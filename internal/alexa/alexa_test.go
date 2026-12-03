package alexa

import (
	"bufio"
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aurabox/internal/db"
	"aurabox/internal/events"
	"aurabox/internal/mpd"
	"aurabox/internal/smartmix"
)

const testSkillID = "amzn1.ask.skill.11111111-2222-3333-4444-555555555555"

// testRoundTripper intercepta descargas HTTPS de certificados Amazon en tests sin salir a red externa.
type testRoundTripper struct {
	fn func(*http.Request) (*http.Response, error)
}

// RoundTrip ejecuta la función simulada de transporte HTTP para tests unitarios.
func (rt testRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return rt.fn(r)
}

// createTestCertChain genera una CA raíz efímera, intermedia y certificado hoja RSA firmante para pruebas X.509 de Alexa.
func createTestCertChain(t *testing.T, sanDNS string, notBefore, notAfter time.Time) (*x509.CertPool, []byte, *rsa.PrivateKey) {
	t.Helper()

	rootKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("error generando clave raíz RSA: %v", err)
	}
	rootTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Alexa Root CA"},
		NotBefore:             time.Now().Add(-24 * time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatalf("error creando certificado raíz: %v", err)
	}
	rootCert, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatalf("error parseando certificado raíz: %v", err)
	}

	interKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("error generando clave intermedia: %v", err)
	}
	interTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "Test Alexa Intermediate CA"},
		NotBefore:             time.Now().Add(-24 * time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	interDER, err := x509.CreateCertificate(rand.Reader, interTmpl, rootCert, &interKey.PublicKey, rootKey)
	if err != nil {
		t.Fatalf("error creando certificado intermedio: %v", err)
	}
	interCert, err := x509.ParseCertificate(interDER)
	if err != nil {
		t.Fatalf("error parseando certificado intermedio: %v", err)
	}

	leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("error generando clave hoja: %v", err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: sanDNS},
		DNSNames:     []string{sanDNS},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, interCert, &leafKey.PublicKey, interKey)
	if err != nil {
		t.Fatalf("error creando certificado hoja: %v", err)
	}

	var pemBuf bytes.Buffer
	_ = pem.Encode(&pemBuf, &pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	_ = pem.Encode(&pemBuf, &pem.Block{Type: "CERTIFICATE", Bytes: interDER})

	pool := x509.NewCertPool()
	pool.AddCert(rootCert)
	return pool, pemBuf.Bytes(), leafKey
}

// signAlexaRequest añade las cabeceras de firma criptográfica RSA (SHA-256 o SHA-1) sobre el cuerpo JSON crudo.
func signAlexaRequest(t *testing.T, req *http.Request, body []byte, key *rsa.PrivateKey, certURL string, useSHA1 bool) {
	t.Helper()
	req.Header.Set("SignatureCertChainUrl", certURL)
	if useSHA1 {
		sum := sha1.Sum(body)
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA1, sum[:])
		if err != nil {
			t.Fatalf("error firmando SHA-1: %v", err)
		}
		req.Header.Set("Signature", base64.StdEncoding.EncodeToString(sig))
		return
	}
	sum := sha256.Sum256(body)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("error firmando SHA-256: %v", err)
	}
	req.Header.Set("Signature-256", base64.StdEncoding.EncodeToString(sig))
}

// startMockMPDForAlexa levanta un servidor MPD mínimo sobre Unix socket para verificar cola, play/pause y volumen.
func startMockMPDForAlexa(t *testing.T, sockPath string) (*sync.Mutex, *[]string) {
	t.Helper()
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix falló: %v", err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
	})

	var mu sync.Mutex
	var cmds []string
	var queueURIs []string
	volVal := "60"
	stateVal := "stop"
	songVal := "-1"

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
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimSpace(line)

					mu.Lock()
					cmds = append(cmds, trimmed)
					switch {
					case trimmed == "outputs":
						mu.Unlock()
						_, _ = c.Write([]byte("outputid: 0\noutputname: DAC Hi-Fi\nplugin: alsa\noutputenabled: 1\nOK\n"))
					case trimmed == "status":
						qLen := len(queueURIs)
						st := fmt.Sprintf("volume: %s\nrepeat: 0\nstate: %s\nsong: %s\nplaylistlength: %d\nelapsed: 25.4\nduration: 200.0\nOK\n", volVal, stateVal, songVal, qLen)
						mu.Unlock()
						_, _ = c.Write([]byte(st))
					case trimmed == "playlistinfo":
						var sb strings.Builder
						for idx, uri := range queueURIs {
							fmt.Fprintf(&sb, "file: %s\nPos: %d\nId: %d\n", uri, idx, idx+1)
						}
						sb.WriteString("OK\n")
						mu.Unlock()
						_, _ = c.Write([]byte(sb.String()))
					case trimmed == "clear":
						queueURIs = nil
						stateVal = "stop"
						songVal = "-1"
						mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "add \""):
						uri := strings.TrimSuffix(strings.TrimPrefix(trimmed, "add \""), "\"")
						queueURIs = append(queueURIs, uri)
						mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "play"):
						stateVal = "play"
						parts := strings.Fields(trimmed)
						if len(parts) > 1 {
							songVal = parts[1]
						} else if songVal == "-1" {
							songVal = "0"
						}
						mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "pause"):
						parts := strings.Fields(trimmed)
						if len(parts) > 1 && parts[1] == "1" {
							stateVal = "pause"
						} else if stateVal == "play" {
							stateVal = "pause"
						} else {
							stateVal = "play"
						}
						mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					case strings.HasPrefix(trimmed, "setvol "):
						volVal = strings.TrimPrefix(trimmed, "setvol ")
						mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					default:
						mu.Unlock()
						_, _ = c.Write([]byte("OK\n"))
					}
				}
			}(conn)
		}
	}()

	return &mu, &cmds
}

