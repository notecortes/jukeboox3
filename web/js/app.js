// =====================================================================
// AuraBox - Main Application Entry Point & SSE Event Listener
// Multi-Device Real-Time Synchronization (<50ms) & PWA Bootstrap
// =====================================================================

import * as api from './api.js';
import { state, updatePlayerState, updateQueueState, notifyListeners } from './state.js';
import { installImageFallbackListener } from './sanitize.js';
import { initPlayer, optimisticTogglePlay, optimisticNext, optimisticPrev, showToast } from './player.js';
import { initGestures, openNowPlaying, closeNowPlaying } from './gestures.js';
import { initQueue } from './queue.js';
import { initLyrics } from './lyrics.js';
import { initViews } from './views.js';
import { initVisualizer, setVisualizerAudible, syncVisualizerState, ensureAudioContextRunning } from './visualizer.js';

let syncRetryTimer = null;
let activeEventSource = null;
let sseReconnectTimer = null;
let sseRetryAttempt = 0;
let pageUnloading = false;

let streamDesired = false;
let streamReconnectTimer = null;
let streamStallWatchdog = null;
let streamRetryAttempt = 0;

// bootstrap inicializa todos los módulos, suscripción SSE y Service Worker.
document.addEventListener('DOMContentLoaded', () => {
  console.log('[AuraBox] Iniciando sistema de audio audiófilo...');

  installImageFallbackListener();
  initThemeToggle();
  initDockNavigation();
  initPlayer();
  initGestures();
  initQueue();
  initLyrics();
  initViews();
  initVisualizer();
  initWebStreamPlayer();
  initKeyboardShortcuts();
  initHistoryHandling();
  initLifecycleRecovery();

  // Establecer conexión bidireccional en tiempo real con Server-Sent Events
  connectSSE();

  // Registrar PWA Service Worker si es soportado
  registerServiceWorker();

  // Cargar estado inicial y cola con reintento automático si hubiera fallo transitorio
  syncPlayerAndQueue();
});

// closeSSEConnection cierra ordenadamente el canal SSE activo y limpia su temporizador.
function closeSSEConnection() {
  if (sseReconnectTimer) {
    clearTimeout(sseReconnectTimer);
    sseReconnectTimer = null;
  }
  if (activeEventSource) {
    activeEventSource.onopen = null;
    activeEventSource.onerror = null;
    activeEventSource.close();
    activeEventSource = null;
  }
}

// initLifecycleRecovery reconecta SSE y streaming web al despertar el dispositivo o recuperar red.
function initLifecycleRecovery() {
  const handleUnload = () => {
    pageUnloading = true;
    closeSSEConnection();
    clearStreamTimers();
  };

  window.addEventListener('pagehide', handleUnload);
  window.addEventListener('pageshow', (e) => {
    if (e.persisted) {
      pageUnloading = false;
      sseRetryAttempt = 0;
      connectSSE();
      if (streamDesired) {
        connectWebAudioStream();
      }
    }
  });

  window.addEventListener('online', () => {
    if (pageUnloading) return;
    if (!activeEventSource || activeEventSource.readyState === EventSource.CLOSED) {
      sseRetryAttempt = 0;
      connectSSE();
    } else {
      syncPlayerAndQueue();
    }
    if (streamDesired) {
      const audio = document.getElementById('webAudioPlayer');
      if (audio && (audio.error || audio.ended || audio.paused || audio.readyState < 2)) {
        connectWebAudioStream();
      }
    }
  });

  document.addEventListener('visibilitychange', () => {
    if (pageUnloading) return;

    if (document.visibilityState === 'hidden') {
      // Si la pantalla se apaga o pasa a segundo plano y no se está transmitiendo audio web al navegador,
      // cerramos la conexión SSE para ahorrar batería y evitar acumulación de eventos en el buffer TCP.
      if (!streamDesired) {
        closeSSEConnection();
      }
      return;
    }

    // Al volver a primer plano (pantalla encendida y visible)
    if (!activeEventSource || activeEventSource.readyState === EventSource.CLOSED) {
      sseRetryAttempt = 0;
      connectSSE();
    } else {
      syncPlayerAndQueue();
    }
    if (streamDesired && state.player.status === 'play') {
      const audio = document.getElementById('webAudioPlayer');
      if (audio && (audio.error || audio.ended || audio.paused || audio.readyState < 2)) {
        connectWebAudioStream();
      }
    }
  });
}

