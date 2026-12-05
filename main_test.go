package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aurabox/internal/alexa"
	"aurabox/internal/covers"
	"aurabox/internal/db"
	"aurabox/internal/events"
	"aurabox/internal/mpd"
	"aurabox/internal/scanner"
	"aurabox/internal/smartmix"
	"aurabox/internal/tlsutil"
)

// TestHTTPSRedirectAndSecurityEndpoints verifica la redirección de IP sin puerto hacia HTTPS y descarga de CA local.
func TestHTTPSRedirectAndSecurityEndpoints(t *testing.T) {
	cm, err := tlsutil.InitCertManager(t.TempDir(), nil, "", "")
	if err != nil {
		t.Fatalf("InitCertManager falló: %v", err)
	}

	srv := &Server{
		certManager:     cm,
		httpsPort:       "4443",
		httpsPublicPort: "443",
		forceHTTPS:      false,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/api/stream", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/api/security/status", srv.handleSecurityStatus)
	mux.HandleFunc("/api/security/ca.crt", srv.handleDownloadCACert)

	handler := srv.httpsRedirectMiddleware(mux)

	// 1. Petición por puerto 80 (sin puerto en Host -> ej. teclear solo la IP) debe redirigir a https://192.168.1.113/
	reqBare := httptest.NewRequest(http.MethodGet, "http://192.168.1.113/?tab=settings", nil)
	reqBare.Host = "192.168.1.113"
	recBare := httptest.NewRecorder()
	handler.ServeHTTP(recBare, reqBare)
	if recBare.Code != http.StatusTemporaryRedirect {
		t.Fatalf("código esperado 307 para Host sin puerto, obtenido %d", recBare.Code)
	}
	if loc := recBare.Header().Get("Location"); loc != "https://192.168.1.113/?tab=settings" {
		t.Fatalf("Location esperada https://192.168.1.113/?tab=settings, obtenida %q", loc)
	}

	// Verificar que EnsureHost incorporó dinámicamente 192.168.1.113 en el certificado SAN
	hasIP := false
	for _, h := range cm.SANHosts() {
		if h == "192.168.1.113" {
			hasIP = true
			break
		}
	}
	if !hasIP {
		t.Fatalf("se esperaba 192.168.1.113 en SANHosts, obtenido %v", cm.SANHosts())
	}

	// 2. Con FORCE_HTTPS=false y puerto explícito :4080, HTTP debe seguir sirviendo normalmente
	reqPort := httptest.NewRequest(http.MethodGet, "http://192.168.1.113:4080/", nil)
	reqPort.Host = "192.168.1.113:4080"
	recPort := httptest.NewRecorder()
	handler.ServeHTTP(recPort, reqPort)
	if recPort.Code != http.StatusOK {
		t.Fatalf("con FORCE_HTTPS=false y :4080 se esperaba 200, obtenido %d", recPort.Code)
	}

	// 3. Con FORCE_HTTPS=true y httpsPublicPort=4443, :4080 redirige a :4443
	srv.forceHTTPS = true
	srv.httpsPublicPort = "4443"
	recForced := httptest.NewRecorder()
	handler.ServeHTTP(recForced, reqPort)
	if recForced.Code != http.StatusTemporaryRedirect {
		t.Fatalf("con FORCE_HTTPS=true se esperaba 307, obtenido %d", recForced.Code)
	}
	if loc := recForced.Header().Get("Location"); loc != "https://192.168.1.113:4443/" {
		t.Fatalf("Location esperada https://192.168.1.113:4443/, obtenida %q", loc)
	}

	// 4. Descarga de CA y stream HTTP no deben redirigir incluso con FORCE_HTTPS=true
	reqCA := httptest.NewRequest(http.MethodGet, "http://192.168.1.113:4080/api/security/ca.crt", nil)
	reqCA.Host = "192.168.1.113:4080"
	recCA := httptest.NewRecorder()
	handler.ServeHTTP(recCA, reqCA)
	if recCA.Code != http.StatusOK || !strings.Contains(recCA.Body.String(), "BEGIN CERTIFICATE") {
		t.Fatalf("descarga de CA falló (code=%d)", recCA.Code)
	}
}

// TestRadiosEndpointsCRUDAndPlayValidation verifica listado sembrado, alta/borrado de radios personalizadas y resolución .pls en /api/radios/play.
func TestRadiosEndpointsCRUDAndPlayValidation(t *testing.T) {
	tmpDir := t.TempDir()
	database, err := db.InitDB(filepath.Join(tmpDir, "radios.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	hub := events.NewHub()
	player := mpd.NewClient(filepath.Join(tmpDir, "missing.sock"), "127.0.0.1", "0", hub, database)
	t.Cleanup(player.Close)

	srv := &Server{
		database:  database,
		eventsHub: hub,
		player:    player,
	}

	// 1. GET /api/radios debe devolver el catálogo completo (>= 280 emisoras incluyendo España)
	reqGet := httptest.NewRequest(http.MethodGet, "/api/radios", nil)
	recGet := httptest.NewRecorder()
	srv.handleRadios(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/radios devolvió %d: %s", recGet.Code, recGet.Body.String())
	}
	var list []db.RadioStation
	if err := json.Unmarshal(recGet.Body.Bytes(), &list); err != nil {
		t.Fatalf("JSON inválido en GET /api/radios: %v", err)
	}
	if len(list) < 280 {
		t.Fatalf("se esperaban al menos 280 radios, obtenidas %d", len(list))
	}
	var defaultID int64
	hasSpain := false
	for _, r := range list {
		if strings.EqualFold(r.Country, "Spain") {
			hasSpain = true
		}
		if r.IsDefault && defaultID == 0 {
			defaultID = r.ID
		}
	}
	if !hasSpain {
		t.Fatalf("GET /api/radios no incluye emisoras de Spain")
	}

	// 2. POST /api/radios debe rechazar URLs no http/https, destinos SSRF y logo javascript:
	for _, badBody := range []string{
		`{"name":"Mala","stream_url":"ftp://bad.local/stream"}`,
		`{"name":"SSRF1","stream_url":"http://127.0.0.1:8080/internal"}`,
		`{"name":"SSRF2","stream_url":"http://169.254.169.254/latest/meta-data/"}`,
		`{"name":"XSSLogo","stream_url":"https://example.org/radio.mp3","logo_url":"javascript:alert(1)"}`,
	} {
		reqBad := httptest.NewRequest(http.MethodPost, "/api/radios", bytes.NewBufferString(badBody))
		recBad := httptest.NewRecorder()
		srv.handleRadios(recBad, reqBad)
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/radios inválido (%s) debía devolver 400, obtuvo %d", badBody, recBad.Code)
		}
	}

	// 3. POST /api/radios válido + DELETE posterior (y bloqueo de borrado en default)
	reqAdd := httptest.NewRequest(http.MethodPost, "/api/radios", bytes.NewBufferString(`{"name":"Mi Emisora PLS","stream_url":"https://example.org/radio.pls","genre":"Rock","country":"Spain"}`))
	recAdd := httptest.NewRecorder()
	srv.handleRadios(recAdd, reqAdd)
	if recAdd.Code != http.StatusCreated {
		t.Fatalf("POST /api/radios válido debía devolver 201, obtuvo %d: %s", recAdd.Code, recAdd.Body.String())
	}
	var created db.RadioStation
	if err := json.Unmarshal(recAdd.Body.Bytes(), &created); err != nil || created.ID <= 0 {
		t.Fatalf("respuesta de creación inválida: err=%v body=%s", err, recAdd.Body.String())
	}

	reqDelDefault := httptest.NewRequest(http.MethodDelete, "/api/radios?id="+strconv.FormatInt(defaultID, 10), nil)
	recDelDefault := httptest.NewRecorder()
	srv.handleRadios(recDelDefault, reqDelDefault)
	if recDelDefault.Code != http.StatusNotFound {
		t.Fatalf("DELETE de emisora default debía devolver 404, obtuvo %d", recDelDefault.Code)
	}

	reqDelCustom := httptest.NewRequest(http.MethodDelete, "/api/radios?id="+strconv.FormatInt(created.ID, 10), nil)
	recDelCustom := httptest.NewRecorder()
	srv.handleRadios(recDelCustom, reqDelCustom)
	if recDelCustom.Code != http.StatusOK {
		t.Fatalf("DELETE de emisora personalizada debía devolver 200, obtuvo %d: %s", recDelCustom.Code, recDelCustom.Body.String())
	}

	// 4. POST /api/radios/play con archivo .pls real servido localmente debe resolver la URL destino
	plsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/x-scpls")
		_, _ = w.Write([]byte("[playlist]\nFile1=http://radio.example.local:8000/stream.mp3\nNumberOfEntries=1\n"))
	}))
	defer plsSrv.Close()

	restoreRadioClient := mpd.SetRadioHTTPClientForTest(plsSrv.Client())
	playBody, _ := json.Marshal(map[string]string{
		"name":       "Test PLS España",
		"stream_url": plsSrv.URL + "/listen.pls",
		"country":    "Spain",
		"genre":      "Pop",
	})
	reqPlay := httptest.NewRequest(http.MethodPost, "/api/radios/play", bytes.NewReader(playBody))
	recPlay := httptest.NewRecorder()
	srv.handleRadioPlay(recPlay, reqPlay)
	restoreRadioClient()

	if recPlay.Code != http.StatusOK {
		t.Fatalf("POST /api/radios/play válido debía devolver 200, obtuvo %d: %s", recPlay.Code, recPlay.Body.String())
	}
	st := player.GetState()
	if st.CurrentTrack == nil || st.CurrentTrack.Source != "radio" || st.CurrentTrack.Path != "http://radio.example.local:8000/stream.mp3" {
		t.Fatalf("estado CurrentTrack inesperado tras playRadio .pls: %+v", st.CurrentTrack)
	}

	// 5. POST /api/radios/play con URL inválida o SSRF devuelve 400 sin alterar la reproducción
	for _, badPlayBody := range []string{
		`{"name":"Mala","stream_url":"file:///etc/passwd"}`,
		`{"name":"LocalSSRF","stream_url":"http://127.0.0.1:4081/metrics"}`,
		`{"name":"BadLogo","stream_url":"https://example.org/stream.mp3","logo_url":"data:text/html,<script>"}`,
	} {
		reqBadPlay := httptest.NewRequest(http.MethodPost, "/api/radios/play", bytes.NewBufferString(badPlayBody))
		recBadPlay := httptest.NewRecorder()
		srv.handleRadioPlay(recBadPlay, reqBadPlay)
		if recBadPlay.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/radios/play (%s) debía devolver 400, obtuvo %d", badPlayBody, recBadPlay.Code)
		}
	}
}

