package alexa

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aurabox/internal/db"
	"aurabox/internal/mpd"
	"aurabox/internal/smartmix"
)

const maxAlexaWebhookBytes = 256 * 1024

// Config agrupa la configuración de integración segura con Amazon Alexa Skills Kit.
type Config struct {
	SkillIDs        []string
	PublicURL       string
	AlexaPort       string
	VerifySignature bool
	DataDir         string
	HMACSecret      string
}

// Service coordina el webhook ASK, la resolución musical en biblioteca/SmartMix/radios y el streaming AudioPlayer.
type Service struct {
	cfg               Config
	publicURL         string
	database          *db.DB
	player            *mpd.Client
	smartmix          *smartmix.SmartMixService
	verifier          *Verifier
	sessions          *SessionStore
	streamProxyClient *http.Client
	isSafePath        func(string) bool
	transcodeSem      chan struct{}
}

// NewService inicializa el servicio completo de Alexa con verificador criptográfico y sesiones independientes por Echo.
func NewService(cfg Config, database *db.DB, player *mpd.Client, sm *smartmix.SmartMixService, isSafePath func(string) bool) (*Service, error) {
	secret, err := LoadOrCreateHMACSecret(cfg.DataDir, cfg.HMACSecret)
	if err != nil {
		return nil, fmt.Errorf("error inicializando clave HMAC de Alexa: %w", err)
	}

	cleanPublic := normalizePublicURL(cfg.PublicURL)
	verifier := NewVerifier(cfg.SkillIDs, cfg.VerifySignature, secret)

	return &Service{
		cfg:               cfg,
		publicURL:         cleanPublic,
		database:          database,
		player:            player,
		smartmix:          sm,
		verifier:          verifier,
		sessions:          NewSessionStore(),
		streamProxyClient: mpd.NewSafeExternalStreamClient(8 * time.Second),
		isSafePath:        isSafePath,
		transcodeSem:      make(chan struct{}, maxConcurrentTranscodes),
	}, nil
}

// normalizePublicURL limpia y valida ALEXA_PUBLIC_URL exigiendo protocolo https:// sin rutas ni credenciales.
func normalizePublicURL(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	parsed, err := url.Parse(clean)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Hostname() == "" || parsed.User != nil {
		log.Printf("[Alexa] Advertencia: ALEXA_PUBLIC_URL (%q) ignorada por no ser HTTPS válida", raw)
		return ""
	}
	base := "https://" + parsed.Host
	return strings.TrimRight(base, "/")
}

// Enabled indica si el endpoint webhook de Alexa tiene al menos un Skill ID autorizado o verificación de prueba desactivada.
func (s *Service) Enabled() bool {
	return len(s.verifier.allowedSkillIDs) > 0 || !s.verifier.verifySignature
}

// Status devuelve el estado público de la integración para mostrarlo en el panel web de Ajustes.
func (s *Service) Status() StatusSnapshot {
	return StatusSnapshot{
		Enabled:           s.Enabled(),
		SkillIDConfigured: len(s.verifier.allowedSkillIDs) > 0,
		PublicURL:         s.publicURL,
		AlexaPort:         s.cfg.AlexaPort,
		VerifySignature:   s.verifier.verifySignature,
		ActiveEchoDevices: s.sessions.ActiveCount(),
	}
}

// HandleStatus expone por REST el resumen no sensible de la integración Alexa.
func (s *Service) HandleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(s.Status())
}

// HandleWebhook recibe, autentica criptográficamente y ejecuta peticiones del servicio Amazon Alexa Skills Kit.
func (s *Service) HandleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}
	if !s.Enabled() {
		http.Error(w, "integración Alexa inactiva: configura ALEXA_SKILL_ID en .env", http.StatusServiceUnavailable)
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxAlexaWebhookBytes+1))
	if err != nil {
		http.Error(w, "error leyendo petición Alexa", http.StatusBadRequest)
		return
	}
	if len(rawBody) == 0 || len(rawBody) > maxAlexaWebhookBytes {
		http.Error(w, "cuerpo Alexa vacío o demasiado grande", http.StatusBadRequest)
		return
	}

	var env RequestEnvelope
	if err := json.Unmarshal(rawBody, &env); err != nil {
		http.Error(w, "JSON de Alexa inválido", http.StatusBadRequest)
		return
	}

	if err := s.verifier.VerifyRequest(r, rawBody, &env); err != nil {
		log.Printf("[Alexa] Petición rechazada: %v", err)
		http.Error(w, "firma o autorización de Alexa inválida", http.StatusUnauthorized)
		return
	}

	resp := s.processEnvelope(r, &env)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// processEnvelope enruta el tipo de evento Alexa (voz, botones PlaybackController o ciclo AudioPlayer).
