// =====================================================================
// AuraBox - Frontend Sanitization & Safe Asset Helpers
// Vanilla ES Module (HTML/CSS/JS puro sin dependencias)
// =====================================================================

const DEFAULT_COVER_URL = '/assets/default-cover.svg';

// escapeHtml escapa caracteres especiales HTML para prevenir inyecciones XSS en plantillas DOM.
export function escapeHtml(str) {
  if (str === null || str === undefined) return '';
  return String(str)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#039;');
}

// sanitizeCoverURL valida que una URL de carátula o logotipo sea relativa segura (/assets/, /api/covers/) o http(s) externa sin caracteres peligrosos.
export function sanitizeCoverURL(rawURL, fallback = DEFAULT_COVER_URL, sizeMode = false) {
  if (!rawURL || typeof rawURL !== 'string') {
    return fallback;
  }
  const clean = rawURL.trim();
  if (!clean || /[\r\n\x00"'<>`()\\]/.test(clean)) {
    return fallback;
  }
  if (clean.startsWith('/assets/') || clean.startsWith('/api/covers/')) {
    if (clean.includes('..')) return fallback;
    if (clean.startsWith('/api/covers/') && !clean.toLowerCase().endsWith('.svg')) {
      const basePath = clean.split('?')[0];
      if (sizeMode === true || sizeMode === 'thumb') {
        return `${basePath}?thumb=1`;
      }
      if (sizeMode === '800' || sizeMode === 'hd') {
        return `${basePath}?size=800`;
      }
    }
    return clean;
  }
  // Solo aceptar URLs externas absolutas http(s) (bloquear rutas relativas arbitrarias como /api/player/...)
  if (!/^https?:\/\//i.test(clean)) {
    return fallback;
  }
  try {
    const parsed = new URL(clean);
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return parsed.href;
    }
  } catch (e) {
    return fallback;
  }
  return fallback;
}

// sanitizeThumbnailURL devuelve la URL de carátula con solicitud de miniatura optimizada (?thumb=1) para rejillas y listados.
export function sanitizeThumbnailURL(rawURL, fallback = DEFAULT_COVER_URL) {
  return sanitizeCoverURL(rawURL, fallback, 'thumb');
}

// sanitizeMediumCoverURL devuelve la URL de carátula optimizada a 800x800 (?size=800) para Now Playing y Detalle de Álbum.
export function sanitizeMediumCoverURL(rawURL, fallback = DEFAULT_COVER_URL) {
  return sanitizeCoverURL(rawURL, fallback, '800');
}

// safeGetStorage lee una clave de localStorage de forma segura en Safari privado o contextos sin almacenamiento.
export function safeGetStorage(key, fallback = null) {
  try {
    const val = window.localStorage.getItem(key);
    return val === null ? fallback : val;
  } catch (e) {
    return fallback;
  }
}

// safeSetStorage escribe una clave en localStorage absorbiendo QuotaExceededError o bloqueos de privacidad.
export function safeSetStorage(key, value) {
  try {
    window.localStorage.setItem(key, String(value));
    return true;
  } catch (e) {
    return false;
  }
}

// sanitizeHTTPSRedirectURL valida que una URL de acceso HTTPS devuelta por la API use exclusivamente esquema https:.
export function sanitizeHTTPSRedirectURL(rawURL) {
  if (!rawURL || typeof rawURL !== 'string') {
    return '';
  }
  try {
    const parsed = new URL(rawURL.trim(), window.location.origin);
    if (parsed.protocol === 'https:') {
      return parsed.href;
    }
  } catch (e) {
    return '';
  }
  return '';
}

// installImageFallbackListener sustituye manejadores onerror inline aplicando carátula, texto alternativo o contenedor hermano por defecto.
export function installImageFallbackListener() {
  if (window.__auraboxImgFallbackInstalled) return;
  window.__auraboxImgFallbackInstalled = true;

  document.addEventListener('error', (event) => {
    const target = event.target;
    if (!target || target.tagName !== 'IMG') return;
    if (target.dataset.fallbackApplied === '1') return;

    target.dataset.fallbackApplied = '1';

    if (target.dataset.fallbackHideNext === '1') {
      target.style.display = 'none';
      if (target.nextElementSibling) {
        target.nextElementSibling.style.display = 'flex';
      }
      return;
    }

    if (target.dataset.fallbackText && target.parentElement) {
      target.parentElement.textContent = target.dataset.fallbackText;
      return;
    }

    const fallback = target.dataset.fallback || DEFAULT_COVER_URL;
    target.src = fallback;
  }, true);
}

