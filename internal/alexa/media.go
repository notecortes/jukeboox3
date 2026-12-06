package alexa

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"aurabox/internal/db"
	"aurabox/internal/mpd"
)

const maxConcurrentTranscodes = 2

// resolveMediaBaseURL determina la URL HTTPS base pública segura para servir medios a Echo Dot AudioPlayer.
func (s *Service) resolveMediaBaseURL(r *http.Request) (string, error) {
	if s.publicURL != "" {
		return s.publicURL, nil
	}
	if r == nil {
		return "", fmt.Errorf("ALEXA_PUBLIC_URL no configurada")
	}
	rawHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if rawHost == "" {
		rawHost = strings.TrimSpace(r.Host)
	}
	if idx := strings.IndexByte(rawHost, ','); idx >= 0 {
		rawHost = strings.TrimSpace(rawHost[:idx])
	}
	if !isSafePublicHost(rawHost) {
		return "", fmt.Errorf("no se pudo determinar dominio HTTPS público válido; configura ALEXA_PUBLIC_URL")
	}
	return "https://" + rawHost, nil
}

// isSafePublicHost valida estrictamente un nombre de host DNS válido evitando localhost, credenciales o rutas.
func isSafePublicHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if strings.ContainsAny(host, "/\\?#@ \t\r\n") {
		return false
	}
	hostname := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostname = h
	}
	lower := strings.ToLower(strings.TrimSpace(hostname))
	if lower == "" || lower == "localhost" || strings.HasSuffix(lower, ".local") {
		return false
	}
	if ip := net.ParseIP(lower); ip != nil {
		return false // Amazon AudioPlayer exige dominio con certificado CA público válido
	}
	return strings.Contains(lower, ".")
}

// buildMediaURL construye la URL HTTPS firmada con HMAC para que el Echo Dot reproduzca una pista o radio.
func (s *Service) buildMediaURL(baseURL string, track db.Track, deviceID string) string {
	if track.Source == "radio" {
		query := s.verifier.SignMediaQuery("radio", track.ID, deviceID, defaultMediaTokenTTL)
		return fmt.Sprintf("%s/api/alexa/radio?%s", baseURL, query)
	}
	query := s.verifier.SignMediaQuery("track", track.ID, deviceID, defaultMediaTokenTTL)
	return fmt.Sprintf("%s/api/alexa/media?%s", baseURL, query)
}

// buildAudioPlayDirective genera la directiva AudioPlayer.Play junto con metadatos opcionales para la app Alexa.
func (s *Service) buildAudioPlayDirective(baseURL string, track db.Track, token, prevToken, playBehavior, deviceID string, offsetMs int64) AudioPlayerPlayDirective {
	streamURL := s.buildMediaURL(baseURL, track, deviceID)
	subtitle := track.Artist
	if track.Album != "" && track.Source != "radio" {
		subtitle = track.Artist + " — " + track.Album
	}
	if track.Source == "radio" && offsetMs > 0 {
		offsetMs = 0
	}

	var art *ArtDisplay
	if strings.HasPrefix(track.CoverURL, "https://") {
		art = &ArtDisplay{
			Sources: []ArtSource{{URL: track.CoverURL}},
		}
	}

	return AudioPlayerPlayDirective{
		Type:         "AudioPlayer.Play",
		PlayBehavior: playBehavior,
		AudioItem: AudioItem{
			Stream: AudioStream{
				URL:                   streamURL,
				Token:                 token,
				ExpectedPreviousToken: prevToken,
				OffsetInMilliseconds:  offsetMs,
			},
			Metadata: &AudioMetadata{
				Title:    track.Title,
				Subtitle: subtitle,
				Art:      art,
			},
		},
	}
}