func (s *Service) processEnvelope(r *http.Request, env *RequestEnvelope) ResponseEnvelope {
	deviceID := env.extractDeviceID()

	switch env.Request.Type {
	case "LaunchRequest":
		return newSpeechResponse(
			"AuraBox conectado. Dime qué artista, disco, emisora o Smart Mix quieres escuchar, y añade aquí si quieres oírlo en este altavoz.",
			"AuraBox",
			false,
		)

	case "SessionEndedRequest":
		return emptySuccessResponse()

	case "PlaybackController.PlayCommandIssued":
		return s.handleResumePlayback(r, deviceID, env, true)

	case "PlaybackController.PauseCommandIssued":
		return s.handlePausePlayback(deviceID, env, true)

	case "PlaybackController.NextCommandIssued":
		return s.handleNextPlayback(r, deviceID, env, true)

	case "PlaybackController.PreviousCommandIssued":
		return s.handlePreviousPlayback(r, deviceID, env, true)

	case "AudioPlayer.PlaybackStarted":
		s.sessions.MarkStarted(deviceID, env.Request.Token, env.Request.OffsetInMilliseconds)
		return emptySuccessResponse()

	case "AudioPlayer.PlaybackStopped":
		s.sessions.MarkPaused(deviceID, env.Request.Token, env.Request.OffsetInMilliseconds)
		return emptySuccessResponse()

	case "AudioPlayer.PlaybackFinished":
		s.sessions.MarkPaused(deviceID, env.Request.Token, 0)
		return emptySuccessResponse()

	case "AudioPlayer.PlaybackNearlyFinished":
		return s.handleAudioNearlyFinished(r, deviceID, env.Request.Token)

	case "AudioPlayer.PlaybackFailed":
		if env.Request.Error != nil {
			log.Printf("[Alexa AudioPlayer] Error en Echo (%s): %s - %s", deviceID, env.Request.Error.Type, env.Request.Error.Message)
		}
		return emptySuccessResponse()

	case "System.ExceptionEncountered":
		if env.Request.Error != nil {
			log.Printf("[Alexa System] Excepción reportada: %s - %s", env.Request.Error.Type, env.Request.Error.Message)
		}
		return emptySuccessResponse()

	case "IntentRequest":
		return s.handleIntent(r, deviceID, env)

	default:
		return emptySuccessResponse()
	}
}

// handleIntent procesa los comandos de voz reconocidos por Alexa en español.
func (s *Service) handleIntent(r *http.Request, deviceID string, env *RequestEnvelope) ResponseEnvelope {
	if env.Request.Intent == nil {
		return newSpeechResponse("No entendí tu petición musical. ¿Qué quieres escuchar?", "AuraBox", false)
	}
	intent := env.Request.Intent

	switch intent.Name {
	case "PlayMusicIntent":
		rawQuery := slotRawValue(intent, "Query")
		if rawQuery == "" {
			rawQuery = slotRawValue(intent, "Artist")
		}
		target, cleanQuery := s.resolveTargetAndCleanQuery(slotValue(intent, "Target"), rawQuery, deviceID)
		if cleanQuery == "" {
			return newSpeechResponse("Dime qué artista, álbum, canción o emisora quieres escuchar.", "AuraBox", false)
		}
		tracks, summary, ok := s.resolveMusicSelection(cleanQuery)
		if !ok || len(tracks) == 0 {
			return newSpeechResponse(fmt.Sprintf("No he encontrado %s en tu biblioteca ni en las emisoras de AuraBox.", cleanQuery), "Sin resultados", true)
		}
		return s.executePlayback(r, deviceID, target, tracks, summary, 0)

	case "SmartMixIntent":
		rawArtist := slotRawValue(intent, "MixQuery")
		if rawArtist == "" {
			rawArtist = slotRawValue(intent, "Artist")
		}
		if rawArtist == "" {
			rawArtist = slotRawValue(intent, "Query")
		}
		target, cleanQuery := s.resolveTargetAndCleanQuery(slotValue(intent, "Target"), rawArtist, deviceID)
		if cleanQuery == "" {
			return newSpeechResponse("Dime un artista, género o década para crear el Smart Mix.", "Smart Mix", false)
		}
		tracks, summary, ok := s.resolveSmartMixSelection(cleanQuery)
		if !ok || len(tracks) == 0 {
			return newSpeechResponse(fmt.Sprintf("No encontré canciones suficientes para crear un Smart Mix de %s.", cleanQuery), "Smart Mix", true)
		}
		return s.executePlayback(r, deviceID, target, tracks, summary, 0)

	case "PlayRadioIntent":
		rawStation := slotRawValue(intent, "Station")
		target, cleanStation := s.resolveTargetAndCleanQuery(slotValue(intent, "Target"), rawStation, deviceID)
		if cleanStation == "" {
			return newSpeechResponse("Dime el nombre de la emisora de radio que quieres sintonizar.", "Radios", false)
		}
		station, err := s.resolveRadioStation(cleanStation)
		if err != nil || station == nil {
			return newSpeechResponse(fmt.Sprintf("No encontré la emisora %s en AuraBox.", cleanStation), "Radios", true)
		}
		track := radioStationToTrack(*station)
		return s.executePlayback(r, deviceID, target, []db.Track{track}, "la emisora "+station.Name, 0)

	case "PlayPlaylistIntent":
		rawPL := slotRawValue(intent, "Playlist")
		target, cleanPL := s.resolveTargetAndCleanQuery(slotValue(intent, "Target"), rawPL, deviceID)
		if cleanPL == "" {
			return newSpeechResponse("Dime el nombre de la playlist que quieres poner.", "Playlists", false)
		}
		detail, err := s.resolvePlaylist(cleanPL)
		if err != nil || detail == nil || len(detail.Tracks) == 0 {
			return newSpeechResponse(fmt.Sprintf("No encontré canciones en la playlist %s.", cleanPL), "Playlists", true)
		}
		return s.executePlayback(r, deviceID, target, detail.Tracks, "la playlist "+detail.Name, 0)

	case "PlayFavoritesIntent":
		target, _ := s.resolveTargetAndCleanQuery(slotValue(intent, "Target"), "", deviceID)
		favs, err := s.database.GetFavorites()
		if err != nil || len(favs) == 0 {
			return newSpeechResponse("Todavía no tienes canciones marcadas como favoritas en AuraBox.", "Favoritas", true)
		}
		shuffled := mpd.AntiRepetitionSort(favs, nil)
		return s.executePlayback(r, deviceID, target, shuffled, "tus canciones favoritas", 0)

	case "SwitchOutputIntent":
		explicit := strings.ToLower(strings.TrimSpace(slotValue(intent, "Target")))
		if explicit != TargetAlexa && explicit != TargetPi {
			raw := slotRawValue(intent, "Target")
			detected, _ := detectTargetFromText(raw)
			explicit = detected
		}
		if explicit != TargetAlexa && explicit != TargetPi {
			return newSpeechResponse("Indícame si quieres pasar la música a Alexa o a la Raspberry.", "Cambiar altavoz", false)
		}
		return s.switchPlaybackTarget(r, deviceID, explicit)

	case "SetVolumeIntent":
		return s.handleVolumeIntent(intent, false)

	case "VolumeUpIntent":
		return s.adjustVolumeStep(10)

	case "VolumeDownIntent":
		return s.adjustVolumeStep(-10)

	case "WhatsPlayingIntent":
		return s.handleWhatsPlaying(deviceID, env)

	case "AMAZON.NextIntent":
		return s.handleNextPlayback(r, deviceID, env, false)

	case "AMAZON.PreviousIntent":
		return s.handlePreviousPlayback(r, deviceID, env, false)

	case "AMAZON.PauseIntent", "AMAZON.StopIntent", "AMAZON.CancelIntent":
		return s.handlePausePlayback(deviceID, env, false)

	case "AMAZON.ResumeIntent":
		return s.handleResumePlayback(r, deviceID, env, false)

	case "AMAZON.ShuffleOnIntent":
		return s.handleShuffleIntent(deviceID, env)

	case "AMAZON.HelpIntent":
		return newSpeechResponse(
			"Puedes decirme: pon música de Queen, crea un smart mix de The Cure, pon Radio 3, pon mis favoritas, o añade en este altavoz para escucharlo en tu Echo.",
			"Ayuda de AuraBox",
			false,
		)

	case "AMAZON.FallbackIntent":
		return newSpeechResponse(
			"No te he entendido bien. Prueba diciendo: pon Pink Floyd, crea un smart mix de rock o pasa a la siguiente.",
			"AuraBox",
			false,
		)

	default:
		return newSpeechResponse("Ese comando todavía no está disponible en AuraBox.", "AuraBox", true)
	}
}