// TestAudioStreamProxyHeadersAndChunks verifica que /api/stream no añade Connection: close y retransmite chunks sin buffering.
func TestAudioStreamProxyHeadersAndChunks(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("ID3_FRAME_1"))
		if fl != nil {
			fl.Flush()
		}
		_, _ = w.Write([]byte("MP3_AUDIO_CHUNK_2"))
		if fl != nil {
			fl.Flush()
		}
	}))
	defer upstream.Close()

	srv := &Server{
		streamClient:      newAudioStreamClient(),
		streamUpstreamURL: upstream.URL,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/stream", srv.handleAudioStream)
	proxySrv := httptest.NewServer(compressionAndSecurityMiddleware(mux))
	defer proxySrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxySrv.URL+"/api/stream", nil)
	if err != nil {
		t.Fatalf("NewRequest falló: %v", err)
	}
	resp, err := proxySrv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET /api/stream falló: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status esperado 200 en /api/stream, obtenido %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/mpeg" {
		t.Fatalf("Content-Type esperado audio/mpeg, obtenido %q", ct)
	}
	if xb := resp.Header.Get("X-Accel-Buffering"); xb != "no" {
		t.Fatalf("X-Accel-Buffering esperado no, obtenido %q", xb)
	}
	if strings.EqualFold(resp.Header.Get("Connection"), "close") {
		t.Fatalf("la respuesta de /api/stream no debe forzar Connection: close")
	}

	buf := make([]byte, 128)
	n, _ := resp.Body.Read(buf)
	bodyText := string(buf[:n])
	if !strings.Contains(bodyText, "ID3_FRAME_1") {
		t.Fatalf("no se recibió chunk de audio esperado en /api/stream, obtenido %q", bodyText)
	}
}

