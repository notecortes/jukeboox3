package mpd

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aurabox/internal/db"
)

// startMockMPDServer levanta un servidor MPD mínimo sobre Unix socket para probar protocolo sin bloquear.
func startMockMPDServer(t *testing.T, sockPath string) (*sync.Mutex, *[]string) {
	t.Helper()
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix falló: %v", err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
	})

	var cmdMu sync.Mutex
	var cmds []string

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte("OK MPD 0.23.15\n"))
				r := bufio.NewReader(c)
				repeatVal := "0"
				volVal := "65"
				stateVal := "stop"
				songVal := "-1"
				out1Enabled := "1"

				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimSpace(line)
					cmdMu.Lock()
					cmds = append(cmds, trimmed)
					cmdMu.Unlock()

					switch {
					case trimmed == "outputs":
						_, _ = c.Write([]byte(fmt.Sprintf(
							"outputid: 0\noutputname: DAC USB Test\nplugin: alsa\noutputenabled: %s\n"+
								"outputid: 1\noutputname: Transmisión Web HTTP\nplugin: httpd\noutputenabled: 1\nOK\n",
							out1Enabled,
						)))
					case trimmed == "status":
						_, _ = c.Write([]byte(fmt.Sprintf(
							"volume: %s\nrepeat: %s\nstate: %s\nsong: %s\nelapsed: 12.5\nduration: 200.0\nOK\n",
							volVal, repeatVal, stateVal, songVal,
						)))
					case trimmed == "playlistinfo":
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "add \""):
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "play"):
						stateVal = "play"
						parts := strings.Fields(trimmed)
						if len(parts) > 1 {
							songVal = parts[1]
						} else if songVal == "-1" {
							songVal = "0"
						}
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "repeat "):
						repeatVal = strings.TrimPrefix(trimmed, "repeat ")
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "setvol "):
						volVal = strings.TrimPrefix(trimmed, "setvol ")
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "disableoutput 0"):
						out1Enabled = "0"
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "enableoutput 0"):
						out1Enabled = "1"
						_, _ = c.Write([]byte("OK\n"))
					default:
						_, _ = c.Write([]byte("OK\n"))
					}
				}
			}(conn)
		}
	}()

	return &cmdMu, &cmds
}

// TestNormalizeMPDFilePath valida la conversión inversa de URIs file:///rawmusic/..., /rawmusic/... y rutas de MPD a SQLite.
func TestNormalizeMPDFilePath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"file:///rawmusic/nas/01.rock/Queen/01.flac", "/music/nas/01.rock/Queen/01.flac"},
		{"/rawmusic/nas/01.rock/Queen/01.flac", "/music/nas/01.rock/Queen/01.flac"},
		{"rawmusic/nas/01.rock/Queen/01.flac", "/music/nas/01.rock/Queen/01.flac"},
		{"/music/rawmusic/nas/01.rock/Queen/01.flac", "/music/nas/01.rock/Queen/01.flac"},
		{"file:///music/local/track.mp3", "/music/local/track.mp3"},
		{"local/The Cure/Boys.mp3", "/music/local/The Cure/Boys.mp3"},
		{"https://stream.radioparadise.com/flacm", "https://stream.radioparadise.com/flacm"},
	}
	for _, tc := range cases {
		if got := normalizeMPDFilePath(tc.in); got != tc.want {
			t.Fatalf("normalizeMPDFilePath(%q) = %q, esperado %q", tc.in, got, tc.want)
		}
	}
}

// TestLocalMPDURIs verifica la correcta resolución de relPath y rawURI evitando duplicaciones o prefijos espurios.
func TestLocalMPDURIs(t *testing.T) {
	cases := []struct {
		in      string
		wantRel string
		wantRaw string
	}{
		{"/music/nas/Abril/track.m4a", "nas/Abril/track.m4a", "file:///rawmusic/nas/Abril/track.m4a"},
		{"/rawmusic/nas/Abril/track.m4a", "nas/Abril/track.m4a", "file:///rawmusic/nas/Abril/track.m4a"},
		{"file:///rawmusic/nas/Abril/track.m4a", "nas/Abril/track.m4a", "file:///rawmusic/nas/Abril/track.m4a"},
		{"nas/Abril/track.m4a", "nas/Abril/track.m4a", "file:///rawmusic/nas/Abril/track.m4a"},
	}
	for _, tc := range cases {
		gotRel, gotRaw := localMPDURIs(tc.in)
		if gotRel != tc.wantRel || gotRaw != tc.wantRaw {
			t.Fatalf("localMPDURIs(%q) = (%q, %q), esperado (%q, %q)", tc.in, gotRel, gotRaw, tc.wantRel, tc.wantRaw)
		}
	}
}

// TestSanitizeCommandForTCP verifica que comandos con file:/// o /music/ se conviertan a rutas relativas seguras para TCP.
func TestSanitizeCommandForTCP(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`add "file:///rawmusic/nas/01.flac"` + "\n", `add "nas/01.flac"` + "\n"},
		{`addid "file:///rawmusic/nas/01.flac" 2` + "\n", `addid "nas/01.flac" 2` + "\n"},
		{`add "/music/local/track.mp3"` + "\n", `add "local/track.mp3"` + "\n"},
	}
	for _, tc := range cases {
		if got := sanitizeCommandForTCP(tc.in); got != tc.want {
			t.Fatalf("sanitizeCommandForTCP(%q) = %q, esperado %q", tc.in, got, tc.want)
		}
	}
}

// TestMPDQuote valida el escape seguro de comillas y barras invertidas manteniendo UTF-8 intacto.
func TestMPDQuote(t *testing.T) {
	got := mpdQuote(`nas/Ólafur\Arnalds "Live"` + "\n")
	want := `"nas/Ólafur\\Arnalds \"Live\""`
	if got != want {
		t.Fatalf("mpdQuote = %q, esperado %q", got, want)
	}
}

// TestAntiRepetitionSort comprueba que las pistas no repiten artista consecutivamente tras reordenar.
func TestAntiRepetitionSort(t *testing.T) {
	tracks := []db.Track{
		{ID: 1, Artist: "IZAL", Title: "I1"},
		{ID: 2, Artist: "IZAL", Title: "I2"},
		{ID: 3, Artist: "IZAL", Title: "I3"},
		{ID: 4, Artist: "Vetusta Morla", Title: "V1"},
		{ID: 5, Artist: "Vetusta Morla", Title: "V2"},
		{ID: 6, Artist: "Vetusta Morla", Title: "V3"},
		{ID: 7, Artist: "Queen", Title: "Q1"},
		{ID: 8, Artist: "Queen", Title: "Q2"},
		{ID: 9, Artist: "The Cure", Title: "C1"},
		{ID: 10, Artist: "The Cure", Title: "C2"},
	}

	cur := &db.Track{ID: 99, Artist: "IZAL"}
	sorted := antiRepetitionSort(tracks, cur)

	if len(sorted) != len(tracks) {
		t.Fatalf("se perdieron pistas al barajar: got=%d want=%d", len(sorted), len(tracks))
	}
	if strings.EqualFold(sorted[0].Artist, cur.Artist) {
		t.Fatalf("la primera pista no debe repetir al artista actual (%s)", sorted[0].Artist)
	}
	for i := 1; i < len(sorted); i++ {
		if strings.EqualFold(sorted[i].Artist, sorted[i-1].Artist) {
			t.Fatalf("repetición consecutiva detectada en índice %d (%s)", i, sorted[i].Artist)
		}
	}
}