// resolveTargetAndCleanQuery deduce si el audio va a Raspberry Pi o al Echo Dot y limpia coletillas de destino.
func (s *Service) resolveTargetAndCleanQuery(explicitTarget, rawQuery, deviceID string) (string, string) {
	detected, stripped := detectTargetFromText(rawQuery)
	target := strings.ToLower(strings.TrimSpace(explicitTarget))
	if target != TargetAlexa && target != TargetPi {
		if detected != "" {
			target = detected
		} else {
			target = s.sessions.GetTarget(deviceID)
		}
	}
	return target, stripped
}

// detectTargetFromText extrae frases como "en alexa", "aquí", "en este altavoz" o "en la raspberry" del texto hablado.
func detectTargetFromText(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	lower := strings.ToLower(trimmed)

	alexaPhrases := []string{
		" en este echo dot",
		" en este altavoz",
		" en este echo",
		" en el echo dot",
		" en el echo",
		" en echo dot",
		" en echo",
		" por el echo",
		" por echo",
		" por alexa",
		" en alexa",
		" en el altavoz",
		" aquí en alexa",
		" aquí",
		" aqui",
	}
	for _, suffix := range alexaPhrases {
		if strings.HasSuffix(lower, suffix) {
			return TargetAlexa, strings.TrimSpace(trimmed[:len(trimmed)-len(suffix)])
		}
	}
	if lower == "alexa" || lower == "echo" || lower == "echo dot" || lower == "aquí" || lower == "aqui" || lower == "este altavoz" {
		return TargetAlexa, ""
	}

	piPhrases := []string{
		" en la raspberry pi",
		" en la raspberry",
		" en raspberry",
		" en la pi",
		" en pi",
		" en el equipo",
		" en el ampli",
		" en el amplificador",
		" en la cadena",
		" en el salón",
		" en el salon",
	}
	for _, suffix := range piPhrases {
		if strings.HasSuffix(lower, suffix) {
			return TargetPi, strings.TrimSpace(trimmed[:len(trimmed)-len(suffix)])
		}
	}
	if lower == "raspberry" || lower == "raspberry pi" || lower == "pi" || lower == "equipo" || lower == "salón" {
		return TargetPi, ""
	}
	return "", trimmed
}