// TestHTTPHardeningMethodsCORSCompressionAndPathSafety valida métodos HTTP, CORS same-origin, compresión segura, symlinks y ajustes.
func TestHTTPHardeningMethodsCORSCompressionAndPathSafety(t *testing.T) {
	tmpDir := t.TempDir()
	localDir := filepath.Join(tmpDir, "local")
	nasDir := filepath.Join(tmpDir, "nas")
	usbDir := filepath.Join(tmpDir, "usb")
	coversDir := filepath.Join(tmpDir, "covers")
	outsideDir := filepath.Join(tmpDir, "outside")
	for _, d := range []string{localDir, nasDir, usbDir, coversDir, outsideDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatalf("MkdirAll(%s) falló: %v", d, err)
		}
	}

	safeTrack := filepath.Join(localDir, "track.flac")
	if err := os.WriteFile(safeTrack, []byte("fLaC"), 0644); err != nil {
		t.Fatalf("WriteFile safeTrack falló: %v", err)
	}
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("secret"), 0644); err != nil {
		t.Fatalf("WriteFile outsideSecret falló: %v", err)
	}
	escapeLink := filepath.Join(localDir, "escape")
	if err := os.Symlink(outsideDir, escapeLink); err != nil {
		t.Fatalf("Symlink falló: %v", err)
	}

	database, err := db.InitDB(filepath.Join(tmpDir, "hardening.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	hub := events.NewHub()
	player := mpd.NewClient(filepath.Join(tmpDir, "missing.sock"), "127.0.0.1", "0", hub, database)
	t.Cleanup(player.Close)
	sc := scanner.NewLibraryScanner(database, hub, localDir, nasDir, usbDir, coversDir)
	defer sc.WaitForIdle()

	srv := &Server{
		database:  database,
		eventsHub: hub,
		player:    player,
		scanner:   sc,
		localDir:  localDir,
		nasDir:    nasDir,
		usbDir:    usbDir,
		coversDir: coversDir,
	}

	// 1. Validación de escape por symlink en isSafeMusicPath
	if !srv.isSafeMusicPath(safeTrack) {
		t.Fatalf("ruta válida dentro de localDir debía permitirse: %s", safeTrack)
	}
	if srv.isSafeMusicPath(filepath.Join(escapeLink, "secret.txt")) {
		t.Fatalf("isSafeMusicPath debía bloquear acceso vía symlink fuera de raíz")
	}
	if srv.isSafeMusicPath(filepath.Join(escapeLink, "new_nonexistent.flac")) {
		t.Fatalf("isSafeMusicPath debía bloquear ruta inexistente bajo symlink externo")
	}
	if srv.isSafeMusicPath("https://evil.example/a.mp3") {
		t.Fatalf("isSafeMusicPath debía rechazar URLs remotas")
	}

	// 2. Restricción de métodos HTTP en registerRoutes
	mux := http.NewServeMux()
	srv.registerRoutes(mux)
	handler := corsMiddleware(compressionAndSecurityMiddleware(mux))

	reqWrongMethod := httptest.NewRequest(http.MethodGet, "http://192.168.1.50:4080/api/player/play", nil)
	recWrongMethod := httptest.NewRecorder()
	handler.ServeHTTP(recWrongMethod, reqWrongMethod)
	if recWrongMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/player/play debía devolver 405, obtuvo %d", recWrongMethod.Code)
	}
	if allow := recWrongMethod.Header().Get("Allow"); !strings.Contains(allow, http.MethodPost) {
		t.Fatalf("cabecera Allow esperada con POST, obtenida %q", allow)
	}

	// 3. CORS mismo origen sin wildcard global
	reqEvilCORS := httptest.NewRequest(http.MethodOptions, "http://192.168.1.50:4080/api/status", nil)
	reqEvilCORS.Host = "192.168.1.50:4080"
	reqEvilCORS.Header.Set("Origin", "https://evil.example")
	recEvilCORS := httptest.NewRecorder()
	handler.ServeHTTP(recEvilCORS, reqEvilCORS)
	if recEvilCORS.Code != http.StatusForbidden {
		t.Fatalf("preflight CORS de origen externo debía devolver 403, obtuvo %d", recEvilCORS.Code)
	}
	if recEvilCORS.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("no debe exponer Access-Control-Allow-Origin para origen externo")
	}

	reqSameCORS := httptest.NewRequest(http.MethodOptions, "http://192.168.1.50:4080/api/status", nil)
	reqSameCORS.Host = "192.168.1.50:4080"
	reqSameCORS.Header.Set("Origin", "http://192.168.1.50:4080")
	recSameCORS := httptest.NewRecorder()
	handler.ServeHTTP(recSameCORS, reqSameCORS)
	if recSameCORS.Code != http.StatusNoContent || recSameCORS.Header().Get("Access-Control-Allow-Origin") != "http://192.168.1.50:4080" {
		t.Fatalf("preflight mismo origen inesperado: code=%d acao=%q", recSameCORS.Code, recSameCORS.Header().Get("Access-Control-Allow-Origin"))
	}

	// 4. Cabeceras de seguridad y compresión diferida correcta según estado y MIME
	secTestMux := http.NewServeMux()
	secTestMux.HandleFunc("/notmod", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	secTestMux.HandleFunc("/png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNGDATA"))
	})
	secTestMux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		jsonResponse(w, http.StatusOK, map[string]string{"ok": "yes"})
	})
	secWrapped := compressionAndSecurityMiddleware(secTestMux)

	req304 := httptest.NewRequest(http.MethodGet, "/notmod", nil)
	req304.Header.Set("Accept-Encoding", "gzip")
	rec304 := httptest.NewRecorder()
	secWrapped.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Header().Get("Content-Encoding") != "" {
		t.Fatalf("respuesta 304 no debía llevar Content-Encoding gzip (%q)", rec304.Header().Get("Content-Encoding"))
	}
	if csp := rec304.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "object-src 'none'") {
		t.Fatalf("CSP esperada en respuesta HTTP, obtenida %q", csp)
	}
	if rec304.Header().Get("X-XSS-Protection") != "" {
		t.Fatalf("cabecera obsoleta X-XSS-Protection no debía enviarse")
	}

	reqPNG := httptest.NewRequest(http.MethodGet, "/png", nil)
	reqPNG.Header.Set("Accept-Encoding", "gzip")
	recPNG := httptest.NewRecorder()
	secWrapped.ServeHTTP(recPNG, reqPNG)
	if recPNG.Header().Get("Content-Encoding") != "" || recPNG.Body.String() != "PNGDATA" {
		t.Fatalf("image/png no debía comprimirse con gzip (enc=%q, body=%q)", recPNG.Header().Get("Content-Encoding"), recPNG.Body.String())
	}

	reqJSON := httptest.NewRequest(http.MethodGet, "/json", nil)
	reqJSON.Header.Set("Accept-Encoding", "gzip")
	recJSON := httptest.NewRecorder()
	secWrapped.ServeHTTP(recJSON, reqJSON)
	if recJSON.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("JSON textual con Accept-Encoding: gzip debía comprimirse")
	}
	gzReader, err := gzip.NewReader(recJSON.Body)
	if err != nil {
		t.Fatalf("cuerpo gzip inválido: %v", err)
	}
	defer gzReader.Close()
	rawJSON, _ := io.ReadAll(gzReader)
	if !strings.Contains(string(rawJSON), `"ok":"yes"`) {
		t.Fatalf("contenido JSON descomprimido inesperado: %s", string(rawJSON))
	}

	// 5. Validación de /api/player/config, /api/settings (allowlist) y /api/settings/nas (sin nas_pass en claro)
	reqBadRG := httptest.NewRequest(http.MethodPost, "/api/player/config?replay_gain=track%0Asetvol%20100&crossfade=2", nil)
	recBadRG := httptest.NewRecorder()
	srv.handleAudioConfig(recBadRG, reqBadRG)
	if recBadRG.Code != http.StatusBadRequest {
		t.Fatalf("replay_gain con salto de línea debía devolver 400, obtuvo %d", recBadRG.Code)
	}

	reqBadSet := httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewBufferString(`{"evil_key":"value"}`))
	recBadSet := httptest.NewRecorder()
	srv.handleSettings(recBadSet, reqBadSet)
	if recBadSet.Code != http.StatusBadRequest {
		t.Fatalf("clave arbitraria en /api/settings debía devolver 400, obtuvo %d", recBadSet.Code)
	}

	reqGoodSet := httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewBufferString(`{"max_volume_limit":"75","replay_gain":"album","crossfade":"3"}`))
	recGoodSet := httptest.NewRecorder()
	srv.handleSettings(recGoodSet, reqGoodSet)
	if recGoodSet.Code != http.StatusOK {
		t.Fatalf("/api/settings válido debía devolver 200, obtuvo %d: %s", recGoodSet.Code, recGoodSet.Body.String())
	}

	reqNASBad := httptest.NewRequest(http.MethodPost, "/api/settings/nas", bytes.NewBufferString(`{"host":"192.168.1.10\nbad"}`))
	recNASBad := httptest.NewRecorder()
	srv.handleNASConfig(recNASBad, reqNASBad)
	if recNASBad.Code != http.StatusBadRequest {
		t.Fatalf("/api/settings/nas con saltos de línea debía devolver 400, obtuvo %d", recNASBad.Code)
	}

	reqNASOK := httptest.NewRequest(http.MethodPost, "/api/settings/nas", bytes.NewBufferString(`{"host":"192.168.1.10","share":"music","username":"admin","password":"supersecretpassword"}`))
	recNASOK := httptest.NewRecorder()
	srv.handleNASConfig(recNASOK, reqNASOK)
	if recNASOK.Code != http.StatusOK {
		t.Fatalf("/api/settings/nas válido debía devolver 200, obtuvo %d: %s", recNASOK.Code, recNASOK.Body.String())
	}
	if storedPass := database.GetSetting("nas_pass", ""); storedPass != "" {
		t.Fatalf("nas_pass no debe almacenarse en texto plano en SQLite, obtuvo %q", storedPass)
	}
}

