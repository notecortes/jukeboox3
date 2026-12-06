package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"aurabox/internal/db"
)

const (
	adminCookieName     = "aurabox_admin"
	adminSessionMaxAge  = 7 * 24 * time.Hour
	settingAdminPINHash = "admin_pin_hash"
	settingAdminHMACKey = "admin_hmac_secret"
	settingPartyEnabled = "party_mode_enabled"
	settingPartyLimit   = "party_max_tracks"
	settingPartyWindow  = "party_window_min"
)

// AdminAuthManager gestiona el PIN de administrador opcional y las cookies firmadas HttpOnly.
type AdminAuthManager struct {
	mu      sync.RWMutex
	pinHash string
	hmacKey []byte
}

// NewAdminAuthManager inicializa el gestor de PIN leyendo ADMIN_PIN del entorno o el hash guardado en SQLite.
func (s *Server) initAdminAuth() {
	secretHex := strings.TrimSpace(s.database.GetSetting(settingAdminHMACKey, ""))
	var hmacKey []byte
	if b, err := hex.DecodeString(secretHex); err == nil && len(b) >= 32 {
		hmacKey = b
	} else {
		hmacKey = make([]byte, 32)
		_, _ = rand.Read(hmacKey)
		_ = s.database.SetSetting(settingAdminHMACKey, hex.EncodeToString(hmacKey))
	}

	pinHash := strings.TrimSpace(s.database.GetSetting(settingAdminPINHash, ""))
	if envPIN := strings.TrimSpace(os.Getenv("ADMIN_PIN")); envPIN != "" && pinHash == "" {
		pinHash = hashAdminPIN(envPIN, hmacKey)
		_ = s.database.SetSetting(settingAdminPINHash, pinHash)
	}

	s.adminAuth = &AdminAuthManager{
		pinHash: pinHash,
		hmacKey: hmacKey,
	}
}

// hashAdminPIN calcula el hash HMAC-SHA256 salado de un PIN numérico o alfanumérico corto.
func hashAdminPIN(pin string, key []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("aurabox-pin-v1:" + strings.TrimSpace(pin)))
	return hex.EncodeToString(mac.Sum(nil))
}

// IsEnabled indica si la protección por PIN de administrador está activa.
func (a *AdminAuthManager) IsEnabled() bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.pinHash != ""
}

// VerifyPIN comprueba en tiempo constante si el PIN introducido coincide con el configurado.
func (a *AdminAuthManager) VerifyPIN(pin string) bool {
	if a == nil {
		return true
	}
	a.mu.RLock()
	stored := a.pinHash
	key := a.hmacKey
	a.mu.RUnlock()
	if stored == "" {
		return true
	}
	candidate := hashAdminPIN(pin, key)
	return subtle.ConstantTimeCompare([]byte(stored), []byte(candidate)) == 1
}

// SetPIN activa, cambia o desactiva (cadena vacía) el PIN de administrador.
func (a *AdminAuthManager) SetPIN(newPIN string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	clean := strings.TrimSpace(newPIN)
	if clean == "" {
		a.pinHash = ""
		return ""
	}
	a.pinHash = hashAdminPIN(clean, a.hmacKey)
	return a.pinHash
}

// signSessionToken genera un token de sesión firmado válido hasta expUnix.
func (a *AdminAuthManager) signSessionToken(expUnix int64) string {
	payload := strconv.FormatInt(expUnix, 10)
	mac := hmac.New(sha256.New, a.hmacKey)
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return payload + "." + sig
}

// IsRequestAuthorized verifica si la petición HTTP tiene una cookie de administrador válida (o si el PIN está desactivado).
func (a *AdminAuthManager) IsRequestAuthorized(r *http.Request) bool {
	if a == nil || !a.IsEnabled() {
		return true
	}
	cookie, err := r.Cookie(adminCookieName)
	if err != nil || cookie == nil {
		return false
	}
	parts := strings.SplitN(cookie.Value, ".", 2)
	if len(parts) != 2 {
		return false
	}
	expUnix, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || time.Now().Unix() > expUnix {
		return false
	}
	expected := a.signSessionToken(expUnix)
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(expected)) == 1
}

// requireAdmin protege endpoints críticos cuando hay un PIN configurado respondiendo 401 si falta sesión de administrador.
func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.adminAuth != nil && s.adminAuth.IsEnabled() && !s.adminAuth.IsRequestAuthorized(r) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"pin_required","message":"Introduce el PIN de administrador para realizar esta acción"}`))
			return
		}
		next(w, r)
	}
}

// handleAuthStatus informa al frontend si el PIN está activo y si la sesión actual está desbloqueada.
func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	enabled := s.adminAuth != nil && s.adminAuth.IsEnabled()
	unlocked := !enabled || (s.adminAuth != nil && s.adminAuth.IsRequestAuthorized(r))
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"pin_enabled": enabled,
		"unlocked":    unlocked,
	})
}

// handleAuthLogin valida el PIN de administrador y emite una cookie HttpOnly SameSite=Strict.
func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PIN string `json:"pin"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "json inválido", http.StatusBadRequest)
		return
	}
	if s.adminAuth == nil || !s.adminAuth.VerifyPIN(req.PIN) {
		http.Error(w, "PIN incorrecto", http.StatusUnauthorized)
		return
	}
	exp := time.Now().Add(adminSessionMaxAge)
	token := s.adminAuth.signSessionToken(exp.Unix())
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookieName,
		Value:    token,
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(adminSessionMaxAge.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":      "ok",
		"pin_enabled": s.adminAuth.IsEnabled(),
		"unlocked":    true,
	})
}