// invokeSignedWebhook construye un RequestEnvelope firmado válidamente y ejecuta Service.HandleWebhook.
func invokeSignedWebhook(t *testing.T, svc *Service, key *rsa.PrivateKey, certURL string, env RequestEnvelope) (int, ResponseEnvelope) {
	t.Helper()
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("error serializando sobre Alexa: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "https://aurabox.tail1234.ts.net/api/alexa", bytes.NewReader(raw))
	req.Host = "aurabox.tail1234.ts.net"
	signAlexaRequest(t, req, raw, key, certURL, false)

	rec := httptest.NewRecorder()
	svc.HandleWebhook(rec, req)

	var respEnv ResponseEnvelope
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &respEnv); err != nil {
			t.Fatalf("respuesta JSON inválida (%s): %v", rec.Body.String(), err)
		}
	}
	return rec.Code, respEnv
}

// TestValidateCertChainURL verifica el bloqueo estricto de URLs de certificado no pertenecientes a Amazon S3 /echo.api/.
func TestValidateCertChainURL(t *testing.T) {
	validCases := []string{
		"https://s3.amazonaws.com/echo.api/echo-api-cert-16.pem",
		"HTTPS://S3.AMAZONAWS.COM:443/echo.api/echo-api-cert.pem",
	}
	for _, u := range validCases {
		if _, err := ValidateCertChainURL(u); err != nil {
			t.Fatalf("ValidateCertChainURL(%q) debía ser válida, error: %v", u, err)
		}
	}

	invalidCases := []string{
		"",
		"http://s3.amazonaws.com/echo.api/echo-api-cert.pem",
		"https://evil.com/echo.api/echo-api-cert.pem",
		"https://s3.amazonaws.com.evil.com/echo.api/echo-api-cert.pem",
		"https://s3.amazonaws.com:8443/echo.api/echo-api-cert.pem",
		"https://s3.amazonaws.com/other.bucket/echo-api-cert.pem",
		"https://s3.amazonaws.com/echo.api/../other/cert.pem",
		"https://s3.amazonaws.com/echo.api/cert.pem?foo=bar",
		"https://user@s3.amazonaws.com/echo.api/cert.pem",
	}
	for _, u := range invalidCases {
		if _, err := ValidateCertChainURL(u); err == nil {
			t.Fatalf("ValidateCertChainURL(%q) debía rechazarse", u)
		}
	}
}