// syncPlayerAndQueue sincroniza estado y cola desde REST como respaldo ante reconexiones.
function syncPlayerAndQueue() {
  if (syncRetryTimer) {
    clearTimeout(syncRetryTimer);
    syncRetryTimer = null;
  }

  const scheduleRetry = () => {
    if (!syncRetryTimer) {
      syncRetryTimer = setTimeout(() => {
        syncRetryTimer = null;
        syncPlayerAndQueue();
      }, 2000);
    }
  };

  api.getStatus()
    .then((st) => {
      if (st) updatePlayerState(st);
    })
    .catch(() => {
      scheduleRetry();
    });

  api.getQueue()
    .then((res) => {
      if (res && res.queue) updateQueueState(res.queue);
    })
    .catch(() => {
      scheduleRetry();
    });
}

// connectSSE mantiene el canal de eventos en tiempo real con instancia única y backoff exponencial.
function connectSSE() {
  if (pageUnloading) {
    return;
  }

  closeSSEConnection();

  const evtSource = new EventSource('/api/events');
  activeEventSource = evtSource;

  evtSource.addEventListener('connected', () => {
    if (activeEventSource !== evtSource) return;
    sseRetryAttempt = 0;
    console.log('[SSE] Conexión en tiempo real activa (<50ms latencia)');
    document.getElementById('headerStatusDot')?.style.setProperty('background-color', 'var(--color-success)');
    syncPlayerAndQueue();
  });

  evtSource.addEventListener('player_state', (e) => {
    try {
      const data = JSON.parse(e.data);
      updatePlayerState(data);
    } catch (err) {
      console.error('[SSE] Error al procesar player_state:', err);
    }
  });

  evtSource.addEventListener('queue_update', (e) => {
    try {
      const data = JSON.parse(e.data);
      if (data && data.queue) {
        updateQueueState(data.queue);
      }
    } catch (err) {
      console.error('[SSE] Error al procesar queue_update:', err);
    }
  });

  evtSource.addEventListener('library_updated', (e) => {
    let payload = null;
    if (e && e.data) {
      try {
        payload = JSON.parse(e.data);
      } catch (err) {
        payload = null;
      }
    }
    notifyListeners('library_updated', payload);
  });

  evtSource.addEventListener('podcasts_updated', (e) => {
    let payload = null;
    if (e && e.data) {
      try {
        payload = JSON.parse(e.data);
      } catch (err) {
        payload = null;
      }
    }
    notifyListeners('podcasts_updated', payload);
  });

  evtSource.addEventListener('party_updated', (e) => {
    let payload = null;
    if (e && e.data) {
      try {
        payload = JSON.parse(e.data);
      } catch (err) {
        payload = null;
      }
    }
    notifyListeners('party_updated', payload);
  });

  evtSource.addEventListener('autoplay_triggered', (e) => {
    try {
      const data = JSON.parse(e.data);
      if (data && data.artist) {
        showToast(`📻 Radio Infinita: Continuando sesión con música similar a ${data.artist}`);
      }
    } catch (err) {
      console.error('[SSE] Error al procesar autoplay_triggered:', err);
    }
  });

  evtSource.onerror = () => {
    if (activeEventSource !== evtSource) return;
    document.getElementById('headerStatusDot')?.style.setProperty('background-color', 'var(--color-warning)');
    closeSSEConnection();
    if (pageUnloading) return;

    const delays = [1500, 3000, 5000, 8000, 10000];
    const waitMs = delays[Math.min(sseRetryAttempt, delays.length - 1)];
    sseRetryAttempt++;
    sseReconnectTimer = setTimeout(() => {
      sseReconnectTimer = null;
      connectSSE();
    }, waitMs);
  };
}