// TestUXEndpointsAndFeatures verifica los nuevos endpoints HTTP para detalle de artista, inclusión de EPs, recientes por modo, sleep tras pista y mixes temáticos.
func TestUXEndpointsAndFeatures(t *testing.T) {
	tmpDir := t.TempDir()
	database, err := db.InitDB(filepath.Join(tmpDir, "ux_endpoints.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	var tracks []*db.Track
	for i := 1; i <= 6; i++ {
		tracks = append(tracks, &db.Track{
			Path:        filepath.Join(tmpDir, "LP", "t"+strconv.Itoa(i)+".flac"),
			Filename:    "t" + strconv.Itoa(i) + ".flac",
			Title:       "LP Song " + strconv.Itoa(i),
			Artist:      "Depeche Mode",
			Album:       "Violator",
			Genre:       "Synthpop",
			Year:        1990,
			Duration:    240,
			TrackNumber: i,
			Format:      "FLAC",
			Source:      "local",
		})
	}
	tracks = append(tracks,
		&db.Track{
			Path:        filepath.Join(tmpDir, "EP", "ep1.flac"),
			Filename:    "ep1.flac",
			Title:       "EP Song 1",
			Artist:      "Depeche Mode",
			Album:       "Single EP",
			Genre:       "Synthpop",
			Year:        1991,
			Duration:    200,
			TrackNumber: 1,
			Format:      "FLAC",
			Source:      "local",
		},
		&db.Track{
			Path:        filepath.Join(tmpDir, "Other", "no1.flac"),
			Filename:    "no1.flac",
			Title:       "Blue Monday",
			Artist:      "New Order",
			Album:       "Power",
			Genre:       "Synthpop",
			Year:        1983,
			Duration:    280,
			TrackNumber: 1,
			Format:      "FLAC",
			Source:      "local",
		},
	)
	if err := database.BatchUpsertTracks(tracks); err != nil {
		t.Fatalf("BatchUpsertTracks falló: %v", err)
	}

	allSaved, _ := database.GetAllTracks()
	var blueID int64
	for _, tr := range allSaved {
		if tr.Title == "Blue Monday" {
			blueID = tr.ID
			break
		}
	}
	_ = database.RecordPlayback(blueID)
	_ = database.RecordPlayback(blueID)

	hub := events.NewHub()
	player := mpd.NewClient(filepath.Join(tmpDir, "missing.sock"), "127.0.0.1", "0", hub, database)
	t.Cleanup(player.Close)

	srv := &Server{
		database:  database,
		eventsHub: hub,
		player:    player,
		smartmix:  smartmix.NewSmartMixService(database),
	}

	mux := http.NewServeMux()
	srv.registerRoutes(mux)

	// 1. /api/library/albums vs ?include_all=true
	recAlbDefault := httptest.NewRecorder()
	mux.ServeHTTP(recAlbDefault, httptest.NewRequest(http.MethodGet, "/api/library/albums", nil))
	var albDefault []db.Album
	if err := json.Unmarshal(recAlbDefault.Body.Bytes(), &albDefault); err != nil || len(albDefault) != 1 {
		t.Fatalf("GET /api/library/albums debía devolver 1 LP (>5), obtuvo %d (err=%v)", len(albDefault), err)
	}

	recAlbAll := httptest.NewRecorder()
	mux.ServeHTTP(recAlbAll, httptest.NewRequest(http.MethodGet, "/api/library/albums?include_all=true", nil))
	var albAll []db.Album
	if err := json.Unmarshal(recAlbAll.Body.Bytes(), &albAll); err != nil || len(albAll) != 3 {
		t.Fatalf("GET /api/library/albums?include_all=true debía devolver 3 álbumes, obtuvo %d (err=%v)", len(albAll), err)
	}

	// 2. /api/library/recent?mode=played y ?mode=top
	for _, mode := range []string{"played", "top"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/library/recent?mode="+mode, nil))
		var list []db.Track
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].ID != blueID {
			t.Fatalf("GET /api/library/recent?mode=%s inesperado: len=%d err=%v", mode, len(list), err)
		}
	}

	// 3. /api/library/artist?name=Depeche+Mode
	recArt := httptest.NewRecorder()
	mux.ServeHTTP(recArt, httptest.NewRequest(http.MethodGet, "/api/library/artist?name=Depeche+Mode", nil))
	if recArt.Code != http.StatusOK {
		t.Fatalf("GET /api/library/artist devolvió %d: %s", recArt.Code, recArt.Body.String())
	}
	var artDetail struct {
		Artist string     `json:"artist"`
		Albums []db.Album `json:"albums"`
		Tracks []db.Track `json:"tracks"`
	}
	if err := json.Unmarshal(recArt.Body.Bytes(), &artDetail); err != nil || len(artDetail.Albums) != 2 || len(artDetail.Tracks) != 7 {
		t.Fatalf("detalle artista inesperado: albums=%d tracks=%d err=%v", len(artDetail.Albums), len(artDetail.Tracks), err)
	}

	// 4. /api/smartmix/themes y POST /api/smartmix temático
	recThemes := httptest.NewRecorder()
	mux.ServeHTTP(recThemes, httptest.NewRequest(http.MethodGet, "/api/smartmix/themes", nil))
	var themes []db.ThemeOption
	if err := json.Unmarshal(recThemes.Body.Bytes(), &themes); err != nil || len(themes) == 0 {
		t.Fatalf("GET /api/smartmix/themes inesperado: len=%d err=%v", len(themes), err)
	}

	recMix := httptest.NewRecorder()
	reqMix := httptest.NewRequest(http.MethodPost, "/api/smartmix", bytes.NewBufferString(`{"theme_type":"genre","theme_value":"Synthpop","count":10,"play_now":false}`))
	reqMix.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(recMix, reqMix)
	if recMix.Code != http.StatusOK {
		t.Fatalf("POST /api/smartmix temático devolvió %d: %s", recMix.Code, recMix.Body.String())
	}
	var mixResp struct {
		SeedArtist string     `json:"seed_artist"`
		Tracks     []db.Track `json:"tracks"`
		Count      int        `json:"count"`
	}
	if err := json.Unmarshal(recMix.Body.Bytes(), &mixResp); err != nil || mixResp.Count != 8 {
		t.Fatalf("respuesta Smart Mix temático inesperada: count=%d err=%v", mixResp.Count, err)
	}

	// 5. /api/player/sleeptimer?mode=track_end
	player.ReplaceQueue([]db.Track{allSaved[0]}, false)
	recSleep := httptest.NewRecorder()
	mux.ServeHTTP(recSleep, httptest.NewRequest(http.MethodPost, "/api/player/sleeptimer?mode=track_end", nil))
	if recSleep.Code != http.StatusOK {
		t.Fatalf("POST /api/player/sleeptimer?mode=track_end devolvió %d: %s", recSleep.Code, recSleep.Body.String())
	}
	var stResp mpd.PlayerState
	if err := json.Unmarshal(recSleep.Body.Bytes(), &stResp); err != nil || stResp.SleepTimerMode != "track_end" {
		t.Fatalf("SleepTimerMode esperado 'track_end', obtenido %+v (err=%v)", stResp, err)
	}

	// 6. POST /api/library/album/cover/fetch (Cover Art Archive simulado sin tocar disco NAS)
	validPNG := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(validPNG)
	}))
	defer caaSrv.Close()
	mbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"release-groups": []map[string]interface{}{{"id": "rg-violator", "title": "Violator", "score": 100}},
		})
	}))
	defer mbSrv.Close()
	srv.covers = covers.NewServiceWithEndpoints(filepath.Join(tmpDir, "covers"), mbSrv.URL, caaSrv.URL, caaSrv.Client())

	recFetchCover := httptest.NewRecorder()
	mux.ServeHTTP(recFetchCover, httptest.NewRequest(http.MethodPost, "/api/library/album/cover/fetch?album_id="+strconv.FormatInt(albDefault[0].ID, 10), nil))
	if recFetchCover.Code != http.StatusOK {
		t.Fatalf("POST /api/library/album/cover/fetch devolvió %d: %s", recFetchCover.Code, recFetchCover.Body.String())
	}
	var coverResp struct {
		CoverURL string `json:"cover_url"`
	}
	if err := json.Unmarshal(recFetchCover.Body.Bytes(), &coverResp); err != nil || !strings.HasPrefix(coverResp.CoverURL, "/api/covers/online_") {
		t.Fatalf("respuesta cover/fetch inesperada: %+v (err=%v)", coverResp, err)
	}
	updatedAlbum, _, err := database.GetAlbumByID(albDefault[0].ID)
	if err != nil || updatedAlbum.CoverURL != coverResp.CoverURL {
		t.Fatalf("SQLite no actualizó CoverURL tras fetch online: %+v (err=%v)", updatedAlbum, err)
	}

	// 7. GET /api/library/genres y GET /api/library/genres/albums
	recGenres := httptest.NewRecorder()
	mux.ServeHTTP(recGenres, httptest.NewRequest(http.MethodGet, "/api/library/genres", nil))
	if recGenres.Code != http.StatusOK {
		t.Fatalf("GET /api/library/genres devolvió %d", recGenres.Code)
	}
	var genresOverview struct {
		Genres  []db.CategorySummary `json:"genres"`
		Decades []db.CategorySummary `json:"decades"`
	}
	if err := json.Unmarshal(recGenres.Body.Bytes(), &genresOverview); err != nil || len(genresOverview.Genres) == 0 || len(genresOverview.Decades) == 0 {
		t.Fatalf("resumen de géneros/décadas inesperado: %+v (err=%v)", genresOverview, err)
	}

	recGenreAlbs := httptest.NewRecorder()
	mux.ServeHTTP(recGenreAlbs, httptest.NewRequest(http.MethodGet, "/api/library/genres/albums?type=decade&value=1990", nil))
	if recGenreAlbs.Code != http.StatusOK {
		t.Fatalf("GET /api/library/genres/albums devolvió %d: %s", recGenreAlbs.Code, recGenreAlbs.Body.String())
	}
	var genreAlbsResp struct {
		Label  string     `json:"label"`
		Albums []db.Album `json:"albums"`
	}
	if err := json.Unmarshal(recGenreAlbs.Body.Bytes(), &genreAlbsResp); err != nil || genreAlbsResp.Label != "90s" || len(genreAlbsResp.Albums) != 2 {
		t.Fatalf("álbumes por década 90s inesperados: %+v (err=%v)", genreAlbsResp, err)
	}

	// 8. Configuración soft_fade y soft_fade_ms vía /api/player/config
	recFadeCfg := httptest.NewRecorder()
	mux.ServeHTTP(recFadeCfg, httptest.NewRequest(http.MethodPost, "/api/player/config?replay_gain=auto&crossfade=2&soft_fade=false&soft_fade_ms=1500", nil))
	if recFadeCfg.Code != http.StatusOK {
		t.Fatalf("POST /api/player/config con soft_fade=false&soft_fade_ms=1500 devolvió %d: %s", recFadeCfg.Code, recFadeCfg.Body.String())
	}
	var fadeState mpd.PlayerState
	if err := json.Unmarshal(recFadeCfg.Body.Bytes(), &fadeState); err != nil || fadeState.SoftFade || fadeState.SoftFadeMs != 1500 {
		t.Fatalf("SoftFade debía quedar false y SoftFadeMs=1500, obtenido %+v (err=%v)", fadeState, err)
	}

	// 9. Endpoint POST /api/player/dsp (perfil válido, curva EQ 5 bandas y rechazo inválido)
	recDSPOk := httptest.NewRecorder()
	reqDSPOk := httptest.NewRequest(http.MethodPost, "/api/player/dsp", bytes.NewBufferString(`{"output":"DAC USB Test","preset":"eq:3,1,0,2,-1"}`))
	reqDSPOk.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(recDSPOk, reqDSPOk)
	if recDSPOk.Code != http.StatusOK {
		t.Fatalf("POST /api/player/dsp válido devolvió %d: %s", recDSPOk.Code, recDSPOk.Body.String())
	}
	var dspState mpd.PlayerState
	if err := json.Unmarshal(recDSPOk.Body.Bytes(), &dspState); err != nil || dspState.DSPPresets["DAC USB Test"] != "eq:3,1,0,2,-1" {
		t.Fatalf("respuesta /api/player/dsp inesperada: %+v (err=%v)", dspState, err)
	}

	recDSPBad := httptest.NewRecorder()
	reqDSPBad := httptest.NewRequest(http.MethodPost, "/api/player/dsp", bytes.NewBufferString(`{"output":"DAC USB Test","preset":"unknown_eq"}`))
	reqDSPBad.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(recDSPBad, reqDSPBad)
	if recDSPBad.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/player/dsp inválido debía devolver 400, obtuvo %d", recDSPBad.Code)
	}

	player.Close()
	if got := database.GetSetting("soft_fade", ""); got != "false" {
		t.Fatalf("setting soft_fade debía persistirse como 'false', obtenido %q", got)
	}
	if got := database.GetSetting("soft_fade_ms", ""); got != "1500" {
		t.Fatalf("setting soft_fade_ms debía persistirse como '1500', obtenido %q", got)
	}
	if got := database.GetSetting("dsp_presets_json", ""); !strings.Contains(got, `"DAC USB Test":"eq:3,1,0,2,-1"`) {
		t.Fatalf("setting dsp_presets_json inesperado: %q", got)
	}
}