// TestVerifierSignatureAndSecurity valida firmas RSA SHA-256/SHA-1, cadena X.509 con SAN Amazon, ventana 150s y Skill ID.
func TestVerifierSignatureAndSecurity(t *testing.T) {
	certURL := "https://s3.amazonaws.com/echo.api/echo-api-cert-16.pem"
	now := time.Now().UTC()

	rootPool, pemChain, leafKey := createTestCertChain(t, "echo-api.amazon.com", now.Add(-1*time.Hour), now.Add(24*time.Hour))
	verifier := NewVerifier([]string{testSkillID}, true, []byte("0123456789abcdef0123456789abcdef"))
	verifier.rootPool = rootPool
	verifier.nowFunc = func() time.Time { return now }
	verifier.httpClient = &http.Client{
		Transport: testRoundTripper{
			fn: func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(pemChain)),
					Header:     make(http.Header),
				}, nil
			},
		},
	}

	baseEnv := RequestEnvelope{
		Version: "1.0",
		Session: &Session{Application: ApplicationInfo{ApplicationID: testSkillID}},
		Request: SkillRequest{
			Type:      "LaunchRequest",
			RequestID: "req-1",
			Timestamp: now.Format(time.RFC3339),
			Locale:    "es-ES",
		},
	}
	raw, _ := json.Marshal(baseEnv)

	// 1. Firma SHA-256 válida
	req256 := httptest.NewRequest(http.MethodPost, "/api/alexa", bytes.NewReader(raw))
	signAlexaRequest(t, req256, raw, leafKey, certURL, false)
	if err := verifier.VerifyRequest(req256, raw, &baseEnv); err != nil {
		t.Fatalf("firma SHA-256 válida falló: %v", err)
	}

	// 2. Respaldo SHA-1 válido
	req1 := httptest.NewRequest(http.MethodPost, "/api/alexa", bytes.NewReader(raw))
	signAlexaRequest(t, req1, raw, leafKey, certURL, true)
	if err := verifier.VerifyRequest(req1, raw, &baseEnv); err != nil {
		t.Fatalf("firma SHA-1 válida falló: %v", err)
	}

	// 3. Cuerpo alterado tras firmar
	tamperedRaw := append(append([]byte{}, raw...), ' ')
	if err := verifier.VerifyRequest(req256, tamperedRaw, &baseEnv); err == nil {
		t.Fatalf("debía rechazar cuerpo alterado")
	}

	// 4. Timestamp fuera de ventana (> 150 segundos)
	staleEnv := baseEnv
	staleEnv.Request.Timestamp = now.Add(-155 * time.Second).Format(time.RFC3339)
	staleRaw, _ := json.Marshal(staleEnv)
	reqStale := httptest.NewRequest(http.MethodPost, "/api/alexa", bytes.NewReader(staleRaw))
	signAlexaRequest(t, reqStale, staleRaw, leafKey, certURL, false)
	if err := verifier.VerifyRequest(reqStale, staleRaw, &staleEnv); err == nil {
		t.Fatalf("debía rechazar petición con timestamp > 150s de antigüedad")
	}

	// 5. Skill ID no autorizado
	evilEnv := baseEnv
	evilEnv.Session = &Session{Application: ApplicationInfo{ApplicationID: "amzn1.ask.skill.atacante"}}
	evilRaw, _ := json.Marshal(evilEnv)
	reqEvil := httptest.NewRequest(http.MethodPost, "/api/alexa", bytes.NewReader(evilRaw))
	signAlexaRequest(t, reqEvil, evilRaw, leafKey, certURL, false)
	if err := verifier.VerifyRequest(reqEvil, evilRaw, &evilEnv); err == nil {
		t.Fatalf("debía rechazar Skill ID no permitido")
	}

	// 6. Certificado con SAN incorrecto (no es echo-api.amazon.com)
	badPool, badPEM, badKey := createTestCertChain(t, "evil.example.com", now.Add(-1*time.Hour), now.Add(24*time.Hour))
	badVerifier := NewVerifier([]string{testSkillID}, true, []byte("0123456789abcdef0123456789abcdef"))
	badVerifier.rootPool = badPool
	badVerifier.nowFunc = func() time.Time { return now }
	badVerifier.httpClient = &http.Client{
		Transport: testRoundTripper{
			fn: func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(badPEM)),
					Header:     make(http.Header),
				}, nil
			},
		},
	}
	reqBadSAN := httptest.NewRequest(http.MethodPost, "/api/alexa", bytes.NewReader(raw))
	signAlexaRequest(t, reqBadSAN, raw, badKey, certURL, false)
	if err := badVerifier.VerifyRequest(reqBadSAN, raw, &baseEnv); err == nil {
		t.Fatalf("debía rechazar certificado sin SAN echo-api.amazon.com")
	}
}