// executePlayback envía la lista elegida a MPD (Raspberry Pi) o devuelve una directiva AudioPlayer.Play al Echo Dot.
func (s *Service) executePlayback(r *http.Request, deviceID, target string, tracks []db.Track, summary string, offsetMs int64) ResponseEnvelope {
	if target == TargetAlexa {
		baseURL, err := s.resolveMediaBaseURL(r)
		if err != nil {
			return newSpeechResponse(
				"Para escuchar música en el altavoz Echo necesito un dominio HTTPS público configurado en ALEXA_PUBLIC_URL.",
				"Configuración pendiente",
				true,
			)
		}
		firstTrack, token, ok := s.sessions.SetQueue(deviceID, tracks, 0, offsetMs)
		if !ok {
			return newSpeechResponse("No hay pistas reproducibles para iniciar.", "AuraBox", true)
		}
		speech := fmt.Sprintf("Reproduciendo %s aquí.", summary)
		resp := newSpeechResponse(speech, "AuraBox en Alexa", true)
		resp.Response.Directives = []interface{}{
			s.buildAudioPlayDirective(baseURL, firstTrack, token, "", "REPLACE_ALL", deviceID, offsetMs),
		}
		return resp
	}

	s.sessions.SetTarget(deviceID, TargetPi)
	s.player.ReplaceQueue(tracks, true)
	if offsetMs > 0 {
		s.player.Seek(float64(offsetMs) / 1000.0)
	}
	speech := fmt.Sprintf("Reproduciendo %s en AuraBox.", summary)
	return newSpeechResponse(speech, "AuraBox Hi-Fi", true)
}

// switchPlaybackTarget traslada la cola activa entre la Raspberry Pi y el altavoz Echo Dot conservando pista y progreso.
func (s *Service) switchPlaybackTarget(r *http.Request, deviceID, target string) ResponseEnvelope {
	if target == TargetAlexa {
		st := s.player.GetState()
		queue := s.player.GetQueue()
		if len(queue) == 0 {
			s.sessions.SetTarget(deviceID, TargetAlexa)
			return newSpeechResponse("He cambiado la salida por defecto a este altavoz. Dime qué música quieres poner.", "Salida: Echo", false)
		}
		baseURL, err := s.resolveMediaBaseURL(r)
		if err != nil {
			return newSpeechResponse(
				"No tengo configurado ALEXA_PUBLIC_URL en HTTPS para enviar el audio a este Echo Dot.",
				"Configuración pendiente",
				true,
			)
		}
		idx := st.CurrentIndex
		if idx < 0 || idx >= len(queue) {
			idx = 0
		}
		var offsetMs int64
		if _, direct := isDirectAudioPlayerTrack(&queue[idx]); direct && st.ElapsedTime > 1 {
			offsetMs = int64(st.ElapsedTime * 1000)
		}
		if st.Status == "play" {
			s.player.Pause()
		}
		// Recortar ventana desde la pista activa para no perder el índice cuando la cola de Pi supera 200 temas
		window := queue[idx:]
		firstTrack, token, _ := s.sessions.SetQueue(deviceID, window, 0, offsetMs)
		resp := newSpeechResponse(fmt.Sprintf("Pasando %s a este altavoz.", firstTrack.Title), "AuraBox en Alexa", true)
		resp.Response.Directives = []interface{}{
			s.buildAudioPlayDirective(baseURL, firstTrack, token, "", "REPLACE_ALL", deviceID, offsetMs),
		}
		return resp
	}

	s.sessions.SetTarget(deviceID, TargetPi)
	sess, hasEchoQueue := s.sessions.Current(deviceID)
	if hasEchoQueue && len(sess.Queue) > 0 {
		ordered := make([]db.Track, 0, len(sess.Queue))
		ordered = append(ordered, sess.Queue[sess.CurrentIndex:]...)
		ordered = append(ordered, sess.Queue[:sess.CurrentIndex]...)
		s.player.ReplaceQueue(ordered, true)
		if sess.LastOffsetMs > 1000 {
			s.player.Seek(float64(sess.LastOffsetMs) / 1000.0)
		}
		resp := newSpeechResponse(fmt.Sprintf("Pasando %s al equipo de la Raspberry Pi.", sess.Queue[sess.CurrentIndex].Title), "AuraBox Hi-Fi", true)
		resp.Response.Directives = []interface{}{
			SimpleDirective{Type: "AudioPlayer.Stop"},
		}
		return resp
	}

	s.player.Play()
	resp := newSpeechResponse("Salida cambiada a la Raspberry Pi.", "AuraBox Hi-Fi", true)
	resp.Response.Directives = []interface{}{
		SimpleDirective{Type: "AudioPlayer.Stop"},
	}
	return resp
}

// handlePausePlayback pausa la reproducción en Echo Dot si AudioPlayer está activo o en la Raspberry Pi en caso contrario.
func (s *Service) handlePausePlayback(deviceID string, env *RequestEnvelope, silent bool) ResponseEnvelope {
	if isEchoAudioActive(env, s.sessions, deviceID) {
		var off int64
		if env.Context != nil {
			off = env.Context.AudioPlayer.OffsetInMilliseconds
			s.sessions.MarkPaused(deviceID, env.Context.AudioPlayer.Token, off)
		}
		resp := emptySuccessResponse()
		if !silent {
			resp = newSpeechResponse("", "", true)
		}
		resp.Response.Directives = []interface{}{
			SimpleDirective{Type: "AudioPlayer.Stop"},
		}
		return resp
	}

	s.player.Pause()
	if silent {
		return emptySuccessResponse()
	}
	return newSpeechResponse("Pausado.", "AuraBox", true)
}