// TestUnixSocketFallbackAndControls verifica fallback file:///rawmusic/..., PlayIndex, SetRepeat, tope de volumen y estado thread-safe.
func TestUnixSocketFallbackAndControls(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "mpd.sock")
	cmdMu, cmds := startMockMPDServer(t, sockPath)

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	st := c.GetState()
	if !c.isConnected() || !c.usingUnixSocket.Load() {
		t.Fatalf("se esperaba conexión activa vía Unix socket")
	}
	if len(st.AudioOutputs) != 2 || st.ActiveOutput != "DAC USB Test" {
		t.Fatalf("salidas de audio inesperadas: %+v (active=%q)", st.AudioOutputs, st.ActiveOutput)
	}

	// Probar salvaguarda de volumen máxima
	c.SetVolume(99)
	if gotVol := c.GetState().Volume; gotVol != 85 {
		t.Fatalf("volumen debería quedar limitado a 85, obtenido %d", gotVol)
	}
	c.SetMaxVolumeLimit(70)
	if gotVol := c.GetState().Volume; gotVol != 70 {
		t.Fatalf("al bajar límite a 70 el volumen debe ajustarse a 70, obtenido %d", gotVol)
	}

	// Probar ReplaceQueue con ruta aún no indexada -> debe caer a file:///rawmusic/... sin error
	tracks := []db.Track{
		{ID: 10, Path: "/music/nas/01.rock/Queen/01 - Bohemian Rhapsody.flac", Title: "Bohemian Rhapsody", Artist: "Queen", Duration: 354},
		{ID: 11, Path: "/music/nas/01.rock/Queen/02 - Killer Queen.flac", Title: "Killer Queen", Artist: "Queen", Duration: 180},
	}
	c.ReplaceQueue(tracks, true)

	// Probar PlayIndex y SetRepeat concurrentemente bajo detector -race
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = c.GetState()
			_ = c.GetQueue()
			c.SetRepeat(idx%2 == 0)
			c.PlayIndex(idx % len(tracks))
		}(i)
	}
	wg.Wait()

	// Esperar hasta 1 segundo a que pushQueueToMPD envíe los comandos asíncronos
	deadline := time.Now().Add(1 * time.Second)
	foundAdd := false
	var joined string
	for time.Now().Before(deadline) {
		cmdMu.Lock()
		joined = strings.Join(*cmds, "\n")
		cmdMu.Unlock()
		if strings.Contains(joined, `add "nas/01.rock/Queen/01 - Bohemian Rhapsody.flac"`) {
			foundAdd = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !foundAdd {
		t.Fatalf("no se ejecutó add para la pista sobre Unix socket; comandos recibidos:\n%s", joined)
	}
}

// TestNonBlockingControlUnderConcurrentDBWrites verifica que PlayIndex, volumen y ajustes responden sin bloquear aunque SQLite esté escribiendo lotes masivos.
func TestNonBlockingControlUnderConcurrentDBWrites(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "concurrent.db")
	database, err := db.InitDB(dbPath)
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	seed := &db.Track{
		Path:     "/music/nas/01.rock/Queen/01 - Bohemian Rhapsody.flac",
		Filename: "01 - Bohemian Rhapsody.flac",
		Title:    "Bohemian Rhapsody",
		Artist:   "Queen",
		Album:    "A Night at the Opera",
		Duration: 354,
		Format:   "FLAC",
		Source:   "nas",
	}
	if err := database.UpsertTrack(seed); err != nil {
		t.Fatalf("UpsertTrack semilla falló: %v", err)
	}

	sockPath := filepath.Join(tmpDir, "mpd.sock")
	startMockMPDServer(t, sockPath)

	c := NewClient(sockPath, "127.0.0.1", "0", nil, database)
	c.tryConnect()
	c.ReplaceQueue([]db.Track{*seed}, false)

	// Lanzar escrituras pesadas concurrentes simulando un escaneo largo del NAS
	var scanWg sync.WaitGroup
	scanWg.Add(1)
	go func() {
		defer scanWg.Done()
		for b := 0; b < 5; b++ {
			batch := make([]*db.Track, 0, 100)
			for i := 0; i < 100; i++ {
				batch = append(batch, &db.Track{
					Path:     fmt.Sprintf("/music/nas/band_%d/album_%d/t_%02d.flac", i%5, b, i),
					Filename: fmt.Sprintf("t_%02d.flac", i),
					Title:    fmt.Sprintf("Track %d-%d", b, i),
					Artist:   fmt.Sprintf("Band %d", i%5),
					Album:    fmt.Sprintf("Album %d", b),
					Duration: 210,
					Format:   "FLAC",
					Source:   "nas",
				})
			}
			_ = database.BatchUpsertTracks(batch)
		}
	}()

	startCtrl := time.Now()
	c.PlayIndex(0)
	c.SetVolume(68)
	c.SetAudioConfig("track", 4)
	_ = c.SelectAudioOutput(0)
	ctrlElapsed := time.Since(startCtrl)
	if ctrlElapsed > 1500*time.Millisecond {
		t.Fatalf("los controles de reproducción tardaron demasiado (%v) durante escrituras SQLite", ctrlElapsed)
	}

	scanWg.Wait()
	// Close debe drenar persistCh de forma ordenada antes de validar en SQLite
	c.Close()

	if gotVol := database.GetSetting("player_volume", ""); gotVol != "68" {
		t.Fatalf("player_volume esperado '68', obtenido %q", gotVol)
	}
	if gotCF := database.GetSetting("crossfade", ""); gotCF != "4" {
		t.Fatalf("crossfade esperado '4', obtenido %q", gotCF)
	}
	saved, err := database.GetTrackByPath(seed.Path)
	if err != nil || saved == nil || saved.PlayCount < 1 {
		t.Fatalf("play_count debería haberse incrementado en segundo plano (err=%v, track=%+v)", err, saved)
	}
}

// TestAudioDiagnosticsAndRefresh verifica la lectura de alsa_cards.txt y el disparo de reload_outputs.
func TestAudioDiagnosticsAndRefresh(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "mpd.sock")
	startMockMPDServer(t, sockPath)

	diagFile := filepath.Join(tmpDir, "alsa_cards.txt")
	sampleAlsa := "**** List of PLAYBACK Hardware Devices ****\ncard 0: Headphones [bcm2835 Headphones], device 0: bcm2835 Headphones [bcm2835 Headphones]\ncard 2: USB Audio CODEC [USB Audio CODEC], device 0: USB Audio [USB Audio]\n"
	if err := os.WriteFile(diagFile, []byte(sampleAlsa), 0644); err != nil {
		t.Fatalf("WriteFile alsa_cards.txt falló: %v", err)
	}

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	// Simular el bucle del entrypoint consumiendo reload_outputs en paralelo
	doneWatch := make(chan struct{})
	go func() {
		defer close(doneWatch)
		triggerPath := filepath.Join(tmpDir, "reload_outputs")
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(triggerPath); err == nil {
				_ = os.Remove(triggerPath)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	diag, err := c.RefreshAudioOutputs()
	if err != nil {
		t.Fatalf("RefreshAudioOutputs devolvió error: %v", err)
	}
	<-doneWatch

	if !diag.HasDAC || !diag.HasHardware {
		t.Fatalf("se esperaba HasDAC=true y HasHardware=true, obtenido: %+v", diag)
	}
	if !strings.Contains(diag.AlsaRaw, "USB Audio CODEC") {
		t.Fatalf("AlsaRaw no contiene la tarjeta esperada: %q", diag.AlsaRaw)
	}
}

// TestResolveStreamURLsAndPlaylistParsing verifica resolución de .pls/.m3u, paso directo de HLS .m3u8 y bloqueo de URLs inválidas.
func TestResolveStreamURLsAndPlaylistParsing(t *testing.T) {
	if _, err := ValidateHTTPStreamURL("ftp://example.org/radio.mp3"); err == nil {
		t.Fatalf("ValidateHTTPStreamURL debía rechazar protocolo ftp://")
	}
	if _, err := ValidateHTTPStreamURL("http://127.0.0.1:8080/internal.mp3"); err == nil {
		t.Fatalf("ValidateHTTPStreamURL debía rechazar IP loopback SSRF")
	}
	if _, err := ValidateHTTPStreamURL("http://169.254.169.254/latest/meta-data/"); err == nil {
		t.Fatalf("ValidateHTTPStreamURL debía rechazar IP link-local/metadata SSRF")
	}
	if _, err := ValidateHTTPStreamURL(""); err == nil {
		t.Fatalf("ValidateHTTPStreamURL debía rechazar URL vacía")
	}

	var tsURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/station.pls", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/x-scpls")
		_, _ = w.Write([]byte("[playlist]\nFile1=https://stream.example.org/a.mp3\nFile2=/mirror/b.mp3\nNumberOfEntries=2\n"))
	})
	mux.HandleFunc("/station.m3u", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/x-mpegurl")
		_, _ = w.Write([]byte("\ufeff#EXTM3U\n#EXTINF:-1,Radio Prueba\nhttps://cdn.example.org/live.aac\n"))
	})
	mux.HandleFunc("/hls/live.m3u8", func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("no se debe descargar una URL .m3u8 antes de pasarla a MPD")
	})
	mux.HandleFunc("/hls.m3u", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-STREAM-INF:BANDWIDTH=128000\nchunklist.m3u8\n"))
	})
	mux.HandleFunc("/audio.pls", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg; charset=utf-8")
		_, _ = w.Write([]byte("MP3_STREAM_BYTES"))
	})
	mux.HandleFunc("/missing.pls", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()
	defer SetRadioHTTPClientForTest(ts.Client())()
	tsURL = ts.URL

	plsURLs, err := ResolveStreamURLs(tsURL + "/station.pls")
	if err != nil {
		t.Fatalf("ResolveStreamURLs(.pls) falló: %v", err)
	}
	if len(plsURLs) != 2 || plsURLs[0] != "https://stream.example.org/a.mp3" || plsURLs[1] != tsURL+"/mirror/b.mp3" {
		t.Fatalf("URLs resueltas de .pls inesperadas: %v", plsURLs)
	}

	m3uURLs, err := ResolveStreamURLs(tsURL + "/station.m3u")
	if err != nil {
		t.Fatalf("ResolveStreamURLs(.m3u) falló: %v", err)
	}
	if len(m3uURLs) != 1 || m3uURLs[0] != "https://cdn.example.org/live.aac" {
		t.Fatalf("URL resuelta de .m3u inesperada: %v", m3uURLs)
	}

	m3u8Direct, err := ResolveStreamURLs(tsURL + "/hls/live.m3u8")
	if err != nil || len(m3u8Direct) != 1 || m3u8Direct[0] != tsURL+"/hls/live.m3u8" {
		t.Fatalf(".m3u8 debe pasar directo sin descarga previa: urls=%v err=%v", m3u8Direct, err)
	}

	hlsViaM3U, err := ResolveStreamURLs(tsURL + "/hls.m3u")
	if err != nil || len(hlsViaM3U) != 1 || hlsViaM3U[0] != tsURL+"/hls.m3u" {
		t.Fatalf("manifiesto #EXT-X- debe pasar directo a ffmpeg de MPD: urls=%v err=%v", hlsViaM3U, err)
	}

	audioDirect, err := ResolveStreamURLs(tsURL + "/audio.pls")
	if err != nil || len(audioDirect) != 1 || audioDirect[0] != tsURL+"/audio.pls" {
		t.Fatalf("Content-Type audio/ debe pasar directo sin consumir stream: urls=%v err=%v", audioDirect, err)
	}

	if _, err := ResolveStreamURLs(tsURL + "/missing.pls"); err == nil {
		t.Fatalf("lista HTTP 404 debía devolver error")
	}
}