// TestVerifierMediaHMAC verifica generación, expiración y resistencia a manipulación de enlaces firmados HMAC.
func TestVerifierMediaHMAC(t *testing.T) {
	currentNow := time.Unix(1700000000, 0).UTC()
	v := NewVerifier([]string{testSkillID}, true, []byte("clave-secreta-aurabox-32-bytes!!"))
	v.nowFunc = func() time.Time { return currentNow }

	queryStr := v.SignMediaQuery("track", 42, "echo-salon", 30*time.Minute)
	vals, err := url.ParseQuery(queryStr)
	if err != nil {
		t.Fatalf("ParseQuery falló: %v", err)
	}

	gotID, err := v.VerifyMediaQuery("track", vals)
	if err != nil || gotID != 42 {
		t.Fatalf("verificación válida falló: id=%d err=%v", gotID, err)
	}

	// Distinto tipo (track vs radio)
	if _, err := v.VerifyMediaQuery("radio", vals); err == nil {
		t.Fatalf("no debe validar firma de 'track' en endpoint 'radio'")
	}

	// Manipulación de id
	tampered, _ := url.ParseQuery(queryStr)
	tampered.Set("id", "99")
	if _, err := v.VerifyMediaQuery("track", tampered); err == nil {
		t.Fatalf("debía rechazar id manipulado")
	}

	// Expiración del enlace
	currentNow = currentNow.Add(31 * time.Minute)
	if _, err := v.VerifyMediaQuery("track", vals); err == nil {
		t.Fatalf("debía rechazar enlace HMAC expirado")
	}
}

// TestSessionStoreAndIsolation comprueba colas independientes por Echo Dot, avance, ENQUEUE y límite máximo.
func TestSessionStoreAndIsolation(t *testing.T) {
	store := NewSessionStore()
	tracksSalon := []db.Track{
		{ID: 1, Title: "Song A", Artist: "Artist 1", Path: "/music/local/a.mp3", Format: "MP3", Bitrate: 320},
		{ID: 2, Title: "Song B", Artist: "Artist 2", Path: "/music/local/b.mp3", Format: "MP3", Bitrate: 320},
	}
	tracksCocina := []db.Track{
		{ID: 3, Title: "Song C", Artist: "Artist 3", Path: "/music/local/c.mp3", Format: "MP3", Bitrate: 320},
	}

	tr1, tok1, ok := store.SetQueue("echo-salon", tracksSalon, 0, 0)
	if !ok || tr1.ID != 1 || tok1 == "" {
		t.Fatalf("SetQueue echo-salon falló")
	}
	trC, _, ok := store.SetQueue("echo-cocina", tracksCocina, 0, 0)
	if !ok || trC.ID != 3 {
		t.Fatalf("SetQueue echo-cocina falló")
	}

	if store.ActiveCount() != 2 {
		t.Fatalf("se esperaban 2 sesiones activas, obtenidas %d", store.ActiveCount())
	}

	// Encolado anticipado (PlaybackNearlyFinished) en salón no altera cocina
	nextTr, nextTok, prevTok, ok := store.PeekNextForEnqueue("echo-salon", tok1)
	if !ok || nextTr.ID != 2 || prevTok != tok1 || nextTok == tok1 {
		t.Fatalf("PeekNextForEnqueue inesperado: tr=%v nextTok=%q prevTok=%q ok=%v", nextTr, nextTok, prevTok, ok)
	}
	sessCocina, hasCocina := store.Current("echo-cocina")
	if !hasCocina || sessCocina.Queue[sessCocina.CurrentIndex].ID != 3 {
		t.Fatalf("cola de echo-cocina se vio afectada por echo-salon")
	}

	// Retroceder en salón vuelve a pista 1
	prevTr, _, ok := store.Previous("echo-salon")
	if !ok || prevTr.ID != 1 {
		t.Fatalf("Previous inesperado: %+v ok=%v", prevTr, ok)
	}

	// Límite de cola acotado a maxEchoQueueLen
	oversized := make([]db.Track, maxEchoQueueLen+25)
	for i := range oversized {
		oversized[i] = db.Track{ID: int64(100 + i), Title: fmt.Sprintf("T%d", i), Artist: "A"}
	}
	store.SetQueue("echo-limit", oversized, 0, 0)
	if sessLim, ok := store.Current("echo-limit"); !ok || len(sessLim.Queue) != maxEchoQueueLen {
		t.Fatalf("tamaño de cola debía acotarse a %d, obtenido %d", maxEchoQueueLen, len(sessLim.Queue))
	}
}

