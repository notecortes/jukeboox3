package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"aurabox/internal/db"
	"aurabox/internal/events"
	"aurabox/internal/mpd"
)

// TestFuzzySearchAndFTS5Rebuild verifica la reconstrucción de tracks_fts_docsize y la búsqueda tolerante a acentos y erratas.
func TestFuzzySearchAndFTS5Rebuild(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test_fuzzy.db")

	database, err := db.InitDB(dbPath)
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}

	tracks := []db.Track{
		{
			Path:        "local/queen/bohemian.flac",
			Filename:    "bohemian.flac",
			Title:       "Bohemian Rhapsody",
			Artist:      "Queen",
			Album:       "A Night at the Opera",
			AlbumArtist: "Queen",
			Genre:       "Rock",
			Year:        1975,
			Format:      "FLAC",
			SampleRate:  96000,
			Duration:    354,
			Source:      "local",
		},
		{
			Path:        "local/jose/mediterraneo.mp3",
			Filename:    "mediterraneo.mp3",
			Title:       "Mediterráneo",
			Artist:      "José Manuel Serrat",
			Album:       "Mediterráneo",
			AlbumArtist: "José Manuel Serrat",
			Genre:       "Cantautor",
			Year:        1971,
			Format:      "MP3",
			SampleRate:  44100,
			Bitrate:     320,
			Duration:    220,
			Source:      "local",
		},
	}
	for i := range tracks {
		if err := database.UpsertTrack(&tracks[i]); err != nil {
			t.Fatalf("UpsertTrack falló: %v", err)
		}
	}

	// 1. Búsqueda sin acentos ("jose" -> "José Manuel Serrat")
	tracksAccent, _, _, err := database.Search("jose")
	if err != nil {
		t.Fatalf("Search('jose') falló: %v", err)
	}
	if len(tracksAccent) == 0 {
		t.Fatalf("esperaba encontrar pistas para 'jose' (sin acento), pero devolvió 0")
	}

	// 2. Búsqueda tolerante a errata ("Bohemien" -> "Bohemian Rhapsody")
	tracksTypo, _, _, err := database.Search("Bohemien")
	if err != nil {
		t.Fatalf("Search('Bohemien') falló: %v", err)
	}
	if len(tracksTypo) == 0 {
		t.Fatalf("esperaba encontrar 'Bohemian Rhapsody' con errata 'Bohemien', devolvió 0")
	}

	// 3. Simular desincronización de tracks_fts y verificar reconstrucción automática al reabrir DB
	_ = database.Close()
	rawSQL, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open falló: %v", err)
	}
	if _, err := rawSQL.Exec("DELETE FROM tracks_fts"); err != nil {
		_ = rawSQL.Close()
		t.Fatalf("error simulando FTS vacío: %v", err)
	}
	_ = rawSQL.Close()

	reopened, err := db.InitDB(dbPath)
	if err != nil {
		t.Fatalf("InitDB reopen falló: %v", err)
	}
	_ = reopened.Close()

	rawCheck, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open check falló: %v", err)
	}
	defer rawCheck.Close()

	var ftsCount int
	if err := rawCheck.QueryRow("SELECT COUNT(*) FROM tracks_fts_docsize").Scan(&ftsCount); err != nil {
		t.Fatalf("error consultando tracks_fts_docsize: %v", err)
	}
	if ftsCount != 2 {
		t.Fatalf("esperaba tracks_fts_docsize=2 tras rebuild automático, obtenido %d", ftsCount)
	}
}