// handleResumePlayback reanuda la pista pausada en Echo Dot o en MPD de la Raspberry Pi.
func (s *Service) handleResumePlayback(r *http.Request, deviceID string, env *RequestEnvelope, silent bool) ResponseEnvelope {
	sess, hasEcho := s.sessions.Current(deviceID)
	if hasEcho && (isEchoAudioActive(env, s.sessions, deviceID) || s.sessions.GetTarget(deviceID) == TargetAlexa) {
		baseURL, err := s.resolveMediaBaseURL(r)
		if err != nil {
			if silent {
				return emptySuccessResponse()
			}
			return newSpeechResponse("No hay dominio HTTPS configurado para reanudar en Echo.", "AuraBox", true)
		}
		track := sess.Queue[sess.CurrentIndex]
		var offsetMs int64
		if _, direct := isDirectAudioPlayerTrack(&track); direct && sess.LastOffsetMs > 0 {
			offsetMs = sess.LastOffsetMs
		}
		token := sess.CurrentToken
		if token == "" {
			_, token, _ = s.sessions.SetQueue(deviceID, sess.Queue, sess.CurrentIndex, offsetMs)
		}
		s.sessions.MarkStarted(deviceID, token, offsetMs)
		resp := emptySuccessResponse()
		if !silent {
			resp = newSpeechResponse("", "", true)
		}
		resp.Response.Directives = []interface{}{
			s.buildAudioPlayDirective(baseURL, track, token, "", "REPLACE_ALL", deviceID, offsetMs),
		}
		return resp
	}

	s.player.Play()
	if silent {
		return emptySuccessResponse()
	}
	return newSpeechResponse("Reanudando en AuraBox.", "AuraBox", true)
}

// handleNextPlayback avanza a la siguiente canción en Echo Dot o en la cola de la Raspberry Pi.
func (s *Service) handleNextPlayback(r *http.Request, deviceID string, env *RequestEnvelope, silent bool) ResponseEnvelope {
	if isEchoAudioActive(env, s.sessions, deviceID) || s.sessions.GetTarget(deviceID) == TargetAlexa {
		if track, token, ok := s.sessions.Advance(deviceID); ok {
			baseURL, err := s.resolveMediaBaseURL(r)
			if err != nil {
				return emptySuccessResponse()
			}
			resp := emptySuccessResponse()
			if !silent {
				resp = newSpeechResponse("", "", true)
			}
			resp.Response.Directives = []interface{}{
				s.buildAudioPlayDirective(baseURL, track, token, "", "REPLACE_ALL", deviceID, 0),
			}
			return resp
		}
		if silent {
			return emptySuccessResponse()
		}
		return newSpeechResponse("Has llegado al final de la cola.", "AuraBox", true)
	}

	s.player.Next()
	if silent {
		return emptySuccessResponse()
	}
	return newSpeechResponse("Siguiente canción.", "AuraBox", true)
}

// handlePreviousPlayback retrocede a la canción anterior en Echo Dot o en la Raspberry Pi.
func (s *Service) handlePreviousPlayback(r *http.Request, deviceID string, env *RequestEnvelope, silent bool) ResponseEnvelope {
	if isEchoAudioActive(env, s.sessions, deviceID) || s.sessions.GetTarget(deviceID) == TargetAlexa {
		if track, token, ok := s.sessions.Previous(deviceID); ok {
			baseURL, err := s.resolveMediaBaseURL(r)
			if err != nil {
				return emptySuccessResponse()
			}
			resp := emptySuccessResponse()
			if !silent {
				resp = newSpeechResponse("", "", true)
			}
			resp.Response.Directives = []interface{}{
				s.buildAudioPlayDirective(baseURL, track, token, "", "REPLACE_ALL", deviceID, 0),
			}
			return resp
		}
		if silent {
			return emptySuccessResponse()
		}
		return newSpeechResponse("No hay canción anterior.", "AuraBox", true)
	}

	s.player.Prev()
	if silent {
		return emptySuccessResponse()
	}
	return newSpeechResponse("Canción anterior.", "AuraBox", true)
}

// handleAudioNearlyFinished encola sin cortes la siguiente pista cuando la canción actual en el Echo Dot está por terminar.
func (s *Service) handleAudioNearlyFinished(r *http.Request, deviceID, currentToken string) ResponseEnvelope {
	nextTrack, nextToken, prevToken, ok := s.sessions.PeekNextForEnqueue(deviceID, currentToken)
	if !ok {
		return emptySuccessResponse()
	}
	baseURL, err := s.resolveMediaBaseURL(r)
	if err != nil {
		return emptySuccessResponse()
	}
	resp := emptySuccessResponse()
	resp.Response.Directives = []interface{}{
		s.buildAudioPlayDirective(baseURL, nextTrack, nextToken, prevToken, "ENQUEUE", deviceID, 0),
	}
	return resp
}