// TestRadioStatusErrorAndStreamTitle verifica sincronización de metadatos ICY, specs audio/bitrate y propagación/limpieza de errores MPD.
func TestRadioStatusErrorAndStreamTitle(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "radio_mpd.sock")
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix falló: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var hasMPDErr atomic.Bool
	var cmdMu sync.Mutex
	var cmds []string

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte("OK MPD 0.24.18\n"))
				r := bufio.NewReader(c)
				for {
					line, rErr := r.ReadString('\n')
					if rErr != nil {
						return
					}
					trimmed := strings.TrimSpace(line)
					cmdMu.Lock()
					cmds = append(cmds, trimmed)
					cmdMu.Unlock()

					switch trimmed {
					case "outputs":
						_, _ = c.Write([]byte("outputid: 0\noutputname: DAC\nplugin: alsa\noutputenabled: 1\nOK\n"))
					case "status":
						if hasMPDErr.Load() {
							_, _ = c.Write([]byte("volume: 65\nstate: stop\nerror: Failed to decode stream\nOK\n"))
						} else {
							_, _ = c.Write([]byte("volume: 65\nstate: play\nsong: 0\nelapsed: 5.0\naudio: 48000:24:2\nbitrate: 192\nOK\n"))
						}
					case "currentsong":
						_, _ = c.Write([]byte("file: https://stream.example.org/live\nName: RNE Radio 3\nTitle: Vetusta Morla - Copenhague\nOK\n"))
					case "clearerror":
						hasMPDErr.Store(false)
						_, _ = c.Write([]byte("OK\n"))
					default:
						_, _ = c.Write([]byte("OK\n"))
					}
				}
			}(conn)
		}
	}()

	client := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(client.Close)
	client.tryConnect()

	client.ReplaceQueue([]db.Track{{
		ID:     -1,
		Path:   "https://stream.example.org/live",
		Title:  "RNE Radio 3",
		Artist: "RNE (Spain)",
		Source: "radio",
	}}, true)

	// Esperar a que pushQueueToMPD termine antes de sondear status
	deadline := time.Now().Add(1 * time.Second)
	for client.syncingQueue.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	// Avanzar reloj mínimo para evitar lastControlNano > startedAt en el test síncrono
	time.Sleep(5 * time.Millisecond)
	client.syncStatusFromMPD()

	st := client.GetState()
	if st.StreamTitle != "Vetusta Morla - Copenhague" {
		t.Fatalf("StreamTitle esperado 'Vetusta Morla - Copenhague', obtenido %q", st.StreamTitle)
	}
	if st.CurrentTrack == nil || st.CurrentTrack.SampleRate != 48000 || st.CurrentTrack.Bitrate != 192 {
		t.Fatalf("specs de radio inesperados: %+v", st.CurrentTrack)
	}

	hasMPDErr.Store(true)
	time.Sleep(5 * time.Millisecond)
	client.syncStatusFromMPD()

	errState := client.GetState()
	if errState.LastError != "Failed to decode stream" {
		t.Fatalf("LastError esperado 'Failed to decode stream', obtenido %q", errState.LastError)
	}
	cmdMu.Lock()
	joined := strings.Join(cmds, "\n")
	cmdMu.Unlock()
	if !strings.Contains(joined, "clearerror") {
		t.Fatalf("se esperaba envío de comando clearerror tras capturar error MPD; comandos:\n%s", joined)
	}
}

type mockMPDBackend struct {
	mu          sync.Mutex
	playlist    []string
	state       string
	song        int
	volume      int
	errMsg      string
	addDelay    time.Duration
	failAddPath string
	outputs     []OutputInfo
	cmds        []string
}

