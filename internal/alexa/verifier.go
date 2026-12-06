package alexa

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"aurabox/internal/mpd"
)

const (
	maxCertChainBytes      = 256 * 1024
	maxTimestampSkew       = 150 * time.Second
	maxCachedCertEntries   = 16
	defaultMediaTokenTTL   = 6 * time.Hour
	alexaExpectedSAN       = "echo-api.amazon.com"
	alexaCertExpectedHost  = "s3.amazonaws.com"
	alexaCertExpectedPrefx = "/echo.api/"
)

// Verifier valida criptográficamente peticiones entrantes de Amazon Alexa y firma URLs temporales para AudioPlayer.
type Verifier struct {
	allowedSkillIDs []string
	verifySignature bool
	hmacSecret      []byte
	httpClient      *http.Client
	rootPool        *x509.CertPool
	nowFunc         func() time.Time

	certMu    sync.RWMutex
	certCache map[string]*cachedCertEntry
}

type cachedCertEntry struct {
	pubKey    *rsa.PublicKey
	notAfter  time.Time
	notBefore time.Time
}

// NewVerifier inicializa el verificador criptográfico de peticiones ASK y gestor de tokens HMAC locales.
func NewVerifier(allowedSkillIDs []string, verifySignature bool, secretBytes []byte) *Verifier {
	cleanedIDs := make([]string, 0, len(allowedSkillIDs))
	for _, id := range allowedSkillIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed != "" {
			cleanedIDs = append(cleanedIDs, trimmed)
		}
	}
	secretCopy := make([]byte, len(secretBytes))
	copy(secretCopy, secretBytes)

	return &Verifier{
		allowedSkillIDs: cleanedIDs,
		verifySignature: verifySignature,
		hmacSecret:      secretCopy,
		httpClient:      mpd.NewSafeExternalHTTPClient(6 * time.Second),
		nowFunc:         time.Now,
		certCache:       make(map[string]*cachedCertEntry),
	}
}