// TestListeningStatsAndAlbumMetadataEditor valida las estadísticas personales y la edición web de metadatos de álbum.
func TestListeningStatsAndAlbumMetadataEditor(t *testing.T) {
	tmpDir := t.TempDir()
	database, err := db.InitDB(filepath.Join(tmpDir, "test_stats.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	tr := &db.Track{
		Path:        "local/pinkfloyd/time.flac",
		Filename:    "time.flac",
		Title:       "Time",
		Artist:      "Pink Floyd",
		Album:       "The Dark Side of the Moon",
		AlbumArtist: "Pink Floyd",
		Genre:       "Progressive Rock",
		Year:        1973,
		Format:      "FLAC",
		SampleRate:  96000,
		Duration:    413,
		Source:      "local",
	}
	if err := database.UpsertTrack(tr); err != nil {
		t.Fatalf("UpsertTrack falló: %v", err)
	}
	saved, err := database.GetTrackByPath(tr.Path)
	if err != nil || saved == nil {
		t.Fatalf("GetTrackByPath falló: %v", err)
	}
	_ = database.RecordPlayback(saved.ID)
	_ = database.RecordPlayback(saved.ID)

	stats, err := database.GetListeningStats(0)
	if err != nil {
		t.Fatalf("GetListeningStats falló: %v", err)
	}
	if stats.TotalPlays != 2 || stats.FLACTracks != 1 || stats.HiResTracks != 1 {
		t.Fatalf("estadísticas inesperadas: %+v", stats)
	}
	if len(stats.TopArtists) == 0 || stats.TopArtists[0].Name != "Pink Floyd" {
		t.Fatalf("top artists inesperado: %+v", stats.TopArtists)
	}

	albums, err := database.GetAlbumsFiltered(0)
	if err != nil || len(albums) == 0 {
		t.Fatalf("GetAlbumsFiltered falló: %v (len=%d)", err, len(albums))
	}
	if albums[0].MaxSampleRate != 96000 || albums[0].PlayCount != 2 {
		t.Fatalf("metadatos Hi-Res/PlayCount de álbum incorrectos: %+v", albums[0])
	}

	if err := database.UpdateAlbumMetadata(albums[0].ID, "Dark Side (Remaster)", "Pink Floyd", "Art Rock", 1973); err != nil {
		t.Fatalf("UpdateAlbumMetadata falló: err=%v", err)
	}

	after, _, err := database.GetAlbumByID(albums[0].ID)
	if err != nil || after == nil || after.Title != "Dark Side (Remaster)" {
		t.Fatalf("el álbum editado no se reflejó en SQLite: %+v err=%v", after, err)
	}
}

// TestReorderPlaylistTrackBackward verifica que mover una pista hacia atrás en una playlist no viola UNIQUE(playlist_id, position).
func TestReorderPlaylistTrackBackward(t *testing.T) {
	tmpDir := t.TempDir()
	database, err := db.InitDB(filepath.Join(tmpDir, "test_pl.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	var ids []int64
	for i := 1; i <= 3; i++ {
		p := filepath.Join("local", "t"+string(rune('0'+i))+".mp3")
		tr := &db.Track{
			Path:     p,
			Filename: "t" + string(rune('0'+i)) + ".mp3",
			Title:    "Track " + string(rune('0'+i)),
			Artist:   "Artist",
			Album:    "Album",
			Source:   "local",
		}
		if err := database.UpsertTrack(tr); err != nil {
			t.Fatalf("UpsertTrack %d falló: %v", i, err)
		}
		got, err := database.GetTrackByPath(p)
		if err != nil || got == nil {
			t.Fatalf("GetTrackByPath %d falló: %v", i, err)
		}
		ids = append(ids, got.ID)
	}

	pl, err := database.CreatePlaylist("Test", "")
	if err != nil {
		t.Fatalf("CreatePlaylist falló: %v", err)
	}
	if _, err := database.AddTracksToPlaylist(pl.ID, ids); err != nil {
		t.Fatalf("AddTracksToPlaylist falló: %v", err)
	}

	// Mover posición 2 hacia atrás a posición 0 (antes fallaba por UNIQUE)
	if err := database.ReorderPlaylistTrack(pl.ID, 2, 0); err != nil {
		t.Fatalf("ReorderPlaylistTrack(2 -> 0) falló: %v", err)
	}
	detail, err := database.GetPlaylistByID(pl.ID)
	if err != nil || detail == nil || len(detail.Tracks) != 3 {
		t.Fatalf("GetPlaylistByID falló: %v", err)
	}
	tracks := detail.Tracks
	if tracks[0].ID != ids[2] || tracks[1].ID != ids[0] || tracks[2].ID != ids[1] {
		t.Fatalf("orden inesperado tras mover hacia atrás: [%d, %d, %d]", tracks[0].ID, tracks[1].ID, tracks[2].ID)
	}
}

// TestSecurityCSRFSeekAndCoversHD verifica protección CSRF, rechazo de NaN en seek, carátulas ?size=800 y cabeceras 4083.
func TestSecurityCSRFSeekAndCoversHD(t *testing.T) {
	tmpDir := t.TempDir()
	coversDir := filepath.Join(tmpDir, "covers")
	_ = os.MkdirAll(coversDir, 0755)

	// Crear una imagen PNG con ruido aleatorio (> 350 KB) para forzar generación de versión HD 800x800 JPEG
	img := image.NewRGBA(image.Rect(0, 0, 900, 900))
	_, _ = rand.Read(img.Pix)
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png.Encode falló: %v", err)
	}
	origCover := filepath.Join(coversDir, "big_cover.png")
	if err := os.WriteFile(origCover, pngBuf.Bytes(), 0644); err != nil {
		t.Fatalf("WriteFile cover falló: %v", err)
	}

	database, err := db.InitDB(filepath.Join(tmpDir, "sec.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	hub := events.NewHub()
	player := mpd.NewClient(filepath.Join(tmpDir, "missing.sock"), "127.0.0.1", "0", hub, database)
	srv := &Server{
		database:    database,
		eventsHub:   hub,
		player:      player,
		coversDir:   coversDir,
		thumbSem:    make(chan struct{}, 2),
		thumbFlight: make(map[string]chan struct{}),
	}

	mux := http.NewServeMux()
	srv.registerRoutes(mux)
	handler := corsMiddleware(compressionAndSecurityMiddleware(mux))

	// 1. CSRF cross-origin POST bloqueado con 403
	reqCSRF := httptest.NewRequest(http.MethodPost, "http://aurabox.local:4080/api/player/toggle", nil)
	reqCSRF.Header.Set("Origin", "https://evil.example.com")
	recCSRF := httptest.NewRecorder()
	handler.ServeHTTP(recCSRF, reqCSRF)
	if recCSRF.Code != http.StatusForbidden {
		t.Fatalf("esperaba 403 en POST cross-origin, obtenido %d", recCSRF.Code)
	}

	// 2. CSRF Sec-Fetch-Site: cross-site bloqueado con 403
	reqSecFetch := httptest.NewRequest(http.MethodPost, "http://aurabox.local:4080/api/player/toggle", nil)
	reqSecFetch.Header.Set("Sec-Fetch-Site", "cross-site")
	recSecFetch := httptest.NewRecorder()
	handler.ServeHTTP(recSecFetch, reqSecFetch)
	if recSecFetch.Code != http.StatusForbidden {
		t.Fatalf("esperaba 403 con Sec-Fetch-Site: cross-site, obtenido %d", recSecFetch.Code)
	}

	// 3. Seek con NaN rechazado con 400
	reqNaN := httptest.NewRequest(http.MethodPost, "http://aurabox.local:4080/api/player/seek?seconds=NaN", nil)
	reqNaN.Header.Set("Origin", "http://aurabox.local:4080")
	recNaN := httptest.NewRecorder()
	handler.ServeHTTP(recNaN, reqNaN)
	if recNaN.Code != http.StatusBadRequest {
		t.Fatalf("esperaba 400 en seek NaN, obtenido %d", recNaN.Code)
	}

	// 4. Carátula HD ?size=800 genera y sirve JPEG optimizado
	reqHD := httptest.NewRequest(http.MethodGet, "http://aurabox.local:4080/api/covers/big_cover.png?size=800", nil)
	recHD := httptest.NewRecorder()
	handler.ServeHTTP(recHD, reqHD)
	if recHD.Code != http.StatusOK {
		t.Fatalf("esperaba 200 en ?size=800, obtenido %d", recHD.Code)
	}
	if ct := recHD.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("esperaba Content-Type image/jpeg para versión HD, obtenido %q", ct)
	}

	// 5. Endpoint GET /api/stats responde JSON válido
	reqStats := httptest.NewRequest(http.MethodGet, "http://aurabox.local:4080/api/stats?days=30", nil)
	recStats := httptest.NewRecorder()
	handler.ServeHTTP(recStats, reqStats)
	if recStats.Code != http.StatusOK {
		t.Fatalf("esperaba 200 en /api/stats, obtenido %d", recStats.Code)
	}
	var parsedStats db.LibraryStats
	if err := json.Unmarshal(recStats.Body.Bytes(), &parsedStats); err != nil {
		t.Fatalf("JSON inválido en /api/stats: %v", err)
	}

	// 6. Cabeceras de endurecimiento en buildAlexaMux (puerto 4083)
	alexaMux := buildAlexaMux(nil, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	reqAlexa := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4083/health", nil)
	recAlexa := httptest.NewRecorder()
	alexaMux.ServeHTTP(recAlexa, reqAlexa)
	if recAlexa.Header().Get("X-Content-Type-Options") != "nosniff" || recAlexa.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("cabeceras de seguridad faltantes en buildAlexaMux: %+v", recAlexa.Header())
	}
}
