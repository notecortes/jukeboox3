package alexa

// RequestEnvelope representa el cuerpo JSON completo enviado por Amazon Alexa Skills Kit hacia el webhook.
type RequestEnvelope struct {
	Version string         `json:"version"`
	Session *Session       `json:"session,omitempty"`
	Context *RequestCtx    `json:"context,omitempty"`
	Request SkillRequest   `json:"request"`
}

// Session modela la sesión activa de la Skill y la aplicación invocante.
type Session struct {
	New         bool                   `json:"new"`
	SessionID   string                 `json:"sessionId"`
	Application ApplicationInfo        `json:"application"`
	Attributes  map[string]interface{} `json:"attributes,omitempty"`
	User        UserInfo               `json:"user,omitempty"`
}

// RequestCtx contiene el contexto del sistema y estado actual de AudioPlayer en el dispositivo Echo.
type RequestCtx struct {
	System      SystemCtx      `json:"System"`
	AudioPlayer AudioPlayerCtx `json:"AudioPlayer,omitempty"`
}

// SystemCtx identifica la aplicación y dispositivo Echo concreto que realiza la petición.
type SystemCtx struct {
	Application ApplicationInfo `json:"application"`
	User        UserInfo        `json:"user,omitempty"`
	Device      DeviceInfo      `json:"device,omitempty"`
	APIEndpoint string          `json:"apiEndpoint,omitempty"`
}

// ApplicationInfo identifica el Skill ID de Amazon Alexa.
type ApplicationInfo struct {
	ApplicationID string `json:"applicationId"`
}

// UserInfo identifica la cuenta de usuario vinculada en Alexa.
type UserInfo struct {
	UserID string `json:"userId"`
}

// DeviceInfo identifica de forma única cada altavoz Echo / Echo Dot.
type DeviceInfo struct {
	DeviceID string `json:"deviceId"`
}

// AudioPlayerCtx refleja qué token, posición en milisegundos y estado tiene el Echo Dot.
type AudioPlayerCtx struct {
	Token                string `json:"token,omitempty"`
	OffsetInMilliseconds int64  `json:"offsetInMilliseconds,omitempty"`
	PlayerActivity       string `json:"playerActivity,omitempty"`
}

// SkillRequest modela tanto LaunchRequest/IntentRequest como PlaybackController y eventos AudioPlayer.
type SkillRequest struct {
	Type                 string          `json:"type"`
	RequestID            string          `json:"requestId"`
	Timestamp            string          `json:"timestamp"`
	Locale               string          `json:"locale"`
	Reason               string          `json:"reason,omitempty"`
	Intent               *Intent         `json:"intent,omitempty"`
	Token                string          `json:"token,omitempty"`
	OffsetInMilliseconds int64           `json:"offsetInMilliseconds,omitempty"`
	Error                *PlaybackError  `json:"error,omitempty"`
}

// PlaybackError recoge fallos notificados por el Echo cuando AudioPlayer no puede reproducir un flujo.
type PlaybackError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// Intent modela un intent resuelto por NLU de Alexa junto a sus slots capturados.
type Intent struct {
	Name               string          `json:"name"`
	ConfirmationStatus string          `json:"confirmationStatus,omitempty"`
	Slots              map[string]Slot `json:"slots,omitempty"`
}

// Slot representa un parámetro capturado por voz y sus resoluciones de sinónimos.
type Slot struct {
	Name        string       `json:"name"`
	Value       string       `json:"value,omitempty"`
	Resolutions *Resolutions `json:"resolutions,omitempty"`
}

// Resolutions agrupa las coincidencias canónicas devueltas por Alexa Entity Resolution.
type Resolutions struct {
	ResolutionsPerAuthority []ResolutionAuthority `json:"resolutionsPerAuthority,omitempty"`
}

// ResolutionAuthority representa un resultado de resolución de valores de slot.
type ResolutionAuthority struct {
	Authority string            `json:"authority"`
	Status    ResolutionStatus  `json:"status"`
	Values    []ResolutionEntry `json:"values,omitempty"`
}

// ResolutionStatus indica si Alexa encontró coincidencia exacta o por sinónimo (`ER_SUCCESS_MATCH`).
type ResolutionStatus struct {
	Code string `json:"code"`
}

// ResolutionEntry envuelve el valor canónico resuelto.
type ResolutionEntry struct {
	Value ResolutionValue `json:"value"`
}

// ResolutionValue guarda el identificador o nombre canónico de un slot personalizado.
type ResolutionValue struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

// ResponseEnvelope representa la respuesta JSON devuelta a Alexa (voz, tarjeta y directivas AudioPlayer).
type ResponseEnvelope struct {
	Version           string                 `json:"version"`
	SessionAttributes map[string]interface{} `json:"sessionAttributes,omitempty"`
	Response          SkillResponse          `json:"response"`
}

// SkillResponse contiene el texto hablado, directivas de audio, reprompt y control de sesión.
type SkillResponse struct {
	OutputSpeech     *OutputSpeech `json:"outputSpeech,omitempty"`
	Card             *Card         `json:"card,omitempty"`
	Reprompt         *Reprompt     `json:"reprompt,omitempty"`
	Directives       []interface{} `json:"directives,omitempty"`
	ShouldEndSession *bool         `json:"shouldEndSession,omitempty"`
}

// OutputSpeech define el mensaje hablado por el altavoz Echo Dot.
type OutputSpeech struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Card muestra una tarjeta informativa visual en la app Alexa del móvil o Echo Show.
type Card struct {
	Type    string `json:"type"`
	Title   string `json:"title"`
	Content string `json:"content"`
}