// startStatefulMockMPDServer levanta un servidor MPD en memoria con soporte completo de playlistlength, move, delete y errores.
func startStatefulMockMPDServer(t *testing.T, sockPath string) *mockMPDBackend {
	t.Helper()
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix falló: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	srv := &mockMPDBackend{
		state:  "stop",
		song:   -1,
		volume: 65,
	}

	unquote := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) >= 2 && strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
			s = s[1 : len(s)-1]
			s = strings.ReplaceAll(s, `\"`, `"`)
			s = strings.ReplaceAll(s, `\\`, `\`)
		}
		return s
	}

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte("OK MPD 0.24.18\n"))
				r := bufio.NewReader(c)
				for {
					line, rErr := r.ReadString('\n')
					if rErr != nil {
						return
					}
					trimmed := strings.TrimSpace(line)
					srv.mu.Lock()
					srv.cmds = append(srv.cmds, trimmed)
					addDelay := srv.addDelay
					failPath := srv.failAddPath
					srv.mu.Unlock()

					switch {
					case trimmed == "outputs":
						srv.mu.Lock()
						outs := append([]OutputInfo(nil), srv.outputs...)
						srv.mu.Unlock()
						if len(outs) == 0 {
							_, _ = c.Write([]byte("outputid: 0\noutputname: DAC USB Test\nplugin: alsa\noutputenabled: 1\nOK\n"))
						} else {
							var sb strings.Builder
							for _, o := range outs {
								en := 0
								if o.Enabled {
									en = 1
								}
								sb.WriteString(fmt.Sprintf("outputid: %d\noutputname: %s\nplugin: %s\noutputenabled: %d\n", o.ID, o.Name, o.Plugin, en))
							}
							sb.WriteString("OK\n")
							_, _ = c.Write([]byte(sb.String()))
						}
					case strings.HasPrefix(trimmed, "enableoutput "):
						if id, convErr := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(trimmed, "enableoutput "))); convErr == nil {
							srv.mu.Lock()
							for i := range srv.outputs {
								if srv.outputs[i].ID == id {
									srv.outputs[i].Enabled = true
								}
							}
							srv.mu.Unlock()
						}
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "disableoutput "):
						if id, convErr := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(trimmed, "disableoutput "))); convErr == nil {
							srv.mu.Lock()
							for i := range srv.outputs {
								if srv.outputs[i].ID == id {
									srv.outputs[i].Enabled = false
								}
							}
							srv.mu.Unlock()
						}
						_, _ = c.Write([]byte("OK\n"))
					case trimmed == "status":
						srv.mu.Lock()
						var sb strings.Builder
						sb.WriteString(fmt.Sprintf("volume: %d\nrepeat: 0\nstate: %s\nplaylistlength: %d\n", srv.volume, srv.state, len(srv.playlist)))
						if srv.song >= 0 && srv.song < len(srv.playlist) {
							sb.WriteString(fmt.Sprintf("song: %d\nelapsed: 5.0\nduration: 200.0\n", srv.song))
						}
						if srv.errMsg != "" {
							sb.WriteString(fmt.Sprintf("error: %s\n", srv.errMsg))
						}
						sb.WriteString("OK\n")
						srv.mu.Unlock()
						_, _ = c.Write([]byte(sb.String()))
					case trimmed == "playlistinfo":
						srv.mu.Lock()
						var sb strings.Builder
						for idx, p := range srv.playlist {
							sb.WriteString(fmt.Sprintf("file: %s\nPos: %d\n", p, idx))
						}
						sb.WriteString("OK\n")
						srv.mu.Unlock()
						_, _ = c.Write([]byte(sb.String()))
					case trimmed == "clear":
						srv.mu.Lock()
						srv.playlist = nil
						srv.state = "stop"
						srv.song = -1
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "add "):
						if addDelay > 0 {
							time.Sleep(addDelay)
						}
						arg := unquote(strings.TrimPrefix(trimmed, "add "))
						if failPath != "" && strings.Contains(arg, failPath) {
							_, _ = c.Write([]byte("ACK [50@0] {add} No such directory\n"))
							continue
						}
						srv.mu.Lock()
						srv.playlist = append(srv.playlist, arg)
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "addid "):
						rest := strings.TrimPrefix(trimmed, "addid ")
						lastQuote := strings.LastIndex(rest, `"`)
						arg := unquote(rest)
						pos := -1
						if lastQuote >= 0 && lastQuote+1 < len(rest) {
							if parsedPos, pErr := strconv.Atoi(strings.TrimSpace(rest[lastQuote+1:])); pErr == nil {
								pos = parsedPos
							}
							arg = unquote(rest[:lastQuote+1])
						}
						srv.mu.Lock()
						if pos < 0 || pos > len(srv.playlist) {
							srv.playlist = append(srv.playlist, arg)
						} else {
							srv.playlist = append(srv.playlist, "")
							copy(srv.playlist[pos+1:], srv.playlist[pos:])
							srv.playlist[pos] = arg
						}
						srv.mu.Unlock()
						_, _ = c.Write([]byte("Id: 1\nOK\n"))
					case strings.HasPrefix(trimmed, "delete "):
						spec := strings.TrimSpace(strings.TrimPrefix(trimmed, "delete "))
						srv.mu.Lock()
						if strings.Contains(spec, ":") {
							parts := strings.SplitN(spec, ":", 2)
							start, _ := strconv.Atoi(parts[0])
							end, _ := strconv.Atoi(parts[1])
							if start >= 0 && start <= end && end <= len(srv.playlist) {
								srv.playlist = append(srv.playlist[:start], srv.playlist[end:]...)
							}
						} else if idx, err := strconv.Atoi(spec); err == nil && idx >= 0 && idx < len(srv.playlist) {
							srv.playlist = append(srv.playlist[:idx], srv.playlist[idx+1:]...)
						}
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "move "):
						fields := strings.Fields(strings.TrimPrefix(trimmed, "move "))
						srv.mu.Lock()
						if len(fields) == 2 {
							from, _ := strconv.Atoi(fields[0])
							to, _ := strconv.Atoi(fields[1])
							if from >= 0 && from < len(srv.playlist) && to >= 0 && to < len(srv.playlist) {
								item := srv.playlist[from]
								srv.playlist = append(srv.playlist[:from], srv.playlist[from+1:]...)
								newPL := make([]string, 0, len(srv.playlist)+1)
								newPL = append(newPL, srv.playlist[:to]...)
								newPL = append(newPL, item)
								newPL = append(newPL, srv.playlist[to:]...)
								srv.playlist = newPL
							}
						}
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "play"):
						parts := strings.Fields(trimmed)
						idx := 0
						if len(parts) > 1 {
							idx, _ = strconv.Atoi(parts[1])
						}
						srv.mu.Lock()
						if idx < 0 || idx >= len(srv.playlist) {
							srv.mu.Unlock()
							_, _ = c.Write([]byte("ACK [2@0] {play} Bad song index\n"))
							continue
						}
						srv.song = idx
						srv.state = "play"
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case trimmed == "pause 0":
						srv.mu.Lock()
						if srv.state == "pause" {
							srv.state = "play"
						}
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case trimmed == "pause 1":
						srv.mu.Lock()
						srv.state = "pause"
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case trimmed == "stop":
						srv.mu.Lock()
						srv.state = "stop"
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case trimmed == "clearerror":
						srv.mu.Lock()
						srv.errMsg = ""
						srv.mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "setvol "):
						volNum, convErr := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(trimmed, "setvol ")))
						if convErr == nil {
							srv.mu.Lock()
							srv.volume = volNum
							srv.mu.Unlock()
						}
						_, _ = c.Write([]byte("OK\n"))
					default:
						_, _ = c.Write([]byte("OK\n"))
					}
				}
			}(conn)
		}
	}()

	return srv
}

// TestQueueRestoreOnReconnectAndOfflineClear verifica restauración de cola tras reconexión y clear pendiente offline.
func TestQueueRestoreOnReconnectAndOfflineClear(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "restore_mpd.sock")

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)

	// Encolar mientras MPD aún no ha arrancado -> debe marcar pendingMPDSync
	tracks := []db.Track{
		{ID: 1, Path: "/music/local/A.flac", Title: "A", Artist: "Artist 1", Duration: 180},
		{ID: 2, Path: "/music/local/B.flac", Title: "B", Artist: "Artist 2", Duration: 200},
	}
	c.ReplaceQueue(tracks, true)
	if !c.pendingMPDSync.Load() {
		t.Fatalf("se esperaba pendingMPDSync=true tras encolar desconectado")
	}

	// Levantar MPD vacío (playlistlength: 0) y reconectar
	srv := startStatefulMockMPDServer(t, sockPath)
	c.tryConnect()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		plLen := len(srv.playlist)
		st := srv.state
		srv.mu.Unlock()
		if plLen == 2 && st == "play" && c.mpdQueueSynced.Load() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	srv.mu.Lock()
	plLen := len(srv.playlist)
	st := srv.state
	srv.mu.Unlock()
	if plLen != 2 || st != "play" {
		t.Fatalf("tryConnect no restauró cola/reproducción pendiente en MPD (len=%d, state=%q)", plLen, st)
	}

	// Desconectar cliente, ejecutar ClearQueue offline y validar que reconectar vacía MPD en lugar de resucitar tracks
	c.connected.Store(false)
	c.ClearQueue()
	if !c.pendingMPDSync.Load() {
		t.Fatalf("ClearQueue offline debe dejar pendingMPDSync=true")
	}
	c.tryConnect()

	srv.mu.Lock()
	afterClearLen := len(srv.playlist)
	srv.mu.Unlock()
	if afterClearLen != 0 || !c.mpdQueueSynced.Load() {
		t.Fatalf("tryConnect debía vaciar MPD tras ClearQueue offline (len=%d, synced=%v)", afterClearLen, c.mpdQueueSynced.Load())
	}
}

// TestPreemptedPushAndDeltaReconciliation verifica que deltas concurrentes sobre un push parcial reconcilian sin perder colas.
func TestPreemptedPushAndDeltaReconciliation(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "reconcile_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)
	srv.mu.Lock()
	srv.addDelay = 45 * time.Millisecond
	srv.mu.Unlock()

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	t0 := db.Track{ID: 1, Path: "/music/local/01.flac", Title: "T0", Artist: "A0"}
	t1 := db.Track{ID: 2, Path: "/music/local/02.flac", Title: "T1", Artist: "A1"}
	t2 := db.Track{ID: 3, Path: "/music/local/03.flac", Title: "T2", Artist: "A2"}
	t3 := db.Track{ID: 4, Path: "/music/local/04.flac", Title: "T3", Artist: "A3"}

	c.ReplaceQueue([]db.Track{t0, t1, t2}, true)
	time.Sleep(55 * time.Millisecond) // Permitir que al menos t0 entre antes de interrumpir el resto
	c.EnqueueTracks([]db.Track{t3}, "append")
	c.MoveInQueue(2, 1)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c.mpdQueueSynced.Load() && c.syncedVersion.Load() == c.queueVersion.Load() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	if !c.mpdQueueSynced.Load() || c.syncedVersion.Load() != c.queueVersion.Load() {
		t.Fatalf("no se completó la reconciliación (synced=%v, syncedVer=%d, queueVer=%d)",
			c.mpdQueueSynced.Load(), c.syncedVersion.Load(), c.queueVersion.Load())
	}

	srv.mu.Lock()
	gotPL := append([]string{}, srv.playlist...)
	gotState := srv.state
	srv.mu.Unlock()

	wantOrder := []string{
		"local/01.flac",
		"local/03.flac",
		"local/02.flac",
		"local/04.flac",
	}
	if len(gotPL) != len(wantOrder) {
		t.Fatalf("longitud de playlist MPD inesperada: got=%v want=%v", gotPL, wantOrder)
	}
	for i := range wantOrder {
		if gotPL[i] != wantOrder[i] {
			t.Fatalf("posición %d de MPD desalineada: got=%v want=%v", i, gotPL, wantOrder)
		}
	}
	if gotState != "play" {
		t.Fatalf("se esperaba MPD en play sin corte tras reconciliación, obtenido %q", gotState)
	}
}