// TestEndToEndAlexaWebhookAndMedia prueba el flujo completo de intents en español, cambio Pi<->Echo, Smart Mix, radios y streaming firmado.
func TestEndToEndAlexaWebhookAndMedia(t *testing.T) {
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	musicDir := filepath.Join(tmpDir, "music")
	outsideDir := filepath.Join(tmpDir, "outside")
	for _, d := range []string{dataDir, musicDir, outsideDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatalf("MkdirAll(%s) falló: %v", d, err)
		}
	}

	mp3Path := filepath.Join(musicDir, "bohemian.mp3")
	mp3Data := bytes.Repeat([]byte("ID3MP3TESTDATA0123456789ABCDEF"), 4)
	if err := os.WriteFile(mp3Path, mp3Data, 0644); err != nil {
		t.Fatalf("WriteFile mp3 falló: %v", err)
	}
	flacPath := filepath.Join(musicDir, "killer.flac")
	if err := os.WriteFile(flacPath, []byte("fLaCtest"), 0644); err != nil {
		t.Fatalf("WriteFile flac falló: %v", err)
	}
	secretPath := filepath.Join(outsideDir, "secret.mp3")
	if err := os.WriteFile(secretPath, []byte("SECRET"), 0644); err != nil {
		t.Fatalf("WriteFile secret falló: %v", err)
	}

	database, err := db.InitDB(filepath.Join(dataDir, "aurabox.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	t1 := &db.Track{
		Path: mp3Path, Filename: "bohemian.mp3", Title: "Bohemian Rhapsody",
		Artist: "Queen", Album: "A Night at the Opera", Genre: "Rock",
		Year: 1975, Duration: 354, Bitrate: 320, SampleRate: 44100, Format: "MP3", Source: "local",
	}
	t2 := &db.Track{
		Path: flacPath, Filename: "killer.flac", Title: "Killer Queen",
		Artist: "Queen", Album: "Sheer Heart Attack", Genre: "Rock",
		Year: 1974, Duration: 180, Bitrate: 950, SampleRate: 96000, Format: "FLAC", Source: "local",
	}
	t3 := &db.Track{
		Path: filepath.Join(musicDir, "time.mp3"), Filename: "time.mp3", Title: "Time",
		Artist: "Pink Floyd", Album: "Dark Side", Genre: "Rock",
		Year: 1982, Duration: 410, Bitrate: 320, SampleRate: 44100, Format: "MP3", Source: "local",
	}
	if err := os.WriteFile(t3.Path, mp3Data, 0644); err != nil {
		t.Fatalf("WriteFile t3 falló: %v", err)
	}
	t4Unsafe := &db.Track{
		Path: secretPath, Filename: "secret.mp3", Title: "Secreto Prohibido",
		Artist: "Evil", Album: "Outside", Genre: "Other", Duration: 100, Bitrate: 320, Format: "MP3", Source: "local",
	}
	for _, tr := range []*db.Track{t1, t2, t3, t4Unsafe} {
		if err := database.UpsertTrack(tr); err != nil {
			t.Fatalf("UpsertTrack(%s) falló: %v", tr.Title, err)
		}
	}
	if _, err := database.ToggleFavorite(t1.ID); err != nil {
		t.Fatalf("ToggleFavorite falló: %v", err)
	}

	pl, err := database.CreatePlaylist("Viaje", "Playlist de pruebas")
	if err != nil {
		t.Fatalf("CreatePlaylist falló: %v", err)
	}
	if _, err := database.AddTracksToPlaylist(pl.ID, []int64{t1.ID, t3.ID}); err != nil {
		t.Fatalf("AddTracksToPlaylist falló: %v", err)
	}

	if err := database.AddRadio(&db.RadioStation{
		Name:      "Radio Local Bloqueada",
		StreamURL: "http://127.0.0.1:9999/live.mp3",
		Genre:     "Test",
		Format:    "MP3",
	}); err != nil {
		t.Fatalf("AddRadio falló: %v", err)
	}

	sockPath := filepath.Join(tmpDir, "mpd.sock")
	cmdMu, cmds := startMockMPDForAlexa(t, sockPath)
	hub := events.NewHub()
	player := mpd.NewClient(sockPath, "", "", hub, database)
	t.Cleanup(player.Close)
	player.SetMaxVolumeLimit(70)

	sm := smartmix.NewSmartMixService(database)
	isSafePath := func(p string) bool {
		cleanP, err1 := filepath.Abs(p)
		cleanRoot, err2 := filepath.Abs(musicDir)
		if err1 != nil || err2 != nil {
			return false
		}
		rel, err := filepath.Rel(cleanRoot, cleanP)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
	}

	svc, err := NewService(Config{
		SkillIDs:        []string{testSkillID},
		PublicURL:       "https://aurabox.tail1234.ts.net",
		AlexaPort:       "4083",
		VerifySignature: true,
		DataDir:         dataDir,
	}, database, player, sm, isSafePath)
	if err != nil {
		t.Fatalf("NewService falló: %v", err)
	}

	certURL := "https://s3.amazonaws.com/echo.api/echo-api-cert-16.pem"
	now := time.Now().UTC()
	rootPool, pemChain, leafKey := createTestCertChain(t, "echo-api.amazon.com", now.Add(-1*time.Hour), now.Add(24*time.Hour))
	svc.verifier.rootPool = rootPool
	svc.verifier.nowFunc = func() time.Time { return now }
	svc.verifier.httpClient = &http.Client{
		Transport: testRoundTripper{
			fn: func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(pemChain)),
					Header:     make(http.Header),
				}, nil
			},
		},
	}

	baseCtx := &RequestCtx{
		System: SystemCtx{
			Application: ApplicationInfo{ApplicationID: testSkillID},
			Device:      DeviceInfo{DeviceID: "echo-salon-01"},
		},
	}

	// 1. LaunchRequest mantiene la sesión abierta esperando comando
	code, resp := invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{Type: "LaunchRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES"},
	})
	if code != http.StatusOK || resp.Response.ShouldEndSession == nil || *resp.Response.ShouldEndSession {
		t.Fatalf("LaunchRequest inesperado: code=%d resp=%+v", code, resp)
	}

	// 2. PlayMusicIntent sin destino explícito reproduce en la Raspberry Pi (MPD)
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "PlayMusicIntent", Slots: map[string]Slot{"Query": {Name: "Query", Value: "Pink Floyd"}}},
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 0 {
		t.Fatalf("reproducción en Pi no debía emitir directivas AudioPlayer: code=%d dirs=%d", code, len(resp.Response.Directives))
	}
	if gotTarget := svc.sessions.GetTarget("echo-salon-01"); gotTarget != TargetPi {
		t.Fatalf("destino esperado 'pi', obtenido %q", gotTarget)
	}
	var joinedCmds string
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		cmdMu.Lock()
		joinedCmds = strings.Join(*cmds, "\n")
		cmdMu.Unlock()
		if strings.Contains(joinedCmds, "clear") && strings.Contains(joinedCmds, "play") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(joinedCmds, "clear") || !strings.Contains(joinedCmds, "play") {
		t.Fatalf("MPD no recibió clear/play al pedir música para la Pi: %q", joinedCmds)
	}

	// 3. PlayMusicIntent "Queen aquí" reproduce en el Echo Dot con AudioPlayer.Play
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "PlayMusicIntent", Slots: map[string]Slot{"Query": {Name: "Query", Value: "Queen aquí"}}},
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("reproducción en Echo debía devolver 1 directiva AudioPlayer.Play: code=%d resp=%+v", code, resp)
	}
	rawDir, _ := json.Marshal(resp.Response.Directives[0])
	var playDir AudioPlayerPlayDirective
	if err := json.Unmarshal(rawDir, &playDir); err != nil {
		t.Fatalf("error decodificando AudioPlayerPlayDirective: %v", err)
	}
	if playDir.Type != "AudioPlayer.Play" || playDir.PlayBehavior != "REPLACE_ALL" {
		t.Fatalf("directiva Play inesperada: %+v", playDir)
	}
	if !strings.HasPrefix(playDir.AudioItem.Stream.URL, "https://aurabox.tail1234.ts.net/api/alexa/media?") {
		t.Fatalf("URL AudioPlayer firmada inesperada: %q", playDir.AudioItem.Stream.URL)
	}

	// 4. Descarga real del flujo firmado desde HandleMedia (y comprobación Range 206 + rechazo sin firma + rechazo ruta insegura)
	parsedStream, _ := url.Parse(playDir.AudioItem.Stream.URL)
	// Forzar descarga directa de la pista MP3 firmada para comprobar Bytes y Range
	mp3Query := svc.verifier.SignMediaQuery("track", t1.ID, "echo-salon-01", time.Hour)
	reqMedia := httptest.NewRequest(http.MethodGet, "/api/alexa/media?"+mp3Query, nil)
	recMedia := httptest.NewRecorder()
	svc.HandleMedia(recMedia, reqMedia)
	if recMedia.Code != http.StatusOK || !bytes.Equal(recMedia.Body.Bytes(), mp3Data) {
		t.Fatalf("HandleMedia MP3 directo falló: code=%d bytes=%d", recMedia.Code, recMedia.Body.Len())
	}

	reqRange := httptest.NewRequest(http.MethodGet, "/api/alexa/media?"+mp3Query, nil)
	reqRange.Header.Set("Range", "bytes=0-9")
	recRange := httptest.NewRecorder()
	svc.HandleMedia(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent || !bytes.Equal(recRange.Body.Bytes(), mp3Data[:10]) {
		t.Fatalf("HandleMedia Range falló: code=%d body=%q", recRange.Code, recRange.Body.String())
	}

	badVals, _ := url.ParseQuery(mp3Query)
	badVals.Set("sig", "invalida")
	reqBadSig := httptest.NewRequest(http.MethodGet, "/api/alexa/media?"+badVals.Encode(), nil)
	recBadSig := httptest.NewRecorder()
	svc.HandleMedia(recBadSig, reqBadSig)
	if recBadSig.Code != http.StatusForbidden {
		t.Fatalf("HandleMedia debía devolver 403 con HMAC inválida, obtuvo %d", recBadSig.Code)
	}

	reqHPP := httptest.NewRequest(http.MethodGet, "/api/alexa/media?"+mp3Query+"&sig=duplicada", nil)
	recHPP := httptest.NewRecorder()
	svc.HandleMedia(recHPP, reqHPP)
	if recHPP.Code != http.StatusForbidden {
		t.Fatalf("HandleMedia debía devolver 403 ante parámetro sig duplicado (HPP), obtuvo %d", recHPP.Code)
	}

	unsafeQuery := svc.verifier.SignMediaQuery("track", t4Unsafe.ID, "echo-salon-01", time.Hour)
	reqUnsafe := httptest.NewRequest(http.MethodGet, "/api/alexa/media?"+unsafeQuery, nil)
	recUnsafe := httptest.NewRecorder()
	svc.HandleMedia(recUnsafe, reqUnsafe)
	if recUnsafe.Code != http.StatusForbidden {
		t.Fatalf("HandleMedia debía bloquear ruta fuera de biblioteca con 403, obtuvo %d", recUnsafe.Code)
	}
	_ = parsedStream

	// 5. AudioPlayer.PlaybackNearlyFinished encola la segunda pista de Queen con ENQUEUE
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "AudioPlayer.PlaybackNearlyFinished", Timestamp: now.Format(time.RFC3339),
			Token: playDir.AudioItem.Stream.Token,
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("PlaybackNearlyFinished debía encolar la siguiente canción: code=%d dirs=%d", code, len(resp.Response.Directives))
	}
	rawEnqueue, _ := json.Marshal(resp.Response.Directives[0])
	var enqueueDir AudioPlayerPlayDirective
	_ = json.Unmarshal(rawEnqueue, &enqueueDir)
	if enqueueDir.PlayBehavior != "ENQUEUE" || enqueueDir.AudioItem.Stream.ExpectedPreviousToken != playDir.AudioItem.Stream.Token {
		t.Fatalf("directiva ENQUEUE inválida: %+v", enqueueDir)
	}

	// 6. SwitchOutputIntent pasa reproducción del Echo a la Raspberry Pi deteniendo AudioPlayer
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "SwitchOutputIntent", Slots: map[string]Slot{"Target": {Name: "Target", Value: "raspberry"}}},
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("SwitchOutputIntent hacia Pi debía emitir AudioPlayer.Stop: code=%d dirs=%d", code, len(resp.Response.Directives))
	}
	if !strings.Contains(fmt.Sprint(resp.Response.Directives[0]), "AudioPlayer.Stop") {
		t.Fatalf("se esperaba directiva AudioPlayer.Stop al pasar a la Pi, obtenido: %+v", resp.Response.Directives[0])
	}

	// 7. SetVolumeIntent respeta salvaguarda MaxVolumeLimit (70)
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "SetVolumeIntent", Slots: map[string]Slot{"Volume": {Name: "Volume", Value: "95"}}},
		},
	})
	if code != http.StatusOK || player.GetState().Volume != 70 {
		t.Fatalf("SetVolumeIntent(95) debía quedar limitado a 70, obtenido %d", player.GetState().Volume)
	}

	// 8. SmartMixIntent con MixQuery (temático y artista dirigido al Echo) + PlayPlaylistIntent ("Viaje aquí")
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "SmartMixIntent", Slots: map[string]Slot{"MixQuery": {Name: "MixQuery", Value: "los 80"}}},
		},
	})
	if code != http.StatusOK || resp.Response.OutputSpeech == nil || !strings.Contains(resp.Response.OutputSpeech.Text, "Smart Mix") {
		t.Fatalf("SmartMixIntent temático inesperado: code=%d resp=%+v", code, resp)
	}

	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "SmartMixIntent", Slots: map[string]Slot{"MixQuery": {Name: "MixQuery", Value: "Queen en el echo"}}},
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("SmartMixIntent con destino hablado 'en el echo' debía emitir AudioPlayer.Play: code=%d resp=%+v", code, resp)
	}

	// PlayMusicIntent usando slot Artist (AMAZON.MusicGroup) + Target (TARGET_DEVICE)
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{
				Name: "PlayMusicIntent",
				Slots: map[string]Slot{
					"Artist": {Name: "Artist", Value: "Pink Floyd"},
					"Target": {Name: "Target", Value: "echo"},
				},
			},
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("PlayMusicIntent (Artist+Target) en Echo debía emitir AudioPlayer.Play: code=%d resp=%+v", code, resp)
	}

	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "PlayPlaylistIntent", Slots: map[string]Slot{"Playlist": {Name: "Playlist", Value: "Viaje aquí"}}},
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("PlayPlaylistIntent en Echo debía emitir AudioPlayer.Play: code=%d", code)
	}

	// 9. PlayFavoritesIntent aquí + PlayRadioIntent ("RNE Radio 3 aquí") + verificación anti-SSRF en HandleRadio
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "PlayFavoritesIntent", Slots: map[string]Slot{"Target": {Name: "Target", Value: "aquí"}}},
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("PlayFavoritesIntent en Echo debía emitir AudioPlayer.Play: code=%d", code)
	}

	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: baseCtx,
		Request: SkillRequest{
			Type: "IntentRequest", Timestamp: now.Format(time.RFC3339), Locale: "es-ES",
			Intent: &Intent{Name: "PlayRadioIntent", Slots: map[string]Slot{"Station": {Name: "Station", Value: "RNE Radio 3 aquí"}}},
		},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("PlayRadioIntent debía emitir AudioPlayer.Play: code=%d", code)
	}
	rawRad, _ := json.Marshal(resp.Response.Directives[0])
	if !strings.Contains(string(rawRad), "/api/alexa/radio?") {
		t.Fatalf("directiva radio debía apuntar a /api/alexa/radio, obtenido: %s", string(rawRad))
	}

	// Verificar que HandleRadio bloquea stream local 127.0.0.1 (anti-SSRF)
	radios, _ := database.SearchRadios("Radio Local Bloqueada")
	if len(radios) == 0 {
		t.Fatalf("no se encontró emisora de prueba anti-SSRF")
	}
	radioQuery := svc.verifier.SignMediaQuery("radio", int64(radios[0].ID), "echo-salon-01", time.Hour)
	reqSSRF := httptest.NewRequest(http.MethodGet, "/api/alexa/radio?"+radioQuery, nil)
	recSSRF := httptest.NewRecorder()
	svc.HandleRadio(recSSRF, reqSSRF)
	if recSSRF.Code != http.StatusBadGateway {
		t.Fatalf("HandleRadio debía bloquear URL interna 127.0.0.1 con 502, obtuvo %d", recSSRF.Code)
	}

	// 10. PlaybackController.NextCommandIssued y PauseCommandIssued sobre Echo
	code, resp = invokeSignedWebhook(t, svc, leafKey, certURL, RequestEnvelope{
		Version: "1.0",
		Context: &RequestCtx{
			System:      baseCtx.System,
			AudioPlayer: AudioPlayerCtx{PlayerActivity: "PLAYING", OffsetInMilliseconds: 15000},
		},
		Request: SkillRequest{Type: "PlaybackController.PauseCommandIssued", Timestamp: now.Format(time.RFC3339)},
	})
	if code != http.StatusOK || len(resp.Response.Directives) != 1 {
		t.Fatalf("PauseCommandIssued en Echo debía emitir AudioPlayer.Stop: code=%d", code)
	}
}