// handleShuffleIntent baraja las pistas restantes con algoritmo anti-repetición de artista.
func (s *Service) handleShuffleIntent(deviceID string, env *RequestEnvelope) ResponseEnvelope {
	if isEchoAudioActive(env, s.sessions, deviceID) {
		if s.sessions.ShuffleQueue(deviceID, mpd.AntiRepetitionSort) {
			return newSpeechResponse("Cola barajada evitando repetir artista.", "AuraBox", true)
		}
	}
	s.player.AntiRepetitionShuffle()
	return newSpeechResponse("Cola barajada en AuraBox.", "AuraBox", true)
}

// handleVolumeIntent fija o ajusta el volumen de la Raspberry Pi respetando siempre la salvaguarda acústica.
func (s *Service) handleVolumeIntent(intent *Intent, _ bool) ResponseEnvelope {
	rawVal := slotValue(intent, "Volume")
	vol, err := strconv.Atoi(strings.TrimSpace(rawVal))
	if err != nil {
		return newSpeechResponse("Dime un porcentaje de volumen entre 0 y 100.", "Volumen", false)
	}
	if vol < 0 {
		vol = 0
	}
	s.player.SetVolume(vol)
	effective := s.player.GetState().Volume
	return newSpeechResponse(fmt.Sprintf("Volumen de AuraBox al %d por ciento.", effective), "Volumen", true)
}

// adjustVolumeStep sube o baja el volumen de la Raspberry Pi en pasos controlados.
func (s *Service) adjustVolumeStep(delta int) ResponseEnvelope {
	s.player.StepVolume(delta)
	effective := s.player.GetState().Volume
	return newSpeechResponse(fmt.Sprintf("Volumen al %d por ciento.", effective), "Volumen", true)
}

// handleWhatsPlaying anuncia qué pista o emisora está sonando actualmente.
func (s *Service) handleWhatsPlaying(deviceID string, env *RequestEnvelope) ResponseEnvelope {
	if isEchoAudioActive(env, s.sessions, deviceID) {
		if sess, ok := s.sessions.Current(deviceID); ok {
			t := sess.Queue[sess.CurrentIndex]
			if t.Artist != "" {
				return newSpeechResponse(fmt.Sprintf("Está sonando %s, de %s.", t.Title, t.Artist), "Ahora suena", true)
			}
			return newSpeechResponse(fmt.Sprintf("Está sonando %s.", t.Title), "Ahora suena", true)
		}
	}
	st := s.player.GetState()
	if st.CurrentTrack == nil || st.Status == "stop" {
		return newSpeechResponse("No hay ninguna canción sonando en AuraBox ahora mismo.", "AuraBox", true)
	}
	if st.StreamTitle != "" {
		return newSpeechResponse(fmt.Sprintf("En AuraBox suena %s en %s.", st.StreamTitle, st.CurrentTrack.Title), "Ahora suena", true)
	}
	if st.CurrentTrack.Artist != "" {
		return newSpeechResponse(fmt.Sprintf("En AuraBox está sonando %s, de %s.", st.CurrentTrack.Title, st.CurrentTrack.Artist), "Ahora suena", true)
	}
	return newSpeechResponse(fmt.Sprintf("En AuraBox está sonando %s.", st.CurrentTrack.Title), "Ahora suena", true)
}

// isEchoAudioActive indica si el dispositivo Echo está reproduciendo o pausado sobre una cola AudioPlayer propia.
func isEchoAudioActive(env *RequestEnvelope, sessions *SessionStore, deviceID string) bool {
	if env != nil && env.Context != nil {
		act := strings.ToUpper(strings.TrimSpace(env.Context.AudioPlayer.PlayerActivity))
		if act == "PLAYING" || act == "BUFFER_UNDERRUN" || act == "PAUSED" {
			return true
		}
	}
	if sess, ok := sessions.Current(deviceID); ok && sess.Playing {
		return true
	}
	return false
}