// LoadOrCreateHMACSecret carga o genera automáticamente una clave HMAC de 32 bytes con permisos 0600 en DATA_DIR.
func LoadOrCreateHMACSecret(dataDir, envSecret string) ([]byte, error) {
	if clean := strings.TrimSpace(envSecret); len(clean) >= 16 {
		return []byte(clean), nil
	}
	if strings.TrimSpace(dataDir) != "" {
		keyPath := filepath.Join(dataDir, "alexa_hmac.key")
		if raw, err := os.ReadFile(keyPath); err == nil {
			if decoded, decErr := hex.DecodeString(strings.TrimSpace(string(raw))); decErr == nil && len(decoded) >= 32 {
				return decoded, nil
			}
		}
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return nil, err
		}
		_ = os.MkdirAll(dataDir, 0755)
		tmpPath := keyPath + ".tmp"
		if err := os.WriteFile(tmpPath, []byte(hex.EncodeToString(buf)+"\n"), 0600); err == nil {
			_ = os.Rename(tmpPath, keyPath)
		}
		return buf, nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// ValidateCertChainURL comprueba estrictamente que la URL de cadena de certificados pertenezca a s3.amazonaws.com/echo.api/.
func ValidateCertChainURL(rawURL string) (*url.URL, error) {
	clean := strings.TrimSpace(rawURL)
	if clean == "" {
		return nil, fmt.Errorf("cabecera SignatureCertChainUrl ausente")
	}
	parsed, err := url.Parse(clean)
	if err != nil {
		return nil, fmt.Errorf("SignatureCertChainUrl inválida: %w", err)
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return nil, fmt.Errorf("SignatureCertChainUrl debe usar HTTPS")
	}
	if !strings.EqualFold(parsed.Hostname(), alexaCertExpectedHost) {
		return nil, fmt.Errorf("host no permitido en SignatureCertChainUrl: %s", parsed.Hostname())
	}
	port := parsed.Port()
	if port != "" && port != "443" {
		return nil, fmt.Errorf("puerto no permitido en SignatureCertChainUrl: %s", port)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("parámetros no permitidos en SignatureCertChainUrl")
	}
	if strings.Contains(parsed.Path, "..") {
		return nil, fmt.Errorf("path traversal en SignatureCertChainUrl")
	}
	normPath := path.Clean(parsed.Path)
	if !strings.HasPrefix(normPath, alexaCertExpectedPrefx) {
		return nil, fmt.Errorf("ruta inválida en SignatureCertChainUrl: %s", normPath)
	}
	parsed.Path = normPath
	return parsed, nil
}

// ValidateSkillAndTimestamp verifica que el Skill ID esté autorizado y que la marca temporal no exceda 150s.
func (v *Verifier) ValidateSkillAndTimestamp(env *RequestEnvelope) error {
	if env == nil {
		return fmt.Errorf("sobre de petición vacío")
	}
	appID := strings.TrimSpace(env.extractApplicationID())
	if len(v.allowedSkillIDs) > 0 {
		matched := false
		for _, allowed := range v.allowedSkillIDs {
			if subtle.ConstantTimeCompare([]byte(appID), []byte(allowed)) == 1 {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("applicationId de Alexa no autorizado")
		}
	}

	tsRaw := strings.TrimSpace(env.Request.Timestamp)
	if tsRaw == "" {
		return fmt.Errorf("timestamp de petición ausente")
	}
	parsedTS, err := time.Parse(time.RFC3339, tsRaw)
	if err != nil {
		return fmt.Errorf("formato de timestamp inválido: %w", err)
	}
	now := v.nowFunc().UTC()
	diff := now.Sub(parsedTS.UTC())
	if diff < 0 {
		diff = -diff
	}
	if diff > maxTimestampSkew {
		return fmt.Errorf("timestamp de petición fuera de ventana permitida (%v)", diff)
	}
	return nil
}

// VerifyRequest valida primero Skill ID y ventana temporal (anti-DoS) y después firma RSA y cadena X.509 de Amazon.
func (v *Verifier) VerifyRequest(r *http.Request, rawBody []byte, env *RequestEnvelope) error {
	if err := v.ValidateSkillAndTimestamp(env); err != nil {
		return err
	}
	if v.verifySignature {
		certURL := r.Header.Get("SignatureCertChainUrl")
		sig256 := strings.TrimSpace(r.Header.Get("Signature-256"))
		sig1 := strings.TrimSpace(r.Header.Get("Signature"))

		if sig256 == "" && sig1 == "" {
			return fmt.Errorf("cabecera Signature ausente")
		}

		pubKey, err := v.resolveSigningPublicKey(r.Context(), certURL)
		if err != nil {
			return err
		}

		if sig256 != "" {
			if err := verifyRSASignature(pubKey, sig256, rawBody, crypto.SHA256); err != nil {
				return fmt.Errorf("firma Signature-256 inválida: %w", err)
			}
		} else {
			if err := verifyRSASignature(pubKey, sig1, rawBody, crypto.SHA1); err != nil {
				return fmt.Errorf("firma Signature inválida: %w", err)
			}
		}
	}

	return nil
}

// resolveSigningPublicKey obtiene de caché o descarga con contexto cancelable y valida la cadena X.509 de Amazon Alexa.
func (v *Verifier) resolveSigningPublicKey(ctx context.Context, rawCertURL string) (*rsa.PublicKey, error) {
	parsedURL, err := ValidateCertChainURL(rawCertURL)
	if err != nil {
		return nil, err
	}
	canonicalURL := parsedURL.String()
	now := v.nowFunc().UTC()

	v.certMu.RLock()
	cached, ok := v.certCache[canonicalURL]
	v.certMu.RUnlock()
	if ok && cached != nil && !now.Before(cached.notBefore) && !now.After(cached.notAfter) {
		return cached.pubKey, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, canonicalURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("error descargando certificado Alexa: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("servidor de certificado Alexa respondió HTTP %d", resp.StatusCode)
	}

	pemBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxCertChainBytes))
	if err != nil {
		return nil, fmt.Errorf("error leyendo certificado Alexa: %w", err)
	}

	certs, err := parsePEMCertificates(pemBytes)
	if err != nil {
		return nil, err
	}
	leaf := certs[0]
	interPool := x509.NewCertPool()
	for i := 1; i < len(certs); i++ {
		interPool.AddCert(certs[i])
	}

	verifyOpts := x509.VerifyOptions{
		DNSName:       alexaExpectedSAN,
		Intermediates: interPool,
		Roots:         v.rootPool,
		CurrentTime:   now,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}
	if _, err := leaf.Verify(verifyOpts); err != nil {
		return nil, fmt.Errorf("cadena de certificados Alexa no confiable: %w", err)
	}

	rsaPub, ok := leaf.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("clave pública de certificado Alexa no es RSA")
	}

	v.certMu.Lock()
	if len(v.certCache) >= maxCachedCertEntries {
		clear(v.certCache)
	}
	v.certCache[canonicalURL] = &cachedCertEntry{
		pubKey:    rsaPub,
		notBefore: leaf.NotBefore,
		notAfter:  leaf.NotAfter,
	}
	v.certMu.Unlock()

	return rsaPub, nil
}