// TestAudioPlayerFormatDetection verifica detección de formatos directos compatibles con Echo vs transcodificación necesaria.
func TestAudioPlayerFormatDetection(t *testing.T) {
	cases := []struct {
		track      db.Track
		wantMime   string
		wantDirect bool
	}{
		{db.Track{Path: "/music/local/a.mp3", Format: "MP3", Bitrate: 320}, "audio/mpeg", true},
		{db.Track{Path: "/music/local/b.m4a", Format: "AAC", Bitrate: 256}, "audio/mp4", true},
		{db.Track{Path: "/music/local/c.aac", Format: "AAC", Bitrate: 192}, "audio/aac", true},
		{db.Track{Path: "/music/local/d.m4a", Format: "ALAC", Bitrate: 1100}, "", false},
		{db.Track{Path: "/music/local/e.flac", Format: "FLAC", Bitrate: 950}, "", false},
		{db.Track{Path: "/music/local/f.opus", Format: "OPUS", Bitrate: 128}, "", false},
	}
	for _, tc := range cases {
		mime, direct := isDirectAudioPlayerTrack(&tc.track)
		if mime != tc.wantMime || direct != tc.wantDirect {
			t.Fatalf("isDirectAudioPlayerTrack(%s/%s) = (%q, %v), esperado (%q, %v)",
				tc.track.Path, tc.track.Format, mime, direct, tc.wantMime, tc.wantDirect)
		}
	}
}