// resolveMusicSelection interpreta peticiones libres en español contra artistas, álbumes, pistas, playlists, favoritas y radios.
func (s *Service) resolveMusicSelection(rawQuery string) ([]db.Track, string, bool) {
	q := cleanSpokenMusicQuery(rawQuery)
	if q == "" {
		return nil, "", false
	}
	lower := strings.ToLower(q)

	if strings.Contains(lower, "favorita") {
		favs, err := s.database.GetFavorites()
		if err == nil && len(favs) > 0 {
			return mpd.AntiRepetitionSort(favs, nil), "tus canciones favoritas", true
		}
	}

	if strings.HasPrefix(lower, "playlist ") || strings.HasPrefix(lower, "lista ") {
		plName := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(lower, "playlist "), "lista "))
		if detail, err := s.resolvePlaylist(plName); err == nil && detail != nil && len(detail.Tracks) > 0 {
			return detail.Tracks, "la playlist " + detail.Name, true
		}
	}

	if strings.HasPrefix(lower, "radio ") || strings.HasPrefix(lower, "emisora ") {
		if st, err := s.resolveRadioStation(q); err == nil && st != nil {
			return []db.Track{radioStationToTrack(*st)}, "la emisora " + st.Name, true
		}
	}

	// Intentar primero coincidencia exacta de artista o disco
	tracks, albums, artists, err := s.database.Search(q)
	if err == nil {
		if len(artists) > 0 {
			for _, a := range artists {
				if strings.EqualFold(a.Name, q) {
					if artTracks, tErr := s.database.GetTracksByArtist(a.Name); tErr == nil && len(artTracks) > 0 {
						return shuffleArtistTracks(artTracks), a.Name, true
					}
				}
			}
		}
		if len(albums) > 0 {
			for _, alb := range albums {
				if strings.EqualFold(alb.Title, q) {
					if detailAlb, albTracks, aErr := s.database.GetAlbumByID(alb.ID); aErr == nil && len(albTracks) > 0 {
						return albTracks, fmt.Sprintf("el álbum %s de %s", detailAlb.Title, detailAlb.Artist), true
					}
				}
			}
		}
		if len(tracks) > 0 {
			for _, tr := range tracks {
				if strings.EqualFold(tr.Title, q) {
					return []db.Track{tr}, fmt.Sprintf("%s de %s", tr.Title, tr.Artist), true
				}
			}
		}
		if len(artists) > 0 {
			if artTracks, tErr := s.database.GetTracksByArtist(artists[0].Name); tErr == nil && len(artTracks) > 0 {
				return shuffleArtistTracks(artTracks), artists[0].Name, true
			}
		}
		if len(albums) > 0 {
			if detailAlb, albTracks, aErr := s.database.GetAlbumByID(albums[0].ID); aErr == nil && len(albTracks) > 0 {
				return albTracks, fmt.Sprintf("el álbum %s de %s", detailAlb.Title, detailAlb.Artist), true
			}
		}
		if len(tracks) > 0 {
			return tracks, fmt.Sprintf("%s de %s", tracks[0].Title, tracks[0].Artist), true
		}
	}

	// Si dijo "<título> de <artista>" y FTS no casó la frase entera, intentar con cada parte
	if parts := strings.SplitN(lower, " de ", 2); len(parts) == 2 {
		left := strings.TrimSpace(parts[0])
		right := strings.TrimSpace(parts[1])
		if t2, al2, ar2, sErr := s.database.Search(left); sErr == nil {
			for _, tr := range t2 {
				if right == "" || strings.Contains(strings.ToLower(tr.Artist), right) {
					return []db.Track{tr}, fmt.Sprintf("%s de %s", tr.Title, tr.Artist), true
				}
			}
			for _, alb := range al2 {
				if right == "" || strings.Contains(strings.ToLower(alb.Artist), right) {
					if dAlb, albTracks, aErr := s.database.GetAlbumByID(alb.ID); aErr == nil && len(albTracks) > 0 {
						return albTracks, fmt.Sprintf("el álbum %s de %s", dAlb.Title, dAlb.Artist), true
					}
				}
			}
			for _, ar := range ar2 {
				if artTracks, tErr := s.database.GetTracksByArtist(ar.Name); tErr == nil && len(artTracks) > 0 {
					return shuffleArtistTracks(artTracks), ar.Name, true
				}
			}
		}
	}

	// Probar playlists y emisoras por nombre directo
	if detail, pErr := s.resolvePlaylist(q); pErr == nil && detail != nil && len(detail.Tracks) > 0 {
		return detail.Tracks, "la playlist " + detail.Name, true
	}
	if st, rErr := s.resolveRadioStation(q); rErr == nil && st != nil {
		return []db.Track{radioStationToTrack(*st)}, "la emisora " + st.Name, true
	}

	// Último recurso: comprobar si pidió un género o década (ej. "rock", "los 80")
	if tType, tVal := s.extractSpanishDecadeOrGenre(q); tType != "" && s.smartmix != nil {
		if mix, label, mErr := s.smartmix.GenerateThemeMix(tType, tVal, 25); mErr == nil && len(mix) > 0 {
			return mix, "un mix de " + label, true
		}
	}
	return nil, "", false
}

// resolveSmartMixSelection genera un Smart Mix por artista o temático por género/década.
func (s *Service) resolveSmartMixSelection(rawQuery string) ([]db.Track, string, bool) {
	q := cleanSpokenMusicQuery(rawQuery)
	if q == "" || s.smartmix == nil {
		return nil, "", false
	}

	if tType, tVal := s.extractSpanishDecadeOrGenre(q); tType != "" {
		if mix, label, err := s.smartmix.GenerateThemeMix(tType, tVal, 25); err == nil && len(mix) > 0 {
			return mix, "un Smart Mix de " + label, true
		}
	}

	seed := q
	if _, _, artists, err := s.database.Search(q); err == nil && len(artists) > 0 {
		seed = artists[0].Name
	}

	mix, artistsUsed, err := s.smartmix.GenerateMix(seed, 6)
	if err != nil || len(mix) == 0 {
		return nil, "", false
	}
	modeNote := ""
	if len(artistsUsed) > 1 {
		modeNote = " con artistas similares"
	}
	return mix, "un Smart Mix de " + seed + modeNote, true
}