// activateDockTab cambia a la pestaña indicada actualizando el DOM y opcionalmente el historial del navegador.
function activateDockTab(targetTab, options = {}) {
  const { pushHistory = true } = options;
  const dockItems = document.querySelectorAll('.dock-item');
  const views = {
    library: document.getElementById('viewLibrary'),
    search: document.getElementById('viewSearch'),
    mixes: document.getElementById('viewMixes'),
    queue: document.getElementById('viewQueue'),
    settings: document.getElementById('viewSettings')
  };
  if (!views[targetTab]) return;

  dockItems.forEach((i) => i.classList.toggle('active', i.dataset.tab === targetTab));
  Object.keys(views).forEach((vKey) => {
    if (views[vKey]) {
      views[vKey].classList.toggle('active', vKey === targetTab);
    }
  });

  state.ui.activeTab = targetTab;
  if (pushHistory) {
    window.history.pushState({ tab: targetTab }, '', `#${targetTab}`);
  }
  notifyListeners('tab_changed', targetTab);
}

// initDockNavigation gestiona la conmutación ergonómica entre las 5 secciones principales.
function initDockNavigation() {
  const dockItems = document.querySelectorAll('.dock-item');

  dockItems.forEach((item) => {
    item.addEventListener('click', () => {
      activateDockTab(item.dataset.tab, { pushHistory: true });
    });
  });
}

// applyTheme aplica el tema ('dark' o 'light'), actualiza los botones de cabecera y ajustes, y persiste la preferencia.
function applyTheme(theme, notify = false) {
  const normalized = (theme === 'light') ? 'light' : 'dark';
  document.documentElement.setAttribute('data-theme', normalized);
  try {
    localStorage.setItem('aurabox_theme', normalized);
  } catch (err) {
    console.warn('[Theme] No se pudo guardar preferencia en localStorage:', err);
  }

  // Actualizar meta theme-color para la barra del navegador
  const metaTheme = document.querySelector('meta[name="theme-color"]');
  if (metaTheme) {
    metaTheme.setAttribute('content', normalized === 'light' ? '#f8fafc' : '#090a0f');
  }

  // Actualizar icono en el botón de la cabecera (muestra el objetivo al pulsar)
  const iconSpan = document.getElementById('themeToggleIcon');
  if (iconSpan) {
    iconSpan.textContent = normalized === 'light' ? '🌙' : '☀️';
  }
  const btnToggle = document.getElementById('btnThemeToggle');
  if (btnToggle) {
    btnToggle.title = normalized === 'light'
      ? 'Cambiar a Modo Oscuro (Obsidian Acoustic OLED)'
      : 'Cambiar a Modo Claro (Brushed Studio Hardware)';
  }

  // Sincronizar tarjetas en Ajustes si están presentes
  const optDark = document.getElementById('themeOptDark');
  const optLight = document.getElementById('themeOptLight');
  if (optDark) optDark.classList.toggle('active', normalized === 'dark');
  if (optLight) optLight.classList.toggle('active', normalized === 'light');

  if (notify) {
    const label = normalized === 'light' ? 'Modo Claro (Brushed Studio)' : 'Modo Oscuro (Obsidian Acoustic)';
    showToast(`Tema activo: ${label}`);
  }
}

// applyUltraLiteMode activa o desactiva los desenfoques GPU y animaciones del espectro para Raspberry Pi o tablets antiguas.
function applyUltraLiteMode(enabled, notify = false) {
  const isLite = Boolean(enabled);
  if (isLite) {
    document.documentElement.setAttribute('data-lite', 'true');
  } else {
    document.documentElement.removeAttribute('data-lite');
  }
  try {
    localStorage.setItem('aurabox_ultra_lite', isLite ? 'true' : 'false');
  } catch (err) {
    console.warn('[Theme] No se pudo guardar aurabox_ultra_lite:', err);
  }
  const chk = document.getElementById('settingUltraLite');
  if (chk) {
    chk.checked = isLite;
  }
  notifyListeners('ultra_lite_changed', isLite);
  if (notify) {
    showToast(isLite ? 'Modo Ultra-Ligero activado (máxima fluidez)' : 'Modo Ultra-Ligero desactivado');
  }
}