// Reprompt mantiene la espera abierta cuando el usuario abre AuraBox en modo conversación.
type Reprompt struct {
	OutputSpeech OutputSpeech `json:"outputSpeech"`
}

// AudioPlayerPlayDirective indica al Echo Dot qué URL HTTPS reproducir o encolar mediante AudioPlayer.
type AudioPlayerPlayDirective struct {
	Type         string    `json:"type"`
	PlayBehavior string    `json:"playBehavior"`
	AudioItem    AudioItem `json:"audioItem"`
}

// AudioItem agrupa el descriptor de flujo HTTP y los metadatos visuales para la app Alexa.
type AudioItem struct {
	Stream   AudioStream    `json:"stream"`
	Metadata *AudioMetadata `json:"metadata,omitempty"`
}

// AudioStream define la URL HTTPS pública firmada, token de cola y posición inicial en milisegundos.
type AudioStream struct {
	URL                   string `json:"url"`
	Token                 string `json:"token"`
	ExpectedPreviousToken string `json:"expectedPreviousToken,omitempty"`
	OffsetInMilliseconds  int64  `json:"offsetInMilliseconds"`
}

// AudioMetadata describe título, subtítulo e imagen opcional de carátula en Echo Show / app Alexa.
type AudioMetadata struct {
	Title    string      `json:"title"`
	Subtitle string      `json:"subtitle,omitempty"`
	Art      *ArtDisplay `json:"art,omitempty"`
}

// ArtDisplay envuelve una lista de fuentes de imagen HTTPS válidas para metadatos multimedia.
type ArtDisplay struct {
	Sources []ArtSource `json:"sources,omitempty"`
}

// ArtSource especifica la URL pública de la carátula.
type ArtSource struct {
	URL string `json:"url"`
}

// SimpleDirective modela directivas sin carga compleja como AudioPlayer.Stop o AudioPlayer.ClearQueue.
type SimpleDirective struct {
	Type          string `json:"type"`
	ClearBehavior string `json:"clearBehavior,omitempty"`
}

// StatusSnapshot expone el estado público seguro de la integración Alexa para el panel web de Ajustes.
type StatusSnapshot struct {
	Enabled           bool   `json:"enabled"`
	SkillIDConfigured bool   `json:"skill_id_configured"`
	PublicURL         string `json:"public_url"`
	AlexaPort         string `json:"alexa_port"`
	VerifySignature   bool   `json:"verify_signature"`
	ActiveEchoDevices int    `json:"active_echo_devices"`
}

// newSpeechResponse construye una respuesta de voz limpia con cierre o continuación de sesión.
func newSpeechResponse(speech string, cardTitle string, endSession bool) ResponseEnvelope {
	resp := ResponseEnvelope{
		Version: "1.0",
		Response: SkillResponse{
			ShouldEndSession: &endSession,
		},
	}
	if speech != "" {
		resp.Response.OutputSpeech = &OutputSpeech{
			Type: "PlainText",
			Text: speech,
		}
	}
	if cardTitle != "" && speech != "" {
		resp.Response.Card = &Card{
			Type:    "Simple",
			Title:   cardTitle,
			Content: speech,
		}
	}
	if !endSession {
		resp.Response.Reprompt = &Reprompt{
			OutputSpeech: OutputSpeech{
				Type: "PlainText",
				Text: "¿Qué artista, disco, radio o Smart Mix quieres escuchar?",
			},
		}
	}
	return resp
}

// emptySuccessResponse devuelve una respuesta vacía válida (usada en eventos en segundo plano de AudioPlayer).
func emptySuccessResponse() ResponseEnvelope {
	return ResponseEnvelope{
		Version:  "1.0",
		Response: SkillResponse{},
	}
}

// extractApplicationID obtiene el Skill ID tanto desde session.application como desde context.System.application.
func (env *RequestEnvelope) extractApplicationID() string {
	if env == nil {
		return ""
	}
	if env.Session != nil && env.Session.Application.ApplicationID != "" {
		return env.Session.Application.ApplicationID
	}
	if env.Context != nil {
		return env.Context.System.Application.ApplicationID
	}
	return ""
}

// extractDeviceID devuelve el identificador estable del dispositivo Echo originador de la petición.
func (env *RequestEnvelope) extractDeviceID() string {
	if env != nil && env.Context != nil && env.Context.System.Device.DeviceID != "" {
		return env.Context.System.Device.DeviceID
	}
	if env != nil && env.Session != nil && env.Session.User.UserID != "" {
		return "user:" + env.Session.User.UserID
	}
	return "default-echo"
}

// slotValue extrae el valor más representativo de un slot (priorizando ID/nombre canónico resuelto sobre texto crudo).
func slotValue(intent *Intent, slotName string) string {
	if intent == nil || len(intent.Slots) == 0 {
		return ""
	}
	slot, ok := intent.Slots[slotName]
	if !ok {
		return ""
	}
	if slot.Resolutions != nil {
		for _, auth := range slot.Resolutions.ResolutionsPerAuthority {
			if auth.Status.Code == "ER_SUCCESS_MATCH" && len(auth.Values) > 0 {
				if auth.Values[0].Value.ID != "" {
					return auth.Values[0].Value.ID
				}
				if auth.Values[0].Value.Name != "" {
					return auth.Values[0].Value.Name
				}
			}
		}
	}
	return slot.Value
}

// slotRawValue devuelve el texto literal pronunciado en un slot sin sustituirlo por IDs de resolución.
func slotRawValue(intent *Intent, slotName string) string {
	if intent == nil || len(intent.Slots) == 0 {
		return ""
	}
	slot, ok := intent.Slots[slotName]
	if !ok {
		return ""
	}
	return slot.Value
}