// resolveRadioStation localiza una emisora de radio en SQLite normalizando variantes habladas comunes.
func (s *Service) resolveRadioStation(query string) (*db.RadioStation, error) {
	q := cleanSpokenMusicQuery(query)
	q = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(q), "emisora "), "la emisora "))
	if q == "" {
		return nil, fmt.Errorf("consulta vacía")
	}

	candidates := []string{q, strings.ReplaceAll(q, " tres", " 3"), strings.ReplaceAll(q, " cinco", " 5"), strings.ReplaceAll(q, " cuarenta", " 40")}
	for _, cand := range candidates {
		radios, err := s.database.SearchRadios(cand)
		if err != nil || len(radios) == 0 {
			continue
		}
		for i := range radios {
			if strings.EqualFold(radios[i].Name, cand) {
				return &radios[i], nil
			}
		}
		return &radios[0], nil
	}
	return nil, fmt.Errorf("emisora no encontrada")
}

// resolvePlaylist busca una lista de reproducción personalizada por coincidencia exacta o parcial.
func (s *Service) resolvePlaylist(query string) (*db.PlaylistDetail, error) {
	q := strings.ToLower(cleanSpokenMusicQuery(query))
	if q == "" {
		return nil, fmt.Errorf("nombre de playlist vacío")
	}
	playlists, err := s.database.GetAllPlaylists()
	if err != nil {
		return nil, err
	}
	var fallbackID int64
	for _, pl := range playlists {
		nameLower := strings.ToLower(strings.TrimSpace(pl.Name))
		if nameLower == q {
			return s.database.GetPlaylistByID(pl.ID)
		}
		if fallbackID == 0 && strings.Contains(nameLower, q) {
			fallbackID = pl.ID
		}
	}
	if fallbackID > 0 {
		return s.database.GetPlaylistByID(fallbackID)
	}
	return nil, fmt.Errorf("playlist no encontrada")
}

// extractSpanishDecadeOrGenre detecta décadas habladas ("los 80", "años noventa") o géneros presentes en la biblioteca.
func (s *Service) extractSpanishDecadeOrGenre(query string) (string, string) {
	lower := strings.ToLower(cleanSpokenMusicQuery(query))
	decadeWords := map[string]string{
		"60": "1960", "sesenta": "1960", "los 60": "1960", "60s": "1960",
		"70": "1970", "setenta": "1970", "los 70": "1970", "70s": "1970",
		"80": "1980", "ochenta": "1980", "los 80": "1980", "80s": "1980",
		"90": "1990", "noventa": "1990", "los 90": "1990", "90s": "1990",
		"2000": "2000", "dos mil": "2000", "los 2000": "2000",
		"2010": "2010", "los 2010": "2010",
		"2020": "2020", "los 2020": "2020",
	}
	cleanDec := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(lower, "años "), "los años "))
	if decVal, ok := decadeWords[cleanDec]; ok {
		return "decade", decVal
	}
	if decVal, ok := decadeWords[lower]; ok {
		return "decade", decVal
	}

	themes, err := s.database.GetLibraryThemes()
	if err == nil {
		for _, th := range themes {
			if th.Type == "genre" && (strings.EqualFold(th.Value, lower) || strings.EqualFold(th.Label, lower)) {
				return "genre", th.Value
			}
		}
		for _, th := range themes {
			if th.Type == "genre" && strings.Contains(strings.ToLower(th.Value), lower) {
				return "genre", th.Value
			}
		}
	}
	return "", ""
}

// cleanSpokenMusicQuery elimina artículos y fórmulas introductorias del lenguaje natural en español.
func cleanSpokenMusicQuery(raw string) string {
	s := strings.TrimSpace(raw)
	prefixes := []string{
		"música de ", "musica de ",
		"canciones de ", "temas de ", "algo de ",
		"el disco ", "el álbum ", "el album ", "álbum ", "album ", "disco ",
		"la canción ", "la cancion ", "canción ", "cancion ", "el tema ",
		"la emisora ", "emisora ",
		"la playlist ", "mi playlist ", "la lista ", "mi lista ",
		"un smart mix de ", "smart mix de ", "un mix de ", "mix de ",
	}
	changed := true
	for changed {
		changed = false
		lower := strings.ToLower(s)
		for _, p := range prefixes {
			if strings.HasPrefix(lower, p) {
				s = strings.TrimSpace(s[len(p):])
				changed = true
				break
			}
		}
	}
	return strings.Trim(s, " .?!\"'")
}

// shuffleArtistTracks baraja aleatoriamente los temas de un artista para variar cada petición por voz.
func shuffleArtistTracks(tracks []db.Track) []db.Track {
	if len(tracks) <= 1 {
		return tracks
	}
	out := make([]db.Track, len(tracks))
	copy(out, tracks)
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	r.Shuffle(len(out), func(i, j int) {
		out[i], out[j] = out[j], out[i]
	})
	return out
}

// radioStationToTrack adapta una emisora RadioStation al modelo Track de las colas MPD y Echo Dot.
func radioStationToTrack(st db.RadioStation) db.Track {
	return db.Track{
		ID:       st.ID,
		Path:     st.StreamURL,
		Filename: st.Name,
		Title:    st.Name,
		Artist:   mpd.FormatRadioArtist(st.Broadcaster, st.Country),
		Album:    st.Genre,
		Genre:    st.Genre,
		Format:   st.Format,
		CoverURL: st.LogoURL,
		Source:   "radio",
	}
}
