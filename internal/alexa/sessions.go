package alexa

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"aurabox/internal/db"
)

const (
	TargetPi    = "pi"
	TargetAlexa = "alexa"

	maxEchoSessions = 32
	maxEchoQueueLen = 200
)

// EchoSession almacena el estado independiente de cola AudioPlayer y salida preferida para cada Echo Dot.
type EchoSession struct {
	DeviceID      string
	DefaultTarget string
	Queue         []db.Track
	CurrentIndex  int
	CurrentToken  string
	PendingIndex  int
	PendingToken  string
	LastOffsetMs  int64
	Playing       bool
	UpdatedAt     time.Time
}

// SessionStore gestiona de forma segura para concurrencia las colas independientes de cada dispositivo Echo.
type SessionStore struct {
	mu       sync.RWMutex
	sessions map[string]*EchoSession
	seq      atomic.Uint64
}

// NewSessionStore inicializa el almacén en memoria acotado para dispositivos Echo vinculados.
func NewSessionStore() *SessionStore {
	return &SessionStore{
		sessions: make(map[string]*EchoSession),
	}
}

// ActiveCount devuelve el número de dispositivos Echo con sesión registrada.
func (s *SessionStore) ActiveCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.sessions)
}

// GetTarget devuelve el destino de audio preferido para ese Echo ("pi" por defecto o "alexa").
func (s *SessionStore) GetTarget(deviceID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if sess, ok := s.sessions[deviceID]; ok && (sess.DefaultTarget == TargetAlexa || sess.DefaultTarget == TargetPi) {
		return sess.DefaultTarget
	}
	return TargetPi
}