// initThemeToggle inicializa la detección y los escuchadores del conmutador de tema claro/oscuro y modo ultra-ligero.
function initThemeToggle() {
  const currentTheme = document.documentElement.getAttribute('data-theme') || 'dark';
  applyTheme(currentTheme, false);

  let savedLite = false;
  try {
    savedLite = (localStorage.getItem('aurabox_ultra_lite') === 'true');
  } catch (_) {}
  applyUltraLiteMode(savedLite, false);

  const chkLite = document.getElementById('settingUltraLite');
  if (chkLite) {
    chkLite.addEventListener('change', () => applyUltraLiteMode(chkLite.checked, true));
  }

  const btnToggle = document.getElementById('btnThemeToggle');
  if (btnToggle) {
    btnToggle.addEventListener('click', () => {
      const active = document.documentElement.getAttribute('data-theme') || 'dark';
      const next = (active === 'light') ? 'dark' : 'light';
      applyTheme(next, true);
    });
  }

  const optDark = document.getElementById('themeOptDark');
  if (optDark) {
    optDark.addEventListener('click', () => applyTheme('dark', true));
  }

  const optLight = document.getElementById('themeOptLight');
  if (optLight) {
    optLight.addEventListener('click', () => applyTheme('light', true));
  }
}

// initHistoryHandling evita que el botón atrás de Android / iOS cierre la PWA accidentalmente.
function initHistoryHandling() {
  window.addEventListener('popstate', (e) => {
    // Si Now Playing está abierto, cerrarlo en lugar de salir
    if (state.ui.isNowPlayingOpen) {
      closeNowPlaying(true);
      return;
    }

    // Si hay una vista de detalle abierta (álbum o artista), volver a la lista anterior preservando scroll
    if (state.ui.detailView && (!e.state || !e.state.detail || e.state.detail !== state.ui.detailView.type)) {
      notifyListeners('navigate_back_detail', e.state || null);
      return;
    }

    if (e.state && e.state.tab) {
      activateDockTab(e.state.tab, { pushHistory: false });
    }
  });
}

let preMuteVolume = null;

// toggleShortcutsModal abre o cierra la ventana de ayuda con la guía de atajos de teclado y mando a distancia.
export function toggleShortcutsModal(forceState = null) {
  const modal = document.getElementById('shortcutsModal');
  if (!modal) return;
  const shouldOpen = (forceState !== null) ? Boolean(forceState) : modal.classList.contains('hidden');
  modal.classList.toggle('hidden', !shouldOpen);
}

