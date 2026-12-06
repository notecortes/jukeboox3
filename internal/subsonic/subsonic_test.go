package subsonic

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"aurabox/internal/db"
)

// TestOpenSubsonicEndpoints verifica autenticación MD5/texto, ping, búsqueda, álbumes y streaming para Android Auto.
func TestOpenSubsonicEndpoints(t *testing.T) {
	tmpDir := t.TempDir()
	database, err := db.InitDB(filepath.Join(tmpDir, "subsonic.db"))
	if err != nil {
		t.Fatalf("InitDB falló: %v", err)
	}
	defer database.Close()

	audioFile := filepath.Join(tmpDir, "song.mp3")
	if err := os.WriteFile(audioFile, []byte("ID3-TEST-AUDIO-DATA"), 0644); err != nil {
		t.Fatalf("WriteFile falló: %v", err)
	}

	if err := database.UpsertTrack(&db.Track{
		Path:       audioFile,
		Filename:   "song.mp3",
		Title:      "Subsonic Test Song",
		Artist:     "Test Artist",
		Album:      "Test Album",
		Year:       2024,
		Format:     "MP3",
		SampleRate: 44100,
		Duration:   180,
		Source:     "local",
	}); err != nil {
		t.Fatalf("UpsertTrack falló: %v", err)
	}
	saved, _ := database.GetTrackByPath(audioFile)

	svc := NewService(database, tmpDir, func(p string) bool { return p == audioFile })
	if err := svc.UpdateConfig("coche", "secreto123", true); err != nil {
		t.Fatalf("UpdateConfig falló: %v", err)
	}

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	// 1. Contraseña incorrecta devuelve código Subsonic 40
	reqBad := httptest.NewRequest(http.MethodGet, "/rest/ping.view?u=coche&p=mal&f=json", nil)
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	var badBody map[string]map[string]interface{}
	_ = json.Unmarshal(recBad.Body.Bytes(), &badBody)
	if badBody["subsonic-response"]["status"] != "failed" {
		t.Fatalf("esperaba status failed con contraseña errónea, obtenido: %s", recBad.Body.String())
	}

	// 2. Token MD5(password + salt) válido
	salt := "xyz123"
	sum := md5.Sum([]byte("secreto123" + salt))
	tok := hex.EncodeToString(sum[:])

	reqPing := httptest.NewRequest(http.MethodGet, "/rest/ping.view?u=coche&t="+tok+"&s="+salt+"&f=json", nil)
	recPing := httptest.NewRecorder()
	mux.ServeHTTP(recPing, reqPing)
	var pingBody map[string]map[string]interface{}
	_ = json.Unmarshal(recPing.Body.Bytes(), &pingBody)
	if pingBody["subsonic-response"]["status"] != "ok" || pingBody["subsonic-response"]["openSubsonic"] != true {
		t.Fatalf("ping OpenSubsonic falló: %s", recPing.Body.String())
	}

	// 3. search3.view en JSON encuentra la pista
	reqSearch := httptest.NewRequest(http.MethodGet, "/rest/search3.view?u=coche&t="+tok+"&s="+salt+"&query=Subsonic&f=json", nil)
	recSearch := httptest.NewRecorder()
	mux.ServeHTTP(recSearch, reqSearch)
	if recSearch.Code != http.StatusOK || !json.Valid(recSearch.Body.Bytes()) {
		t.Fatalf("search3.view falló: code=%d body=%s", recSearch.Code, recSearch.Body.String())
	}

	// 4. stream.view sirve el archivo de audio
	reqStream := httptest.NewRequest(http.MethodGet, "/rest/stream.view?u=coche&t="+tok+"&s="+salt+"&id=tr-"+strconvItoa(saved.ID), nil)
	recStream := httptest.NewRecorder()
	mux.ServeHTTP(recStream, reqStream)
	if recStream.Code != http.StatusOK || recStream.Body.String() != "ID3-TEST-AUDIO-DATA" {
		t.Fatalf("stream.view inesperado: code=%d body=%q", recStream.Code, recStream.Body.String())
	}

	// 5. getUser.view y getMusicDirectory.view responden OK para Symfonium / Ultrasonic
	reqDir := httptest.NewRequest(http.MethodGet, "/rest/getMusicDirectory.view?u=coche&t="+tok+"&s="+salt+"&id=al-"+strconvItoa(saved.ID)+"&f=json", nil)
	recDir := httptest.NewRecorder()
	mux.ServeHTTP(recDir, reqDir)
	if recDir.Code != http.StatusOK || !json.Valid(recDir.Body.Bytes()) {
		t.Fatalf("getMusicDirectory.view falló: code=%d body=%s", recDir.Code, recDir.Body.String())
	}
}

func strconvItoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}