// SetTarget actualiza la salida preferida ("pi" o "alexa") para el dispositivo Echo indicado.
func (s *SessionStore) SetTarget(deviceID, target string) {
	if target != TargetAlexa && target != TargetPi {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.getOrCreateLocked(deviceID)
	sess.DefaultTarget = target
	sess.UpdatedAt = time.Now()
}

// SetQueue reemplaza la cola del Echo Dot (acotada a maxEchoQueueLen pistas) y devuelve el token inicial.
func (s *SessionStore) SetQueue(deviceID string, tracks []db.Track, startIdx int, offsetMs int64) (db.Track, string, bool) {
	if len(tracks) == 0 {
		return db.Track{}, "", false
	}
	if len(tracks) > maxEchoQueueLen {
		tracks = tracks[:maxEchoQueueLen]
	}
	if startIdx < 0 || startIdx >= len(tracks) {
		startIdx = 0
	}

	copied := make([]db.Track, len(tracks))
	copy(copied, tracks)

	token := s.makeToken(startIdx, copied[startIdx].ID)

	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.getOrCreateLocked(deviceID)
	sess.Queue = copied
	sess.CurrentIndex = startIdx
	sess.CurrentToken = token
	sess.PendingIndex = -1
	sess.PendingToken = ""
	sess.LastOffsetMs = offsetMs
	sess.Playing = true
	sess.DefaultTarget = TargetAlexa
	sess.UpdatedAt = time.Now()

	return copied[startIdx], token, true
}

// Current retorna una copia de la sesión actual para un dispositivo Echo concreto.
func (s *SessionStore) Current(deviceID string) (EchoSession, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[deviceID]
	if !ok || len(sess.Queue) == 0 || sess.CurrentIndex < 0 || sess.CurrentIndex >= len(sess.Queue) {
		return EchoSession{}, false
	}
	copySess := *sess
	copySess.Queue = make([]db.Track, len(sess.Queue))
	copy(copySess.Queue, sess.Queue)
	return copySess, true
}

// Advance avanza a la siguiente pista de la cola Echo y devuelve la nueva pista y token.
func (s *SessionStore) Advance(deviceID string) (db.Track, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[deviceID]
	if !ok || len(sess.Queue) == 0 {
		return db.Track{}, "", false
	}
	nextIdx := sess.CurrentIndex + 1
	if nextIdx >= len(sess.Queue) {
		return db.Track{}, "", false
	}
	sess.CurrentIndex = nextIdx
	sess.CurrentToken = s.makeToken(nextIdx, sess.Queue[nextIdx].ID)
	sess.LastOffsetMs = 0
	sess.Playing = true
	sess.UpdatedAt = time.Now()
	return sess.Queue[nextIdx], sess.CurrentToken, true
}

// PeekNextForEnqueue obtiene la siguiente pista pendiente sin modificar CurrentIndex hasta que Alexa confirme PlaybackStarted.
func (s *SessionStore) PeekNextForEnqueue(deviceID, currentToken string) (db.Track, string, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[deviceID]
	if !ok || len(sess.Queue) == 0 {
		return db.Track{}, "", "", false
	}
	idx := sess.CurrentIndex
	if currentToken != "" && sess.PendingToken == currentToken && sess.PendingIndex >= 0 && sess.PendingIndex < len(sess.Queue) {
		idx = sess.PendingIndex
	}
	nextIdx := idx + 1
	if nextIdx >= len(sess.Queue) {
		return db.Track{}, "", "", false
	}
	prevToken := currentToken
	if prevToken == "" {
		prevToken = sess.CurrentToken
	}
	// Si ya se encoló esta misma transición, devolver el mismo token de forma idempotente
	if sess.PendingIndex == nextIdx && sess.PendingToken != "" {
		return sess.Queue[nextIdx], sess.PendingToken, prevToken, true
	}
	nextToken := s.makeToken(nextIdx, sess.Queue[nextIdx].ID)
	sess.PendingIndex = nextIdx
	sess.PendingToken = nextToken
	sess.UpdatedAt = time.Now()
	return sess.Queue[nextIdx], nextToken, prevToken, true
}

// Previous retrocede a la pista anterior en la cola Echo si existe.
func (s *SessionStore) Previous(deviceID string) (db.Track, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[deviceID]
	if !ok || len(sess.Queue) == 0 {
		return db.Track{}, "", false
	}
	prevIdx := sess.CurrentIndex - 1
	if prevIdx < 0 {
		prevIdx = 0
	}
	sess.CurrentIndex = prevIdx
	sess.CurrentToken = s.makeToken(prevIdx, sess.Queue[prevIdx].ID)
	sess.LastOffsetMs = 0
	sess.Playing = true
	sess.UpdatedAt = time.Now()
	return sess.Queue[prevIdx], sess.CurrentToken, true
}

// MarkPaused registra la posición en milisegundos donde el Echo Dot pausó o detuvo AudioPlayer.
func (s *SessionStore) MarkPaused(deviceID, token string, offsetMs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[deviceID]
	if !ok {
		return
	}
	if token != "" {
		sess.CurrentToken = token
	}
	if offsetMs >= 0 {
		sess.LastOffsetMs = offsetMs
	}
	sess.Playing = false
	sess.UpdatedAt = time.Now()
}

// MarkStarted actualiza el token y promueve la pista pendiente cuando AudioPlayer confirma inicio de pista.
func (s *SessionStore) MarkStarted(deviceID, token string, offsetMs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[deviceID]
	if !ok {
		return
	}
	if token != "" && token == sess.PendingToken && sess.PendingIndex >= 0 && sess.PendingIndex < len(sess.Queue) {
		sess.CurrentIndex = sess.PendingIndex
		sess.CurrentToken = token
		sess.PendingIndex = -1
		sess.PendingToken = ""
	} else if token != "" {
		sess.CurrentToken = token
	}
	if offsetMs >= 0 {
		sess.LastOffsetMs = offsetMs
	}
	sess.Playing = true
	sess.UpdatedAt = time.Now()
}

// ShuffleQueue baraja las pistas restantes de la cola del Echo manteniendo la pista actual en curso.
func (s *SessionStore) ShuffleQueue(deviceID string, sortFn func([]db.Track, *db.Track) []db.Track) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[deviceID]
	if !ok || len(sess.Queue) <= 1 {
		return false
	}
	var cur *db.Track
	if sess.CurrentIndex >= 0 && sess.CurrentIndex < len(sess.Queue) {
		c := sess.Queue[sess.CurrentIndex]
		cur = &c
	}
	sess.Queue = sortFn(sess.Queue, cur)
	if cur != nil {
		for i, t := range sess.Queue {
			if t.Path == cur.Path {
				sess.CurrentIndex = i
				break
			}
		}
	} else {
		sess.CurrentIndex = 0
	}
	sess.UpdatedAt = time.Now()
	return true
}

// getOrCreateLocked recupera o crea una sesión Echo expulsando la más antigua si se supera el límite de memoria.
func (s *SessionStore) getOrCreateLocked(deviceID string) *EchoSession {
	if deviceID == "" {
		deviceID = "default-echo"
	}
	if sess, ok := s.sessions[deviceID]; ok {
		return sess
	}
	if len(s.sessions) >= maxEchoSessions {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range s.sessions {
			if oldestKey == "" || v.UpdatedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.UpdatedAt
			}
		}
		if oldestKey != "" {
			delete(s.sessions, oldestKey)
		}
	}
	sess := &EchoSession{
		DeviceID:      deviceID,
		DefaultTarget: TargetPi,
		UpdatedAt:     time.Now(),
	}
	s.sessions[deviceID] = sess
	return sess
}

// makeToken construye un identificador único por pista encolada en Alexa AudioPlayer.
func (s *SessionStore) makeToken(idx int, trackID int64) string {
	n := s.seq.Add(1)
	return fmt.Sprintf("ab:%d:%d:%d", idx, trackID, n)
}