// initKeyboardShortcuts habilita controles desde teclado físico, mandos multimedia y control remoto por infrarrojos.
function initKeyboardShortcuts() {
  document.getElementById('btnCloseShortcuts')?.addEventListener('click', () => {
    toggleShortcutsModal(false);
  });
  document.getElementById('btnDesktopShortcuts')?.addEventListener('click', () => {
    toggleShortcutsModal(true);
  });
  const modal = document.getElementById('shortcutsModal');
  if (modal) {
    modal.addEventListener('click', (e) => {
      if (e.target === modal) toggleShortcutsModal(false);
    });
  }

  window.addEventListener('keydown', (e) => {
    // 1. Atajo universal Cmd+K / Ctrl+K para abrir buscador omnibox
    if ((e.key === 'k' || e.key === 'K') && (e.metaKey || e.ctrlKey)) {
      e.preventDefault();
      activateDockTab('search');
      setTimeout(() => {
        const input = document.getElementById('searchInput');
        if (input) {
          input.focus();
          input.select();
        }
      }, 50);
      return;
    }

    // 2. Tecla Escape: deseleccionar campos o cerrar modales activos
    if (e.key === 'Escape') {
      const shortcutsModal = document.getElementById('shortcutsModal');
      if (shortcutsModal && !shortcutsModal.classList.contains('hidden')) {
        e.preventDefault();
        toggleShortcutsModal(false);
        return;
      }
      const editorModal = document.getElementById('albumEditorModal');
      if (editorModal && editorModal.classList.contains('active')) {
        e.preventDefault();
        editorModal.classList.remove('active');
        return;
      }
      const npModal = document.getElementById('nowPlayingModal');
      if (npModal && npModal.classList.contains('open')) {
        e.preventDefault();
        closeNowPlaying();
        return;
      }
      const cMenu = document.getElementById('contextMenuModal');
      if (cMenu && cMenu.classList.contains('active')) {
        e.preventDefault();
        cMenu.classList.remove('active');
        return;
      }
      if (e.target && typeof e.target.blur === 'function') {
        e.target.blur();
      }
      return;
    }

    // 2b. Teclas multimedia dedicadas de teclados (Logitech MediaPlayPause, Next, Prev, Stop)
    const mediaKey = e.key || e.code;
    if (
      mediaKey === 'MediaPlayPause' ||
      mediaKey === 'MediaPlay' ||
      mediaKey === 'MediaPause' ||
      mediaKey === 'MediaStop' ||
      mediaKey === 'MediaTrackNext' ||
      mediaKey === 'MediaTrackPrevious'
    ) {
      if (document.body.classList.contains('party-guest')) return;
      e.preventDefault();
      if (mediaKey === 'MediaPlayPause') {
        optimisticTogglePlay();
      } else if (mediaKey === 'MediaPlay') {
        if (state.player.status !== 'play') optimisticTogglePlay();
      } else if (mediaKey === 'MediaPause' || mediaKey === 'MediaStop') {
        if (state.player.status === 'play') optimisticTogglePlay();
      } else if (mediaKey === 'MediaTrackNext') {
        optimisticNext();
      } else if (mediaKey === 'MediaTrackPrevious') {
        optimisticPrev();
      }
      return;
    }

    // 3. Ignorar atajos cuando el foco está en un campo editable o hay teclas modificadoras activas
    if (e.ctrlKey || e.metaKey || e.altKey) {
      return;
    }
    const tag = (e.target?.tagName || '').toUpperCase();
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || e.target?.isContentEditable) {
      return;
    }

    // 4. Mapeo completo de controles de reproducción y volumen
    switch (e.key) {
      case ' ':
      case 'Spacebar':
        if (tag === 'BUTTON' || tag === 'A') return;
        e.preventDefault();
        api.toggle();
        break;

      case 'k':
      case 'K':
        if (!e.metaKey && !e.ctrlKey) {
          e.preventDefault();
          api.next();
        }
        break;

      case 'j':
      case 'J':
        e.preventDefault();
        api.prev();
        break;

      case 'ArrowRight':
        e.preventDefault();
        api.next();
        break;

      case 'ArrowLeft':
        e.preventDefault();
        api.prev();
        break;

      case '+':
      case '=':
      case 'ArrowUp':
        e.preventDefault();
        api.stepVolume(5);
        break;

      case '-':
      case '_':
      case 'ArrowDown':
        e.preventDefault();
        api.stepVolume(-5);
        break;

      case 'm':
      case 'M': {
        e.preventDefault();
        const currentVol = Number(state.player.volume) || 0;
        if (currentVol > 0) {
          preMuteVolume = currentVol;
          api.setVolume(0);
          showToast('Silenciado (Mute)');
        } else {
          const restoreVol = preMuteVolume && preMuteVolume > 0 ? preMuteVolume : 40;
          preMuteVolume = null;
          api.setVolume(restoreVol);
          showToast(`Volumen restaurado: ${restoreVol}%`);
        }
        break;
      }

      case 'f':
      case 'F': {
        e.preventDefault();
        const npModal = document.getElementById('nowPlayingModal');
        if (npModal?.classList.contains('open')) {
          closeNowPlaying();
        } else {
          openNowPlaying();
        }
        break;
      }

      case 'l':
      case 'L': {
        e.preventDefault();
        const npModal = document.getElementById('nowPlayingModal');
        if (!npModal?.classList.contains('open')) {
          openNowPlaying();
        }
        const btnLyrics = document.getElementById('npBtnLyrics') || document.getElementById('npBadgeLyrics');
        if (btnLyrics) btnLyrics.click();
        break;
      }

      case 's':
      case 'S': {
        e.preventDefault();
        const btnShuffle = document.getElementById('npBtnShuffle');
        if (btnShuffle) {
          btnShuffle.click();
        } else {
          api.shuffleQueue().then(() => showToast('Cola barajada')).catch(() => {});
        }
        break;
      }

      case 'r':
      case 'R': {
        e.preventDefault();
        const btnRepeat = document.getElementById('npBtnRepeat');
        if (btnRepeat) {
          btnRepeat.click();
        }
        break;
      }

      case '?':
        e.preventDefault();
        toggleShortcutsModal();
        break;
    }
  });
}

