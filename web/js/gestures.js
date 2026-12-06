// =====================================================================
// AuraBox - Touch Gestures Manager (Mobile-First Ergonomics)
// Swipe-Up, Swipe-Down, Swipe-Horizontal & Queue Drag-and-Drop
// =====================================================================

import { state, notifyListeners } from './state.js';
import { renderNowPlaying, optimisticNext, optimisticPrev } from './player.js';

// initGestures configura los detectores de gestos táctiles para el Mini-Player y Now Playing.
export function initGestures() {
  setupMiniPlayerGestures();
  setupNowPlayingGestures();
}

// setupMiniPlayerGestures gestiona Swipe-Up para desplegar y Swipe-Horizontal para saltar pista.
function setupMiniPlayerGestures() {
  const miniPlayer = document.getElementById('miniPlayer');
  if (!miniPlayer) return;

  let startX = 0;
  let startY = 0;
  let startTime = 0;

  miniPlayer.addEventListener('touchstart', (e) => {
    if (e.target.closest('button')) return; // Permitir pulsación directa en botones
    const touch = e.touches[0];
    startX = touch.clientX;
    startY = touch.clientY;
    startTime = Date.now();
  }, { passive: true });

  miniPlayer.addEventListener('touchend', (e) => {
    if (e.target.closest('button')) return;
    const touch = e.changedTouches[0];
    const diffX = touch.clientX - startX;
    const diffY = touch.clientY - startY;
    const elapsed = Date.now() - startTime;

    // Distinguir entre Tap, Swipe Vertical y Swipe Horizontal
    const absX = Math.abs(diffX);
    const absY = Math.abs(diffY);

    if (absX < 15 && absY < 15 && elapsed < 350) {
      // Tap simple -> Abrir Now Playing
      openNowPlaying();
      return;
    }

    // Swipe Up (deslizar hacia arriba al menos 40px)
    if (diffY < -40 && absY > absX) {
      openNowPlaying();
      return;
    }

    // Swipe Horizontal (deslizar izquierda o derecha al menos 50px; bloqueado en modo invitado de fiesta)
    if (absX > 50 && absX > absY && !document.body.classList.contains('party-guest')) {
      if (diffX < 0) {
        // Deslizar izquierda -> Pista siguiente
        triggerNextWithFeedback(miniPlayer);
      } else {
        // Deslizar derecha -> Pista anterior
        triggerPrevWithFeedback(miniPlayer);
      }
    }
  }, { passive: true });
}

// setupNowPlayingGestures gestiona el gesto Swipe-Down en el modal completo para cerrarlo.
function setupNowPlayingGestures() {
  const modal = document.getElementById('nowPlayingModal');
  const grabber = document.getElementById('npGrabber');
  if (!modal || !grabber) return;

  let startY = 0;
  let startScrollTop = 0;

  modal.addEventListener('touchstart', (e) => {
    // Si se desliza en scrubber, slider de volumen o letras, no cerrar
    if (e.target.closest('input') || e.target.closest('.np-lyrics-container')) return;
    startY = e.touches[0].clientY;
    startScrollTop = modal.scrollTop;
  }, { passive: true });

  modal.addEventListener('touchend', (e) => {
    if (e.target.closest('input') || e.target.closest('.np-lyrics-container')) return;
    if (startScrollTop > 2) return;
    const diffY = e.changedTouches[0].clientY - startY;
    // Deslizamiento hacia abajo significativo (> 70px)
    if (diffY > 70) {
      closeNowPlaying();
    }
  }, { passive: true });

  // Cerrar al pulsar el grabber superior directamente
  grabber.addEventListener('click', closeNowPlaying);
}

// openNowPlaying despliega la vista Now Playing a pantalla completa registrando estado en el historial del navegador.
export function openNowPlaying() {
  const modal = document.getElementById('nowPlayingModal');
  if (modal && !state.ui.isNowPlayingOpen) {
    modal.classList.add('open');
    state.ui.isNowPlayingOpen = true;
    if (window.history && typeof window.history.pushState === 'function') {
      try {
        window.history.pushState({ nowPlaying: true, tab: state.ui.activeTab }, '', `#now-playing`);
      } catch (e) {
        // Ignorar en contextos restringidos
      }
    }
    renderNowPlaying();
    notifyListeners('now_playing_toggled', true);
  }
}

// closeNowPlaying oculta el modal Now Playing y limpia la entrada #now-playing del historial sin salir de la app.
export function closeNowPlaying(fromPopState = false) {
  const modal = document.getElementById('nowPlayingModal');
  if (modal) {
    modal.classList.remove('open');
    state.ui.isNowPlayingOpen = false;
    if (!fromPopState && window.location.hash === '#now-playing' && window.history?.replaceState) {
      try {
        window.history.replaceState({ tab: state.ui.activeTab }, '', `#${state.ui.activeTab || 'library'}`);
      } catch (_) {}
    }
    notifyListeners('now_playing_toggled', false);
  }
}

// triggerNextWithFeedback dispara canción siguiente con animación y estado optimista en el mini-player.
function triggerNextWithFeedback(el) {
  el.style.transform = 'translateX(-20px)';
  el.style.opacity = '0.7';
  setTimeout(() => {
    el.style.transform = 'translateX(0)';
    el.style.opacity = '1';
  }, 180);
  optimisticNext();
}

// triggerPrevWithFeedback dispara canción anterior con animación y estado optimista en el mini-player.
function triggerPrevWithFeedback(el) {
  el.style.transform = 'translateX(20px)';
  el.style.opacity = '0.7';
  setTimeout(() => {
    el.style.transform = 'translateX(0)';
    el.style.opacity = '1';
  }, 180);
  optimisticPrev();
}