// TestBadSongIndexTriggersSyncRetry verifica que Next/PlayIndex recuperan y reproducen cuando MPD responde Bad song index.
func TestBadSongIndexTriggersSyncRetry(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "badsong_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	tracks := []db.Track{
		{ID: 1, Path: "/music/local/One.flac", Title: "One", Artist: "Art"},
		{ID: 2, Path: "/music/local/Two.flac", Title: "Two", Artist: "Art"},
	}
	c.ReplaceQueue(tracks, true)

	deadline := time.Now().Add(2 * time.Second)
	for !c.mpdQueueSynced.Load() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}

	// Vaciar MPD en secreto dejando mpdQueueSynced aún optimista para provocar "Bad song index" en Next()
	srv.mu.Lock()
	srv.playlist = nil
	srv.song = -1
	srv.state = "stop"
	srv.mu.Unlock()

	c.Next()

	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		srv.mu.Lock()
		song := srv.song
		st := srv.state
		plLen := len(srv.playlist)
		srv.mu.Unlock()
		if plLen == 2 && song == 1 && st == "play" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}

	srv.mu.Lock()
	t.Fatalf("Next() tras Bad song index debía reconciliar y sonar índice 1 (song=%d, state=%q, pl=%v)", srv.song, srv.state, srv.playlist)
}

// TestHardwareOutputErrorVsDecodeAndRadioRecovery valida errores de DAC vs errores de pista y reconexión automática de radio.
func TestHardwareOutputErrorVsDecodeAndRadioRecovery(t *testing.T) {
	if !isAudioOutputHardwareError(`Failed to open "DAC USB" (alsa); device busy`) {
		t.Fatalf("se esperaba clasificar error de dispositivo ALSA como hardware output error")
	}
	if isAudioOutputHardwareError("Failed to decode /music/nas/corrupt.flac") {
		t.Fatalf("error de decodificación de archivo no debe tratarse como fallo hardware ALSA")
	}

	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "recovery_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	// 1. Con fallo de salida ALSA hardware, syncStatusFromMPD NO debe avanzar trackSkipCount
	c.ReplaceQueue([]db.Track{
		{ID: 1, Path: "/music/local/A.flac", Title: "A", Artist: "X"},
		{ID: 2, Path: "/music/local/B.flac", Title: "B", Artist: "Y"},
	}, true)
	deadline := time.Now().Add(2 * time.Second)
	for !c.mpdQueueSynced.Load() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}

	srv.mu.Lock()
	srv.state = "stop"
	srv.errMsg = `Failed to open "DAC USB" (alsa); No such device`
	srv.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	c.syncStatusFromMPD()

	c.mu.RLock()
	skips := c.trackSkipCount
	c.mu.RUnlock()
	if skips != 0 {
		t.Fatalf("un error de hardware ALSA no debe incrementar trackSkipCount (got=%d)", skips)
	}

	// 2. Corte inesperado en emisora de radio activa -> debe reintentar automáticamente tras 2s
	c.ReplaceQueue([]db.Track{
		{ID: -1, Path: "https://stream.example.org/live.mp3", Title: "Radio Test", Artist: "Spain", Source: "radio"},
	}, true)
	deadline2 := time.Now().Add(2 * time.Second)
	for !c.mpdQueueSynced.Load() && time.Now().Before(deadline2) {
		time.Sleep(15 * time.Millisecond)
	}

	// Simular que la radio sonó brevemente y cayó de golpe (state: stop sin intervención)
	srv.mu.Lock()
	srv.state = "stop"
	srv.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	c.syncStatusFromMPD()

	// En ~2s scheduleRadioReconnect debería reactivar "play" en índice 0
	deadline3 := time.Now().Add(3500 * time.Millisecond)
	restarted := false
	for time.Now().Before(deadline3) {
		srv.mu.Lock()
		st := srv.state
		srv.mu.Unlock()
		if st == "play" {
			restarted = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !restarted {
		t.Fatalf("la radio cortada inesperadamente debía reconectarse automáticamente")
	}
}

// TestSelectAudioOutputRollbackAndValidation verifica rollback al fallar enableoutput y normalización de ReplayGain/Crossfade.
func TestSelectAudioOutputRollbackAndValidation(t *testing.T) {
	if got, ok := NormalizeReplayGainMode("Track"); !ok || got != "track" {
		t.Fatalf("NormalizeReplayGainMode('Track') inesperado: %q, %v", got, ok)
	}
	if _, ok := NormalizeReplayGainMode("track\nsetvol 100"); ok {
		t.Fatalf("NormalizeReplayGainMode debía rechazar saltos de línea")
	}
	if ClampCrossfade(-5) != 0 || ClampCrossfade(99) != 15 || ClampCrossfade(4) != 4 {
		t.Fatalf("ClampCrossfade fuera de rango esperado")
	}

	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "rollback_mpd.sock")
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix falló: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var mu sync.Mutex
	var cmds []string
	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte("OK MPD 0.24.18\n"))
				r := bufio.NewReader(c)
				for {
					line, rErr := r.ReadString('\n')
					if rErr != nil {
						return
					}
					trimmed := strings.TrimSpace(line)
					mu.Lock()
					cmds = append(cmds, trimmed)
					mu.Unlock()
					switch trimmed {
					case "outputs":
						_, _ = c.Write([]byte("outputid: 0\noutputname: DAC USB\nplugin: alsa\noutputenabled: 1\n" +
							"outputid: 1\noutputname: Jack 3.5mm\nplugin: alsa\noutputenabled: 0\nOK\n"))
					case "enableoutput 1":
						_, _ = c.Write([]byte("ACK [50@0] {enableoutput} Device or resource busy\n"))
					default:
						_, _ = c.Write([]byte("OK\n"))
					}
				}
			}(conn)
		}
	}()

	client := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(client.Close)
	client.tryConnect()

	if err := client.SelectAudioOutput(1); err == nil {
		t.Fatalf("SelectAudioOutput(1) debía devolver error cuando enableoutput falla")
	}

	mu.Lock()
	joined := strings.Join(cmds, "\n")
	mu.Unlock()
	if strings.Contains(joined, "disableoutput 0") {
		t.Fatalf("no debía deshabilitar la salida previa 0 si falló enableoutput 1; comandos:\n%s", joined)
	}

	st := client.GetState()
	if st.ActiveOutput != "DAC USB" || len(st.AudioOutputs) < 2 || !st.AudioOutputs[0].Enabled || st.AudioOutputs[1].Enabled {
		t.Fatalf("rollback de salidas inconsistente: active=%q outputs=%+v", st.ActiveOutput, st.AudioOutputs)
	}
}

// TestMixSkipsBrokenTracksOnStartAndNext verifica que una pista rota/inexistente en un mix no detiene la reproducción ni muestra ACK error si quedan pistas válidas.
func TestMixSkipsBrokenTracksOnStartAndNext(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "mix_skip_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)

	srv.mu.Lock()
	srv.failAddPath = "broken_"
	srv.mu.Unlock()

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	mix := []db.Track{
		{ID: 1, Path: "/music/nas/05.recopilatorios/broken_intro.mp3", Title: "Broken Intro", Artist: "Joy Division"},
		{ID: 2, Path: "/music/nas/05.recopilatorios/chemical.mp3", Title: "Chemical", Artist: "New Order"},
		{ID: 3, Path: "/music/nas/05.recopilatorios/broken_lost_control.mp3", Title: "She's Lost Control", Artist: "Joy Division"},
		{ID: 4, Path: "/music/nas/05.recopilatorios/blue_monday.mp3", Title: "Blue Monday", Artist: "New Order"},
	}

	// 1. Si falla la primera pista del mix, debe saltar a Chemical y podar las pistas rotas de la cola
	c.ReplaceQueue(mix, true)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.mpdQueueSynced.Load() && c.syncedVersion.Load() == c.queueVersion.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	st := c.GetState()
	q := c.GetQueue()
	if st.Status != "play" || st.LastError != "" {
		t.Fatalf("el mix debía seguir sonando sin error tras saltar pista rota: status=%q lastErr=%q", st.Status, st.LastError)
	}
	if st.CurrentTrack == nil || st.CurrentTrack.Title != "Chemical" {
		t.Fatalf("pista activa esperada 'Chemical', obtenida %+v", st.CurrentTrack)
	}
	if len(q) != 2 || q[0].Title != "Chemical" || q[1].Title != "Blue Monday" {
		t.Fatalf("cola esperada podada a [Chemical, Blue Monday], obtenida %+v", q)
	}

	// 2. Si el usuario pulsa Next mientras hay una pista rota pendiente en reconciliación, también debe saltarla y reproducir la siguiente válida
	srv.mu.Lock()
	srv.addDelay = 120 * time.Millisecond
	srv.mu.Unlock()

	mix2 := []db.Track{
		{ID: 10, Path: "/music/nas/chemical.mp3", Title: "Chemical", Artist: "New Order"},
		{ID: 11, Path: "/music/nas/broken_lost_control.mp3", Title: "She's Lost Control", Artist: "Joy Division"},
		{ID: 12, Path: "/music/nas/blue_monday.mp3", Title: "Blue Monday", Artist: "New Order"},
	}
	c.ReplaceQueue(mix2, true)
	time.Sleep(30 * time.Millisecond)
	c.Next() // Salta al índice 1 (broken_lost_control) mientras pushQueueToMPD sigue en curso

	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		cur := c.GetState()
		if c.mpdQueueSynced.Load() && cur.Status == "play" && cur.CurrentTrack != nil && cur.CurrentTrack.Title == "Blue Monday" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}

	cur := c.GetState()
	t.Fatalf("Next() sobre pista rota durante sincronización debía avanzar a 'Blue Monday' sin error (status=%q err=%q track=%+v q=%+v)",
		cur.Status, cur.LastError, cur.CurrentTrack, c.GetQueue())
}