// clearStreamTimers cancela cualquier temporizador activo de reconexión o bloqueo del audio web.
function clearStreamTimers() {
  if (streamReconnectTimer) {
    clearTimeout(streamReconnectTimer);
    streamReconnectTimer = null;
  }
  if (streamStallWatchdog) {
    clearTimeout(streamStallWatchdog);
    streamStallWatchdog = null;
  }
}

// updateWebStreamUI actualiza apariencia y texto del botón de escucha directa en el móvil.
function updateWebStreamUI(mode, labelOverride = '') {
  const btn = document.getElementById('btnToggleWebStream');
  const btnText = document.getElementById('streamButtonText');
  const icon = document.getElementById('streamIndicatorIcon');
  if (!btn) return;

  switch (mode) {
    case 'playing':
      btn.style.background = 'var(--accent)';
      if (btnText) btnText.textContent = labelOverride || 'En Vivo';
      if (icon) icon.textContent = '🔊';
      break;
    case 'connecting':
      btn.style.background = 'rgba(99, 102, 241, 0.4)';
      if (btnText) btnText.textContent = labelOverride || 'Conectando...';
      if (icon) icon.textContent = '⏳';
      break;
    case 'reconnecting':
      btn.style.background = 'rgba(245, 158, 11, 0.35)';
      if (btnText) btnText.textContent = labelOverride || 'Reconectando...';
      if (icon) icon.textContent = '🔄';
      break;
    default:
      btn.style.background = 'rgba(255, 255, 255, 0.08)';
      if (btnText) btnText.textContent = 'Móvil';
      if (icon) icon.textContent = '📻';
      break;
  }
}

// stopWebAudioStream detiene el reproductor HTML5 y retira el atributo src sin provocar peticiones a '/'.
function stopWebAudioStream() {
  const audio = document.getElementById('webAudioPlayer');
  streamDesired = false;
  setVisualizerAudible(false);
  streamRetryAttempt = 0;
  clearStreamTimers();

  if (audio) {
    audio.pause();
    audio.removeAttribute('src');
    audio.load();
  }
  updateWebStreamUI('idle');
  syncVisualizerState();
}

// scheduleWebStreamReconnect programa un reintento escalonado tras un corte temporal del stream web.
function scheduleWebStreamReconnect() {
  if (!streamDesired || pageUnloading || streamReconnectTimer) {
    return;
  }
  if (typeof navigator !== 'undefined' && navigator.onLine === false) {
    updateWebStreamUI('reconnecting');
    return;
  }

  const delays = [1500, 3000, 5000, 8000];
  const waitMs = delays[Math.min(streamRetryAttempt, delays.length - 1)];
  streamRetryAttempt++;
  updateWebStreamUI('reconnecting');

  streamReconnectTimer = setTimeout(() => {
    streamReconnectTimer = null;
    if (streamDesired && !pageUnloading) {
      connectWebAudioStream();
    }
  }, waitMs);
}

// startStreamStallWatchdog vigila si el flujo MP3 queda congelado y recicla la conexión si no avanza.
function startStreamStallWatchdog() {
  const audio = document.getElementById('webAudioPlayer');
  if (!audio || !streamDesired || streamStallWatchdog) {
    return;
  }

  const snapshotTime = audio.currentTime || 0;
  streamStallWatchdog = setTimeout(() => {
    streamStallWatchdog = null;
    if (!streamDesired || pageUnloading) {
      return;
    }
    const stillStuck = audio.paused || (audio.currentTime <= snapshotTime + 0.05 && audio.readyState < 3);
    if (stillStuck && state.player.status === 'play') {
      console.warn('[Stream] Flujo bloqueado detectado por watchdog, reciclando conexión...');
      connectWebAudioStream();
    }
  }, 12000);
}