// isDirectAudioPlayerTrack indica si el archivo es nativamente compatible con Alexa AudioPlayer sin transcodificar.
func isDirectAudioPlayerTrack(t *db.Track) (string, bool) {
	if t == nil {
		return "", false
	}
	ext := strings.ToLower(filepath.Ext(t.Path))
	format := strings.ToUpper(strings.TrimSpace(t.Format))
	if format == "ALAC" {
		return "", false
	}
	switch ext {
	case ".mp3":
		if t.Bitrate <= 384 {
			return "audio/mpeg", true
		}
	case ".aac":
		return "audio/aac", true
	case ".m4a":
		return "audio/mp4", true
	}
	return "", false
}

// HandleMedia sirve archivos de biblioteca firmados por HMAC de forma directa (MP3/M4A/AAC) o transcodificados a MP3 320k.
func (s *Service) HandleMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}

	trackID, err := s.verifier.VerifyMediaQuery("track", r.URL.Query())
	if err != nil {
		http.Error(w, "acceso denegado", http.StatusForbidden)
		return
	}

	track, err := s.database.GetTrackByID(trackID)
	if err != nil || track == nil {
		http.Error(w, "pista no encontrada", http.StatusNotFound)
		return
	}

	if s.isSafePath != nil && !s.isSafePath(track.Path) {
		http.Error(w, "ruta no permitida", http.StatusForbidden)
		return
	}

	info, statErr := os.Lstat(track.Path)
	if statErr != nil || !info.Mode().IsRegular() {
		http.Error(w, "archivo de audio no disponible", http.StatusNotFound)
		return
	}

	// 1. Formatos nativos soportados directamente por Echo Dot (con soporte Range para pausa/reanudar)
	if mimeType, direct := isDirectAudioPlayerTrack(track); direct {
		f, err := os.Open(track.Path)
		if err != nil {
			http.Error(w, "no se pudo abrir archivo", http.StatusInternalServerError)
			return
		}
		defer f.Close()

		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, filepath.Base(track.Path), info.ModTime(), f)
		return
	}

	// 2. Transcodificación ligera bajo demanda para FLAC, OGG, OPUS, WAV o ALAC hacia MP3 320 kbps
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	if err := s.streamTranscodedMP3(r.Context(), w, track.Path); err != nil {
		log.Printf("[Alexa Media] Error sirviendo pista %d (%s): %v", track.ID, filepath.Base(track.Path), err)
	}
}