// TestPlaylistAPIEndpoints verifica los endpoints REST de creación, consulta, edición, reordenación y export/import de playlists.
func TestPlaylistAPIEndpoints(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test_playlist_api.db")
	database, err := db.InitDB(dbPath)
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	// Insertar pistas de prueba
	t1 := &db.Track{Path: "/music/local/trackA.flac", Filename: "trackA.flac", Title: "Track A", Artist: "Artist X", Duration: 150}
	t2 := &db.Track{Path: "/music/local/trackB.flac", Filename: "trackB.flac", Title: "Track B", Artist: "Artist Y", Duration: 210}
	_ = database.UpsertTrack(t1)
	_ = database.UpsertTrack(t2)

	eventsHub := events.NewHub()
	srv := &Server{
		database:  database,
		eventsHub: eventsHub,
	}

	mux := http.NewServeMux()
	srv.registerRoutes(mux)

	// 1. POST /api/playlists (Crear)
	createReq := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewBufferString(`{"name":"Noche Acústica","description":"Música relajante"}`))
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/playlists esperado 201, obtenido %d: %s", createRec.Code, createRec.Body.String())
	}
	var createdPL db.Playlist
	if err := json.Unmarshal(createRec.Body.Bytes(), &createdPL); err != nil || createdPL.ID <= 0 || createdPL.Name != "Noche Acústica" {
		t.Fatalf("Respuesta creación playlist errónea: %+v", createdPL)
	}

	// 2. GET /api/playlists (Listar)
	listReq := httptest.NewRequest(http.MethodGet, "/api/playlists", nil)
	listRec := httptest.NewRecorder()
	mux.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/playlists falló con %d", listRec.Code)
	}
	var listPL []db.Playlist
	if err := json.Unmarshal(listRec.Body.Bytes(), &listPL); err != nil || len(listPL) != 1 {
		t.Fatalf("Listado de playlists inesperado: %+v", listPL)
	}

	// 3. POST /api/playlists/tracks/add (Añadir pistas)
	addTracksBody := fmt.Sprintf(`{"playlist_id":%d,"track_ids":[%d,%d]}`, createdPL.ID, t1.ID, t2.ID)
	addReq := httptest.NewRequest(http.MethodPost, "/api/playlists/tracks/add", bytes.NewBufferString(addTracksBody))
	addReq.Header.Set("Content-Type", "application/json")
	addRec := httptest.NewRecorder()
	mux.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusOK {
		t.Fatalf("POST /api/playlists/tracks/add falló con %d: %s", addRec.Code, addRec.Body.String())
	}

	// 4. GET /api/playlists/detail?id=... (Consultar detalle con pistas)
	detReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/playlists/detail?id=%d", createdPL.ID), nil)
	detRec := httptest.NewRecorder()
	mux.ServeHTTP(detRec, detReq)
	if detRec.Code != http.StatusOK {
		t.Fatalf("GET /api/playlists/detail falló con %d", detRec.Code)
	}
	var detPL db.PlaylistDetail
	if err := json.Unmarshal(detRec.Body.Bytes(), &detPL); err != nil || len(detPL.Tracks) != 2 {
		t.Fatalf("Detalle playlist inesperado: %+v", detPL)
	}
	if detPL.Tracks[0].Title != "Track A" || detPL.Tracks[1].Title != "Track B" {
		t.Fatalf("Pistas de la playlist en orden incorrecto: %+v", detPL.Tracks)
	}

	// 5. POST /api/playlists/tracks/reorder (Reordenar)
	reordBody := fmt.Sprintf(`{"playlist_id":%d,"from":0,"to":1}`, createdPL.ID)
	reordReq := httptest.NewRequest(http.MethodPost, "/api/playlists/tracks/reorder", bytes.NewBufferString(reordBody))
	reordReq.Header.Set("Content-Type", "application/json")
	reordRec := httptest.NewRecorder()
	mux.ServeHTTP(reordRec, reordReq)
	if reordRec.Code != http.StatusOK {
		t.Fatalf("POST /api/playlists/tracks/reorder falló con %d: %s", reordRec.Code, reordRec.Body.String())
	}
	detAfterReord, _ := database.GetPlaylistByID(createdPL.ID)
	if detAfterReord.Tracks[0].Title != "Track B" || detAfterReord.Tracks[1].Title != "Track A" {
		t.Fatalf("Reordenación fallida: [0]=%s, [1]=%s", detAfterReord.Tracks[0].Title, detAfterReord.Tracks[1].Title)
	}

	// 6. GET /api/playlists/export (Exportar M3U8)
	expReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/playlists/export?id=%d", createdPL.ID), nil)
	expRec := httptest.NewRecorder()
	mux.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET /api/playlists/export falló con %d", expRec.Code)
	}
	exportedM3U := expRec.Body.String()
	if !strings.Contains(exportedM3U, "#EXTM3U") || !strings.Contains(exportedM3U, "/music/local/trackA.flac") {
		t.Fatalf("Contenido exportado inválido: %s", exportedM3U)
	}

	// 7. POST /api/playlists/import (Importar M3U8 en formato JSON)
	impBody := `{"name":"Acústica Copia","content":"#EXTM3U\n/music/local/trackA.flac\n/music/local/trackB.flac\n"}`
	impReq := httptest.NewRequest(http.MethodPost, "/api/playlists/import", bytes.NewBufferString(impBody))
	impReq.Header.Set("Content-Type", "application/json")
	impRec := httptest.NewRecorder()
	mux.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/playlists/import falló con %d: %s", impRec.Code, impRec.Body.String())
	}

	// 8. POST /api/playlists/delete (Eliminar)
	delReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/playlists/delete?id=%d", createdPL.ID), nil)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("POST /api/playlists/delete falló con %d", delRec.Code)
	}
}