// handleAuthLogout cierra la sesión de administrador limpiando la cookie.
func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":      "ok",
		"pin_enabled": s.adminAuth != nil && s.adminAuth.IsEnabled(),
		"unlocked":    s.adminAuth == nil || !s.adminAuth.IsEnabled(),
	})
}

// handleAuthSetPIN configura, actualiza o elimina el PIN de administrador (requiere estar desbloqueado si ya había uno).
func (s *Server) handleAuthSetPIN(w http.ResponseWriter, r *http.Request) {
	if s.adminAuth == nil {
		http.Error(w, "auth no inicializado", http.StatusInternalServerError)
		return
	}
	var req struct {
		CurrentPIN string `json:"current_pin"`
		NewPIN     string `json:"new_pin"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "json inválido", http.StatusBadRequest)
		return
	}
	if s.adminAuth.IsEnabled() && !s.adminAuth.IsRequestAuthorized(r) && !s.adminAuth.VerifyPIN(req.CurrentPIN) {
		http.Error(w, "PIN actual requerido o incorrecto", http.StatusUnauthorized)
		return
	}
	cleanNew := strings.TrimSpace(req.NewPIN)
	if cleanNew != "" && (len(cleanNew) < 4 || len(cleanNew) > 16) {
		http.Error(w, "el PIN debe tener entre 4 y 16 caracteres (o vacío para desactivar)", http.StatusBadRequest)
		return
	}

	newHash := s.adminAuth.SetPIN(cleanNew)
	_ = s.database.SetSetting(settingAdminPINHash, newHash)

	// Mantener al administrador que acaba de fijar el PIN autenticado automáticamente
	if newHash != "" {
		exp := time.Now().Add(adminSessionMaxAge)
		http.SetCookie(w, &http.Cookie{
			Name:     adminCookieName,
			Value:    s.adminAuth.signSessionToken(exp.Unix()),
			Path:     "/",
			Expires:  exp,
			MaxAge:   int(adminSessionMaxAge.Seconds()),
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   r.TLS != nil,
		})
	}
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":      "ok",
		"pin_enabled": newHash != "",
		"unlocked":    true,
	})
}

// PartyModeManager controla las reglas anti-caos y límites de peticiones en Modo Fiesta con QR.
type PartyModeManager struct {
	mu           sync.Mutex
	enabled      bool
	maxTracks    int
	windowMin    int
	guestHistory map[string][]time.Time
}

// initPartyMode carga desde SQLite la configuración persistida del Modo Fiesta.
func (s *Server) initPartyMode() {
	enabled := s.database.GetSetting(settingPartyEnabled, "false") == "true"
	maxTracks, err := strconv.Atoi(s.database.GetSetting(settingPartyLimit, "3"))
	if err != nil || maxTracks < 1 || maxTracks > 20 {
		maxTracks = 3
	}
	windowMin, err := strconv.Atoi(s.database.GetSetting(settingPartyWindow, "15"))
	if err != nil || windowMin < 1 || windowMin > 180 {
		windowMin = 15
	}
	s.partyMode = &PartyModeManager{
		enabled:      enabled,
		maxTracks:    maxTracks,
		windowMin:    windowMin,
		guestHistory: make(map[string][]time.Time),
	}
}

// clientGuestKey obtiene un identificador estable por IP para limitar envíos por invitado en Modo Fiesta.
func clientGuestKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil || host == "" {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

// handlePartyStatus devuelve el estado actual del Modo Fiesta y la cuota restante del invitado.
func (s *Server) handlePartyStatus(w http.ResponseWriter, r *http.Request) {
	if s.partyMode == nil {
		jsonResponse(w, http.StatusOK, map[string]interface{}{"enabled": false})
		return
	}
	s.partyMode.mu.Lock()
	enabled := s.partyMode.enabled
	maxTracks := s.partyMode.maxTracks
	windowMin := s.partyMode.windowMin
	key := clientGuestKey(r)
	cutoff := time.Now().Add(-time.Duration(windowMin) * time.Minute)
	used := 0
	var fresh []time.Time
	for _, ts := range s.partyMode.guestHistory[key] {
		if ts.After(cutoff) {
			fresh = append(fresh, ts)
			used++
		}
	}
	s.partyMode.guestHistory[key] = fresh
	s.partyMode.mu.Unlock()

	remaining := maxTracks - used
	if remaining < 0 {
		remaining = 0
	}
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"enabled":         enabled,
		"max_tracks":      maxTracks,
		"window_minutes":  windowMin,
		"guest_used":      used,
		"guest_remaining": remaining,
	})
}

// handlePartyConfig activa o ajusta el Modo Fiesta (protegido por PIN de administrador si existe).
func (s *Server) handlePartyConfig(w http.ResponseWriter, r *http.Request) {
	if s.partyMode == nil {
		http.Error(w, "modo fiesta no inicializado", http.StatusInternalServerError)
		return
	}
	var req struct {
		Enabled       bool `json:"enabled"`
		MaxTracks     int  `json:"max_tracks"`
		WindowMinutes int  `json:"window_minutes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "json inválido", http.StatusBadRequest)
		return
	}
	if req.MaxTracks < 1 || req.MaxTracks > 20 {
		req.MaxTracks = 3
	}
	if req.WindowMinutes < 1 || req.WindowMinutes > 180 {
		req.WindowMinutes = 15
	}

	s.partyMode.mu.Lock()
	s.partyMode.enabled = req.Enabled
	s.partyMode.maxTracks = req.MaxTracks
	s.partyMode.windowMin = req.WindowMinutes
	if !req.Enabled {
		s.partyMode.guestHistory = make(map[string][]time.Time)
	}
	s.partyMode.mu.Unlock()

	_ = s.database.SetSetting(settingPartyEnabled, strconv.FormatBool(req.Enabled))
	_ = s.database.SetSetting(settingPartyLimit, strconv.Itoa(req.MaxTracks))
	_ = s.database.SetSetting(settingPartyWindow, strconv.Itoa(req.WindowMinutes))

	s.eventsHub.Broadcast("party_updated", map[string]interface{}{
		"enabled":        req.Enabled,
		"max_tracks":     req.MaxTracks,
		"window_minutes": req.WindowMinutes,
	})
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":         "ok",
		"enabled":        req.Enabled,
		"max_tracks":     req.MaxTracks,
		"window_minutes": req.WindowMinutes,
	})
}