// streamTranscodedMP3 convierte al vuelo un archivo lossless/Vorbis/Opus a flujo MP3 320 kbps respetando límite de concurrencia.
func (s *Service) streamTranscodedMP3(ctx context.Context, w http.ResponseWriter, filePath string) error {
	select {
	case s.transcodeSem <- struct{}{}:
		defer func() { <-s.transcodeSem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	tCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	ext := strings.ToLower(filepath.Ext(filePath))
	var decCmd *exec.Cmd
	var encCmd *exec.Cmd

	switch ext {
	case ".flac":
		decCmd = exec.CommandContext(tCtx, "flac", "-d", "-c", "-s", filePath)
		encCmd = exec.CommandContext(tCtx, "lame", "-b", "320", "--silent", "-", "-")
	case ".ogg":
		decCmd = exec.CommandContext(tCtx, "oggdec", "-Q", "-o", "-", filePath)
		encCmd = exec.CommandContext(tCtx, "lame", "-b", "320", "--silent", "-", "-")
	case ".opus":
		decCmd = exec.CommandContext(tCtx, "opusdec", "--quiet", "--force-wav", filePath, "-")
		encCmd = exec.CommandContext(tCtx, "lame", "-b", "320", "--silent", "-", "-")
	case ".wav":
		encCmd = exec.CommandContext(tCtx, "lame", "-b", "320", "--silent", filePath, "-")
	default:
		// Respaldo genérico vía SoX para otros contenedores PCM/audio soportados
		decCmd = exec.CommandContext(tCtx, "sox", "-q", filePath, "-t", "wav", "-")
		encCmd = exec.CommandContext(tCtx, "lame", "-b", "320", "--silent", "-", "-")
	}

	if decCmd != nil {
		decOut, err := decCmd.StdoutPipe()
		if err != nil {
			return err
		}
		encCmd.Stdin = decOut

		encOut, err := encCmd.StdoutPipe()
		if err != nil {
			return err
		}

		if err := decCmd.Start(); err != nil {
			return fmt.Errorf("error iniciando decodificador (%s): %w", ext, err)
		}
		if err := encCmd.Start(); err != nil {
			cancel()
			_ = decCmd.Wait()
			return fmt.Errorf("error iniciando codificador lame: %w", err)
		}

		w.WriteHeader(http.StatusOK)
		_, copyErr := copyWithFlush(w, encOut)
		if copyErr != nil {
			cancel()
		}
		encErr := encCmd.Wait()
		decErr := decCmd.Wait()

		if copyErr != nil {
			return copyErr
		}
		if encErr != nil {
			return encErr
		}
		return decErr
	}

	// Caso directo WAV -> lame sin proceso decodificador previo
	encOut, err := encCmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := encCmd.Start(); err != nil {
		return fmt.Errorf("error iniciando lame para WAV: %w", err)
	}
	w.WriteHeader(http.StatusOK)
	_, copyErr := copyWithFlush(w, encOut)
	if copyErr != nil {
		cancel()
	}
	encErr := encCmd.Wait()
	if copyErr != nil {
		return copyErr
	}
	return encErr
}

// HandleRadio retransmite por HTTPS puerto 443 una emisora de radio firmada por HMAC hacia el Echo Dot.
func (s *Service) HandleRadio(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}

	radioID, err := s.verifier.VerifyMediaQuery("radio", r.URL.Query())
	if err != nil {
		http.Error(w, "acceso denegado", http.StatusForbidden)
		return
	}

	station, err := s.database.GetRadioByID(int(radioID))
	if err != nil || station == nil {
		http.Error(w, "emisora no encontrada", http.StatusNotFound)
		return
	}

	resolvedURLs, err := mpd.ResolveStreamURLs(station.StreamURL)
	if err != nil || len(resolvedURLs) == 0 {
		http.Error(w, "flujo de radio no disponible", http.StatusBadGateway)
		return
	}

	if r.Method == http.MethodHead {
		ct := "audio/mpeg"
		if strings.EqualFold(station.Format, "AAC") {
			ct = "audio/aac"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, resolvedURLs[0], nil)
	if err != nil {
		http.Error(w, "error preparando stream de radio", http.StatusInternalServerError)
		return
	}
	req.Header.Set("User-Agent", "AuraBoxJukebox/1.0")

	resp, err := s.streamProxyClient.Do(req)
	if err != nil {
		http.Error(w, "no se pudo conectar con la emisora", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusBadRequest {
		http.Error(w, "emisora devolvió error HTTP", http.StatusBadGateway)
		return
	}

	ct := sanitizeAudioStreamContentType(resp.Header.Get("Content-Type"))
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.WriteHeader(http.StatusOK)

	_, _ = copyWithFlush(w, resp.Body)
}

// sanitizeAudioStreamContentType restringe Content-Type reflejado a tipos MIME de audio seguros (anti-XSS).
func sanitizeAudioStreamContentType(raw string) string {
	base := strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
	if strings.HasPrefix(base, "audio/") || base == "application/ogg" || base == "application/octet-stream" {
		return base
	}
	return "audio/mpeg"
}

// copyWithFlush transmite fragmentos binarios de audio con plazo de escritura acotado y Flush hacia el Echo Dot.
func copyWithFlush(w http.ResponseWriter, src io.Reader) (int64, error) {
	rc := http.NewResponseController(w)
	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}
	buf := make([]byte, 8192)
	var total int64
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			written, writeErr := w.Write(buf[:n])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				return total, nil
			}
			return total, readErr
		}
	}
}