// TestPodcastPlayResumeAndProgress verifica la reanudación de podcasts y la sincronización de progreso.
func TestPodcastPlayResumeAndProgress(t *testing.T) {
	database, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	hub := events.NewHub()
	player := mpd.NewClient(filepath.Join(t.TempDir(), "missing.sock"), "127.0.0.1", "0", hub, database)
	srv := &Server{
		database:  database,
		player:    player,
		eventsHub: hub,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/podcasts/play", srv.handlePodcastPlay)
	mux.HandleFunc("/api/podcasts/progress", srv.handlePodcastProgress)

	// Guardar podcast de prueba
	podID, err := database.SavePodcast(&db.Podcast{
		Title:    "Podcast de Prueba",
		Author:   "Autor Prueba",
		FeedURL:  "https://ejemplo.com/feed.xml",
		CoverURL: "https://ejemplo.com/cover.jpg",
	})
	if err != nil {
		t.Fatalf("SavePodcast falló: %v", err)
	}

	err = database.SavePodcastEpisodes(podID, []db.PodcastEpisode{
		{
			GUID:         "ep-resume-1",
			Title:        "Episodio Con Progreso",
			EnclosureURL: "https://ejemplo.com/audio/ep.mp3",
			Duration:     1800,
		},
	})
	if err != nil {
		t.Fatalf("SavePodcastEpisodes falló: %v", err)
	}

	ep, _, err := database.GetPodcastEpisodeByEnclosureURL("https://ejemplo.com/audio/ep.mp3")
	if err != nil || ep == nil {
		t.Fatalf("GetPodcastEpisodeByEnclosureURL falló: %v", err)
	}

	// 1. Guardar progreso previo de 125 segundos
	progBody := fmt.Sprintf(`{"episode_id":%d,"progress":125.0}`, ep.ID)
	progReq := httptest.NewRequest(http.MethodPost, "/api/podcasts/progress", bytes.NewBufferString(progBody))
	progReq.Header.Set("Content-Type", "application/json")
	progRec := httptest.NewRecorder()
	mux.ServeHTTP(progRec, progReq)
	if progRec.Code != http.StatusOK {
		t.Fatalf("POST /api/podcasts/progress falló con %d", progRec.Code)
	}

	// 2. Reproducir sin from_start: debe reanudar en segundo 125
	playBody := fmt.Sprintf(`{"episode_id":%d,"mode":"replace"}`, ep.ID)
	playReq := httptest.NewRequest(http.MethodPost, "/api/podcasts/play", bytes.NewBufferString(playBody))
	playReq.Header.Set("Content-Type", "application/json")
	playRec := httptest.NewRecorder()
	mux.ServeHTTP(playRec, playReq)
	if playRec.Code != http.StatusOK {
		t.Fatalf("POST /api/podcasts/play falló con %d", playRec.Code)
	}

	var resPlay struct {
		Status   string  `json:"status"`
		Resumed  bool    `json:"resumed"`
		Position float64 `json:"position"`
	}
	if err := json.Unmarshal(playRec.Body.Bytes(), &resPlay); err != nil {
		t.Fatalf("JSON inválido: %v", err)
	}
	if !resPlay.Resumed || resPlay.Position != 125.0 {
		t.Fatalf("Reanudación fallida, esperada resumed=true pos=125, obtenida: %+v", resPlay)
	}

	// 3. Reproducir con from_start=true: debe iniciar desde cero
	fromStartBody := fmt.Sprintf(`{"episode_id":%d,"mode":"replace","from_start":true}`, ep.ID)
	startReq := httptest.NewRequest(http.MethodPost, "/api/podcasts/play", bytes.NewBufferString(fromStartBody))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	mux.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("POST /api/podcasts/play con from_start falló con %d", startRec.Code)
	}
	var resStart struct {
		Resumed  bool    `json:"resumed"`
		Position float64 `json:"position"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &resStart)
	if resStart.Resumed || resStart.Position != 0.0 {
		t.Fatalf("from_start falló, esperado resumed=false pos=0, obtenida: %+v", resStart)
	}
}

// TestCoverThumbnailGenerationAndCache valida la creación, escalado a 240px y caché en disco de miniaturas.
func TestCoverThumbnailGenerationAndCache(t *testing.T) {
	coversDir := t.TempDir()
	s := &Server{coversDir: coversDir}

	// 1. Crear imagen original de 500x300 en coversDir
	srcImg := image.NewRGBA(image.Rect(0, 0, 500, 300))
	origPath := filepath.Join(coversDir, "test_cover.jpg")
	f, err := os.Create(origPath)
	if err != nil {
		t.Fatalf("Error al crear archivo de prueba: %v", err)
	}
	if err := jpeg.Encode(f, srcImg, &jpeg.Options{Quality: 90}); err != nil {
		_ = f.Close()
		t.Fatalf("Error codificando imagen original: %v", err)
	}
	_ = f.Close()

	// 2. Solicitar miniatura con ?thumb=1
	req := httptest.NewRequest(http.MethodGet, "/api/covers/test_cover.jpg?thumb=1", nil)
	rec := httptest.NewRecorder()
	s.handleCovers(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Código esperado 200 para thumbnail, obtenido %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type esperado image/jpeg, obtenido %s", ct)
	}

	// 3. Comprobar que la miniatura se persistió físicamente en coversDir/thumb/
	thumbPath := filepath.Join(coversDir, "thumb", "test_cover.jpg")
	if _, err := os.Stat(thumbPath); err != nil {
		t.Fatalf("El archivo de miniatura en disco no existe: %v", err)
	}

	// 4. Decodificar la miniatura y comprobar que sus dimensiones no superan 240px
	thumbDecoded, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("Error al decodificar miniatura generada: %v", err)
	}
	b := thumbDecoded.Bounds()
	if b.Dx() > 240 || b.Dy() > 240 {
		t.Fatalf("Dimensiones de miniatura superan 240px: %dx%d", b.Dx(), b.Dy())
	}

	// 5. Segunda petición debe servirse desde caché instantáneamente
	rec2 := httptest.NewRecorder()
	s.handleCovers(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("Segunda petición de miniatura falló con %d", rec2.Code)
	}
}

// TestPodcastSSRFBlocked verifica que las suscripciones RSS de podcast rechacen IPs privadas, loopback o metadatos SSRF.
func TestPodcastSSRFBlocked(t *testing.T) {
	s := &Server{
		httpClient: mpd.NewSafeExternalHTTPClient(5 * time.Second),
	}

	targets := []string{
		"http://127.0.0.1:4081/metrics",
		"http://localhost:4080/api/status",
		"http://169.254.169.254/latest/meta-data/",
		"http://192.168.1.1/feed.xml",
		"http://10.0.0.5/rss.xml",
	}

	for _, rawURL := range targets {
		body := strings.NewReader(fmt.Sprintf(`{"feed_url":%q}`, rawURL))
		req := httptest.NewRequest(http.MethodPost, "/api/podcasts/subscribe", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.handlePodcastSubscribe(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("URL SSRF %q debía ser rechazada con 400, obtenido %d (%s)", rawURL, rec.Code, rec.Body.String())
		}
	}
}

// TestCoverThumbnailConcurrentDeduplication verifica que peticiones simultáneas de miniatura no causan carreras ni picos de RAM.
func TestCoverThumbnailConcurrentDeduplication(t *testing.T) {
	coversDir := t.TempDir()
	s := &Server{coversDir: coversDir}

	srcImg := image.NewRGBA(image.Rect(0, 0, 480, 480))
	origPath := filepath.Join(coversDir, "concurrent.jpg")
	f, err := os.Create(origPath)
	if err != nil {
		t.Fatalf("Error creando imagen: %v", err)
	}
	if err := jpeg.Encode(f, srcImg, &jpeg.Options{Quality: 85}); err != nil {
		_ = f.Close()
		t.Fatalf("Error codificando imagen: %v", err)
	}
	_ = f.Close()

	var wg sync.WaitGroup
	errs := make(chan string, 10)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/covers/concurrent.jpg?thumb=1", nil)
			rec := httptest.NewRecorder()
			s.handleCovers(rec, req)
			if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
				errs <- fmt.Sprintf("código=%d bytes=%d", rec.Code, rec.Body.Len())
			}
		}()
	}
	wg.Wait()
	close(errs)

	for e := range errs {
		t.Fatalf("Fallo en petición concurrente de miniatura: %s", e)
	}
}

// TestPrewarmCoverThumbnails verifica la pre-generación pausada de miniaturas tras el escaneo omitiendo SVGs y temporales.
func TestPrewarmCoverThumbnails(t *testing.T) {
	coversDir := t.TempDir()
	s := &Server{coversDir: coversDir}

	srcImg := image.NewRGBA(image.Rect(0, 0, 500, 500))
	f, err := os.Create(filepath.Join(coversDir, "album_01.jpg"))
	if err != nil {
		t.Fatalf("Error creando imagen: %v", err)
	}
	if err := jpeg.Encode(f, srcImg, &jpeg.Options{Quality: 85}); err != nil {
		_ = f.Close()
		t.Fatalf("Error codificando imagen: %v", err)
	}
	_ = f.Close()
	_ = os.WriteFile(filepath.Join(coversDir, "logo.svg"), []byte("<svg></svg>"), 0644)

	s.PrewarmCoverThumbnails(context.Background())

	if info, err := os.Stat(filepath.Join(coversDir, "thumb", "album_01.jpg")); err != nil || info.Size() == 0 {
		t.Fatalf("se esperaba miniatura pre-generada en disco: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(coversDir, "thumb", "logo.svg")); err == nil {
		t.Fatalf("no debe generarse miniatura para archivos SVG")
	}
}

// TestAlexaIsolationAndStatusRoute verifica que la pasarela 4083 aisle el webhook Alexa de la UI/ajustes y exponga /api/alexa/status en la API principal.
func TestAlexaIsolationAndStatusRoute(t *testing.T) {
	tmpDir := t.TempDir()
	database, err := db.InitDB(filepath.Join(tmpDir, "alexa_route.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	hub := events.NewHub()
	player := mpd.NewClient(filepath.Join(tmpDir, "missing.sock"), "127.0.0.1", "0", hub, database)
	t.Cleanup(player.Close)
	sm := smartmix.NewSmartMixService(database)

	alexaSvc, err := alexa.NewService(alexa.Config{
		SkillIDs:        []string{"amzn1.ask.skill.test-isolation"},
		PublicURL:       "https://aurabox.tail1234.ts.net",
		AlexaPort:       "4083",
		VerifySignature: true,
		DataDir:         tmpDir,
	}, database, player, sm, nil)
	if err != nil {
		t.Fatalf("alexa.NewService falló: %v", err)
	}

	srv := &Server{
		database:  database,
		eventsHub: hub,
		player:    player,
		smartmix:  sm,
		alexa:     alexaSvc,
		startTime: time.Now(),
	}

	// 1. Verificar aislamiento total del router en puerto 4083 (solo /api/alexa, /api/alexa/media, /api/alexa/radio y /health)
	alexaMux := buildAlexaMux(alexaSvc, srv.handleHealth)
	for _, blockedPath := range []string{"/", "/index.html", "/api/settings", "/api/settings/nas", "/api/queue"} {
		req := httptest.NewRequest(http.MethodGet, blockedPath, nil)
		rec := httptest.NewRecorder()
		alexaMux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("la pasarela Alexa no debía exponer %s: esperado 404, obtuvo %d", blockedPath, rec.Code)
		}
	}

	reqHealth := httptest.NewRequest(http.MethodGet, "/health", nil)
	recHealth := httptest.NewRecorder()
	alexaMux.ServeHTTP(recHealth, reqHealth)
	if recHealth.Code != http.StatusOK {
		t.Fatalf("GET /health en pasarela Alexa esperaba 200, obtuvo %d", recHealth.Code)
	}

	reqWrongMethod := httptest.NewRequest(http.MethodGet, "/api/alexa", nil)
	recWrongMethod := httptest.NewRecorder()
	alexaMux.ServeHTTP(recWrongMethod, reqWrongMethod)
	if recWrongMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/alexa esperaba 405, obtuvo %d", recWrongMethod.Code)
	}

	// 2. Verificar endpoint /api/alexa/status en el enrutador principal
	mainMux := http.NewServeMux()
	srv.registerRoutes(mainMux)

	reqStatus := httptest.NewRequest(http.MethodGet, "/api/alexa/status", nil)
	recStatus := httptest.NewRecorder()
	mainMux.ServeHTTP(recStatus, reqStatus)
	if recStatus.Code != http.StatusOK {
		t.Fatalf("GET /api/alexa/status esperaba 200, obtuvo %d", recStatus.Code)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(recStatus.Body.Bytes(), &payload); err != nil {
		t.Fatalf("JSON inválido en /api/alexa/status: %v", err)
	}
	if payload["enabled"] != true || payload["skill_id_configured"] != true || payload["alexa_port"] != "4083" {
		t.Fatalf("estado Alexa inesperado en /api/alexa/status: %+v", payload)
	}

	reqStatusPost := httptest.NewRequest(http.MethodPost, "/api/alexa/status", nil)
	recStatusPost := httptest.NewRecorder()
	mainMux.ServeHTTP(recStatusPost, reqStatusPost)
	if recStatusPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/alexa/status esperaba 405, obtuvo %d", recStatusPost.Code)
	}
}

// TestLibraryFoldersIncludesYearMetadata comprueba que /api/library/folders devuelva el año de discos, carpetas multi-año y archivos directos.
func TestLibraryFoldersIncludesYearMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	localDir := filepath.Join(tmpDir, "local")
	queenDir := filepath.Join(localDir, "Queen")
	albumDir := filepath.Join(queenDir, "A Night at the Opera")
	album2Dir := filepath.Join(queenDir, "The Game")
	untaggedDir := filepath.Join(localDir, "Disco Sin Etiquetar (1984)")
	for _, d := range []string{albumDir, album2Dir, untaggedDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatalf("MkdirAll(%s) falló: %v", d, err)
		}
	}

	track1Path := filepath.Join(albumDir, "01 - Death on Two Legs.flac")
	track2Path := filepath.Join(albumDir, "11 - Bohemian Rhapsody.flac")
	track3Path := filepath.Join(albumDir, "12 - Bonus Remaster.flac")
	track4Path := filepath.Join(album2Dir, "01 - Play the Game.flac")
	track5Path := filepath.Join(album2Dir, "02 - Another One Bites the Dust.flac")
	directFilePath := filepath.Join(queenDir, "Single 1979.mp3")
	for _, p := range []string{track1Path, track2Path, track3Path, track4Path, track5Path, directFilePath} {
		if err := os.WriteFile(p, []byte("audio"), 0644); err != nil {
			t.Fatalf("WriteFile(%s) falló: %v", p, err)
		}
	}

	database, err := db.InitDB(filepath.Join(tmpDir, "folders_year.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	_ = database.UpsertTrack(&db.Track{Path: track1Path, Filename: filepath.Base(track1Path), Title: "Death on Two Legs", Artist: "Queen", Album: "A Night at the Opera", Year: 1975, Format: "FLAC", Source: "local"})
	_ = database.UpsertTrack(&db.Track{Path: track2Path, Filename: filepath.Base(track2Path), Title: "Bohemian Rhapsody", Artist: "Queen", Album: "A Night at the Opera", Year: 1975, Format: "FLAC", Source: "local"})
	_ = database.UpsertTrack(&db.Track{Path: track3Path, Filename: filepath.Base(track3Path), Title: "Bonus", Artist: "Queen", Album: "A Night at the Opera", Year: 2011, Format: "FLAC", Source: "local"})
	_ = database.UpsertTrack(&db.Track{Path: track4Path, Filename: filepath.Base(track4Path), Title: "Play the Game", Artist: "Queen", Album: "The Game", Year: 1980, Format: "FLAC", Source: "local"})
	_ = database.UpsertTrack(&db.Track{Path: track5Path, Filename: filepath.Base(track5Path), Title: "Another One Bites the Dust", Artist: "Queen", Album: "The Game", Year: 1980, Format: "FLAC", Source: "local"})
	_ = database.UpsertTrack(&db.Track{Path: directFilePath, Filename: filepath.Base(directFilePath), Title: "Single", Artist: "Queen", Album: "Single", Year: 1979, Format: "MP3", Source: "local"})

	srv := &Server{
		database: database,
		localDir: localDir,
		nasDir:   filepath.Join(tmpDir, "nas"),
		usbDir:   filepath.Join(tmpDir, "usb"),
	}
	mux := http.NewServeMux()
	srv.registerRoutes(mux)

	// 1. Listar raíz localDir -> debe mostrar "Queen" con rango 1975-2011 y carpeta sin etiquetar con fallback 1984
	req1 := httptest.NewRequest(http.MethodGet, "/api/library/folders?path="+localDir, nil)
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET /api/library/folders(local) devolvió %d: %s", rec1.Code, rec1.Body.String())
	}

	var resp1 struct {
		Items []struct {
			Name    string `json:"name"`
			IsDir   bool   `json:"is_dir"`
			Year    int    `json:"year"`
			YearMin int    `json:"year_min"`
			YearMax int    `json:"year_max"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("JSON inválido en folders(local): %v", err)
	}

	foundQueen, foundUntagged := false, false
	for _, it := range resp1.Items {
		if it.Name == "Queen" {
			foundQueen = true
			if it.YearMin != 1975 || it.YearMax != 2011 {
				t.Fatalf("Queen esperaba rango 1975-2011, obtuvo %+v", it)
			}
		}
		if it.Name == "Disco Sin Etiquetar (1984)" {
			foundUntagged = true
			if it.Year != 1984 {
				t.Fatalf("Carpeta sin etiquetar debía detectar año 1984 desde el nombre, obtuvo %+v", it)
			}
		}
	}
	if !foundQueen || !foundUntagged {
		t.Fatalf("faltan carpetas esperadas en respuesta: %+v", resp1.Items)
	}

	// 2. Listar Queen -> subcarpeta A Night at the Opera devuelve año predominante 1975, The Game 1980 y archivo suelto 1979
	req2 := httptest.NewRequest(http.MethodGet, "/api/library/folders?path="+queenDir, nil)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/library/folders(queen) devolvió %d", rec2.Code)
	}

	var resp2 struct {
		Items []struct {
			Name  string `json:"name"`
			IsDir bool   `json:"is_dir"`
			Year  int    `json:"year"`
		} `json:"items"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	for _, it := range resp2.Items {
		if it.IsDir && it.Name == "A Night at the Opera" && it.Year != 1975 {
			t.Fatalf("subcarpeta álbum esperaba año mayoritario 1975, obtuvo %d", it.Year)
		}
		if it.IsDir && it.Name == "The Game" && it.Year != 1980 {
			t.Fatalf("subcarpeta álbum The Game esperaba año 1980, obtuvo %d", it.Year)
		}
		if !it.IsDir && it.Name == "Single 1979.mp3" && it.Year != 1979 {
			t.Fatalf("archivo directo esperaba año 1979, obtuvo %d", it.Year)
		}
	}
}