// parsePEMCertificates decodifica todos los bloques CERTIFICATE PEM de la respuesta de Amazon.
func parsePEMCertificates(pemBytes []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	rest := pemBytes
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("certificado X.509 corrupto: %w", err)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("cadena PEM sin certificados válidos")
	}
	return certs, nil
}

// verifyRSASignature decodifica la firma Base64 y comprueba el digest RSA PKCS1v15 sobre el cuerpo crudo.
func verifyRSASignature(pub *rsa.PublicKey, sigB64 string, rawBody []byte, hashAlg crypto.Hash) error {
	sigBytes, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		return err
	}
	var digest []byte
	switch hashAlg {
	case crypto.SHA256:
		sum := sha256.Sum256(rawBody)
		digest = sum[:]
	case crypto.SHA1:
		sum := sha1.Sum(rawBody)
		digest = sum[:]
	default:
		return fmt.Errorf("algoritmo de hash no soportado")
	}
	return rsa.VerifyPKCS1v15(pub, hashAlg, digest, sigBytes)
}

// SignMediaQuery genera parámetros query firmados por HMAC-SHA256 y con caducidad para urls AudioPlayer.
func (v *Verifier) SignMediaQuery(kind string, itemID int64, deviceID string, ttl time.Duration) string {
	if ttl <= 0 {
		ttl = defaultMediaTokenTTL
	}
	exp := v.nowFunc().UTC().Add(ttl).Unix()
	devHash := shortDeviceHash(deviceID)
	sig := v.computeMediaHMAC(kind, itemID, exp, devHash)
	vals := url.Values{}
	vals.Set("id", strconv.FormatInt(itemID, 10))
	vals.Set("exp", strconv.FormatInt(exp, 10))
	vals.Set("dev", devHash)
	vals.Set("sig", sig)
	return vals.Encode()
}

// VerifyMediaQuery valida firma HMAC-SHA256, unicidad de parámetros (anti-HPP) y expiración en descargas AudioPlayer.
func (v *Verifier) VerifyMediaQuery(kind string, q url.Values) (int64, error) {
	for _, k := range []string{"id", "exp", "dev", "sig"} {
		if len(q[k]) != 1 {
			return 0, fmt.Errorf("parámetro %s ausente o duplicado", k)
		}
	}
	idStr := strings.TrimSpace(q.Get("id"))
	expStr := strings.TrimSpace(q.Get("exp"))
	devHash := strings.TrimSpace(q.Get("dev"))
	sig := strings.TrimSpace(q.Get("sig"))

	itemID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || itemID <= 0 {
		return 0, fmt.Errorf("id de medio inválido")
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || exp <= 0 {
		return 0, fmt.Errorf("expiración inválida")
	}
	if v.nowFunc().UTC().Unix() > exp {
		return 0, fmt.Errorf("enlace firmado expirado")
	}
	expectedSig := v.computeMediaHMAC(kind, itemID, exp, devHash)
	if !hmac.Equal([]byte(strings.ToLower(sig)), []byte(expectedSig)) {
		return 0, fmt.Errorf("firma HMAC multimedia inválida")
	}
	return itemID, nil
}

// computeMediaHMAC calcula el resumen hexadecimal HMAC-SHA256 sobre el recurso multimedia autorizado.
func (v *Verifier) computeMediaHMAC(kind string, itemID, exp int64, devHash string) string {
	mac := hmac.New(sha256.New, v.hmacSecret)
	_, _ = fmt.Fprintf(mac, "%s|%d|%d|%s", kind, itemID, exp, devHash)
	return hex.EncodeToString(mac.Sum(nil))
}

// shortDeviceHash acorta el deviceId de Echo a 12 caracteres hexadecimales para no exponer IDs completos en URLs.
func shortDeviceHash(deviceID string) string {
	sum := sha256.Sum256([]byte(deviceID))
	return hex.EncodeToString(sum[:6])
}