// connectWebAudioStream abre el flujo seguro /api/stream mediante proxy interno con respaldo automático.
function connectWebAudioStream() {
  const audio = document.getElementById('webAudioPlayer');
  if (!audio) return;

  clearStreamTimers();
  streamDesired = true;
  setVisualizerAudible(true);
  ensureAudioContextRunning();
  updateWebStreamUI('connecting');

  audio.src = `/api/stream?_t=${Date.now()}`;
  audio.load();

  const playPromise = audio.play();
  if (playPromise === undefined) {
    return;
  }

  playPromise.then(() => {
    streamRetryAttempt = 0;
    updateWebStreamUI('playing');
  }).catch((err) => {
    if (!streamDesired || pageUnloading) {
      return;
    }
    if (err && err.name === 'AbortError') {
      return;
    }
    if (err && err.name === 'NotAllowedError') {
      console.warn('[Stream] Reproducción bloqueada por política del navegador:', err);
      stopWebAudioStream();
      showToast('Pulsa de nuevo en Móvil para activar el audio');
      return;
    }

    console.warn('[Stream] Corte o error de conexión en audio web, reintentando:', err);
    scheduleWebStreamReconnect();
  });
}

// initWebStreamPlayer permite escuchar el audio del reproductor directamente en el móvil con autorecuperación.
function initWebStreamPlayer() {
  const btn = document.getElementById('btnToggleWebStream');
  const audio = document.getElementById('webAudioPlayer');
  if (!btn || !audio) return;

  audio.addEventListener('playing', () => {
    if (!streamDesired) return;
    streamRetryAttempt = 0;
    clearStreamTimers();
    updateWebStreamUI('playing', 'En Vivo');
  });

  audio.addEventListener('timeupdate', () => {
    if (streamStallWatchdog) {
      clearTimeout(streamStallWatchdog);
      streamStallWatchdog = null;
    }
  });

  audio.addEventListener('waiting', () => {
    if (streamDesired && !pageUnloading) {
      startStreamStallWatchdog();
    }
  });

  audio.addEventListener('stalled', () => {
    if (streamDesired && !pageUnloading) {
      startStreamStallWatchdog();
    }
  });

  audio.addEventListener('ended', () => {
    if (!streamDesired || pageUnloading || !audio.hasAttribute('src')) return;
    console.warn('[Stream] Flujo finalizado inesperadamente, reconectando...');
    scheduleWebStreamReconnect();
  });

  audio.addEventListener('error', () => {
    if (!streamDesired || pageUnloading || !audio.hasAttribute('src')) return;
    console.warn('[Stream] Error en flujo de audio web, programando reconexión...');
    scheduleWebStreamReconnect();
  });

  btn.addEventListener('click', () => {
    ensureAudioContextRunning();
    if (streamDesired) {
      stopWebAudioStream();
    } else {
      connectWebAudioStream();
    }
  });
}

// registerServiceWorker instala el Service Worker de forma segura sin recargas en bucle ni cortes de SSE.
function registerServiceWorker() {
  if ('serviceWorker' in navigator) {
    // Si existieran registros obsoletos con query string '?v=', desregistrarlos ordenadamente
    navigator.serviceWorker.getRegistrations().then((regs) => {
      regs.forEach((reg) => {
        const scriptURL = reg.active?.scriptURL || reg.waiting?.scriptURL || reg.installing?.scriptURL || '';
        if (scriptURL.includes('?v=')) {
          reg.unregister();
        }
      });
    }).catch(() => {});

    navigator.serviceWorker.register('/sw.js').then((reg) => {
      // Comprobar actualización silenciosa en segundo plano sin interrumpir reproducción
      reg.update().catch(() => {});
    }).catch((err) => {
      console.warn('[PWA] Service Worker no registrado:', err);
    });
  }
}