// TestSleepAfterTrackPausesOnTrackAdvance verifica que StartSleepAfterTrack detiene la reproducción justo al cambiar de pista y permite cancelación.
func TestSleepAfterTrackPausesOnTrackAdvance(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "sleep_track_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	// Sin cola activa debe devolver error limpio
	if err := c.StartSleepAfterTrack(); err == nil {
		t.Fatalf("StartSleepAfterTrack con cola vacía debía devolver error")
	}

	tracks := []db.Track{
		{ID: 1, Path: "/music/local/01.flac", Title: "Primera", Artist: "Alpha", Duration: 180},
		{ID: 2, Path: "/music/local/02.flac", Title: "Segunda", Artist: "Beta", Duration: 200},
	}
	c.ReplaceQueue(tracks, true)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.mpdQueueSynced.Load() && c.syncedVersion.Load() == c.queueVersion.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if err := c.StartSleepAfterTrack(); err != nil {
		t.Fatalf("StartSleepAfterTrack falló: %v", err)
	}
	if st := c.GetState(); st.SleepTimerMode != "track_end" {
		t.Fatalf("SleepTimerMode esperado 'track_end', obtenido %q", st.SleepTimerMode)
	}

	// Cancelar limpia el modo
	c.CancelSleepTimer()
	if st := c.GetState(); st.SleepTimerMode != "" {
		t.Fatalf("CancelSleepTimer debía limpiar SleepTimerMode, obtuvo %q", st.SleepTimerMode)
	}

	// Re-armar y simular transición natural de MPD a song=1
	if err := c.StartSleepAfterTrack(); err != nil {
		t.Fatalf("StartSleepAfterTrack (2) falló: %v", err)
	}

	srv.mu.Lock()
	srv.song = 1
	srv.state = "play"
	srv.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	c.syncStatusFromMPD()

	st := c.GetState()
	if st.Status != "pause" || st.SleepTimerMode != "" || st.CurrentIndex != 1 {
		t.Fatalf("tras cambiar de pista debía pausar y limpiar sleep timer: status=%q mode=%q idx=%d", st.Status, st.SleepTimerMode, st.CurrentIndex)
	}
}