// handlePartyAdd permite a un invitado añadir una canción al final de la cola respetando la cuota anti-caos.
func (s *Server) handlePartyAdd(w http.ResponseWriter, r *http.Request) {
	if s.partyMode == nil {
		http.Error(w, "modo fiesta no disponible", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		TrackID int64 `json:"track_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.TrackID <= 0 {
		http.Error(w, "track_id inválido", http.StatusBadRequest)
		return
	}

	track, err := s.database.GetTrackByID(req.TrackID)
	if err != nil || track == nil {
		http.Error(w, "canción no encontrada", http.StatusNotFound)
		return
	}

	s.partyMode.mu.Lock()
	if !s.partyMode.enabled {
		s.partyMode.mu.Unlock()
		http.Error(w, "el Modo Fiesta está desactivado actualmente", http.StatusForbidden)
		return
	}
	key := clientGuestKey(r)
	cutoff := time.Now().Add(-time.Duration(s.partyMode.windowMin) * time.Minute)
	var fresh []time.Time
	for _, ts := range s.partyMode.guestHistory[key] {
		if ts.After(cutoff) {
			fresh = append(fresh, ts)
		}
	}
	if len(fresh) >= s.partyMode.maxTracks {
		s.partyMode.guestHistory[key] = fresh
		waitMin := s.partyMode.windowMin
		s.partyMode.mu.Unlock()
		http.Error(w, fmt.Sprintf("Límite alcanzado (%d canciones cada %d min). Espera un momento antes de pedir otra.", s.partyMode.maxTracks, waitMin), http.StatusTooManyRequests)
		return
	}
	fresh = append(fresh, time.Now())
	s.partyMode.guestHistory[key] = fresh
	remaining := s.partyMode.maxTracks - len(fresh)
	s.partyMode.mu.Unlock()

	s.player.EnqueueTracks([]db.Track{*track}, "append")
	queueLen := len(s.player.GetQueue())

	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":          "ok",
		"track_title":     track.Title,
		"track_artist":    track.Artist,
		"guest_remaining": remaining,
		"queue_length":    queueLen,
	})
}


// handleSubsonicStatus devuelve el estado y usuario configurado para clientes Android Auto / OpenSubsonic.
func (s *Server) handleSubsonicStatus(w http.ResponseWriter, r *http.Request) {
	if s.subsonic == nil {
		jsonResponse(w, http.StatusOK, map[string]interface{}{"enabled": false})
		return
	}
	jsonResponse(w, http.StatusOK, s.subsonic.StatusSnapshot())
}

// handleSubsonicConfig actualiza usuario, contraseña y estado de la pasarela OpenSubsonic (protegido por PIN Admin).
func (s *Server) handleSubsonicConfig(w http.ResponseWriter, r *http.Request) {
	if s.subsonic == nil {
		http.Error(w, "OpenSubsonic no inicializado", http.StatusInternalServerError)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Enabled  bool   `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "json inválido", http.StatusBadRequest)
		return
	}
	if err := s.subsonic.UpdateConfig(req.Username, req.Password, req.Enabled); err != nil {
		http.Error(w, "no se pudo guardar configuración OpenSubsonic", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, http.StatusOK, s.subsonic.StatusSnapshot())
}