// TestSoftFadePauseResumeAndInterruption verifica Fade Out al pausar, restauración de volumen objetivo, Fade In al reanudar y cancelación segura.
func TestSoftFadePauseResumeAndInterruption(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "softfade_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)

	database, err := db.InitDB(filepath.Join(tmpDir, "fade.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	c := NewClient(sockPath, "127.0.0.1", "0", nil, database)
	c.fadeDuration = 70 * time.Millisecond // Rampa ágil para prueba determinista
	t.Cleanup(c.Close)
	c.tryConnect()

	c.SetVolume(72)
	tracks := []db.Track{
		{ID: 1, Path: "/music/local/01.flac", Title: "Fade Track", Artist: "Tester", Duration: 180},
	}
	c.ReplaceQueue(tracks, true)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.mpdQueueSynced.Load() && c.syncedVersion.Load() == c.queueVersion.Load() {
			srv.mu.Lock()
			st := srv.state
			srv.mu.Unlock()
			if st == "play" {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Limpiar histórico de comandos antes de probar Pause()
	srv.mu.Lock()
	srv.cmds = nil
	srv.mu.Unlock()

	c.Pause()
	if st := c.GetState(); st.Status != "pause" || st.Volume != 72 {
		t.Fatalf("estado optimista tras Pause inesperado: status=%q vol=%d", st.Status, st.Volume)
	}

	// Esperar a que termine la rampa de fade-out
	c.fadeWg.Wait()

	srv.mu.Lock()
	pauseCmds := append([]string(nil), srv.cmds...)
	finalVol := srv.volume
	finalState := srv.state
	srv.cmds = nil
	srv.mu.Unlock()

	if finalState != "pause" || finalVol != 72 {
		t.Fatalf("tras completar fade-out MPD debe quedar pausado y con volumen restaurado a 72: state=%q vol=%d", finalState, finalVol)
	}

	pauseIdx := -1
	setvolZeroBeforePause := false
	for idx, cmd := range pauseCmds {
		if cmd == "pause 1" {
			pauseIdx = idx
			break
		}
		if cmd == "setvol 0" {
			setvolZeroBeforePause = true
		}
	}
	if pauseIdx <= 1 || !setvolZeroBeforePause {
		t.Fatalf("se esperaba rampa gradual hasta setvol 0 antes de pause 1; comandos=%v", pauseCmds)
	}

	// Probar Fade In al reanudar desde pausa
	c.Play()
	c.fadeWg.Wait()

	srv.mu.Lock()
	playCmds := append([]string(nil), srv.cmds...)
	resumedVol := srv.volume
	resumedState := srv.state
	srv.cmds = nil
	srv.mu.Unlock()

	if resumedState != "play" || resumedVol != 72 {
		t.Fatalf("tras fade-in debía quedar reproduciendo a volumen 72: state=%q vol=%d", resumedState, resumedVol)
	}
	if len(playCmds) < 5 || !strings.Contains(strings.Join(playCmds, "\n"), "setvol 0\npause 0") {
		t.Fatalf("se esperaba setvol 0 seguido de pause 0 y subida gradual; comandos=%v", playCmds)
	}

	// Probar cancelación instantánea si el usuario ajusta volumen manualmente durante fade-out
	c.fadeDuration = 400 * time.Millisecond
	c.Pause()
	time.Sleep(40 * time.Millisecond)
	c.SetVolume(55)
	c.fadeWg.Wait()

	srv.mu.Lock()
	postCancelVol := srv.volume
	postCancelState := srv.state
	srv.mu.Unlock()
	if postCancelVol != 55 || postCancelState != "play" {
		t.Fatalf("SetVolume durante fade-out debía cancelar la pausa y fijar volumen 55: vol=%d state=%q", postCancelVol, postCancelState)
	}

	// Desactivar SoftFade debe pausar instantáneamente sin enviar setvol 0
	c.SetSoftFade(false)
	srv.mu.Lock()
	srv.cmds = nil
	srv.mu.Unlock()
	c.Pause()
	srv.mu.Lock()
	noFadeCmds := strings.Join(srv.cmds, "\n")
	srv.mu.Unlock()
	if strings.Contains(noFadeCmds, "setvol 0") || !strings.Contains(noFadeCmds, "pause 1") {
		t.Fatalf("con SoftFade=false debía pausar al instante sin atenuar volumen: %s", noFadeCmds)
	}
}

// TestOutputDSPPresetPersistenceAndSwitch verifica validación, persistencia por salida, generación de dsp_config y conmutación ALSA/pipe.
func TestOutputDSPPresetPersistenceAndSwitch(t *testing.T) {
	if _, ok := NormalizeDSPPreset("night"); !ok {
		t.Fatalf("NormalizeDSPPreset debía aceptar 'night'")
	}
	if _, ok := NormalizeDSPPreset("evil;rm -rf /"); ok {
		t.Fatalf("NormalizeDSPPreset debía rechazar valores fuera de lista blanca")
	}

	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "dsp_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)
	srv.mu.Lock()
	srv.outputs = []OutputInfo{
		{ID: 0, Name: "DAC USB (Topping)", Plugin: "alsa", Enabled: true},
		{ID: 1, Name: "Jack 3.5mm (bcm2835)", Plugin: "alsa", Enabled: false},
		{ID: 2, Name: "Altavoces del Sistema (PipeWire / PulseAudio)", Plugin: "pulse", Enabled: false},
		{ID: 3, Name: "Transmisión Web HTTP (Hi-Fi Stream)", Plugin: "httpd", Enabled: true},
	}
	srv.mu.Unlock()

	database, err := db.InitDB(filepath.Join(tmpDir, "dsp.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	// Simular entrypoint.sh observando reload_outputs y actualizando plugins ALSA/Pulse/pipe según dsp_config
	reloadStop := make(chan struct{})
	defer close(reloadStop)
	go func() {
		reloadPath := filepath.Join(tmpDir, "reload_outputs")
		cfgPath := filepath.Join(tmpDir, "dsp_config")
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-reloadStop:
				return
			case <-ticker.C:
				if _, statErr := os.Stat(reloadPath); statErr == nil {
					presets := map[string]string{}
					activeName := ""
					if raw, rErr := os.ReadFile(cfgPath); rErr == nil {
						for _, ln := range strings.Split(string(raw), "\n") {
							if strings.HasPrefix(ln, "ACTIVE=") {
								activeName = strings.TrimPrefix(ln, "ACTIVE=")
							} else if strings.HasPrefix(ln, "DSP\t") {
								parts := strings.SplitN(ln, "\t", 3)
								if len(parts) == 3 {
									presets[parts[1]] = parts[2]
								}
							}
						}
					}
					srv.mu.Lock()
					for i := range srv.outputs {
						if srv.outputs[i].Plugin == "httpd" {
							continue
						}
						origPlugin := "alsa"
						if srv.outputs[i].Name == "Altavoces del Sistema (PipeWire / PulseAudio)" {
							origPlugin = "pulse"
						}
						if p := presets[srv.outputs[i].Name]; p != "" && p != "flat" {
							srv.outputs[i].Plugin = "pipe"
						} else {
							srv.outputs[i].Plugin = origPlugin
						}
						if activeName != "" {
							srv.outputs[i].Enabled = (srv.outputs[i].Name == activeName)
						}
					}
					srv.mu.Unlock()
					_ = os.Remove(reloadPath)
				}
			}
		}
	}()

	c := NewClient(sockPath, "127.0.0.1", "0", nil, database)
	t.Cleanup(c.Close)
	c.tryConnect()

	// Preset inválido o salida HTTP deben devolver error controlado
	if _, err := c.SetOutputDSPPreset("DAC USB (Topping)", "invalid"); err == nil {
		t.Fatalf("se esperaba error al pasar preset DSP inválido")
	}
	if _, err := c.SetOutputDSPPreset("Transmisión Web HTTP (Hi-Fi Stream)", "night"); err == nil {
		t.Fatalf("se esperaba error al asignar DSP ALSA al stream HTTP")
	}

	// Asignar 'night' al DAC USB activo -> debe generar dsp_config y recargar salida a plugin "pipe"
	st, err := c.SetOutputDSPPreset("DAC USB (Topping)", "night")
	if err != nil {
		t.Fatalf("SetOutputDSPPreset('night') falló: %v", err)
	}
	if st.DSPPreset != "night" || st.DSPPresets["DAC USB (Topping)"] != "night" {
		t.Fatalf("estado DSP tras asignar 'night' inesperado: %+v", st)
	}
	diag := c.GetAudioDiagnostics()
	if !diag.HasHardware || diag.Outputs[0].Plugin != "pipe" {
		t.Fatalf("se esperaba DAC USB recargado con plugin 'pipe' y HasHardware=true: %+v", diag)
	}

	cfgBytes, err := os.ReadFile(filepath.Join(tmpDir, "dsp_config"))
	if err != nil {
		t.Fatalf("no se generó dsp_config: %v", err)
	}
	if !strings.Contains(string(cfgBytes), "DSP\tDAC USB (Topping)\tnight") {
		t.Fatalf("dsp_config inesperado:\n%s", string(cfgBytes))
	}

	// Cambiar a Jack 3.5mm (flat) -> debe actualizar DSPPreset activo a 'flat' y mantener plugin 'alsa'
	if err := c.SelectAudioOutput(1); err != nil {
		t.Fatalf("SelectAudioOutput(1) falló: %v", err)
	}
	stJack := c.GetState()
	if stJack.ActiveOutput != "Jack 3.5mm (bcm2835)" || stJack.DSPPreset != "flat" {
		t.Fatalf("al cambiar a Jack sin perfil debía quedar DSPPreset='flat', obtenido %+v", stJack)
	}

	// Volver al DAC USB -> debe recordar 'night' automáticamente y recargar plugin 'pipe'
	if err := c.SelectAudioOutput(0); err != nil {
		t.Fatalf("SelectAudioOutput(0) falló: %v", err)
	}
	stBack := c.GetState()
	if stBack.ActiveOutput != "DAC USB (Topping)" || stBack.DSPPreset != "night" || stBack.AudioOutputs[0].Plugin != "pipe" {
		t.Fatalf("al volver a DAC USB debía restaurar perfil 'night' y plugin 'pipe': %+v", stBack)
	}

	// Verificar curva paramétrica personalizada eq:b1,b2,b3,b4,b5 y normalización de ceros a flat
	if norm, ok := NormalizeDSPPreset("EQ:18,-20,0,3,5"); !ok || norm != "eq:12,-12,0,3,5" {
		t.Fatalf("NormalizeDSPPreset debía acotar bandas [-12..12], obtenido %q ok=%v", norm, ok)
	}
	if norm, ok := NormalizeDSPPreset("eq:0,0,0,0,0"); !ok || norm != "flat" {
		t.Fatalf("eq todo ceros debía canonicalizarse a 'flat', obtenido %q ok=%v", norm, ok)
	}
	if _, ok := NormalizeDSPPreset("eq:1,2,3"); ok {
		t.Fatalf("eq con menos de 5 bandas debía rechazarse")
	}

	stCustom, err := c.SetOutputDSPPreset("DAC USB (Topping)", "eq:4,1,0,-2,3")
	if err != nil {
		t.Fatalf("SetOutputDSPPreset('eq:4,1,0,-2,3') falló: %v", err)
	}
	if stCustom.DSPPreset != "eq:4,1,0,-2,3" || stCustom.AudioOutputs[0].Plugin != "pipe" {
		t.Fatalf("curva EQ personalizada no reflejada en estado/plugin pipe: %+v", stCustom)
	}

	// Probar que las salidas PulseAudio / PipeWire admiten DSP sin error 400 y conmutan a pipe
	if err := c.SelectAudioOutput(2); err != nil {
		t.Fatalf("SelectAudioOutput(2) falló: %v", err)
	}
	stPulse, err := c.SetOutputDSPPreset("Altavoces del Sistema (PipeWire / PulseAudio)", "voice")
	if err != nil {
		t.Fatalf("SetOutputDSPPreset en salida PulseAudio falló: %v", err)
	}
	if stPulse.DSPPreset != "voice" || stPulse.AudioOutputs[2].Plugin != "pipe" {
		t.Fatalf("se esperaba salida PulseAudio con DSP 'voice' y plugin 'pipe': %+v", stPulse)
	}

	// Revertir a flat en PulseAudio -> debe volver a plugin 'pulse'
	stPulseFlat, err := c.SetOutputDSPPreset("Altavoces del Sistema (PipeWire / PulseAudio)", "flat")
	if err != nil {
		t.Fatalf("SetOutputDSPPreset('flat') en PulseAudio falló: %v", err)
	}
	if stPulseFlat.DSPPreset != "flat" || stPulseFlat.AudioOutputs[2].Plugin != "pulse" {
		t.Fatalf("se esperaba salida PulseAudio restablecida a plugin 'pulse': %+v", stPulseFlat)
	}

	// Volver al DAC USB para el resto del test
	if err := c.SelectAudioOutput(0); err != nil {
		t.Fatalf("SelectAudioOutput(0) falló: %v", err)
	}

	// Verificar duración configurable de soft fade
	c.SetSoftFadeDuration(1500)
	if gotMs := c.GetState().SoftFadeMs; gotMs != 1500 {
		t.Fatalf("SoftFadeMs esperado 1500, obtenido %d", gotMs)
	}

	// Verificar persistencia tras reiniciar el cliente desde la misma SQLite
	c.Close()
	c2 := NewClient(sockPath, "127.0.0.1", "0", nil, database)
	t.Cleanup(c2.Close)
	reloaded := c2.GetState()
	if reloaded.DSPPreset != "eq:4,1,0,-2,3" || reloaded.DSPPresets["DAC USB (Topping)"] != "eq:4,1,0,-2,3" {
		t.Fatalf("el nuevo Client debía recuperar curva EQ desde SQLite: %+v", reloaded)
	}
	if reloaded.SoftFadeMs != 1500 {
		t.Fatalf("el nuevo Client debía recuperar SoftFadeMs=1500 desde SQLite, obtenido %d", reloaded.SoftFadeMs)
	}
}

// TestAutoplayProviderAndTriggers valida la invocación automática del proveedor de temas similares al terminar la cola.
func TestAutoplayProviderAndTriggers(t *testing.T) {
	sockDir := t.TempDir()
	sockPath := filepath.Join(sockDir, "autoplay_mpd.sock")
	startMockMPDServer(t, sockPath)

	dbPath := filepath.Join(sockDir, "test_autoplay.db")
	database, err := db.InitDB(dbPath)
	if err != nil {
		t.Fatalf("error creando base de datos: %v", err)
	}
	defer database.Close()

	c := NewClient(sockPath, "127.0.0.1", "0", nil, database)
	defer c.Close()

	if !c.IsAutoplayEnabled() {
		t.Fatalf("se esperaba autoplay activado por defecto")
	}

	c.SetAutoplayEnabled(false)
	if c.IsAutoplayEnabled() || c.GetState().AutoplaySimilar {
		t.Fatalf("autoplay debía estar desactivado")
	}

	c.SetAutoplayEnabled(true)
	if !c.IsAutoplayEnabled() || !c.GetState().AutoplaySimilar {
		t.Fatalf("autoplay debía estar reactivado")
	}

	called := make(chan string, 1)
	c.SetAutoplayProvider(func(seed db.Track) ([]db.Track, error) {
		called <- seed.Artist
		return []db.Track{
			{ID: 101, Title: "Sim 1", Artist: "Similar Band", Duration: 180, Path: "/music/local/sim1.mp3"},
			{ID: 102, Title: "Sim 2", Artist: "Similar Band", Duration: 210, Path: "/music/local/sim2.mp3"},
		}, nil
	})

	seedTrack := db.Track{ID: 99, Title: "Original Song", Artist: "Main Artist", Duration: 200, Path: "/music/local/orig.mp3"}
	c.ReplaceQueue([]db.Track{seedTrack}, false)

	triggered := c.triggerAutoplay(seedTrack, false)
	if !triggered {
		t.Fatalf("triggerAutoplay debía retornar true")
	}

	select {
	case artist := <-called:
		if artist != "Main Artist" {
			t.Fatalf("proveedor recibió artista %q, esperado 'Main Artist'", artist)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timeout esperando ejecución del proveedor autoplay")
	}

	// Esperar que las pistas se hayan anexado a la cola
	time.Sleep(100 * time.Millisecond)
	q := c.GetQueue()
	if len(q) < 3 {
		t.Fatalf("se esperaban al menos 3 temas en la cola tras autoplay, obtenidos %d", len(q))
	}
	if q[1].Title != "Sim 1" || q[2].Title != "Sim 2" {
		t.Fatalf("temas recomendados inesperados en la cola: %+v", q)
	}
}

// TestCoalescedNextSkipsIntermediateTracks verifica que múltiples saltos Next() rápidos colapsan hacia la pista final sin bloquear.
func TestCoalescedNextSkipsIntermediateTracks(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "coalesce_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	tracks := []db.Track{
		{ID: 1, Path: "/music/nas/01.flac", Title: "FLAC 1", Artist: "Band"},
		{ID: 2, Path: "/music/nas/02.flac", Title: "FLAC 2", Artist: "Band"},
		{ID: 3, Path: "/music/nas/03.flac", Title: "FLAC 3", Artist: "Band"},
		{ID: 4, Path: "/music/nas/04.flac", Title: "FLAC 4", Artist: "Band"},
	}
	c.ReplaceQueue(tracks, true)

	deadline := time.Now().Add(2 * time.Second)
	for (!c.mpdQueueSynced.Load() || c.syncedVersion.Load() != c.queueVersion.Load()) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	start := time.Now()
	c.Next()
	c.Next()
	c.Next()
	elapsed := time.Since(start)
	if elapsed > 100*time.Millisecond {
		t.Fatalf("Next() debería responder de forma no bloqueante, tardó %v", elapsed)
	}

	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		srv.mu.Lock()
		song := srv.song
		st := srv.state
		srv.mu.Unlock()
		if song == 3 && st == "play" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	srv.mu.Lock()
	finalSong := srv.song
	finalState := srv.state
	srv.mu.Unlock()
	if finalSong != 3 || finalState != "play" {
		t.Fatalf("se esperaba reproducción final en índice 3 tras colapso, obtenido song=%d state=%q", finalSong, finalState)
	}
}

// TestNextDuringPhase2PlaysImmediately verifica que pulsar Next hacia una pista durante Phase 2 del encolado no espera al final del álbum.
func TestNextDuringPhase2PlaysImmediately(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "phase2_jump.sock")
	srv := startStatefulMockMPDServer(t, sockPath)

	srv.mu.Lock()
	srv.addDelay = 90 * time.Millisecond
	srv.mu.Unlock()

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	tracks := []db.Track{
		{ID: 1, Path: "/music/nas/01.flac", Title: "FLAC 1", Artist: "Band"},
		{ID: 2, Path: "/music/nas/02.flac", Title: "FLAC 2", Artist: "Band"},
		{ID: 3, Path: "/music/nas/03.flac", Title: "FLAC 3", Artist: "Band"},
		{ID: 4, Path: "/music/nas/04.flac", Title: "FLAC 4", Artist: "Band"},
		{ID: 5, Path: "/music/nas/05.flac", Title: "FLAC 5", Artist: "Band"},
		{ID: 6, Path: "/music/nas/06.flac", Title: "FLAC 6", Artist: "Band"},
	}
	c.ReplaceQueue(tracks, true)

	// Esperar a que track 0 arranque (~90ms) mientras 1..5 siguen añadiéndose (~450ms restantes)
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		plLen := len(srv.playlist)
		song := srv.song
		srv.mu.Unlock()
		if plLen >= 1 && song == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	c.Next() // Saltar a índice 1 inmediatamente

	// Debe empezar a sonar índice 1 ANTES de que terminen los 6 FLACs de añadirse (plLen < 6)
	jumpedEarly := false
	deadline2 := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline2) {
		srv.mu.Lock()
		song := srv.song
		plLen := len(srv.playlist)
		st := srv.state
		srv.mu.Unlock()
		if song == 1 && st == "play" {
			if plLen < 6 {
				jumpedEarly = true
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !jumpedEarly {
		srv.mu.Lock()
		t.Fatalf("se esperaba saltar a pista 1 antes de terminar los 6 adds (song=%d, plLen=%d)", srv.song, len(srv.playlist))
		srv.mu.Unlock()
	}
}

// TestAppendStartsPlaybackWhenStoppedOnNonEmptyQueue verifica que pedir una canción en Modo Fiesta ("append") cuando la cola anterior había terminado ("stop") arranca automáticamente la reproducción en MPD.
func TestAppendStartsPlaybackWhenStoppedOnNonEmptyQueue(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "party_append_mpd.sock")
	srv := startStatefulMockMPDServer(t, sockPath)

	c := NewClient(sockPath, "127.0.0.1", "0", nil, nil)
	t.Cleanup(c.Close)
	c.tryConnect()

	t0 := db.Track{ID: 1, Path: "/music/local/prev1.flac", Title: "Prev1", Artist: "A1", Duration: 180}
	t1 := db.Track{ID: 2, Path: "/music/local/prev2.flac", Title: "Prev2", Artist: "A2", Duration: 200}
	tParty := db.Track{ID: 3, Path: "/music/local/party.flac", Title: "PartyHit", Artist: "Guest", Duration: 210}

	// Cargar una cola previa sin autoPlay (simulando una cola que ya terminó y quedó en "stop")
	c.ReplaceQueue([]db.Track{t0, t1}, false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.mpdQueueSynced.Load() && c.syncedVersion.Load() == c.queueVersion.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	srv.mu.Lock()
	srv.state = "stop"
	srv.mu.Unlock()
	c.mu.Lock()
	c.state.Status = "stop"
	c.mu.Unlock()

	// Un invitado en Modo Fiesta pide tParty mediante EnqueueTracks(..., "append")
	c.EnqueueTracks([]db.Track{tParty}, "append")

	st := c.GetState()
	if st.Status != "play" || st.CurrentIndex != 2 {
		t.Fatalf("se esperaba auto-play en índice 2 al anexar sobre cola detenida, obtenido status=%q idx=%d", st.Status, st.CurrentIndex)
	}

	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		srv.mu.Lock()
		mpdSt := srv.state
		mpdSong := srv.song
		plLen := len(srv.playlist)
		srv.mu.Unlock()
		if mpdSt == "play" && mpdSong == 2 && plLen == 3 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	t.Fatalf("MPD no arrancó la pista anexada en índice 2: state=%q song=%d playlist=%v", srv.state, srv.song, srv.playlist)
}





