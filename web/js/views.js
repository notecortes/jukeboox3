// =====================================================================
// AuraBox - Views, Catalogs, A-Z Index & Context Menu Controller
// Album Grids, Artists, Search, Smart Mix Generator & Settings
// =====================================================================

import * as api from './api.js';
import { state, subscribe, notifyListeners, updatePlayerState, updateQueueState } from './state.js';
import { escapeHtml, sanitizeCoverURL, sanitizeThumbnailURL, sanitizeMediumCoverURL, sanitizeHTTPSRedirectURL, safeGetStorage, safeSetStorage } from './sanitize.js';
import { formatTime, renderSleepTimerUI, showToast, parseDSPBands, formatEQPresetString, renderEQSliders, syncSettingsAudioControls } from './player.js';
import { openNowPlaying } from './gestures.js';
import { renderQRCodeSVG } from './qr.js';

// debounce retrasa la ejecución de una función para no sobrecargar el hilo UI con entradas continuas.
function debounce(fn, wait = 150) {
  let timeout;
  return function (...args) {
    clearTimeout(timeout);
    timeout = setTimeout(() => fn.apply(this, args), wait);
  };
}

// Estado reactivo de selección múltiple y vistas de biblioteca
let isSelectingAlbums = false;
let selectedAlbumIds = new Set();
let albumViewMode = safeGetStorage('aurabox_album_view', 'grid-4') || 'grid-4'; // 'grid-4' | 'grid-3' | 'list'
let albumSortBy = safeGetStorage('aurabox_album_sort', 'title') || 'title'; // 'title' | 'year' | 'recent' | 'tracks' | 'plays'
let includeAllAlbums = safeGetStorage('aurabox_include_all_albums') === 'true';
let albumQualityFilter = 'all'; // 'all' | 'flac' | 'hires' | 'mp3' | 'unplayed' | 'top'
let albumDecadeFilter = 'all';  // 'all' | '2020' | '2010' | '2000' | '1990' | '1980' | '1970' | 'classic'
let statsSelectedDays = 0;      // 0 = todo el historial, 7, 30
let genreColumnsMode = safeGetStorage('aurabox_genre_columns', '2') || '2'; // '1' | '2' | '3' | '4'

// triggerFileDownload inicia la descarga de un archivo (M3U8/OPML) sin navegar ni cerrar la conexión SSE activa.
function triggerFileDownload(url, fallbackFilename = '') {
  const link = document.createElement('a');
  link.href = url;
  link.download = fallbackFilename;
  link.rel = 'noopener';
  link.style.display = 'none';
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
}
let genreFilterQuery = '';
let cachedGenresData = null;
let albumFilterQuery = '';
let artistFilterQuery = '';
let recentMode = 'added';
const savedScrollTop = { albums: 0, artists: 0, artistDetail: 0, genres: 0, genreDetail: 0 };
let preservedAlbumsRenderLimit = 48;
let radioFilterQuery = '';
let radioGenreFilter = 'Todos';
let cachedRadios = [];
let hasLoadedRadios = false;
let isGeneratingMix = false;
let outputSwitchInFlight = false;
let outputRefreshInFlight = false;
let dspSwitchInFlight = false;
let lastDiagnosticsFetchAt = 0;
let cachedDiagnostics = null;
let isLoadingLibrary = false;
let pendingLibraryReload = null;
let lastProgressiveFetchAt = 0;
let activeAlbumsObserver = null;
let artistsLoadPromise = null;

// saveScrollPosition guarda el desplazamiento actual del contenedor principal bajo una clave de vista.
function saveScrollPosition(key) {
  const mainEl = document.querySelector('.main-content');
  if (mainEl && key) {
    savedScrollTop[key] = mainEl.scrollTop || 0;
  }
}

// restoreScrollPosition recupera el desplazamiento guardado al volver desde una vista de detalle.
function restoreScrollPosition(key) {
  const targetTop = savedScrollTop[key] || 0;
  if (targetTop <= 0) return;
  requestAnimationFrame(() => {
    const mainEl = document.querySelector('.main-content');
    if (mainEl) mainEl.scrollTop = targetTop;
  });
}

// isActiveTextInput indica si el usuario está escribiendo actualmente en cualquier caja de texto o selector editable.
function isActiveTextInput(el) {
  if (!el || !el.tagName) return false;
  const tag = el.tagName.toUpperCase();
  if (tag === 'TEXTAREA' || tag === 'SELECT' || el.isContentEditable) return true;
  if (tag === 'INPUT') {
    const type = (el.type || 'text').toLowerCase();
    return type !== 'checkbox' && type !== 'radio' && type !== 'range' && type !== 'button' && type !== 'submit';
  }
  return false;
}

// shouldDeferLibraryRender comprueba si el usuario interactúa con una vista que no conviene sobrescribir durante un escaneo progresivo.
function shouldDeferLibraryRender(isScanning = false) {
  if (isSelectingAlbums) return true;
  if (document.getElementById('albumTracksList') !== null) return true;
  if (document.getElementById('artistDetailView') !== null) return true;
  if (document.getElementById('genreDetailView') !== null) return true;
  if (state.ui.activeSubTab === 'folders') return true;
  if (isActiveTextInput(document.activeElement)) return true;
  if (isScanning) {
    const mainEl = document.querySelector('.main-content');
    if (mainEl && mainEl.scrollTop > 120) return true;
  }
  return false;
}

// switchToLibrarySubTab cambia a Biblioteca y activa la sub-pestaña indicada sin perder sincronización visual.
function switchToLibrarySubTab(subtab) {
  document.querySelectorAll('.dock-item').forEach((item) => {
    item.classList.toggle('active', item.dataset.tab === 'library');
  });
  const views = ['viewLibrary', 'viewSearch', 'viewMixes', 'viewQueue', 'viewSettings'];
  views.forEach((id) => {
    const el = document.getElementById(id);
    if (el) el.classList.toggle('active', id === 'viewLibrary');
  });
  state.ui.activeTab = 'library';
  state.ui.activeSubTab = subtab;
  document.querySelectorAll('.sub-tab-btn').forEach((btn) => {
    btn.classList.toggle('active', btn.dataset.subtab === subtab);
  });
}

let outputsRenderFramePending = false;

// scheduleOutputsRender agrupa el renderizado de salidas de audio en el siguiente cuadro de animación para no bloquear el hilo principal.
function scheduleOutputsRender() {
  if (outputsRenderFramePending) return;
  if (document.visibilityState === 'hidden') return;
  outputsRenderFramePending = true;
  requestAnimationFrame(() => {
    outputsRenderFramePending = false;
    renderAudioOutputs();
  });
}

// initViews inicializa sub-pestañas, índice A-Z, buscador y panel de ajustes.
export function initViews() {
  bindSubTabs();
  bindAZIndex();
  bindSearch();
  bindSmartMixView();
  bindSettingsView();
  bindContextMenu();
  bindMultiSelectBar();

  // Cargar catálogo inicial
  loadLibraryData();

  const debouncedLibraryRefresh = debounce((payload) => {
    const isScanning = Boolean(payload && payload.scanning === true);
    const isFinalUpdate = (!payload || payload.scanning === false);
    const now = Date.now();
    // Si ya hay catálogo visible en pantalla, espaciar refrescos intermedios durante escaneos largos
    if (isScanning && state.library.albums.length >= 50 && now - lastProgressiveFetchAt < 10000) {
      return;
    }
    lastProgressiveFetchAt = now;
    loadLibraryData({ skipRender: shouldDeferLibraryRender(isScanning) });
    if (isFinalUpdate) {
      showToast('Biblioteca musical actualizada');
    }
  }, 800);

  subscribe((event, payload) => {
    if (event === 'library_updated') {
      debouncedLibraryRefresh(payload);
    } else if (event === 'podcasts_updated') {
      hasLoadedPodcasts = false;
      if (state.ui.activeSubTab === 'podcasts' && !isActiveTextInput(document.activeElement)) {
        if (state.ui.detailView && state.ui.detailView.type === 'podcast') {
          openPodcastDetail(state.ui.detailView.id);
        } else {
          renderPodcastsView(document.getElementById('libraryContent'), true);
        }
      }
    } else if (event === 'playlists_updated') {
      hasLoadedPlaylists = false;
      if (state.ui.activeSubTab === 'playlists' && !isActiveTextInput(document.activeElement)) {
        if (state.ui.detailView && state.ui.detailView.type === 'playlist') {
          openPlaylistDetail(state.ui.detailView.id);
        } else {
          renderPlaylistsView(document.getElementById('libraryContent'), true);
        }
      }
    } else if (event === 'player_updated') {
      scheduleOutputsRender();
    } else if (event === 'trigger_artist_mix' && payload) {
      triggerSmartMix(payload);
    } else if (event === 'navigate_to_artist' && payload) {
      switchToLibrarySubTab('artists');
      openArtistDetail(payload);
    } else if (event === 'navigate_back_detail') {
      navigateBackFromDetail();
    } else if (event === 'tab_changed' && payload === 'mixes') {
      ensureArtistsLoaded().catch(() => {});
    }
  });

  initPartyGuestMode();
  window.addEventListener('aurabox:pin-required', () => openAdminPinModal('unlock'));

  // Al volver a ser visible la pantalla, sincronizar salidas de audio
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      scheduleOutputsRender();
    }
  });
}

// ensureArtistsLoaded descarga bajo demanda el catálogo de artistas la primera vez que se necesita (ahorra 460 KB en arranque).
async function ensureArtistsLoaded(force = false) {
  if (!force && Array.isArray(state.library.artists) && state.library.artists.length > 0) {
    return state.library.artists;
  }
  if (artistsLoadPromise) return artistsLoadPromise;
  artistsLoadPromise = api.getLibraryArtists()
    .then((artists) => {
      state.library.artists = artists || [];
      populateSmartMixArtists();
      return state.library.artists;
    })
    .finally(() => {
      artistsLoadPromise = null;
    });
  return artistsLoadPromise;
}

// loadLibraryData descarga álbumes, recientes y temáticas offline desde la API Go (artistas bajo demanda) sin solapamientos.
export async function loadLibraryData(options = {}) {
  const { skipRender = false } = options;
  if (isLoadingLibrary) {
    const prevSkip = pendingLibraryReload ? pendingLibraryReload.skipRender : true;
    pendingLibraryReload = { skipRender: Boolean(prevSkip && skipRender) };
    return;
  }
  isLoadingLibrary = true;
  try {
    const [albums, recent, themes] = await Promise.all([
      api.getLibraryAlbums(includeAllAlbums),
      api.getLibraryRecent(30, recentMode),
      api.getSmartMixThemes().catch(() => [])
    ]);
    state.library.albums = albums || [];
    state.library.recentTracks = recent || [];
    state.library.themes = themes || [];
    cachedGenresData = null;
    if (state.ui.activeSubTab === 'artists' || state.ui.activeTab === 'mixes') {
      await ensureArtistsLoaded(true).catch(() => {});
    }

    if (!skipRender) {
      renderActiveSubTab();
    }
    populateSmartMixThemes();
  } catch (err) {
    console.error('[Views] Error al cargar biblioteca:', err);
  } finally {
    isLoadingLibrary = false;
    if (pendingLibraryReload) {
      const nextOpts = pendingLibraryReload;
      pendingLibraryReload = null;
      loadLibraryData(nextOpts);
    }
  }
}

// bindSubTabs gestiona la navegación entre Álbumes, Artistas, Recientes y Carpetas.
function bindSubTabs() {
  const tabs = document.querySelectorAll('.sub-tab-btn');
  tabs.forEach((tab) => {
    tab.addEventListener('click', () => {
      tabs.forEach((t) => t.classList.remove('active'));
      tab.classList.add('active');
      state.ui.detailView = null;
      state.ui.activeSubTab = tab.dataset.subtab;
      renderActiveSubTab();
    });
  });
}

// renderActiveSubTab dibuja la vista correspondiente a la sub-pestaña activa.
function renderActiveSubTab(restoreScrollKey = '') {
  const container = document.getElementById('libraryContent');
  if (!container) return;

  state.ui.detailView = null;

  switch (state.ui.activeSubTab) {
    case 'albums':
      renderAlbumsGrid(container, restoreScrollKey === 'albums');
      break;
    case 'artists':
      renderArtistsList(container, restoreScrollKey === 'artists');
      break;
    case 'genres':
      renderGenresView(container, restoreScrollKey === 'genres');
      break;
    case 'recent':
      renderRecentTracks(container);
      break;
    case 'favorites':
      renderFavoritesView(container);
      break;
    case 'playlists':
      renderPlaylistsView(container);
      break;
    case 'radios':
      renderRadiosView(container);
      break;
    case 'podcasts':
      renderPodcastsView(container);
      break;
    case 'folders':
      renderFolderBrowser(container, '');
      break;
    case 'stats':
      renderStatsView(container);
      break;
  }
}

// navigateBackFromDetail cierra la ficha actual de álbum, artista o género restaurando la vista previa y su scroll.
function navigateBackFromDetail() {
  const detail = state.ui.detailView;
  if (!detail) {
    renderActiveSubTab();
    return;
  }
  if (detail.type === 'podcast') {
    state.ui.detailView = null;
    state.ui.activeSubTab = 'podcasts';
    renderActiveSubTab();
    return;
  }
  if (detail.type === 'playlist') {
    state.ui.detailView = null;
    state.ui.activeSubTab = 'playlists';
    renderActiveSubTab();
    return;
  }
  if (detail.type === 'album' && detail.backContext?.type === 'artist' && detail.backContext.name) {
    openArtistDetail(detail.backContext.name, { restoreScroll: true, skipPush: true });
    return;
  }
  if (detail.type === 'album' && detail.backContext?.type === 'genre' && detail.backContext.catValue) {
    openGenreDetail(detail.backContext.catType, detail.backContext.catValue, detail.backContext.label, { restoreScroll: true, skipPush: true });
    return;
  }
  const restoreKey = detail.type === 'artist' ? 'artists' : (detail.type === 'genre' ? 'genres' : 'albums');
  state.ui.detailView = null;
  renderActiveSubTab(restoreKey);
}

// cleanDisplayAlbumTitle simplifica nombres cargados de etiquetas técnicas para la interfaz.
function cleanDisplayAlbumTitle(raw) {
  if (!raw) return 'Álbum';
  return raw
    .replace(/\[(?:FLAC|PMEDIA|Lossless|Hunter|FRG|320kbps|24Bit[^\s]*|[^\]]*)\]/gi, '')
    .replace(/\((?:19|20)\d{2}[^)]*\)/gi, '')
    .replace(/⭐️/g, '')
    .trim();
}

// resolveItemYear devuelve el año o rango de años representativo ("1975" o "1973–1991") para discos, pistas o carpetas.
function resolveItemYear(item, fallbackText = '') {
  if (!item) return '';
  const y = Number(item.year || 0);
  const yMin = Number(item.year_min || 0);
  const yMax = Number(item.year_max || 0);
  if (yMin > 0 && yMax > yMin) {
    return `${yMin}–${yMax}`;
  }
  if (y > 0) {
    return String(y);
  }
  if (yMax > 0) {
    return String(yMax);
  }
  if (fallbackText) {
    const match = String(fallbackText).match(/(?:^|[\s(\[-])((?:19|20)\d{2})(?=$|[\s)\]-])/);
    if (match) return match[1];
  }
  return '';
}

// renderTitleWithYearHtml genera el título junto al año de publicación evitando que el truncado oculte el año.
function renderTitleWithYearHtml(displayTitle, yearLabel) {
  const safeTitle = escapeHtml(displayTitle);
  if (!yearLabel) {
    return `<span class="title-text">${safeTitle}</span>`;
  }
  return `<span class="title-text">${safeTitle}</span><span class="title-year-tag">${escapeHtml(yearLabel)}</span>`;
}

// sortAlbums ordena el catálogo de álbumes según el criterio seleccionado por el usuario.
function sortAlbums(albums, mode) {
  const copy = [...albums];
  switch (mode) {
    case 'year':
      return copy.sort((a, b) => (b.year || 0) - (a.year || 0) || (a.title || '').localeCompare(b.title || '', 'es'));
    case 'recent':
      return copy.sort((a, b) => (b.added_seq || 0) - (a.added_seq || 0) || (b.id || 0) - (a.id || 0));
    case 'tracks':
      return copy.sort((a, b) => (b.track_count || 0) - (a.track_count || 0) || (a.title || '').localeCompare(b.title || '', 'es'));
    case 'plays':
      return copy.sort((a, b) => (b.play_count || 0) - (a.play_count || 0) || (a.title || '').localeCompare(b.title || '', 'es'));
    default:
      return copy.sort((a, b) => (a.title || '').localeCompare(b.title || '', 'es'));
  }
}

// getVisibleAlbums devuelve los álbumes filtrados (texto, formato Hi-Res, escuchas y década) y ordenados.
function getVisibleAlbums() {
  let albums = includeAllAlbums
    ? [...(state.library.albums || [])]
    : (state.library.albums || []).filter(a => Number(a.track_count || 0) > 5);

  if (albumQualityFilter === 'flac') {
    albums = albums.filter(a => ['FLAC', 'ALAC', 'WAV', 'DSD', 'APE'].includes((a.format || '').toUpperCase()));
  } else if (albumQualityFilter === 'hires') {
    albums = albums.filter(a => Number(a.max_sample_rate || 0) > 48000);
  } else if (albumQualityFilter === 'mp3') {
    albums = albums.filter(a => (a.format || '').toUpperCase() === 'MP3');
  } else if (albumQualityFilter === 'unplayed') {
    albums = albums.filter(a => Number(a.play_count || 0) === 0);
  } else if (albumQualityFilter === 'top') {
    albums = albums.filter(a => Number(a.play_count || 0) > 0);
  }

  if (albumDecadeFilter !== 'all') {
    albums = albums.filter((a) => {
      const y = Number(a.year || 0);
      if (y <= 0) return false;
      if (albumDecadeFilter === 'classic') return y < 1970;
      const dec = parseInt(albumDecadeFilter, 10);
      return y >= dec && y <= dec + 9;
    });
  }

  if (albumFilterQuery) {
    const q = albumFilterQuery.toLowerCase();
    albums = albums.filter(a => (a.title && a.title.toLowerCase().includes(q)) || (a.artist && a.artist.toLowerCase().includes(q)));
  }
  const effectiveSort = (albumQualityFilter === 'top' && albumSortBy === 'title') ? 'plays' : albumSortBy;
  return sortAlbums(albums, effectiveSort);
}

// renderAlbumsGrid dibuja la cuadrícula o lista compacta con ordenación, filtro, álbum aleatorio y toggle de EPs.
function renderAlbumsGrid(container, shouldRestoreScroll = false) {
  const albums = getVisibleAlbums();

  const isList = (albumViewMode === 'list');
  const is3Col = (albumViewMode === 'grid-3');
  const is4Col = (albumViewMode === 'grid-4' || albumViewMode === 'grid');
  const gridClass = isList ? 'albums-list' : `albums-grid ${is3Col ? 'density-3col' : 'density-4col'}`;

  // Si la barra ya existe en el DOM, solo actualizamos el contenedor para no perder el foco de escritura
  let albumsContainer = document.getElementById('albumsContainer');
  let filterInput = document.getElementById('albumFilterInput');

  if (!filterInput || !albumsContainer) {
    container.innerHTML = `
      <div class="albums-toolbar">
        <input type="text" id="albumFilterInput" placeholder="Filtrar álbumes..." value="${escapeHtml(albumFilterQuery)}" style="height:34px; padding:0 12px; font-size:0.82rem; border-radius:var(--radius-full); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-primary); outline:none; flex:1; min-width:120px;"/>
        <div class="albums-toolbar-actions">
          <select id="albumSortSelect" class="album-sort-select" title="Ordenar álbumes">
            <option value="title" ${albumSortBy === 'title' ? 'selected' : ''}>A–Z</option>
            <option value="year" ${albumSortBy === 'year' ? 'selected' : ''}>Año</option>
            <option value="recent" ${albumSortBy === 'recent' ? 'selected' : ''}>Recientes</option>
            <option value="tracks" ${albumSortBy === 'tracks' ? 'selected' : ''}>Nº temas</option>
            <option value="plays" ${albumSortBy === 'plays' ? 'selected' : ''}>Más escuchados</option>
          </select>
          <button type="button" id="btnRandomAlbum" class="btn-secondary" style="height:34px; padding:0 10px; font-size:0.82rem; border-radius:var(--radius-full);" title="Reproducir un álbum al azar en 1 toque">
            🎲
          </button>
          <button type="button" id="btnToggleAllAlbums" class="btn-secondary btn-ep-toggle ${includeAllAlbums ? 'active' : ''}" style="height:34px; padding:0 10px; font-size:0.78rem; border-radius:var(--radius-full);" title="Mostrar solo discos largos (>5 temas) o incluir EPs y singles">
            ${includeAllAlbums ? 'Todos' : 'LPs (>5)'}
          </button>
          <button type="button" id="btnToggleAlbumView" class="btn-secondary" style="height:34px; padding:0 10px; font-size:0.82rem; border-radius:var(--radius-full);" title="Cambiar tamaño de carátulas / lista">
            ${is4Col ? '⊞ 4 Col' : is3Col ? '⊟ 3 Col' : '☰ Lista'}
          </button>
          <button type="button" id="btnToggleSelectAlbums" class="btn-secondary ${isSelectingAlbums ? 'active' : ''}" style="height:34px; padding:0 12px; font-size:0.82rem; border-radius:var(--radius-full); background:${isSelectingAlbums ? 'var(--accent)' : 'var(--bg-surface)'}; color:${isSelectingAlbums ? '#fff' : 'var(--text-secondary)'}; font-weight:600;">
            ${isSelectingAlbums ? '✓ Listo' : 'Seleccionar'}
          </button>
        </div>
      </div>
      <div class="album-filters-bar" id="albumAdvancedFilters" role="group" aria-label="Filtros avanzados de álbumes">
        <button type="button" class="filter-pill-btn ${albumQualityFilter === 'all' ? 'active' : ''}" data-qfilter="all">Todos</button>
        <button type="button" class="filter-pill-btn ${albumQualityFilter === 'flac' ? 'active' : ''}" data-qfilter="flac">FLAC / Lossless</button>
        <button type="button" class="filter-pill-btn ${albumQualityFilter === 'hires' ? 'active' : ''}" data-qfilter="hires">Hi-Res &gt;48kHz</button>
        <button type="button" class="filter-pill-btn ${albumQualityFilter === 'mp3' ? 'active' : ''}" data-qfilter="mp3">MP3</button>
        <button type="button" class="filter-pill-btn ${albumQualityFilter === 'unplayed' ? 'active' : ''}" data-qfilter="unplayed">Sin escuchar</button>
        <button type="button" class="filter-pill-btn ${albumQualityFilter === 'top' ? 'active' : ''}" data-qfilter="top">Más escuchados</button>
        <select id="albumDecadeSelect" class="filter-decade-select" aria-label="Filtrar por década">
          <option value="all" ${albumDecadeFilter === 'all' ? 'selected' : ''}>Todas las décadas</option>
          <option value="2020" ${albumDecadeFilter === '2020' ? 'selected' : ''}>2020s</option>
          <option value="2010" ${albumDecadeFilter === '2010' ? 'selected' : ''}>2010s</option>
          <option value="2000" ${albumDecadeFilter === '2000' ? 'selected' : ''}>2000s</option>
          <option value="1990" ${albumDecadeFilter === '1990' ? 'selected' : ''}>1990s</option>
          <option value="1980" ${albumDecadeFilter === '1980' ? 'selected' : ''}>1980s</option>
          <option value="1970" ${albumDecadeFilter === '1970' ? 'selected' : ''}>1970s</option>
          <option value="classic" ${albumDecadeFilter === 'classic' ? 'selected' : ''}>&lt; 1970</option>
        </select>
      </div>
      <div class="${gridClass} ${isSelectingAlbums ? 'selection-mode' : ''}" id="albumsContainer"></div>
    `;

    filterInput = document.getElementById('albumFilterInput');
    albumsContainer = document.getElementById('albumsContainer');

    const debouncedFilter = debounce((val) => {
      albumFilterQuery = val;
      preservedAlbumsRenderLimit = 48;
      renderAlbumsGrid(container);
    }, 150);

    filterInput?.addEventListener('input', (e) => {
      debouncedFilter(e.target.value);
    });

    document.querySelectorAll('#albumAdvancedFilters .filter-pill-btn').forEach((btn) => {
      btn.addEventListener('click', () => {
        albumQualityFilter = btn.dataset.qfilter || 'all';
        document.querySelectorAll('#albumAdvancedFilters .filter-pill-btn').forEach((b) => {
          b.classList.toggle('active', b.dataset.qfilter === albumQualityFilter);
        });
        preservedAlbumsRenderLimit = 48;
        renderAlbumsGrid(container);
      });
    });

    document.getElementById('albumDecadeSelect')?.addEventListener('change', (e) => {
      albumDecadeFilter = e.target.value || 'all';
      preservedAlbumsRenderLimit = 48;
      renderAlbumsGrid(container);
    });

    document.getElementById('albumSortSelect')?.addEventListener('change', (e) => {
      albumSortBy = e.target.value || 'title';
      safeSetStorage('aurabox_album_sort', albumSortBy);
      preservedAlbumsRenderLimit = 48;
      renderAlbumsGrid(container);
    });

    document.getElementById('btnRandomAlbum')?.addEventListener('click', () => {
      playRandomAlbum(getVisibleAlbums());
    });

    document.getElementById('btnToggleAllAlbums')?.addEventListener('click', async (e) => {
      e.preventDefault();
      includeAllAlbums = !includeAllAlbums;
      safeSetStorage('aurabox_include_all_albums', includeAllAlbums ? 'true' : 'false');
      preservedAlbumsRenderLimit = 48;
      try {
        const fetched = await api.getLibraryAlbums(includeAllAlbums);
        state.library.albums = fetched || [];
      } catch (err) {
        showToast('Error al cargar catálogo de álbumes');
      }
      renderAlbumsGrid(container);
    });

    document.getElementById('btnToggleAlbumView')?.addEventListener('click', (e) => {
      e.preventDefault();
      if (albumViewMode === 'grid-4' || albumViewMode === 'grid') albumViewMode = 'grid-3';
      else if (albumViewMode === 'grid-3') albumViewMode = 'list';
      else albumViewMode = 'grid-4';
      safeSetStorage('aurabox_album_view', albumViewMode);
      renderAlbumsGrid(container);
    });

    document.getElementById('btnToggleSelectAlbums')?.addEventListener('click', (e) => {
      e.preventDefault();
      isSelectingAlbums = !isSelectingAlbums;
      if (!isSelectingAlbums) {
        selectedAlbumIds.clear();
        updateMultiSelectBar();
      }
      renderAlbumsGrid(container);
    });
  } else {
    albumsContainer.className = `${gridClass} ${isSelectingAlbums ? 'selection-mode' : ''}`;
    const btnToggle = document.getElementById('btnToggleAlbumView');
    if (btnToggle) {
      btnToggle.textContent = is4Col ? '⊞ 4 Col' : is3Col ? '⊟ 3 Col' : '☰ Lista';
    }
    const btnEp = document.getElementById('btnToggleAllAlbums');
    if (btnEp) {
      btnEp.classList.toggle('active', includeAllAlbums);
      btnEp.textContent = includeAllAlbums ? 'Todos' : 'LPs (>5)';
    }
    const btnSelect = document.getElementById('btnToggleSelectAlbums');
    if (btnSelect) {
      btnSelect.className = `btn-secondary ${isSelectingAlbums ? 'active' : ''}`;
      btnSelect.style.background = isSelectingAlbums ? 'var(--accent)' : 'var(--bg-surface)';
      btnSelect.style.color = isSelectingAlbums ? '#fff' : 'var(--text-secondary)';
      btnSelect.textContent = isSelectingAlbums ? '✓ Listo' : 'Seleccionar';
    }
  }

  // Renderizar álbumes en bloques progresivos (chunking)
  const initialCount = shouldRestoreScroll ? Math.max(48, preservedAlbumsRenderLimit) : 48;
  renderAlbumCardsChunked(albumsContainer, albums, isList, initialCount);
  updateMultiSelectBar();
  if (shouldRestoreScroll) {
    restoreScrollPosition('albums');
  }
}

// playRandomAlbum selecciona un disco al azar de la vista activa y comienza su reproducción inmediata.
async function playRandomAlbum(candidateAlbums) {
  const pool = Array.isArray(candidateAlbums) && candidateAlbums.length > 0
    ? candidateAlbums
    : (state.library.albums || []).filter(a => includeAllAlbums || Number(a.track_count || 0) > 5);

  if (pool.length === 0) {
    showToast('No hay álbumes disponibles para elegir al azar');
    return;
  }

  const pick = pool[Math.floor(Math.random() * pool.length)];
  try {
    await api.addToQueue({ album_id: pick.id, mode: 'replace', clear_first: true });
    showToast(`🎲 ${cleanDisplayAlbumTitle(pick.title)} — ${pick.artist || 'Artista'}`, 'Ver álbum', () => openAlbumDetail(pick.id));
  } catch (err) {
    showToast('No se pudo reproducir el álbum aleatorio');
  }
}

// renderAlbumCardsChunked renderiza álbumes progresivamente con IntersectionObserver evitando bloqueos en móviles.
function renderAlbumCardsChunked(container, albums, isList, initialBatchSize = 48) {
  container.innerHTML = '';
  if (albums.length === 0) {
    const emptyMsg = albumFilterQuery
      ? 'No se encontraron álbumes'
      : (includeAllAlbums ? 'No hay álbumes en la biblioteca' : 'No hay álbumes con más de 5 canciones');
    container.innerHTML = `<div style="text-align:center; padding:40px; color:var(--text-muted); grid-column:1/-1;">${emptyMsg}</div>`;
    return;
  }

  const BATCH_SIZE = 48;
  let currentIndex = 0;

  function appendBatch(batchSize = BATCH_SIZE) {
    const end = Math.min(currentIndex + batchSize, albums.length);
    const fragment = document.createDocumentFragment();

    for (let i = currentIndex; i < end; i++) {
      const album = albums[i];
      const isSelected = selectedAlbumIds.has(album.id);
      const cover = sanitizeThumbnailURL(album.cover_url);
      const displayTitle = cleanDisplayAlbumTitle(album.title);
      const yearLabel = resolveItemYear(album, album.title);
      const fullTooltip = yearLabel ? `${album.title} (${yearLabel})` : (album.title || displayTitle);

      if (!isList) {
        const card = document.createElement('div');
        card.className = `album-card ${isSelected ? 'selected' : ''}`;
        if (album.title) {
          card.id = `album-${album.title.charAt(0).toUpperCase()}`;
        }

        card.innerHTML = `
          <div class="album-card-checkbox">${isSelected ? '✓' : ''}</div>
          <img class="album-card-cover" src="${escapeHtml(cover)}" alt="${escapeHtml(displayTitle)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg"/>
          <div class="album-card-title album-title-with-year" title="${escapeHtml(fullTooltip)}">${renderTitleWithYearHtml(displayTitle, yearLabel)}</div>
          <div class="album-card-artist" title="${escapeHtml(album.artist)}">${escapeHtml(album.artist || 'Artista')}</div>
        `;

        card.addEventListener('click', () => {
          if (isSelectingAlbums) {
            if (selectedAlbumIds.has(album.id)) {
              selectedAlbumIds.delete(album.id);
              card.classList.remove('selected');
              card.querySelector('.album-card-checkbox').textContent = '';
            } else {
              selectedAlbumIds.add(album.id);
              card.classList.add('selected');
              card.querySelector('.album-card-checkbox').textContent = '✓';
            }
            updateMultiSelectBar();
          } else {
            preservedAlbumsRenderLimit = Math.max(preservedAlbumsRenderLimit, currentIndex);
            openAlbumDetail(album.id);
          }
        });
        fragment.appendChild(card);
      } else {
        const row = document.createElement('div');
        row.className = `album-list-row ${isSelected ? 'selected' : ''}`;
        if (album.title) {
          row.id = `album-${album.title.charAt(0).toUpperCase()}`;
        }
        row.innerHTML = `
          <img class="album-list-cover" src="${escapeHtml(cover)}" alt="${escapeHtml(displayTitle)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg"/>
          <div class="album-list-info">
            <div class="album-list-title album-title-with-year" title="${escapeHtml(fullTooltip)}">${renderTitleWithYearHtml(displayTitle, yearLabel)}</div>
            <div class="album-list-artist">${escapeHtml(album.artist || 'Artista')}</div>
          </div>
          <div style="font-size:0.75rem; color:var(--text-muted);">${album.track_count || ''} temas</div>
        `;

        row.addEventListener('click', () => {
          if (isSelectingAlbums) {
            if (selectedAlbumIds.has(album.id)) {
              selectedAlbumIds.delete(album.id);
              row.classList.remove('selected');
            } else {
              selectedAlbumIds.add(album.id);
              row.classList.add('selected');
            }
            updateMultiSelectBar();
          } else {
            preservedAlbumsRenderLimit = Math.max(preservedAlbumsRenderLimit, currentIndex);
            openAlbumDetail(album.id);
          }
        });
        fragment.appendChild(row);
      }
    }

    container.appendChild(fragment);
    currentIndex = end;

    if (currentIndex < albums.length) {
      ensureSentinel();
    }
  }

  if (activeAlbumsObserver) {
    activeAlbumsObserver.disconnect();
    activeAlbumsObserver = null;
  }
  let sentinel = null;
  let observer = null;

  function ensureSentinel() {
    if (sentinel && sentinel.parentNode) {
      sentinel.parentNode.removeChild(sentinel);
    }
    sentinel = document.createElement('div');
    sentinel.className = 'albums-scroll-sentinel';
    sentinel.style.cssText = 'height:30px; width:100%; grid-column:1/-1; pointer-events:none;';
    container.appendChild(sentinel);

    if ('IntersectionObserver' in window) {
      observer = new IntersectionObserver((entries) => {
        if (entries[0].isIntersecting) {
          observer.disconnect();
          if (activeAlbumsObserver === observer) activeAlbumsObserver = null;
          appendBatch(BATCH_SIZE);
        }
      }, { rootMargin: '300px' });
      observer.observe(sentinel);
      activeAlbumsObserver = observer;
    } else {
      setTimeout(() => appendBatch(BATCH_SIZE), 100);
    }
  }

  appendBatch(initialBatchSize);
}

// updateMultiSelectBar actualiza la barra flotante de selección múltiple.
function updateMultiSelectBar() {
  const bar = document.getElementById('multiSelectBar');
  const countLabel = document.getElementById('multiSelectCount');
  if (!bar || !countLabel) return;

  const count = selectedAlbumIds.size;
  if (count > 0 && isSelectingAlbums) {
    bar.classList.remove('hidden');
    countLabel.textContent = `${count} álbum${count > 1 ? 'es' : ''} seleccionado${count > 1 ? 's' : ''}`;
  } else {
    bar.classList.add('hidden');
  }
}

// bindMultiSelectBar conecta los botones de acción para álbumes seleccionados.
function bindMultiSelectBar() {
  document.getElementById('btnMultiPlayNow')?.addEventListener('click', async () => {
    if (selectedAlbumIds.size === 0) return;
    const ids = Array.from(selectedAlbumIds);
    showToast(`Reproduciendo ${ids.length} álbumes seleccionados...`);
    await api.addToQueue({ album_ids: ids, mode: 'replace', clear_first: true });
    selectedAlbumIds.clear();
    isSelectingAlbums = false;
    updateMultiSelectBar();
    renderActiveSubTab();
  });

  document.getElementById('btnMultiAppend')?.addEventListener('click', async () => {
    if (selectedAlbumIds.size === 0) return;
    const ids = Array.from(selectedAlbumIds);
    await api.addToQueue({ album_ids: ids, mode: 'append' });
    showToast(`Añadidos ${ids.length} álbumes a la cola`);
    selectedAlbumIds.clear();
    isSelectingAlbums = false;
    updateMultiSelectBar();
    renderActiveSubTab();
  });

  document.getElementById('btnMultiPlaylist')?.addEventListener('click', async () => {
    if (selectedAlbumIds.size === 0) return;
    const albumIds = Array.from(selectedAlbumIds);
    showToast('Recopilando canciones de los álbumes seleccionados...');
    const trackIds = [];
    for (const albId of albumIds) {
      try {
        const detail = await api.getLibraryAlbumDetail(albId);
        if (detail && detail.tracks) {
          detail.tracks.forEach((t) => trackIds.push(t.id));
        }
      } catch {}
    }
    if (trackIds.length > 0) {
      selectedAlbumIds.clear();
      isSelectingAlbums = false;
      updateMultiSelectBar();
      renderActiveSubTab();
      openAddToPlaylistModal(trackIds);
    } else {
      showToast('No se encontraron canciones en los álbumes seleccionados');
    }
  });

  document.getElementById('btnMultiCancel')?.addEventListener('click', () => {
    selectedAlbumIds.clear();
    isSelectingAlbums = false;
    updateMultiSelectBar();
    renderActiveSubTab();
  });
}

// openAlbumDetail carga y muestra los temas de un álbum conservando el historial y la posición de scroll anterior.
async function openAlbumDetail(albumId, backContext = null) {
  if (backContext?.type === 'artist') {
    saveScrollPosition('artistDetail');
  } else if (backContext?.type === 'genre') {
    saveScrollPosition('genreDetail');
  } else {
    saveScrollPosition('albums');
  }

  try {
    const data = await api.getLibraryAlbumDetail(albumId);
    const container = document.getElementById('libraryContent');
    if (!container || !data) return;

    const album = data.album;
    const tracks = data.tracks || [];
    state.ui.detailView = { type: 'album', id: albumId, backContext };
    window.history.pushState({ tab: 'library', detail: 'album' }, '', '#library');

    const backLabel = backContext?.type === 'artist'
      ? `← Volver a ${backContext.name}`
      : (backContext?.type === 'genre'
        ? `← Volver a ${backContext.label || backContext.catValue}`
        : '← Volver a Álbumes');
    const cover = sanitizeMediumCoverURL(album.cover_url);
    const hasMissingCover = !album.cover_url || cover === '/assets/default-cover.svg';
    const detailTitle = cleanDisplayAlbumTitle(album.title);
    const detailYear = resolveItemYear(album, album.title);
    container.innerHTML = `
      <div style="margin-bottom:16px;">
        <button id="btnBackToAlbums" class="btn-secondary" style="margin-bottom:12px;">
          ${escapeHtml(backLabel)}
        </button>
        <div style="display:flex; gap:16px; align-items:center;">
          <img id="albumDetailCoverImg" src="${escapeHtml(cover)}" alt="${escapeHtml(detailTitle)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg" style="width:96px; height:96px; border-radius:var(--radius-md); object-fit:cover; box-shadow:0 8px 24px rgba(0,0,0,0.5);"/>
          <div style="min-width:0;">
            <h2 class="album-detail-title-with-year" style="font-size:1.25rem; font-weight:700;"><span>${escapeHtml(detailTitle)}</span>${detailYear ? `<span class="title-year-tag title-year-tag-lg">${escapeHtml(detailYear)}</span>` : ''}</h2>
            <div id="albumDetailArtistLink" style="color:var(--accent-light); font-size:0.9rem; cursor:pointer; text-decoration:underline; text-decoration-style:dotted;">${escapeHtml(album.artist || 'Artista')}</div>
            <div style="margin-top:8px; display:flex; flex-wrap:wrap; gap:8px;">
              <button id="btnPlayAlbumNow" class="btn-secondary" style="background:var(--accent); border-color:var(--accent); color:#fff;">
                ▶ Reproducir Álbum (${tracks.length} temas)
              </button>
              <button type="button" id="btnEditAlbumMetadata" class="btn-secondary" style="font-size:0.8rem;" title="Editar metadatos o subir carátula personalizada">
                ✏️ Editar
              </button>
              ${hasMissingCover ? `
                <button type="button" id="btnFetchOnlineCover" class="btn-secondary" style="font-size:0.8rem;" title="Descargar portada desde Cover Art Archive / MusicBrainz">
                  🌐 Buscar carátula online
                </button>
              ` : ''}
            </div>
          </div>
        </div>
      </div>
      <div class="tracks-list" id="albumTracksList"></div>
    `;

    const mainEl = document.querySelector('.main-content');
    if (mainEl) mainEl.scrollTop = 0;

    document.getElementById('btnBackToAlbums')?.addEventListener('click', () => navigateBackFromDetail());
    document.getElementById('btnEditAlbumMetadata')?.addEventListener('click', () => {
      openAlbumEditorModal(album, tracks[0]?.genre || '', backContext);
    });
    document.getElementById('albumDetailArtistLink')?.addEventListener('click', () => {
      if (album.artist) {
        switchToLibrarySubTab('artists');
        openArtistDetail(album.artist);
      }
    });
    document.getElementById('btnPlayAlbumNow')?.addEventListener('click', () => {
      api.addToQueue({ album_id: album.id, mode: 'replace', clear_first: true });
      showToast(`Reproduciendo álbum: ${album.title}`);
    });
    document.getElementById('btnFetchOnlineCover')?.addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      btn.disabled = true;
      btn.textContent = 'Buscando portada...';
      try {
        const res = await api.fetchAlbumCoverOnline(album.id);
        const newCover = sanitizeCoverURL(res?.cover_url);
        const imgEl = document.getElementById('albumDetailCoverImg');
        if (imgEl && newCover && newCover !== '/assets/default-cover.svg') {
          imgEl.src = newCover;
          btn.textContent = '✓ Carátula guardada';
          showToast('Carátula descargada en caché local');
          loadLibraryData({ skipRender: true });
        } else {
          btn.disabled = false;
          btn.textContent = '🌐 Buscar carátula online';
          showToast('No se encontró carátula para este álbum');
        }
      } catch (err) {
        btn.disabled = false;
        btn.textContent = '🌐 Buscar carátula online';
        showToast('No se encontró carátula online para este disco');
      }
    });

    const list = document.getElementById('albumTracksList');
    const fragment = document.createDocumentFragment();
    tracks.forEach((track) => {
      const row = createTrackRow(track, () => {
        api.addToQueue({ track_ids: [track.id], mode: 'play_now' });
      });
      fragment.appendChild(row);
    });
    list.appendChild(fragment);
  } catch (err) {
    showToast('Error al cargar álbum');
  }
}

// openArtistDetail muestra la ficha completa de un artista (discografía, canciones y acciones rápidas).
async function openArtistDetail(artistName, options = {}) {
  const { restoreScroll = false, skipPush = false } = options;
  if (!artistName) return;

  if (!state.ui.detailView && state.ui.activeSubTab === 'artists') {
    saveScrollPosition('artists');
  }

  const container = document.getElementById('libraryContent');
  if (!container) return;

  try {
    const data = await api.getLibraryArtistDetail(artistName);
    const albums = data?.albums || [];
    const tracks = data?.tracks || [];
    const initial = artistName.charAt(0).toUpperCase();

    state.ui.detailView = { type: 'artist', name: artistName };
    if (!skipPush) {
      window.history.pushState({ tab: 'library', detail: 'artist', name: artistName }, '', '#library');
    }

    container.innerHTML = `
      <div id="artistDetailView" style="margin-bottom:16px;">
        <button id="btnBackToArtists" class="btn-secondary" style="margin-bottom:12px;">
          ← Volver a Artistas
        </button>

        <div style="display:flex; gap:14px; align-items:center; margin-bottom:14px;">
          <div class="artist-avatar" style="width:64px; height:64px; min-width:64px; font-size:1.5rem;">${escapeHtml(initial)}</div>
          <div style="min-width:0;">
            <h2 style="font-size:1.3rem; font-weight:700; word-break:break-word;">${escapeHtml(data?.artist || artistName)}</h2>
            <div style="font-size:0.84rem; color:var(--text-secondary); margin-top:2px;">
              ${albums.length} ${albums.length === 1 ? 'álbum' : 'álbumes'} • ${tracks.length} canciones
            </div>
          </div>
        </div>

        <div style="display:flex; flex-wrap:wrap; gap:8px; margin-bottom:18px;">
          <button type="button" id="btnPlayArtistAll" class="btn-secondary" style="background:var(--accent); border-color:var(--accent); color:#ffffff; font-weight:700;">
            ▶ Reproducir todo
          </button>
          <button type="button" id="btnShuffleArtistAll" class="btn-secondary">
            🔀 Aleatorio
          </button>
          <button type="button" id="btnArtistSmartMix" class="btn-secondary">
            ⚡ Smart Mix
          </button>
        </div>

        ${albums.length > 0 ? `
          <h3 class="settings-section-title" style="margin-bottom:10px;">Discografía</h3>
          <div class="artist-discography-grid" id="artistAlbumsGrid"></div>
        ` : ''}

        <h3 class="settings-section-title" style="margin-bottom:10px;">Todas las Canciones</h3>
        <div class="tracks-list" id="artistTracksList"></div>
      </div>
    `;

    if (restoreScroll) {
      restoreScrollPosition('artistDetail');
    } else {
      const mainEl = document.querySelector('.main-content');
      if (mainEl) mainEl.scrollTop = 0;
    }

    document.getElementById('btnBackToArtists')?.addEventListener('click', () => navigateBackFromDetail());
    document.getElementById('btnPlayArtistAll')?.addEventListener('click', async () => {
      await api.addToQueue({ artist: artistName, mode: 'replace', clear_first: true });
      showToast(`Reproduciendo todo de ${artistName}`);
    });
    document.getElementById('btnShuffleArtistAll')?.addEventListener('click', async () => {
      await api.addToQueue({ artist: artistName, mode: 'replace', clear_first: true, shuffle: true });
      showToast(`🔀 Reproduciendo ${artistName} en aleatorio`);
    });
    document.getElementById('btnArtistSmartMix')?.addEventListener('click', () => {
      triggerSmartMix(artistName);
    });

    const albGrid = document.getElementById('artistAlbumsGrid');
    if (albGrid) {
      albums.forEach((alb) => {
        const card = document.createElement('div');
        card.className = 'album-card';
        const cover = sanitizeThumbnailURL(alb.cover_url);
        const displayTitle = cleanDisplayAlbumTitle(alb.title);
        const yearLabel = resolveItemYear(alb, alb.title);
        card.innerHTML = `
          <img class="album-card-cover" src="${escapeHtml(cover)}" alt="${escapeHtml(displayTitle)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg"/>
          <div class="album-card-title album-title-with-year" title="${escapeHtml(alb.title)}">${renderTitleWithYearHtml(displayTitle, yearLabel)}</div>
          <div class="album-card-artist">${alb.track_count || 0} temas</div>
        `;
        card.addEventListener('click', () => {
          openAlbumDetail(alb.id, { type: 'artist', name: artistName });
        });
        albGrid.appendChild(card);
      });
    }

    const tracksList = document.getElementById('artistTracksList');
    if (tracksList) {
      tracks.forEach((track) => {
        const row = createTrackRow(track, () => {
          api.addToQueue({ track_ids: [track.id], mode: 'play_now' });
        });
        tracksList.appendChild(row);
      });
    }
  } catch (err) {
    showToast(`No se pudo cargar la ficha de ${artistName}`);
  }
}

// buildGenreCategoryCard construye una tarjeta interactiva de género o década con carátula ampliada, tipografía multilínea y botón Smart Mix.
function buildGenreCategoryCard(cat) {
  const card = document.createElement('div');
  card.className = 'genre-card';
  const cover = sanitizeThumbnailURL(cat.cover_url);
  const albumCount = Number(cat.album_count || 0);
  const trackCount = Number(cat.track_count || 0);
  const albumLabel = albumCount === 1 ? '1 álbum' : `${albumCount.toLocaleString()} álbumes`;
  const trackLabel = trackCount === 1 ? '1 tema' : `${trackCount.toLocaleString()} temas`;

  card.innerHTML = `
    <img class="genre-card-cover" src="${escapeHtml(cover)}" alt="${escapeHtml(cat.label)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg"/>
    <div class="genre-card-info">
      <div class="genre-card-title" title="${escapeHtml(cat.label)}">${escapeHtml(cat.label)}</div>
      <div class="genre-card-meta">${escapeHtml(albumLabel)} • ${escapeHtml(trackLabel)}</div>
    </div>
    <button type="button" class="genre-card-mix-btn" title="Crear Smart Mix de ${escapeHtml(cat.label)}">⚡</button>
  `;

  card.querySelector('.genre-card-mix-btn')?.addEventListener('click', (e) => {
    e.stopPropagation();
    triggerThemeMix(cat.type, cat.value, cat.label);
  });

  card.addEventListener('click', () => {
    saveScrollPosition('genres');
    openGenreDetail(cat.type, cat.value, cat.label);
  });
  return card;
}

// renderGenresView muestra todos los estilos musicales y décadas con selector de columnas por fila y filtro en vivo.
async function renderGenresView(container, shouldRestoreScroll = false) {
  if (!cachedGenresData) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Cargando estilos y décadas...</div>';
  }
  try {
    if (!cachedGenresData) {
      cachedGenresData = await api.getLibraryGenres();
    }
    const data = cachedGenresData;
    const allGenres = data?.genres || [];
    const allDecades = data?.decades || [];

    if (allGenres.length === 0 && allDecades.length === 0) {
      container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">No hay etiquetas de género o año registradas en tu música</div>';
      return;
    }

    // Filtrado reactivo en vivo por texto de búsqueda
    const q = genreFilterQuery.trim().toLowerCase();
    const visibleGenres = q
      ? allGenres.filter((g) => (g.label && g.label.toLowerCase().includes(q)) || (g.value && g.value.toLowerCase().includes(q)))
      : allGenres;
    const visibleDecades = q
      ? allDecades.filter((d) => (d.label && d.label.toLowerCase().includes(q)) || (d.value && d.value.toLowerCase().includes(q)))
      : allDecades;

    const totalResults = visibleGenres.length + visibleDecades.length;

    let filterInput = document.getElementById('genreFilterInput');
    let overviewView = document.getElementById('genresOverviewView');

    if (!filterInput || !overviewView) {
      container.innerHTML = `
        <div class="genres-toolbar">
          <input type="text" id="genreFilterInput" class="genre-filter-input" placeholder="Buscar estilo, género o década..." value="${escapeHtml(genreFilterQuery)}" />
          <div class="genres-toolbar-actions">
            <div class="genre-density-selector" title="Número de tarjetas por fila">
              <span class="genre-density-label">Por fila:</span>
              <button type="button" class="genre-density-btn ${genreColumnsMode === '1' ? 'active' : ''}" data-cols="1" title="1 tarjeta por fila (Lista amplia y legible)">1</button>
              <button type="button" class="genre-density-btn ${genreColumnsMode === '2' ? 'active' : ''}" data-cols="2" title="2 tarjetas por fila (Confortable - Recomendado)">2</button>
              <button type="button" class="genre-density-btn ${genreColumnsMode === '3' ? 'active' : ''}" data-cols="3" title="3 tarjetas por fila">3</button>
              <button type="button" class="genre-density-btn ${genreColumnsMode === '4' ? 'active' : ''}" data-cols="4" title="4 tarjetas por fila (Compacto)">4</button>
            </div>
          </div>
        </div>
        <div id="genresOverviewView"></div>
      `;

      filterInput = document.getElementById('genreFilterInput');
      overviewView = document.getElementById('genresOverviewView');

      const debouncedGenreFilter = debounce((val) => {
        genreFilterQuery = val;
        renderGenresView(container);
      }, 120);

      filterInput?.addEventListener('input', (e) => {
        debouncedGenreFilter(e.target.value);
      });

      // Control de columnas por fila con actualización instantánea sin recarga
      document.querySelectorAll('.genre-density-btn').forEach((btn) => {
        btn.addEventListener('click', (e) => {
          e.preventDefault();
          const selectedCols = btn.dataset.cols;
          if (!selectedCols || selectedCols === genreColumnsMode) return;
          genreColumnsMode = selectedCols;
          try {
            localStorage.setItem('aurabox_genre_columns', genreColumnsMode);
          } catch (_) {}

          document.querySelectorAll('.genre-density-btn').forEach((b) => {
            b.classList.toggle('active', b.dataset.cols === genreColumnsMode);
          });

          // Conmutación inmediata de clases en el DOM
          const curGGrid = document.getElementById('genresGridList');
          const curDGrid = document.getElementById('decadesGridList');
          [curGGrid, curDGrid].forEach((gridEl) => {
            if (!gridEl) return;
            gridEl.classList.remove('cols-1', 'cols-2', 'cols-3', 'cols-4');
            gridEl.classList.add(`cols-${genreColumnsMode}`);
          });
        });
      });
    }

    // Actualizar únicamente el contenido de genresOverviewView sin tocar el <input>
    overviewView.innerHTML = `
      ${visibleGenres.length > 0 ? `
        <div class="settings-section-title" style="margin-bottom:12px; display:flex; justify-content:space-between; align-items:center;">
          <span>Estilos y Géneros</span>
          <span style="font-size:0.75rem; color:var(--text-muted); font-weight:normal;">${visibleGenres.length} ${visibleGenres.length === 1 ? 'estilo' : 'estilos'}</span>
        </div>
        <div class="genres-grid cols-${genreColumnsMode}" id="genresGridList"></div>
      ` : ''}

      ${visibleDecades.length > 0 ? `
        <div class="settings-section-title" style="margin-top:20px; margin-bottom:12px; display:flex; justify-content:space-between; align-items:center;">
          <span>Por Década</span>
          <span style="font-size:0.75rem; color:var(--text-muted); font-weight:normal;">${visibleDecades.length} décadas</span>
        </div>
        <div class="genres-grid cols-${genreColumnsMode}" id="decadesGridList"></div>
      ` : ''}

      ${totalResults === 0 ? `
        <div style="text-align:center; padding:40px 20px; color:var(--text-muted); font-size:0.9rem;">
          No se encontraron estilos o décadas para "<strong>${escapeHtml(genreFilterQuery)}</strong>"
        </div>
      ` : ''}
    `;

    // Renderizado de las tarjetas en las cuadrículas
    const gGrid = document.getElementById('genresGridList');
    if (gGrid && visibleGenres.length > 0) {
      const frag = document.createDocumentFragment();
      visibleGenres.forEach((g) => frag.appendChild(buildGenreCategoryCard(g)));
      gGrid.appendChild(frag);
    }

    const dGrid = document.getElementById('decadesGridList');
    if (dGrid && visibleDecades.length > 0) {
      const frag = document.createDocumentFragment();
      visibleDecades.forEach((d) => frag.appendChild(buildGenreCategoryCard(d)));
      dGrid.appendChild(frag);
    }

    if (shouldRestoreScroll) {
      restoreScrollPosition('genres');
    }
  } catch (err) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--color-danger);">Error al cargar géneros y décadas</div>';
  }
}

// openGenreDetail lista los álbumes filtrados de un género o década concreta con acceso a Smart Mix.
async function openGenreDetail(catType, catValue, label = '', options = {}) {
  const { restoreScroll = false, skipPush = false } = options;
  const container = document.getElementById('libraryContent');
  if (!container || !catValue) return;

  try {
    const data = await api.getLibraryGenreAlbums(catType || 'genre', catValue);
    const albums = data?.albums || [];
    const displayLabel = data?.label || label || catValue;

    state.ui.detailView = {
      type: 'genre',
      catType: catType || 'genre',
      catValue,
      label: displayLabel
    };
    if (!skipPush) {
      window.history.pushState({ tab: 'library', detail: 'genre', value: catValue }, '', '#library');
    }

    container.innerHTML = `
      <div id="genreDetailView" style="margin-bottom:16px;">
        <button id="btnBackToGenres" class="btn-secondary" style="margin-bottom:12px;">
          ← Volver a Géneros
        </button>

        <div style="display:flex; justify-content:space-between; align-items:center; flex-wrap:wrap; gap:10px; margin-bottom:16px;">
          <div>
            <h2 style="font-size:1.3rem; font-weight:700;">${escapeHtml(displayLabel)}</h2>
            <div style="font-size:0.84rem; color:var(--text-secondary); margin-top:2px;">
              ${albums.length} ${albums.length === 1 ? 'álbum' : 'álbumes'} disponibles
            </div>
          </div>
          <button type="button" id="btnGenreSmartMix" class="btn-secondary" style="background:var(--accent); border-color:var(--accent); color:#ffffff; font-weight:700;">
            ⚡ Smart Mix ${escapeHtml(displayLabel)}
          </button>
        </div>

        <div class="albums-grid density-3col" id="genreAlbumsGrid"></div>
      </div>
    `;

    if (restoreScroll) {
      restoreScrollPosition('genreDetail');
    } else {
      const mainEl = document.querySelector('.main-content');
      if (mainEl) mainEl.scrollTop = 0;
    }

    document.getElementById('btnBackToGenres')?.addEventListener('click', () => navigateBackFromDetail());
    document.getElementById('btnGenreSmartMix')?.addEventListener('click', () => {
      triggerThemeMix(catType || 'genre', catValue, displayLabel);
    });

    const grid = document.getElementById('genreAlbumsGrid');
    if (grid) {
      if (albums.length === 0) {
        grid.innerHTML = '<div style="text-align:center; padding:32px; color:var(--text-muted); grid-column:1/-1;">No hay álbumes completos en esta categoría</div>';
      } else {
        const frag = document.createDocumentFragment();
        albums.forEach((alb) => {
          const card = document.createElement('div');
          card.className = 'album-card';
          const cover = sanitizeThumbnailURL(alb.cover_url);
          const displayTitle = cleanDisplayAlbumTitle(alb.title);
          const yearLabel = resolveItemYear(alb, alb.title);
          card.innerHTML = `
            <img class="album-card-cover" src="${escapeHtml(cover)}" alt="${escapeHtml(displayTitle)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg"/>
            <div class="album-card-title album-title-with-year" title="${escapeHtml(alb.title)}">${renderTitleWithYearHtml(displayTitle, yearLabel)}</div>
            <div class="album-card-artist">${escapeHtml(alb.artist || 'Artista')}</div>
          `;
          card.addEventListener('click', () => {
            openAlbumDetail(alb.id, { type: 'genre', catType: catType || 'genre', catValue, label: displayLabel });
          });
          frag.appendChild(card);
        });
        grid.appendChild(frag);
      }
    }
  } catch (err) {
    showToast('No se pudieron cargar los álbumes de esta categoría');
  }
}

// renderArtistsList dibuja el listado de artistas cargándolos bajo demanda si aún no están en memoria.
async function renderArtistsList(container, shouldRestoreScroll = false) {
  if (!state.library.artists || state.library.artists.length === 0) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Cargando artistas...</div>';
    try {
      await ensureArtistsLoaded();
    } catch (_) {}
  }
  const allArtists = (state.library.artists || []).filter(a => a && a.name);
  if (allArtists.length === 0) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">No hay artistas registrados</div>';
    return;
  }

  const q = artistFilterQuery.trim().toLowerCase();
  const artists = q ? allArtists.filter(a => a.name.toLowerCase().includes(q)) : allArtists;

  let filterInput = document.getElementById('artistFilterInput');
  let list = document.getElementById('artistsList');
  let countEl = document.getElementById('artistCountBadge');

  if (!filterInput || !list) {
    container.innerHTML = `
      <div class="artist-filter-bar">
        <input type="text" id="artistFilterInput" placeholder="Filtrar artistas..." value="${escapeHtml(artistFilterQuery)}" style="height:36px; padding:0 14px; font-size:0.84rem; border-radius:var(--radius-full); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-primary); outline:none; flex:1; min-width:0;"/>
        <span class="badge-format" id="artistCountBadge" style="background:var(--bg-surface); color:var(--text-secondary); font-size:0.75rem; white-space:nowrap;">${artists.length} artistas</span>
      </div>
      <div class="artists-list" id="artistsList"></div>
    `;

    filterInput = document.getElementById('artistFilterInput');
    list = document.getElementById('artistsList');
    countEl = document.getElementById('artistCountBadge');

    const debouncedArtistFilter = debounce((val) => {
      artistFilterQuery = val;
      renderArtistsList(container);
    }, 150);

    filterInput?.addEventListener('input', (e) => {
      debouncedArtistFilter(e.target.value);
    });
  } else if (countEl) {
    countEl.textContent = `${artists.length} artistas`;
  }

  list.innerHTML = '';
  if (artists.length === 0) {
    list.innerHTML = '<div style="text-align:center; padding:32px; color:var(--text-muted);">No hay artistas que coincidan con el filtro</div>';
    return;
  }

  const fragment = document.createDocumentFragment();
  artists.forEach((art) => {
    const row = document.createElement('div');
    row.className = 'artist-row';
    const initial = art.name.charAt(0).toUpperCase();
    row.id = `artist-${initial}`;

    row.innerHTML = `
      <div class="artist-row-left">
        <div class="artist-avatar">${escapeHtml(initial)}</div>
        <div>
          <div class="artist-name">${escapeHtml(art.name)}</div>
          <div class="artist-meta">${art.track_count} temas • ${escapeHtml(art.genre || 'Música')}</div>
        </div>
      </div>
      <button class="btn-secondary btn-quick-mix" style="padding:4px 10px; font-size:0.75rem;">
        ⚡ Smart Mix
      </button>
    `;

    // Tap en botón rápido -> Generar mix instantáneo
    row.querySelector('.btn-quick-mix').addEventListener('click', (e) => {
      e.stopPropagation();
      triggerSmartMix(art.name);
    });

    // Tap en fila -> Abrir discografía y temas completos del artista
    row.addEventListener('click', () => {
      openArtistDetail(art.name);
    });

    fragment.appendChild(row);
  });
  list.appendChild(fragment);

  if (shouldRestoreScroll) {
    restoreScrollPosition('artists');
  }
}

// renderRecentTracks dibuja pistas recientes con selector entre Añadidas, Escuchadas y Más escuchadas.
function renderRecentTracks(container) {
  const modeOptions = [
    { id: 'added', label: 'Añadidas' },
    { id: 'played', label: 'Escuchadas' },
    { id: 'top', label: 'Top' }
  ];

  let chipsWrapper = document.getElementById('recentModeChips');
  let list = document.getElementById('recentTracksList');

  if (!chipsWrapper || !list) {
    container.innerHTML = `
      <div class="recent-mode-chips" id="recentModeChips">
        ${modeOptions.map(opt => `
          <button type="button" class="recent-mode-chip ${recentMode === opt.id ? 'active' : ''}" data-recent-mode="${opt.id}">
            ${opt.label}
          </button>
        `).join('')}
      </div>
      <div class="tracks-list" id="recentTracksList"></div>
    `;

    chipsWrapper = document.getElementById('recentModeChips');
    list = document.getElementById('recentTracksList');

    chipsWrapper?.querySelectorAll('.recent-mode-chip').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const nextMode = btn.dataset.recentMode || 'added';
        if (nextMode === recentMode && state.library.recentTracks?.length > 0) return;
        recentMode = nextMode;
        chipsWrapper.querySelectorAll('.recent-mode-chip').forEach((b) => {
          b.classList.toggle('active', b.dataset.recentMode === recentMode);
        });
        list.innerHTML = '<div style="text-align:center; padding:28px; color:var(--text-muted);">Cargando pistas...</div>';
        try {
          const fresh = await api.getLibraryRecent(30, recentMode);
          state.library.recentTracks = fresh || [];
        } catch (err) {
          showToast('Error al cargar historial reciente');
        }
        renderRecentTracks(container);
      });
    });
  } else {
    chipsWrapper.querySelectorAll('.recent-mode-chip').forEach((b) => {
      b.classList.toggle('active', b.dataset.recentMode === recentMode);
    });
  }

  const tracks = state.library.recentTracks || [];
  list.innerHTML = '';
  if (tracks.length === 0) {
    const emptyText = recentMode === 'played'
      ? 'Aún no has reproducido pistas en AuraBox'
      : (recentMode === 'top' ? 'Aún no hay estadísticas de reproducción' : 'No hay pistas recientes');
    list.innerHTML = `<div style="text-align:center; padding:36px; color:var(--text-muted);">${emptyText}</div>`;
    return;
  }

  const fragment = document.createDocumentFragment();
  tracks.forEach((track) => {
    const row = createTrackRow(track, () => {
      api.addToQueue({ track_ids: [track.id], mode: 'play_now' });
    });
    fragment.appendChild(row);
  });
  list.appendChild(fragment);
}

// renderFavoritesView dibuja la colección de pistas marcadas como favoritas con acciones de reproducción masiva.
async function renderFavoritesView(container) {
  container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Cargando canciones favoritas...</div>';
  try {
    const data = await api.getFavorites();
    const tracks = data.tracks || [];

    if (tracks.length === 0) {
      container.innerHTML = `
        <div style="text-align:center; padding:60px 20px; color:var(--text-secondary); max-width:400px; margin:0 auto;">
          <div style="font-size:3.5rem; color:#ff4b72; margin-bottom:16px; opacity:0.8;">♥</div>
          <h3 style="font-size:1.25rem; font-weight:700; color:var(--text-primary); margin-bottom:8px;">Aún no tienes canciones favoritas</h3>
          <p style="font-size:0.88rem; line-height:1.5; color:var(--text-muted); margin-bottom:24px;">
            Pulsa el corazón <b>♥</b> en el reproductor o en cualquier canción de tu biblioteca para guardarla en esta colección.
          </p>
          <button class="btn-primary" id="btnExploreLibrary" style="margin:0 auto; padding:10px 24px; font-size:0.9rem; border-radius:var(--radius-full); cursor:pointer;">
            Explorar Álbumes
          </button>
        </div>
      `;
      document.getElementById('btnExploreLibrary')?.addEventListener('click', () => {
        state.ui.activeSubTab = 'albums';
        document.querySelectorAll('.sub-tab-btn').forEach(b => {
          b.classList.toggle('active', b.dataset.subtab === 'albums');
        });
        renderAlbumsGrid(container);
      });
      return;
    }

    // Calcular duración acumulada de las canciones favoritas
    const totalSec = tracks.reduce((acc, t) => acc + (t.duration || 0), 0);
    const hours = Math.floor(totalSec / 3600);
    const mins = Math.floor((totalSec % 3600) / 60);
    const durationStr = hours > 0 ? `${hours} h ${mins} min` : `${mins} min`;

    container.innerHTML = `
      <div class="favorites-banner" style="background:linear-gradient(135deg, rgba(255, 75, 114, 0.16) 0%, rgba(138, 43, 226, 0.10) 100%); border:1px solid rgba(255, 75, 114, 0.25); border-radius:var(--radius-lg); padding:20px; margin-bottom:16px;">
        <div style="display:flex; align-items:center; gap:16px; margin-bottom:16px;">
          <div style="width:52px; height:52px; border-radius:var(--radius-md); background:linear-gradient(135deg, #ff4b72, #e02852); display:flex; align-items:center; justify-content:center; font-size:1.7rem; color:#fff; box-shadow:0 4px 16px rgba(255, 75, 114, 0.4);">
            ♥
          </div>
          <div style="flex:1; min-width:0;">
            <h2 style="font-size:1.25rem; font-weight:700; color:var(--text-primary); margin:0 0 4px 0;">Canciones Favoritas</h2>
            <div style="font-size:0.82rem; color:var(--text-secondary); font-weight:500;">
              ${tracks.length} ${tracks.length === 1 ? 'canción' : 'canciones'} • ${durationStr}
            </div>
          </div>
        </div>

        <div style="display:flex; gap:10px; flex-wrap:wrap;">
          <button class="btn-primary" id="btnPlayAllFavorites" style="flex:1; min-width:140px; height:42px; border-radius:var(--radius-full); font-size:0.88rem; font-weight:600; display:flex; align-items:center; justify-content:center; gap:8px; cursor:pointer;">
            ▶ <span>Reproducir todas</span>
          </button>
          <button class="btn-secondary" id="btnShuffleFavorites" style="height:42px; padding:0 16px; border-radius:var(--radius-full); font-size:0.88rem; font-weight:600; display:flex; align-items:center; gap:6px; cursor:pointer;">
            🔀 <span>Aleatorio</span>
          </button>
          <button class="btn-secondary" id="btnEnqueueFavorites" style="height:42px; padding:0 16px; border-radius:var(--radius-full); font-size:0.88rem; font-weight:600; display:flex; align-items:center; gap:6px; cursor:pointer;">
            ➕ <span>Encolar</span>
          </button>
        </div>
      </div>

      <div class="tracks-list" id="favoritesTracksList"></div>
    `;

    document.getElementById('btnPlayAllFavorites')?.addEventListener('click', async () => {
      try {
        await api.playFavorites(false, 'play_now');
        showToast('Reproduciendo canciones favoritas');
      } catch (err) {
        showToast('Error al reproducir favoritas', true);
      }
    });

    document.getElementById('btnShuffleFavorites')?.addEventListener('click', async () => {
      try {
        await api.playFavorites(true, 'play_now');
        showToast('Reproduciendo favoritas en modo aleatorio 🔀');
      } catch (err) {
        showToast('Error al barajar favoritas', true);
      }
    });

    document.getElementById('btnEnqueueFavorites')?.addEventListener('click', async () => {
      try {
        await api.playFavorites(false, 'append');
        showToast(`${tracks.length} canciones añadidas a la cola`);
      } catch (err) {
        showToast('Error al encolar favoritas', true);
      }
    });

    const list = document.getElementById('favoritesTracksList');
    const fragment = document.createDocumentFragment();
    tracks.forEach((track) => {
      const row = createTrackRow(track, () => {
        api.addToQueue({ track_ids: [track.id], mode: 'play_now' });
      });
      fragment.appendChild(row);
    });
    list.appendChild(fragment);

  } catch (err) {
    container.innerHTML = `<div style="text-align:center; padding:40px; color:var(--color-danger);">Error al cargar favoritas: ${escapeHtml(err.message)}</div>`;
  }
}

// renderFolderBrowser renderiza el explorador de carpetas con migas de pan y controles de reproducción directa.
async function renderFolderBrowser(container, path = '') {
  container.innerHTML = '<div style="color:var(--text-muted); padding:20px;">Explorando directorios...</div>';
  try {
    const data = await api.getLibraryFolders(path);
    const items = data.items || [];
    const isRoot = !path || data.is_root;

    // Calcular migas de pan (breadcrumbs) evitando apuntar al directorio padre /music restringido
    let breadcrumbHtml = `<span class="folder-crumb" data-path="" style="color:var(--accent-light); font-weight:700; cursor:pointer;">🏠 Raíz</span>`;
    const parts = path ? path.split('/').filter(Boolean) : [];
    if (parts.length > 0) {
      let accumulated = '';
      parts.forEach((p, idx) => {
        accumulated += '/' + p;
        const isLast = (idx === parts.length - 1);
        const crumbTarget = (accumulated === '/music') ? '' : accumulated;
        breadcrumbHtml += ` <span style="color:var(--text-muted); margin:0 4px;">/</span> `;
        if (isLast) {
          const currentFolderYear = resolveItemYear({
            year: data.folder_year,
            year_min: data.folder_year_min,
            year_max: data.folder_year_max
          }, p);
          breadcrumbHtml += `<span style="color:var(--text-primary); font-weight:700;">${escapeHtml(p)}${currentFolderYear ? ` <span class="title-year-tag">${escapeHtml(currentFolderYear)}</span>` : ''}</span>`;
        } else {
          breadcrumbHtml += `<span class="folder-crumb" data-path="${escapeHtml(crumbTarget)}" style="color:var(--accent-light); cursor:pointer;">${escapeHtml(p)}</span>`;
        }
      });
    }

    // Cabecera y barra de acciones
    container.innerHTML = `
      <div class="folder-browser-header" style="margin-bottom:14px;">
        <div style="display:flex; align-items:center; justify-content:space-between; margin-bottom:8px; flex-wrap:wrap; gap:8px;">
          <div style="font-size:0.85rem; line-height:1.6; word-break:break-all;">
            ${breadcrumbHtml}
          </div>
          ${path ? `<button id="btnBackFolder" class="btn-secondary" style="height:32px; padding:0 12px; font-size:0.8rem; border-radius:var(--radius-full);">← Subir un nivel</button>` : ''}
        </div>

        ${!isRoot ? `
          <div class="folder-actions-bar" style="display:flex; align-items:center; gap:8px; flex-wrap:wrap; background:var(--bg-surface-elevated); padding:10px 12px; border-radius:var(--radius-md); border:1px solid var(--border-subtle); margin-bottom:12px;">
            <button id="btnPlayAllFolder" class="btn-secondary" style="background:var(--accent); border-color:var(--accent); color:#ffffff; font-weight:700; font-size:0.82rem; padding:6px 14px; border-radius:var(--radius-full);" title="Reproducir inmediatamente todo el contenido">
              ▶ Reproducir Carpeta
            </button>
            <button id="btnShuffleFolder" class="btn-secondary" style="font-size:0.82rem; padding:6px 12px; border-radius:var(--radius-full);" title="Mezclar y reproducir carpeta">
              🔀 Mezclar
            </button>
            <button id="btnEnqueueFolder" class="btn-secondary" style="font-size:0.82rem; padding:6px 12px; border-radius:var(--radius-full);" title="Añadir carpeta a la cola de reproducción">
              ➕ Añadir a Cola
            </button>
          </div>
        ` : ''}
      </div>

      <div class="tracks-list" id="folderItemsList"></div>
    `;

    // Conectar eventos de migas de pan y subir nivel
    container.querySelectorAll('.folder-crumb').forEach((crumb) => {
      crumb.addEventListener('click', () => {
        renderFolderBrowser(container, crumb.dataset.path);
      });
    });

    if (path) {
      document.getElementById('btnBackFolder')?.addEventListener('click', () => {
        const parent = path.substring(0, path.lastIndexOf('/'));
        const nextPath = (parts.length <= 2 || parent === '/music' || parent === '') ? '' : parent;
        renderFolderBrowser(container, nextPath);
      });

      // Conectar botones de acción de carpeta completa
      const folderName = path.split('/').filter(Boolean).pop() || 'Carpeta';
      document.getElementById('btnPlayAllFolder')?.addEventListener('click', async () => {
        await api.playFolder(path, false);
        showToast(`▶ Reproduciendo carpeta: ${folderName}`, 'Ver en grande ⛶', openNowPlaying);
        openNowPlaying();
      });

      document.getElementById('btnShuffleFolder')?.addEventListener('click', async () => {
        await api.playFolder(path, true);
        showToast(`🔀 Mezclando carpeta: ${folderName}`, 'Ver en grande ⛶', openNowPlaying);
        openNowPlaying();
      });

      document.getElementById('btnEnqueueFolder')?.addEventListener('click', async () => {
        await api.enqueueFolder(path, false);
        showToast(`➕ Carpeta añadida a la cola: ${folderName}`);
      });
    }

    const list = document.getElementById('folderItemsList');
    if (items.length === 0) {
      list.innerHTML = '<div style="color:var(--text-muted); padding:32px 16px; text-align:center;">Esta carpeta no contiene archivos de audio</div>';
      return;
    }

    const fragment = document.createDocumentFragment();
    items.forEach((item) => {
      const row = document.createElement('div');
      row.className = 'track-row folder-item-row';
      row.style.cursor = 'pointer';
      const isDir = item.is_dir !== false;

      if (isDir) {
        // Fila de Directorio
        const folderYear = resolveItemYear(item, item.name);
        row.innerHTML = `
          <div style="font-size:1.2rem; min-width:28px; color:var(--accent-light);">📁</div>
          <div class="track-info">
            <div class="track-title album-title-with-year" style="font-weight:600;" title="${escapeHtml(item.name)}">${renderTitleWithYearHtml(item.name, folderYear)}</div>
            <div class="track-artist" style="font-size:0.75rem; color:var(--text-muted);">Carpeta de música</div>
          </div>
          <div class="track-right" style="gap:6px;">
            <button class="btn-icon btn-dir-play" style="width:34px; height:34px; min-width:34px; border-radius:var(--radius-full); background:rgba(99,102,241,0.15); border:1px solid var(--accent); color:var(--accent-light);" title="Reproducir carpeta directamente">
              ▶
            </button>
            <button class="btn-icon btn-dir-add" style="width:34px; height:34px; min-width:34px; border-radius:var(--radius-full); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-secondary);" title="Añadir a la cola">
              ➕
            </button>
          </div>
        `;

        // Botón reproducir carpeta directa
        row.querySelector('.btn-dir-play')?.addEventListener('click', async (e) => {
          e.stopPropagation();
          await api.playFolder(item.path, false);
          showToast(`▶ Reproduciendo carpeta: ${item.name}`, 'Ver en grande ⛶', openNowPlaying);
          openNowPlaying();
        });

        // Botón encolar carpeta
        row.querySelector('.btn-dir-add')?.addEventListener('click', async (e) => {
          e.stopPropagation();
          await api.enqueueFolder(item.path, false);
          showToast(`➕ Añadida a cola: ${item.name}`);
        });

        // Clic en la fila navega dentro de la carpeta
        row.addEventListener('click', () => {
          renderFolderBrowser(container, item.path);
        });
      } else {
        // Fila de Archivo de Audio
        const ext = item.name.split('.').pop().toUpperCase();
        const cleanName = item.name.replace(/\.[^/.]+$/, '');
        const fileYear = resolveItemYear(item, '');

        row.innerHTML = `
          <div style="font-size:1.1rem; min-width:28px; color:var(--accent);">🎵</div>
          <div class="track-info">
            <div class="track-title album-title-with-year" style="font-weight:500;">${renderTitleWithYearHtml(cleanName, fileYear)}</div>
            <div class="track-artist" style="font-size:0.75rem; color:var(--text-muted);">${escapeHtml(item.name)}</div>
          </div>
          <div class="track-right" style="gap:6px;">
            <span class="badge-format" style="font-size:0.7rem; padding:2px 6px;">${escapeHtml(ext)}</span>
            <button class="btn-icon btn-file-play" style="width:34px; height:34px; min-width:34px; border-radius:var(--radius-full); background:rgba(99,102,241,0.15); border:1px solid var(--accent); color:var(--accent-light);" title="Reproducir ahora">
              ▶
            </button>
            <button class="btn-icon btn-file-add" style="width:34px; height:34px; min-width:34px; border-radius:var(--radius-full); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-secondary);" title="Añadir a la cola">
              ➕
            </button>
          </div>
        `;

        // Botón play en el archivo
        row.querySelector('.btn-file-play')?.addEventListener('click', async (e) => {
          e.stopPropagation();
          await api.playFile(item.path);
          showToast(`▶ Reproduciendo: ${cleanName}`, 'Ver en grande ⛶', openNowPlaying);
          openNowPlaying();
        });

        // Botón añadir a la cola
        row.querySelector('.btn-file-add')?.addEventListener('click', async (e) => {
          e.stopPropagation();
          await api.enqueueFile(item.path);
          showToast(`➕ Añadido a cola: ${cleanName}`);
        });

        // Clic en toda la fila reproduce el archivo y abre Now Playing
        row.addEventListener('click', async () => {
          await api.playFile(item.path);
          showToast(`▶ Reproduciendo: ${cleanName}`, 'Ver en grande ⛶', openNowPlaying);
          openNowPlaying();
        });
      }

      fragment.appendChild(row);
    });
    list.appendChild(fragment);
  } catch (err) {
    container.innerHTML = '<div style="color:var(--color-danger); padding:20px;">Error al explorar carpetas: ' + escapeHtml(err.message || 'Error de red') + '</div>';
  }
}

// createTrackRow construye el elemento visual de una pista con botón de favorito, menú contextual o botón de Modo Fiesta.
function createTrackRow(track, onPlayClick) {
  const row = document.createElement('div');
  row.className = 'track-row';

  if (isPartyGuestMode()) {
    row.innerHTML = `
      <span class="track-number">${track.track_number || '•'}</span>
      <div class="track-info">
        <div class="track-title">${escapeHtml(track.title || 'Pista')}</div>
        <div class="track-artist">${escapeHtml(track.artist || 'Artista')}</div>
      </div>
      <div class="track-right">
        <span class="badge-format">${escapeHtml(track.format || 'FLAC')}</span>
        <span class="track-duration">${formatTime(track.duration)}</span>
        <button type="button" class="btn-secondary btn-party-add" title="Añadir al final de la cola">+ Cola</button>
      </div>
    `;
    const triggerPartyAdd = (e) => {
      e.stopPropagation();
      requestPartyTrack(track);
    };
    row.addEventListener('click', triggerPartyAdd);
    row.querySelector('.btn-party-add')?.addEventListener('click', triggerPartyAdd);
    return row;
  }

  const isFav = !!track.favorite;
  row.innerHTML = `
    <span class="track-number">${track.track_number || '•'}</span>
    <div class="track-info">
      <div class="track-title">${escapeHtml(track.title || 'Pista')}</div>
      <div class="track-artist">${escapeHtml(track.artist || 'Artista')}</div>
    </div>
    <div class="track-right">
      <button class="btn-icon btn-track-fav ${isFav ? 'active' : ''}" data-track-id="${track.id}" title="${isFav ? 'Quitar de favoritas' : 'Añadir a favoritas'}" style="width:32px; height:32px; min-width:32px; border:none; background:transparent; font-size:1.15rem; color:${isFav ? '#ff4b72' : 'var(--text-muted)'}; cursor:pointer; padding:0; display:flex; align-items:center; justify-content:center;">
        ${isFav ? '♥' : '♡'}
      </button>
      <span class="badge-format">${escapeHtml(track.format || 'FLAC')}</span>
      <span class="track-duration">${formatTime(track.duration)}</span>
      <button class="btn-icon btn-track-menu" style="width:32px; height:32px; min-width:32px; border:none; background:transparent;">
        ⋮
      </button>
    </div>
  `;

  row.addEventListener('click', (e) => {
    if (e.target.closest('.btn-track-menu') || e.target.closest('.btn-track-fav')) return;
    onPlayClick();
  });

  const favBtn = row.querySelector('.btn-track-fav');
  if (favBtn) {
    favBtn.addEventListener('click', async (e) => {
      e.stopPropagation();
      try {
        const res = await api.toggleFavorite(track.id);
        track.favorite = res.favorite;
        favBtn.classList.toggle('active', res.favorite);
        favBtn.innerHTML = res.favorite ? '♥' : '♡';
        favBtn.style.color = res.favorite ? '#ff4b72' : 'var(--text-muted)';
        favBtn.title = res.favorite ? 'Quitar de favoritas' : 'Añadir a favoritas';
        showToast(res.favorite ? 'Añadida a canciones favoritas ♥' : 'Quitada de favoritas');
        // Si estamos en la sub-pestaña de favoritos y se desmarca, refrescar la lista
        if (state.ui.activeSubTab === 'favorites') {
          const container = document.getElementById('libraryContent');
          if (container) renderFavoritesView(container);
        }
      } catch (err) {
        showToast('Error al actualizar favorita', true);
      }
    });
  }

  row.querySelector('.btn-track-menu').addEventListener('click', (e) => {
    e.stopPropagation();
    openContextMenu(track);
  });

  return row;
}

// bindAZIndex conecta el índice lateral flotante para salto rápido en scroll.
function bindAZIndex() {
  const azContainer = document.getElementById('azIndexSlider');
  if (!azContainer) return;

  const letters = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ#'.split('');
  azContainer.innerHTML = '';

  letters.forEach((letter) => {
    const el = document.createElement('span');
    el.className = 'az-letter';
    el.textContent = letter;

    const jumpToLetter = () => {
      const target = document.getElementById(`album-${letter}`) || document.getElementById(`artist-${letter}`);
      if (target) {
        target.scrollIntoView({ behavior: 'smooth', block: 'start' });
      }
    };

    el.addEventListener('click', jumpToLetter);
    azContainer.appendChild(el);
  });
}

// bindSearch configura el buscador en tiempo real con debouncing de 200ms.
function bindSearch() {
  const input = document.getElementById('searchInput');
  const resultsContainer = document.getElementById('searchResults');
  if (!input || !resultsContainer) return;

  let debounceTimer;
  input.addEventListener('input', () => {
    clearTimeout(debounceTimer);
    const query = input.value.trim();
    if (query.length === 0) {
      resultsContainer.innerHTML = '';
      return;
    }

    debounceTimer = setTimeout(async () => {
      try {
        const res = await api.search(query);
        renderSearchResults(resultsContainer, res);
      } catch (err) {
        console.error('[Search] Error:', err);
      }
    }, 200);
  });
}

// renderSearchResults muestra canciones, álbumes, artistas y emisoras coincidentes con la búsqueda.
function renderSearchResults(container, data) {
  container.innerHTML = '';

  const hasTracks = (data.tracks?.length || 0) > 0;
  const hasAlbums = (data.albums?.length || 0) > 0;
  const hasArtists = (data.artists?.length || 0) > 0;
  const hasRadios = (data.radios?.length || 0) > 0;

  if (!hasTracks && !hasAlbums && !hasArtists && !hasRadios) {
    container.innerHTML = '<div style="text-align:center; padding:30px; color:var(--text-muted);">Sin resultados para esta búsqueda</div>';
    return;
  }

  // Emisoras de radio coincidentes
  if (hasRadios) {
    const header = document.createElement('h3');
    header.className = 'settings-section-title';
    header.textContent = `Emisoras de Radio (${data.radios.length})`;
    container.appendChild(header);

    const grid = document.createElement('div');
    grid.className = 'radios-grid';
    renderRadiosChunked(grid, data.radios, container);
    container.appendChild(grid);
  }

  // Pistas coincidentes
  if (hasTracks) {
    const header = document.createElement('h3');
    header.className = 'settings-section-title';
    header.style.marginTop = hasRadios ? '22px' : '0';
    header.textContent = 'Canciones';
    container.appendChild(header);

    const list = document.createElement('div');
    list.className = 'tracks-list';
    data.tracks.forEach((track) => {
      const row = createTrackRow(track, () => {
        if (isPartyGuestMode()) {
          requestPartyTrack(track);
        } else {
          api.addToQueue({ track_ids: [track.id], mode: 'play_now' });
        }
      });
      list.appendChild(row);
    });
    container.appendChild(list);
  }

  // Álbumes coincidentes
  if (hasAlbums) {
    const header = document.createElement('h3');
    header.className = 'settings-section-title';
    header.style.marginTop = '18px';
    header.textContent = 'Álbumes';
    container.appendChild(header);

    const grid = document.createElement('div');
    grid.className = 'albums-grid';
    data.albums.forEach((album) => {
      const card = document.createElement('div');
      card.className = 'album-card';
      const cover = sanitizeThumbnailURL(album.cover_url);
      const displayTitle = cleanDisplayAlbumTitle(album.title);
      const yearLabel = resolveItemYear(album, album.title);
      card.innerHTML = `
        <img class="album-card-cover" src="${escapeHtml(cover)}" alt="${escapeHtml(displayTitle)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg"/>
        <div class="album-card-title album-title-with-year" title="${escapeHtml(album.title)}">${renderTitleWithYearHtml(displayTitle, yearLabel)}</div>
        <div class="album-card-artist">${escapeHtml(album.artist)}</div>
      `;
      card.addEventListener('click', () => {
        switchToLibrarySubTab('albums');
        openAlbumDetail(album.id);
      });
      grid.appendChild(card);
    });
    container.appendChild(grid);
  }

  // Artistas coincidentes
  if (hasArtists) {
    const header = document.createElement('h3');
    header.className = 'settings-section-title';
    header.style.marginTop = '18px';
    header.textContent = 'Artistas';
    container.appendChild(header);

    const list = document.createElement('div');
    list.className = 'artists-list';
    data.artists.forEach((art) => {
      const row = document.createElement('div');
      row.className = 'artist-row';
      const initial = (art.name || 'A').charAt(0).toUpperCase();
      row.innerHTML = `
        <div class="artist-row-left">
          <div class="artist-avatar">${escapeHtml(initial)}</div>
          <div>
            <div class="artist-name">${escapeHtml(art.name)}</div>
            <div class="artist-meta">${art.track_count || 0} temas</div>
          </div>
        </div>
        <button type="button" class="btn-secondary btn-quick-mix" style="padding:4px 10px; font-size:0.75rem;">
          ⚡ Smart Mix
        </button>
      `;
      row.querySelector('.btn-quick-mix')?.addEventListener('click', (e) => {
        e.stopPropagation();
        triggerSmartMix(art.name);
      });
      row.addEventListener('click', () => {
        switchToLibrarySubTab('artists');
        openArtistDetail(art.name);
      });
      list.appendChild(row);
    });
    container.appendChild(list);
  }
}

// bindSmartMixView configura el generador inteligente con autocompletado y chips táctiles para cualquier grupo.
function bindSmartMixView() {
  const input = document.getElementById('inputMixArtist');
  const suggestions = document.getElementById('mixSuggestions');
  const btnGen = document.getElementById('btnGenerateMix');

  if (input && suggestions) {
    input.addEventListener('input', () => {
      const q = input.value.trim().toLowerCase();
      if (!q) {
        suggestions.classList.remove('open');
        suggestions.innerHTML = '';
        return;
      }

      const matches = (state.library.artists || []).filter(a => a.name.toLowerCase().includes(q)).slice(0, 8);
      if (matches.length === 0) {
        suggestions.classList.remove('open');
        suggestions.innerHTML = '';
        return;
      }

      suggestions.innerHTML = matches.map(m => `
        <div class="mix-suggestion-item" data-artist="${escapeHtml(m.name)}">
          <b>${escapeHtml(m.name)}</b> <span style="font-size:0.75rem; color:var(--text-muted);">(${m.track_count} temas)</span>
        </div>
      `).join('');

      suggestions.querySelectorAll('.mix-suggestion-item').forEach(item => {
        item.addEventListener('click', (e) => {
          e.preventDefault();
          input.value = item.dataset.artist;
          suggestions.classList.remove('open');
          suggestions.innerHTML = '';
          triggerSmartMix(item.dataset.artist);
        });
      });
      suggestions.classList.add('open');
    });

    // Tecla Enter en teclado móvil o de sobremesa: evitar submit de página y lanzar mix
    input.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        input.blur();
        const artist = input.value.trim();
        if (artist) {
          suggestions.classList.remove('open');
          triggerSmartMix(artist);
        } else {
          showToast('Escribe o selecciona un grupo o artista');
        }
      }
    });

    document.addEventListener('click', (e) => {
      if (!input.contains(e.target) && !suggestions.contains(e.target)) {
        suggestions.classList.remove('open');
      }
    });
  }

  if (btnGen) {
    btnGen.addEventListener('click', (e) => {
      e.preventDefault();
      const artist = input ? input.value.trim() : '';
      if (!artist) {
        showToast('Escribe o selecciona un grupo o artista');
        return;
      }
      triggerSmartMix(artist);
    });
  }

  populateSmartMixArtists();
  populateSmartMixThemes();
}

// populateSmartMixArtists genera chips interactivos para los principales artistas del catálogo.
function populateSmartMixArtists() {
  const container = document.getElementById('mixArtistChips');
  if (!container) return;

  const topArtists = (state.library.artists || [])
    .filter(a => a.name && !a.name.startsWith('0') && a.name !== 'Artista Desconocido' && a.name !== 'Varios Artistas')
    .sort((a, b) => (b.track_count || 0) - (a.track_count || 0))
    .slice(0, 16);

  container.innerHTML = '';
  topArtists.forEach(art => {
    const chip = document.createElement('button');
    chip.type = 'button';
    chip.className = 'mix-chip';
    chip.textContent = `${art.name} (${art.track_count})`;
    chip.addEventListener('click', (e) => {
      e.preventDefault();
      const input = document.getElementById('inputMixArtist');
      if (input) input.value = art.name;
      triggerSmartMix(art.name);
    });
    container.appendChild(chip);
  });
}

// populateSmartMixThemes dibuja chips de géneros y décadas disponibles localmente para mixes 100% offline.
function populateSmartMixThemes() {
  const container = document.getElementById('mixThemeChips');
  if (!container) return;

  const themes = state.library.themes || [];
  container.innerHTML = '';
  if (themes.length === 0) {
    container.innerHTML = '<span style="font-size:0.78rem; color:var(--text-muted);">Escanea etiquetas de género o año en tu música para activar mixes temáticos</span>';
    return;
  }

  themes.forEach((theme) => {
    const chip = document.createElement('button');
    chip.type = 'button';
    chip.className = 'mix-chip mix-chip-theme';
    const icon = theme.type === 'decade' ? '🗓️' : '🎸';
    chip.textContent = `${icon} ${theme.label} (${theme.track_count})`;
    chip.addEventListener('click', (e) => {
      e.preventDefault();
      triggerThemeMix(theme.type, theme.value, theme.label);
    });
    container.appendChild(chip);
  });
}

// renderMixResultsCard dibuja el resumen interactivo y la lista de pistas del Smart Mix generado.
function renderMixResultsCard(resultsArea, res, titleLabel, subtitleLabel) {
  if (!resultsArea || !res) return;
  const similarChips = (res.similar_artists || []).map(a => `<span class="badge-format" style="background:rgba(99,102,241,0.18); color:var(--accent-light); margin:3px 2px;">${escapeHtml(a)}</span>`).join(' ');
  resultsArea.innerHTML = `
    <div class="mix-results-card">
      <div style="display:flex; justify-content:space-between; align-items:flex-start; margin-bottom:12px;">
        <div>
          <div style="font-size:0.75rem; text-transform:uppercase; color:var(--accent-light); font-weight:700;">Smart Mix Generado</div>
          <h3 style="font-size:1.2rem; font-weight:700; margin-top:2px;">${escapeHtml(titleLabel)}</h3>
          <div style="font-size:0.82rem; color:var(--text-secondary); margin-top:4px;">
            ${escapeHtml(subtitleLabel)}
          </div>
        </div>
        <span class="badge-format" style="background:var(--accent); color:#ffffff; font-weight:700; font-size:0.8rem;">▶ REPRODUCIENDO</span>
      </div>

      ${similarChips ? `
        <div style="margin-bottom:14px;">
          <div style="font-size:0.75rem; color:var(--text-muted); margin-bottom:6px; font-weight:600;">Artistas en esta sesión:</div>
          <div style="display:flex; flex-wrap:wrap; gap:4px;">
            ${similarChips}
          </div>
        </div>
      ` : ''}

      <div style="display:flex; gap:8px; margin-bottom:14px;">
        <button type="button" id="btnPlayMixNow" class="btn-secondary" style="flex:1; background:var(--accent); border-color:var(--accent); color:#ffffff; font-weight:700; justify-content:center;">
          ▶ Reiniciar Mix
        </button>
        <button type="button" id="btnAppendMixToQueue" class="btn-secondary" style="flex:1; justify-content:center;">
          ➕ Añadir a Cola
        </button>
      </div>

      <div style="font-size:0.75rem; font-weight:700; color:var(--text-muted); text-transform:uppercase; margin-bottom:8px;">Lista de temas remezclados:</div>
      <div class="tracks-list" style="max-height:300px; overflow-y:auto; border-radius:var(--radius-sm); border:1px solid var(--border-subtle); padding:4px;">
        ${res.tracks.map((t, idx) => `
          <div class="track-row" style="padding:6px 10px;">
            <span class="track-number" style="font-size:0.75rem;">${idx + 1}</span>
            <img src="${escapeHtml(sanitizeThumbnailURL(t.cover_url))}" alt="" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg" style="width:32px; height:32px; border-radius:4px; object-fit:cover; margin-right:8px;"/>
            <div class="track-info">
              <div class="track-title" style="font-size:0.85rem;">${escapeHtml(t.title)}</div>
              <div class="track-artist" style="font-size:0.72rem;">${escapeHtml(t.artist)} • ${escapeHtml(t.album)}</div>
            </div>
          </div>
        `).join('')}
      </div>
    </div>
  `;

  document.getElementById('btnPlayMixNow')?.addEventListener('click', async (e) => {
    e.preventDefault();
    await api.addToQueue({ track_ids: res.tracks.map(t => t.id), mode: 'replace', clear_first: true });
    showToast('Reproduciendo Smart Mix...');
  });

  document.getElementById('btnAppendMixToQueue')?.addEventListener('click', async (e) => {
    e.preventDefault();
    await api.addToQueue({ track_ids: res.tracks.map(t => t.id), mode: 'append' });
    showToast(`Añadidas ${res.tracks.length} canciones del Mix a la cola`);
  });
}

// triggerThemeMix genera una sesión offline balanceada por género o década desde el catálogo local.
async function triggerThemeMix(themeType, themeValue, label) {
  if (isGeneratingMix) return;
  isGeneratingMix = true;

  const resultsArea = document.getElementById('mixResultsArea');
  showToast(`Creando Smart Mix offline de ${label}...`);

  if (resultsArea) {
    resultsArea.innerHTML = `
      <div class="mix-results-card" style="text-align:center; padding:30px;">
        <div style="font-size:2rem; animation: pulse 1s infinite;">⚡</div>
        <div style="font-size:0.95rem; font-weight:700; margin-top:8px;">Generando sesión "${escapeHtml(label)}"...</div>
        <div style="font-size:0.8rem; color:var(--text-muted); margin-top:4px;">Remezclando pistas locales sin repetir artistas consecutivos</div>
      </div>
    `;
  }

  try {
    const res = await api.generateThemeMix(themeType, themeValue, 30, true);
    if (!res || !res.tracks || res.tracks.length === 0) {
      if (resultsArea) {
        resultsArea.innerHTML = '<div class="mix-results-card" style="color:var(--color-danger);">No se encontraron temas suficientes para esta temática</div>';
      }
      return;
    }

    showToast(`¡Mix "${label}" sonando! ${res.tracks.length} temas`);
    renderMixResultsCard(resultsArea, res, label, `${res.count} canciones locales intercaladas`);
  } catch (err) {
    showToast(`Error al crear mix temático: ${err.message}`);
    if (resultsArea) {
      resultsArea.innerHTML = `<div class="mix-results-card" style="color:var(--color-danger);">Error: ${escapeHtml(err.message)}</div>`;
    }
  } finally {
    isGeneratingMix = false;
  }
}

// triggerSmartMix busca 10 artistas similares al elegido, extrae 10 canciones de cada uno y los remezcla.
async function triggerSmartMix(artist) {
  if (isGeneratingMix) return;
  isGeneratingMix = true;

  const resultsArea = document.getElementById('mixResultsArea');
  showToast(`Buscando 10 artistas similares a ${artist}...`);

  if (resultsArea) {
    resultsArea.innerHTML = `
      <div class="mix-results-card" style="text-align:center; padding:30px;">
        <div style="font-size:2rem; animation: pulse 1s infinite;">⚡</div>
        <div style="font-size:0.95rem; font-weight:700; margin-top:8px;">Buscando 10 artistas similares a "${escapeHtml(artist)}"...</div>
        <div style="font-size:0.8rem; color:var(--text-muted); margin-top:4px;">Seleccionando hasta 10 temas por grupo y remezclando sin artistas consecutivos</div>
      </div>
    `;
  }

  try {
    const res = await api.generateSmartMix(artist, 10, true);
    if (!res || !res.tracks || res.tracks.length === 0) {
      if (resultsArea) {
        resultsArea.innerHTML = `<div class="mix-results-card" style="color:var(--color-danger);">No se encontraron temas suficientes en la biblioteca para generar el mix</div>`;
      }
      return;
    }

    showToast(`¡Smart Mix listo! ${res.tracks.length} temas remezclados`);
    renderMixResultsCard(
      resultsArea,
      res,
      `${res.seed_artist} & 10 Similares`,
      `${res.count} canciones de ${1 + (res.similar_artists?.length || 0)} artistas intercalados`
    );
  } catch (err) {
    showToast(`Error al crear mix: ${err.message}`);
    if (resultsArea) {
      resultsArea.innerHTML = `<div class="mix-results-card" style="color:var(--color-danger);">Error: ${escapeHtml(err.message)}</div>`;
    }
  } finally {
    isGeneratingMix = false;
  }
}

// isSpanishRadio identifica si una emisora pertenece a España según su campo país.
function isSpanishRadio(radio) {
  if (!radio || !radio.country) return false;
  const c = radio.country.trim().toLowerCase();
  return c === 'spain' || c === 'españa' || c === 'espana' || c === 'es';
}

// tuneRadioStation sintoniza una emisora validando la respuesta del servidor antes de abrir Now Playing.
async function tuneRadioStation(radio) {
  if (!radio) return;
  showToast(`Sintonizando ${radio.name}...`);
  try {
    await api.playRadio(radio);
    openNowPlaying();
  } catch (err) {
    showToast(`No se pudo sintonizar ${radio.name}: ${err.message || 'URL inválida'}`);
  }
}

// openRadiosCatalog navega directamente a Biblioteca -> Radios aplicando el filtro indicado.
function openRadiosCatalog(filterGenre = 'Todos') {
  radioGenreFilter = filterGenre;
  radioFilterQuery = '';
  document.querySelector('.dock-item[data-tab="library"]')?.click();
  state.ui.activeSubTab = 'radios';
  document.querySelectorAll('.sub-tab-btn').forEach((btn) => {
    btn.classList.toggle('active', btn.dataset.subtab === 'radios');
  });
  renderActiveSubTab();
  const mainContent = document.querySelector('.main-content');
  if (mainContent) mainContent.scrollTop = 0;
}

// handleSaveCustomRadio guarda una nueva emisora personalizada ingresada por el usuario y recarga la lista.
async function handleSaveCustomRadio(container) {
  const nameInput = document.getElementById('newRadioName');
  const urlInput = document.getElementById('newRadioUrl');
  const genreInput = document.getElementById('newRadioGenre');
  const countryInput = document.getElementById('newRadioCountry');
  const broadcasterInput = document.getElementById('newRadioBroadcaster');
  const formatSelect = document.getElementById('newRadioFormat');
  const submitBtn = document.getElementById('btnSubmitNewRadio');

  const name = nameInput ? nameInput.value.trim() : '';
  const streamURL = urlInput ? urlInput.value.trim() : '';
  if (!name || !streamURL) {
    showToast('Indica el nombre y la URL http/https de la emisora');
    return;
  }

  if (submitBtn) submitBtn.disabled = true;
  try {
    await api.addRadio({
      name,
      stream_url: streamURL,
      genre: (genreInput?.value.trim()) || 'General',
      country: (countryInput?.value.trim()) || 'Spain',
      broadcaster: broadcasterInput?.value.trim() || '',
      format: formatSelect?.value || ''
    });
    cachedRadios = (await api.getRadios()) || [];
    hasLoadedRadios = true;
    if (nameInput) nameInput.value = '';
    if (urlInput) urlInput.value = '';
    if (genreInput) genreInput.value = '';
    if (broadcasterInput) broadcasterInput.value = '';
    if (formatSelect) formatSelect.value = '';
    document.getElementById('addRadioPanel')?.classList.add('hidden');
    showToast(`Emisora guardada: ${name}`);
    renderRadiosView(container);
    loadRadioStations();
  } catch (err) {
    showToast(`Error al guardar emisora: ${err.message}`);
  } finally {
    if (submitBtn) submitBtn.disabled = false;
  }
}

// handleDeleteCustomRadio elimina una emisora añadida manualmente tras confirmación sencilla.
async function handleDeleteCustomRadio(radio, container) {
  if (!radio || !radio.id || radio.is_default) return;
  try {
    await api.deleteRadio(radio.id);
    cachedRadios = cachedRadios.filter((r) => r.id !== radio.id);
    showToast(`Emisora eliminada: ${radio.name}`);
    if (container && container.id !== 'searchResults') {
      renderRadiosView(container);
    } else if (container && container.id === 'searchResults') {
      document.getElementById('searchInput')?.dispatchEvent(new Event('input'));
    }
    loadRadioStations();
  } catch (err) {
    showToast(`No se pudo eliminar: ${err.message}`);
  }
}

// renderRadiosView dibuja el catálogo completo de emisoras web con filtro de favoritos, España, buscador y alta personalizada.
async function renderRadiosView(container, forceRefresh = false) {
  if (!hasLoadedRadios || forceRefresh || !cachedRadios || cachedRadios.length === 0) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Cargando catálogo de radios web...</div>';
    try {
      cachedRadios = (await api.getRadios()) || [];
      hasLoadedRadios = true;
    } catch (err) {
      container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--color-danger);">Error al cargar emisoras de radio</div>';
      return;
    }
  } else {
    // Sincronización en segundo plano para refrescar cambios si se añadieron emisoras en otra sesión
    api.getRadios().then((radios) => {
      if (Array.isArray(radios) && radios.length > 0) {
        cachedRadios = radios;
      }
    }).catch(() => {});
  }

  // Filtros rápidos incluyendo emisoras favoritas y emisoras españolas verificadas
  const popularGenres = ['Todos', '❤️ Favoritas', '🇪🇸 España', 'Rock', 'Alternative', 'Pop', 'Jazz', 'Classical', 'Electronic', 'Flamenco', 'News', 'Talk', 'Ambient', 'Blues', 'Folk', 'World'];

  // Filtrado reactivo
  const q = radioFilterQuery.trim().toLowerCase();
  let filtered = cachedRadios;
  if (radioGenreFilter === '❤️ Favoritas') {
    filtered = filtered.filter((r) => r.favorite);
  } else if (radioGenreFilter === '🇪🇸 España') {
    filtered = filtered.filter(isSpanishRadio);
  } else if (radioGenreFilter !== 'Todos') {
    filtered = filtered.filter((r) => (r.genre && r.genre.toLowerCase().includes(radioGenreFilter.toLowerCase())));
  }
  if (q) {
    filtered = filtered.filter((r) =>
      (r.name && r.name.toLowerCase().includes(q)) ||
      (r.genre && r.genre.toLowerCase().includes(q)) ||
      (r.broadcaster && r.broadcaster.toLowerCase().includes(q)) ||
      (r.country && r.country.toLowerCase().includes(q))
    );
  }

  let filterInput = document.getElementById('radioFilterInput');
  let listContainer = document.getElementById('radiosContainer');
  let countBadge = document.getElementById('radioCountBadge');

  if (!filterInput || !listContainer) {
    container.innerHTML = `
      <div class="radios-toolbar">
        <input type="text" id="radioFilterInput" placeholder="Buscar emisora, género o país..." value="${escapeHtml(radioFilterQuery)}" style="height:38px; padding:0 14px; font-size:0.85rem; border-radius:var(--radius-full); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-primary); outline:none; flex:1; min-width:0;"/>
        <span class="badge-format" id="radioCountBadge" style="background:var(--bg-surface); color:var(--text-secondary); font-size:0.75rem; white-space:nowrap;">${filtered.length} radios</span>
        <button type="button" id="btnRefreshRadios" class="btn-secondary" title="Actualizar catálogo de radios" style="height:38px; width:38px; padding:0; display:flex; align-items:center; justify-content:center; border-radius:var(--radius-full); font-size:0.9rem;">
          🔄
        </button>
        <button type="button" id="btnToggleAddRadio" class="btn-secondary" style="height:38px; padding:0 12px; font-size:0.8rem; border-radius:var(--radius-full); font-weight:700; white-space:nowrap;">
          + Añadir
        </button>
      </div>

      <div id="addRadioPanel" class="add-radio-panel hidden">
        <div style="font-size:0.84rem; font-weight:700; margin-bottom:8px; color:var(--text-primary);">
          Añadir emisora web (.mp3, .aac, .m3u, .pls, .m3u8)
        </div>
        <form id="addRadioForm" class="add-radio-form">
          <input type="text" id="newRadioName" placeholder="Nombre de la emisora *" required />
          <input type="url" id="newRadioUrl" placeholder="URL del stream (https://... o .pls/.m3u/.m3u8) *" required />
          <div class="add-radio-row">
            <input type="text" id="newRadioGenre" placeholder="Género (ej: Rock, Noticias)" />
            <input type="text" id="newRadioCountry" placeholder="País (ej: Spain)" value="Spain" />
          </div>
          <div class="add-radio-row">
            <input type="text" id="newRadioBroadcaster" placeholder="Cadena (opcional)" />
            <select id="newRadioFormat">
              <option value="">Formato automático</option>
              <option value="MP3">MP3</option>
              <option value="AAC">AAC</option>
              <option value="HLS">HLS (.m3u8)</option>
              <option value="FLAC">FLAC</option>
              <option value="OGG">OGG</option>
            </select>
          </div>
          <div class="add-radio-actions">
            <button type="submit" id="btnSubmitNewRadio" class="btn-secondary add-radio-submit">💾 Guardar emisora</button>
            <button type="button" id="btnCancelNewRadio" class="btn-secondary">Cancelar</button>
          </div>
        </form>
      </div>

      <div class="radios-genre-chips" id="radioGenreChips">
        ${popularGenres.map((g) => `
          <button type="button" class="radio-genre-chip ${radioGenreFilter === g ? 'active' : ''}" data-genre="${escapeHtml(g)}">
            ${escapeHtml(g)}
          </button>
        `).join('')}
      </div>

      <div class="radios-grid" id="radiosContainer"></div>
    `;

    filterInput = document.getElementById('radioFilterInput');
    listContainer = document.getElementById('radiosContainer');
    countBadge = document.getElementById('radioCountBadge');

    const debouncedRadioFilter = debounce((val) => {
      radioFilterQuery = val;
      renderRadiosView(container);
    }, 150);

    filterInput?.addEventListener('input', (e) => {
      debouncedRadioFilter(e.target.value);
    });

    document.getElementById('btnRefreshRadios')?.addEventListener('click', async () => {
      showToast('Actualizando emisoras...');
      try {
        cachedRadios = (await api.getRadios()) || [];
        hasLoadedRadios = true;
        renderRadiosView(container);
        showToast(`${cachedRadios.length} emisoras sincronizadas`);
      } catch (err) {
        showToast('Error al refrescar radios');
      }
    });

    document.getElementById('btnToggleAddRadio')?.addEventListener('click', () => {
      document.getElementById('addRadioPanel')?.classList.toggle('hidden');
    });

    document.getElementById('btnCancelNewRadio')?.addEventListener('click', () => {
      document.getElementById('addRadioPanel')?.classList.add('hidden');
    });

    document.getElementById('addRadioForm')?.addEventListener('submit', (e) => {
      e.preventDefault();
      handleSaveCustomRadio(container);
    });

    document.querySelectorAll('#radioGenreChips .radio-genre-chip').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.preventDefault();
        radioGenreFilter = btn.dataset.genre;
        document.querySelectorAll('#radioGenreChips .radio-genre-chip').forEach((b) => {
          b.classList.toggle('active', b.dataset.genre === radioGenreFilter);
        });
        renderRadiosView(container);
      });
    });
  } else {
    if (countBadge) countBadge.textContent = `${filtered.length} radios`;
    document.querySelectorAll('#radioGenreChips .radio-genre-chip').forEach((b) => {
      b.classList.toggle('active', b.dataset.genre === radioGenreFilter);
    });
  }

  // Renderizar tarjetas con chunking progresivo
  renderRadiosChunked(listContainer, filtered, container);
}

// renderRadiosChunked dibuja las emisoras en bloques de 40 elementos garantizando carga instantánea.
function renderRadiosChunked(container, radios, viewContainer) {
  container.innerHTML = '';
  if (radios.length === 0) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted); grid-column:1/-1;">No se encontraron emisoras con los criterios actuales</div>';
    return;
  }

  const BATCH_SIZE = 40;
  let currentIndex = 0;

  function appendBatch() {
    const end = Math.min(currentIndex + BATCH_SIZE, radios.length);
    const fragment = document.createDocumentFragment();

    for (let i = currentIndex; i < end; i++) {
      const radio = radios[i];
      const card = document.createElement('div');
      card.className = 'radio-station-card';

      const subText = [radio.broadcaster, radio.country].filter(Boolean).join(' • ') || 'Emisora Web';
      const bitrateText = radio.bitrate ? `${radio.bitrate}k` : '';
      const formatText = radio.format || 'STREAM';
      const spanishBadge = isSpanishRadio(radio) ? '<span class="radio-badge-country">🇪🇸 España</span>' : '';
      const customBadge = (!radio.is_default) ? '<span class="radio-badge-genre">★ Propia</span>' : '';
      const favBadge = radio.favorite ? '<span class="radio-badge-genre" style="background:rgba(239,68,68,0.15); color:#ef4444; border-color:rgba(239,68,68,0.3);">❤️ Fav</span>' : '';
      const deleteBtn = (!radio.is_default && radio.id > 0)
        ? '<button type="button" class="radio-delete-btn" title="Eliminar emisora personalizada">🗑️</button>'
        : '';
      const favBtn = radio.id > 0
        ? `<button type="button" class="radio-fav-btn ${radio.favorite ? 'active' : ''}" title="${radio.favorite ? 'Quitar de favoritas' : 'Añadir a favoritas'}">${radio.favorite ? '❤️' : '🤍'}</button>`
        : '';

      const safeLogoURL = radio.logo_url ? sanitizeCoverURL(radio.logo_url, '') : '';
      const logoHtml = safeLogoURL
        ? `<img class="radio-card-logo-img" src="${escapeHtml(safeLogoURL)}" alt="${escapeHtml(radio.name)}" loading="lazy" decoding="async" data-fallback-text="📻" />`
        : '📻';

      card.innerHTML = `
        <div class="radio-card-icon">${logoHtml}</div>
        <div class="radio-card-info">
          <div class="radio-card-title">${escapeHtml(radio.name)}</div>
          <div class="radio-card-sub">${escapeHtml(subText)}</div>
          <div class="radio-card-badges">
            ${favBadge}
            ${spanishBadge}
            ${customBadge}
            ${radio.genre ? `<span class="radio-badge-genre">${escapeHtml(radio.genre.split(',')[0].trim())}</span>` : ''}
            <span class="radio-badge-format">${escapeHtml(formatText)} ${escapeHtml(bitrateText)}</span>
          </div>
        </div>
        <div class="radio-card-actions">
          ${favBtn}
          ${deleteBtn}
          <button type="button" class="radio-play-btn" title="Reproducir">▶</button>
        </div>
      `;

      const favBtnEl = card.querySelector('.radio-fav-btn');
      if (favBtnEl) {
        favBtnEl.addEventListener('click', async (e) => {
          e.stopPropagation();
          e.preventDefault();
          const prevFav = !!radio.favorite;
          const nextFav = !prevFav;
          radio.favorite = nextFav;
          favBtnEl.classList.toggle('active', nextFav);
          favBtnEl.textContent = nextFav ? '❤️' : '🤍';
          favBtnEl.title = nextFav ? 'Quitar de favoritas' : 'Añadir a favoritas';
          showToast(nextFav ? `❤️ Añadida a favoritas: ${radio.name}` : `🤍 Quitada de favoritas: ${radio.name}`);

          // Sincronizar en cachedRadios
          const matchedCached = cachedRadios.find((r) => r.id === radio.id);
          if (matchedCached) {
            matchedCached.favorite = nextFav;
          }

          try {
            const res = await api.toggleRadioFavorite(radio.id);
            if (res && typeof res.favorite === 'boolean') {
              radio.favorite = res.favorite;
              if (matchedCached) matchedCached.favorite = res.favorite;
              favBtnEl.classList.toggle('active', res.favorite);
              favBtnEl.textContent = res.favorite ? '❤️' : '🤍';
            }
          } catch (err) {
            radio.favorite = prevFav;
            if (matchedCached) matchedCached.favorite = prevFav;
            favBtnEl.classList.toggle('active', prevFav);
            favBtnEl.textContent = prevFav ? '❤️' : '🤍';
            showToast(`Error al marcar favorita: ${err.message}`);
          }

          // Si estamos filtrando activamente por Favoritas, re-renderizar para actualizar la lista
          if (radioGenreFilter === '❤️ Favoritas' && viewContainer) {
            renderRadiosView(viewContainer);
          }
        });
      }

      const delBtnEl = card.querySelector('.radio-delete-btn');
      if (delBtnEl) {
        delBtnEl.addEventListener('click', (e) => {
          e.stopPropagation();
          handleDeleteCustomRadio(radio, viewContainer);
        });
      }

      card.addEventListener('click', (e) => {
        if (e.target.closest('.radio-delete-btn') || e.target.closest('.radio-fav-btn')) return;
        e.preventDefault();
        tuneRadioStation(radio);
      });

      fragment.appendChild(card);
    }

    container.appendChild(fragment);
    currentIndex = end;

    if (currentIndex < radios.length) {
      ensureRadioSentinel();
    }
  }

  let sentinel = null;
  let observer = null;

  function ensureRadioSentinel() {
    if (sentinel && sentinel.parentNode) {
      sentinel.parentNode.removeChild(sentinel);
    }
    sentinel = document.createElement('div');
    sentinel.className = 'radios-scroll-sentinel';
    sentinel.style.cssText = 'height:30px; width:100%; grid-column:1/-1; pointer-events:none;';
    container.appendChild(sentinel);

    if ('IntersectionObserver' in window) {
      observer = new IntersectionObserver((entries) => {
        if (entries[0].isIntersecting) {
          observer.disconnect();
          appendBatch();
        }
      }, { rootMargin: '300px' });
      observer.observe(sentinel);
      activeAlbumsObserver = observer;
    } else {
      setTimeout(appendBatch, 100);
    }
  }

  appendBatch();
}

// ---------------------------------------------------------------------------
// GESTIÓN DE PLAYLISTS DE USUARIO (M3U)
// ---------------------------------------------------------------------------

// Variables de estado del catálogo de Playlists
let cachedPlaylists = [];
let hasLoadedPlaylists = false;
let playlistFilterQuery = '';

// formatPlaylistDuration formatea segundos acumulados en una etiqueta amigable "X h Y min" o "Y min".
function formatPlaylistDuration(totalSec) {
  if (!totalSec || totalSec <= 0) return '0 min';
  const hours = Math.floor(totalSec / 3600);
  const mins = Math.floor((totalSec % 3600) / 60);
  if (hours > 0) {
    return `${hours} h ${mins} min`;
  }
  return `${mins} min`;
}

// renderPlaylistsView renderiza la colección de playlists del usuario con búsqueda, creación e importación M3U.
async function renderPlaylistsView(container, forceRefresh = false) {
  if (!hasLoadedPlaylists || forceRefresh || !cachedPlaylists) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Cargando playlists...</div>';
    try {
      cachedPlaylists = (await api.getPlaylists()) || [];
      hasLoadedPlaylists = true;
    } catch (err) {
      container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--color-danger);">Error al cargar playlists: ' + escapeHtml(err.message || '') + '</div>';
      return;
    }
  }

  let filtered = cachedPlaylists;
  const q = playlistFilterQuery.trim().toLowerCase();
  if (q) {
    filtered = filtered.filter((p) => p.name && p.name.toLowerCase().includes(q));
  }

  container.innerHTML = `
    <div class="playlists-toolbar" style="display:flex; flex-wrap:wrap; gap:10px; align-items:center; justify-content:space-between; margin-bottom:18px;">
      <div style="position:relative; flex:1; min-width:200px; max-width:380px;">
        <input type="text" id="playlistSearchInput" value="${escapeHtml(playlistFilterQuery)}" placeholder="Buscar en mis playlists..." 
               style="width:100%; height:40px; border-radius:var(--radius-full); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-primary); padding:0 14px 0 38px; font-size:0.88rem; outline:none;"/>
        <svg style="position:absolute; left:12px; top:11px; color:var(--text-muted); pointer-events:none;" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
          <circle cx="11" cy="11" r="8"/><line x1="21" y1="21" x2="16.65" y2="16.65"/>
        </svg>
      </div>

      <div style="display:flex; gap:8px;">
        <button id="btnNewPlaylistTop" class="btn-primary" style="padding:8px 16px; font-size:0.85rem; font-weight:700; border-radius:var(--radius-full); display:flex; align-items:center; gap:6px;">
          ➕ Nueva Playlist
        </button>
        <button id="btnImportM3UTop" class="btn-secondary" style="padding:8px 14px; font-size:0.85rem; border-radius:var(--radius-full); display:flex; align-items:center; gap:6px;">
          📥 Importar M3U
        </button>
      </div>
    </div>

    <div id="playlistsGridContainer"></div>
  `;

  // Búsqueda en tiempo real
  const searchInput = document.getElementById('playlistSearchInput');
  if (searchInput) {
    searchInput.addEventListener('input', (e) => {
      playlistFilterQuery = e.target.value;
      const grid = document.getElementById('playlistsGridContainer');
      if (grid) renderPlaylistsCards(grid);
    });
  }

  document.getElementById('btnNewPlaylistTop')?.addEventListener('click', openNewPlaylistModal);
  document.getElementById('btnImportM3UTop')?.addEventListener('click', openImportM3UModal);

  const gridContainer = document.getElementById('playlistsGridContainer');
  if (gridContainer) {
    renderPlaylistsCards(gridContainer);
  }
}

// renderPlaylistsCards dibuja la rejilla de tarjetas de playlists o el mensaje informativo si no hay ninguna.
function renderPlaylistsCards(container) {
  let filtered = cachedPlaylists || [];
  const q = playlistFilterQuery.trim().toLowerCase();
  if (q) {
    filtered = filtered.filter((p) => p.name && p.name.toLowerCase().includes(q));
  }

  if (filtered.length === 0) {
    if (q) {
      container.innerHTML = `
        <div style="text-align:center; padding:50px 20px; color:var(--text-muted);">
          No se encontró ninguna playlist coincidente con "<b>${escapeHtml(q)}</b>"
        </div>
      `;
    } else {
      container.innerHTML = `
        <div style="text-align:center; padding:60px 20px; max-width:440px; margin:0 auto; color:var(--text-secondary);">
          <div style="font-size:3.5rem; margin-bottom:14px; opacity:0.8;">📑</div>
          <h3 style="font-size:1.25rem; font-weight:700; color:var(--text-primary); margin-bottom:8px;">Crea tu primera Playlist</h3>
          <p style="font-size:0.88rem; line-height:1.5; color:var(--text-muted); margin-bottom:24px;">
            Organiza tus canciones favoritas por temática, evento o estado de ánimo. También puedes importar listas existentes en formato M3U.
          </p>
          <div style="display:flex; gap:10px; justify-content:center;">
            <button class="btn-primary" id="btnEmptyCreatePL" style="padding:10px 20px; border-radius:var(--radius-full); font-size:0.9rem;">
              ➕ Crear Playlist
            </button>
            <button class="btn-secondary" id="btnEmptyImportM3U" style="padding:10px 18px; border-radius:var(--radius-full); font-size:0.9rem;">
              📥 Importar M3U
            </button>
          </div>
        </div>
      `;
      document.getElementById('btnEmptyCreatePL')?.addEventListener('click', openNewPlaylistModal);
      document.getElementById('btnEmptyImportM3U')?.addEventListener('click', openImportM3UModal);
    }
    return;
  }

  const grid = document.createElement('div');
  grid.className = 'playlists-grid';
  grid.style.cssText = 'display:grid; grid-template-columns:repeat(auto-fill, minmax(260px, 1fr)); gap:16px;';

  filtered.forEach((pl) => {
    const card = document.createElement('div');
    card.className = 'playlist-card';
    card.style.cssText = 'background:var(--bg-surface); border:1px solid var(--border-subtle); border-radius:var(--radius-lg); overflow:hidden; display:flex; flex-direction:column; cursor:pointer; transition:transform 0.15s ease, border-color 0.15s ease; box-shadow:0 4px 12px rgba(0,0,0,0.15);';

    const coverSrc = pl.cover_url ? sanitizeCoverURL(pl.cover_url, '') : '';
    const coverHTML = coverSrc
      ? `<img src="${escapeHtml(coverSrc)}" alt="${escapeHtml(pl.name)}" loading="lazy" decoding="async" data-fallback-hide-next="1" style="width:100%; height:160px; object-fit:cover; display:block;"/>`
      : '';
    const fallbackDisplay = coverSrc ? 'none' : 'flex';

    card.innerHTML = `
      <div style="position:relative; width:100%; height:160px; background:linear-gradient(135deg, rgba(99,102,241,0.25) 0%, rgba(168,85,247,0.2) 100%);">
        ${coverHTML}
        <div style="width:100%; height:100%; display:${fallbackDisplay}; align-items:center; justify-content:center; font-size:3rem; color:var(--accent-light);">
          🎵
        </div>
        <div style="position:absolute; bottom:8px; right:8px; display:flex; gap:6px;">
          <button class="btn-pl-play" title="Reproducir playlist" style="width:38px; height:38px; border-radius:50%; background:var(--accent); border:none; color:#ffffff; display:flex; align-items:center; justify-content:center; font-size:1rem; cursor:pointer; box-shadow:0 4px 12px rgba(0,0,0,0.5);">
            ▶
          </button>
        </div>
      </div>
      <div style="padding:14px; flex:1; display:flex; flex-direction:column; justify-content:space-between;">
        <div>
          <h4 style="font-size:1.05rem; font-weight:700; color:var(--text-primary); margin:0 0 4px 0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">
            ${escapeHtml(pl.name)}
          </h4>
          <p style="font-size:0.8rem; color:var(--text-muted); margin:0 0 10px 0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">
            ${escapeHtml(pl.description || 'Sin descripción')}
          </p>
        </div>
        <div style="display:flex; align-items:center; justify-content:space-between; font-size:0.78rem; color:var(--text-secondary); border-top:1px solid var(--border-subtle); padding-top:10px;">
          <span>${pl.track_count} temas • ${formatPlaylistDuration(pl.duration)}</span>
          <div style="display:flex; gap:4px;">
            <button class="btn-pl-append btn-icon" title="Añadir a la cola" style="padding:4px 8px; font-size:0.85rem;">
              ➕
            </button>
            <button class="btn-pl-menu btn-icon" title="Opciones" style="padding:4px 8px; font-size:0.85rem;">
              ⋮
            </button>
          </div>
        </div>
      </div>
    `;

    // Reproducir inmediatamente
    card.querySelector('.btn-pl-play')?.addEventListener('click', async (e) => {
      e.stopPropagation();
      try {
        await api.playPlaylist(pl.id, 'play_now', false);
        showToast(`▶ Reproduciendo playlist "${pl.name}"`);
      } catch (err) {
        showToast(`Error: ${err.message || 'No se pudo reproducir'}`);
      }
    });

    // Encolar al final
    card.querySelector('.btn-pl-append')?.addEventListener('click', async (e) => {
      e.stopPropagation();
      try {
        await api.playPlaylist(pl.id, 'append', false);
        showToast(`➕ Añadida playlist "${pl.name}" a la cola`);
      } catch (err) {
        showToast(`Error: ${err.message || 'No se pudo encolar'}`);
      }
    });

    // Menú de opciones de la tarjeta
    card.querySelector('.btn-pl-menu')?.addEventListener('click', (e) => {
      e.stopPropagation();
      openPlaylistActionMenu(pl);
    });

    // Clic en la tarjeta abre su detalle
    card.addEventListener('click', () => {
      openPlaylistDetail(pl.id);
    });

    grid.appendChild(card);
  });

  container.innerHTML = '';
  container.appendChild(grid);
}

// openPlaylistDetail muestra la pantalla completa de canciones de una playlist con controles de reproducción, orden y borrado.
async function openPlaylistDetail(playlistId) {
  state.ui.detailView = { type: 'playlist', id: playlistId };
  const container = document.getElementById('libraryContent');
  if (!container) return;

  container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Cargando canciones de la playlist...</div>';

  try {
    const detail = await api.getPlaylistDetail(playlistId);
    const pl = detail;
    const tracks = detail.tracks || [];

    const coverSrc = pl.cover_url ? sanitizeCoverURL(pl.cover_url, '') : '';
    const coverHTML = coverSrc
      ? `<img src="${escapeHtml(coverSrc)}" alt="${escapeHtml(pl.name)}" decoding="async" data-fallback-hide-next="1" style="width:130px; height:130px; border-radius:var(--radius-md); object-fit:cover; box-shadow:0 8px 24px rgba(0,0,0,0.4);"/>`
      : '';
    const fallbackDisplay = coverSrc ? 'none' : 'flex';

    container.innerHTML = `
      <div style="margin-bottom:16px;">
        <button id="btnBackToPlaylists" class="btn-secondary" style="margin-bottom:14px; padding:6px 14px; font-size:0.85rem; border-radius:var(--radius-full);">
          ← Volver a Playlists
        </button>

        <div class="playlist-detail-header" style="background:linear-gradient(135deg, rgba(99,102,241,0.2) 0%, rgba(139,92,246,0.1) 100%); border:1px solid var(--border-subtle); border-radius:var(--radius-lg); padding:20px; display:flex; flex-wrap:wrap; gap:20px; align-items:center;">
          <div style="position:relative; width:130px; height:130px; flex-shrink:0;">
            ${coverHTML}
            <div style="width:130px; height:130px; border-radius:var(--radius-md); background:var(--bg-surface-elevated); display:${fallbackDisplay}; align-items:center; justify-content:center; font-size:3rem; color:var(--accent-light);">
              🎵
            </div>
          </div>

          <div style="flex:1; min-width:220px;">
            <div style="display:flex; align-items:center; gap:10px; margin-bottom:6px;">
              <span class="badge-format" style="background:var(--accent); color:#ffffff; font-weight:700;">PLAYLIST</span>
              <span style="font-size:0.8rem; color:var(--text-muted);">${tracks.length} canciones • ${formatPlaylistDuration(pl.duration)}</span>
            </div>
            <h2 style="font-size:1.6rem; font-weight:800; color:var(--text-primary); margin:0 0 6px 0;">
              ${escapeHtml(pl.name)}
            </h2>
            <p style="font-size:0.9rem; color:var(--text-secondary); margin:0 0 16px 0; line-height:1.4;">
              ${escapeHtml(pl.description || 'Lista de reproducción personalizada')}
            </p>

            <div style="display:flex; flex-wrap:wrap; gap:8px;">
              <button id="btnPlayAllPlaylist" class="btn-primary" style="padding:8px 18px; font-size:0.88rem; font-weight:700; border-radius:var(--radius-full);">
                ▶ Reproducir Todo
              </button>
              <button id="btnShufflePlaylist" class="btn-secondary" style="padding:8px 14px; font-size:0.88rem; border-radius:var(--radius-full);">
                🔀 Aleatorio
              </button>
              <button id="btnAppendPlaylist" class="btn-secondary" style="padding:8px 14px; font-size:0.88rem; border-radius:var(--radius-full);">
                ➕ A la Cola
              </button>
              <button id="btnExportPlaylistM3U" class="btn-secondary" style="padding:8px 14px; font-size:0.88rem; border-radius:var(--radius-full);">
                💾 Exportar M3U
              </button>
              <button id="btnEditPlaylistInfo" class="btn-secondary" style="padding:8px 12px; font-size:0.88rem; border-radius:var(--radius-full);" title="Editar nombre o descripción">
                ✏️
              </button>
              <button id="btnDeletePlaylistDetail" class="btn-secondary" style="padding:8px 12px; font-size:0.88rem; border-radius:var(--radius-full); color:var(--color-danger);" title="Eliminar playlist">
                🗑️
              </button>
            </div>
          </div>
        </div>
      </div>

      <div class="playlist-tracks-section">
        <h3 style="font-size:1.1rem; font-weight:700; margin:16px 0 10px 0;">Canciones en la lista</h3>
        <div id="playlistTracksList" class="playlist-tracks-list"></div>
      </div>
    `;

    document.getElementById('btnBackToPlaylists')?.addEventListener('click', () => {
      navigateBackFromDetail();
    });

    document.getElementById('btnPlayAllPlaylist')?.addEventListener('click', async () => {
      try {
        await api.playPlaylist(playlistId, 'play_now', false);
        showToast(`▶ Reproduciendo "${pl.name}"`);
      } catch (err) {
        showToast(`Error: ${err.message}`);
      }
    });

    document.getElementById('btnShufflePlaylist')?.addEventListener('click', async () => {
      try {
        await api.playPlaylist(playlistId, 'play_now', true);
        showToast(`🔀 Reproduciendo "${pl.name}" en orden aleatorio`);
      } catch (err) {
        showToast(`Error: ${err.message}`);
      }
    });

    document.getElementById('btnAppendPlaylist')?.addEventListener('click', async () => {
      try {
        await api.playPlaylist(playlistId, 'append', false);
        showToast(`➕ Añadidas ${tracks.length} canciones a la cola`);
      } catch (err) {
        showToast(`Error: ${err.message}`);
      }
    });

    document.getElementById('btnExportPlaylistM3U')?.addEventListener('click', () => {
      triggerFileDownload(api.exportPlaylistURL(playlistId), `${pl.name || 'playlist'}.m3u8`);
      showToast(`Descargando archivo M3U8 de "${pl.name}"`);
    });

    document.getElementById('btnEditPlaylistInfo')?.addEventListener('click', () => {
      openEditPlaylistModal(pl);
    });

    document.getElementById('btnDeletePlaylistDetail')?.addEventListener('click', async () => {
      if (confirm(`¿Seguro que deseas eliminar la playlist "${pl.name}"?`)) {
        try {
          await api.deletePlaylist(playlistId);
          showToast(`Playlist "${pl.name}" eliminada`);
          hasLoadedPlaylists = false;
          navigateBackFromDetail();
        } catch (err) {
          showToast(`Error al eliminar: ${err.message}`);
        }
      }
    });

    const listEl = document.getElementById('playlistTracksList');
    if (!listEl) return;

    if (tracks.length === 0) {
      listEl.innerHTML = `
        <div style="text-align:center; padding:40px; color:var(--text-muted); background:var(--bg-surface); border-radius:var(--radius-md); border:1px dashed var(--border-subtle);">
          Esta playlist aún no tiene canciones.<br/>
          Explora la biblioteca y pulsa <b>⋮ > Añadir a Playlist...</b> en cualquier canción para incorporarla aquí.
        </div>
      `;
      return;
    }

    const fragment = document.createDocumentFragment();
    tracks.forEach((track, idx) => {
      const row = document.createElement('div');
      row.className = 'track-row playlist-track-row';
      row.style.cssText = 'display:flex; align-items:center; gap:12px; padding:10px 14px; background:var(--bg-surface); border-radius:var(--radius-sm); margin-bottom:6px; cursor:pointer;';

      const isFirst = idx === 0;
      const isLast = idx === tracks.length - 1;

      row.innerHTML = `
        <div class="pl-reorder-controls" style="display:flex; flex-direction:column; gap:2px; flex-shrink:0;">
          <button type="button" class="btn-pl-up" title="Subir" ${isFirst ? 'disabled' : ''} style="background:none; border:none; color:var(--text-secondary); font-size:0.75rem; padding:1px 4px; line-height:1; ${isFirst ? 'opacity:0.25; cursor:default;' : 'cursor:pointer;'}">
            ▲
          </button>
          <button type="button" class="btn-pl-down" title="Bajar" ${isLast ? 'disabled' : ''} style="background:none; border:none; color:var(--text-secondary); font-size:0.75rem; padding:1px 4px; line-height:1; ${isLast ? 'opacity:0.25; cursor:default;' : 'cursor:pointer;'}">
            ▼
          </button>
        </div>

        <span class="track-number" style="min-width:24px; font-weight:700; color:var(--text-muted); font-size:0.82rem;">
          #${idx + 1}
        </span>

        <div class="track-info" style="flex:1; min-width:0;">
          <div class="track-title" style="font-weight:600; color:var(--text-primary); overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">
            ${escapeHtml(track.title || 'Canción')}
          </div>
          <div class="track-artist" style="font-size:0.8rem; color:var(--text-muted); overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">
            ${escapeHtml(track.artist || 'Artista desconocido')} • ${escapeHtml(track.album || '')}
          </div>
        </div>

        <span class="track-duration" style="font-size:0.8rem; color:var(--text-muted); flex-shrink:0;">
          ${formatTime(track.duration)}
        </span>

        <button type="button" class="btn-pl-remove btn-icon" title="Quitar de esta playlist" style="width:30px; height:30px; border:none; background:transparent; color:var(--text-muted); font-size:1rem; cursor:pointer; flex-shrink:0;">
          ✕
        </button>
      `;

      row.querySelector('.pl-reorder-controls')?.addEventListener('click', (e) => {
        e.stopPropagation();
      });

      // Clic en la fila reproduce la playlist desde este punto
      row.addEventListener('click', async () => {
        const sliceTracks = tracks.slice(idx);
        await api.addToQueue({ track_ids: sliceTracks.map((t) => t.id), mode: 'play_now', clear_first: true });
        showToast(`▶ Reproduciendo desde "${track.title}"`);
      });

      // Subir posición
      row.querySelector('.btn-pl-up')?.addEventListener('click', async (e) => {
        e.stopPropagation();
        if (isFirst) return;
        try {
          await api.reorderPlaylistTrack(playlistId, idx, idx - 1);
          openPlaylistDetail(playlistId);
        } catch (err) {
          showToast(`Error al reordenar: ${err.message}`);
        }
      });

      // Bajar posición
      row.querySelector('.btn-pl-down')?.addEventListener('click', async (e) => {
        e.stopPropagation();
        if (isLast) return;
        try {
          await api.reorderPlaylistTrack(playlistId, idx, idx + 1);
          openPlaylistDetail(playlistId);
        } catch (err) {
          showToast(`Error al reordenar: ${err.message}`);
        }
      });

      // Quitar de la playlist
      row.querySelector('.btn-pl-remove')?.addEventListener('click', async (e) => {
        e.stopPropagation();
        try {
          await api.removeTrackFromPlaylist(playlistId, idx);
          showToast(`Pista eliminada de la playlist`);
          openPlaylistDetail(playlistId);
        } catch (err) {
          showToast(`Error al retirar pista: ${err.message}`);
        }
      });

      fragment.appendChild(row);
    });
    listEl.appendChild(fragment);
  } catch (err) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--color-danger);">Error al abrir la playlist: ' + escapeHtml(err.message || '') + '</div>';
  }
}

// openAddToPlaylistModal abre el diálogo emergente para añadir una o varias pistas a una playlist existente o nueva.
async function openAddToPlaylistModal(trackOrTracks) {
  const existing = document.getElementById('addToPlaylistModal');
  if (existing) existing.remove();

  let trackIDs = [];
  let summaryTitle = '';
  if (Array.isArray(trackOrTracks)) {
    trackIDs = trackOrTracks.map((t) => (typeof t === 'object' ? t.id : Number(t))).filter(Boolean);
    summaryTitle = `${trackIDs.length} canciones seleccionadas`;
  } else if (trackOrTracks && typeof trackOrTracks === 'object') {
    trackIDs = [trackOrTracks.id];
    summaryTitle = `"${trackOrTracks.title || 'Canción'}" — ${trackOrTracks.artist || ''}`;
  }

  if (trackIDs.length === 0) {
    showToast('No se seleccionaron canciones para añadir a la playlist');
    return;
  }

  // Cargar playlists disponibles
  let playlists = [];
  try {
    playlists = (await api.getPlaylists()) || [];
  } catch {
    playlists = [];
  }

  const modal = document.createElement('div');
  modal.id = 'addToPlaylistModal';
  modal.style.cssText = 'position:fixed; inset:0; z-index:9999; background:rgba(0,0,0,0.85); backdrop-filter:blur(10px); display:flex; align-items:flex-end; justify-content:center; padding:0;';

  const plListHTML = playlists.length === 0
    ? '<div style="padding:20px; text-align:center; color:var(--text-muted); font-size:0.88rem;">Aún no tienes ninguna playlist creada. ¡Escribe un nombre arriba para crear tu primera lista!</div>'
    : playlists.map((pl) => `
        <div class="add-pl-item" data-pl-id="${pl.id}" style="display:flex; align-items:center; justify-content:space-between; padding:12px 14px; background:var(--bg-surface-elevated); border:1px solid var(--border-subtle); border-radius:var(--radius-sm); margin-bottom:8px; cursor:pointer;">
          <div style="min-width:0;">
            <div style="font-weight:700; color:var(--text-primary); font-size:0.95rem; overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">
              ${escapeHtml(pl.name)}
            </div>
            <div style="font-size:0.78rem; color:var(--text-muted);">
              ${pl.track_count} temas • ${formatPlaylistDuration(pl.duration)}
            </div>
          </div>
          <button type="button" class="btn-secondary" style="padding:6px 14px; font-size:0.8rem; pointer-events:none;">
            + Añadir
          </button>
        </div>
      `).join('');

  modal.innerHTML = `
    <div style="width:100%; max-width:540px; max-height:85vh; background:var(--bg-surface); border-top-left-radius:var(--radius-xl); border-top-right-radius:var(--radius-xl); border:1px solid var(--border-subtle); display:flex; flex-direction:column; overflow:hidden; box-shadow:0 -10px 40px rgba(0,0,0,0.7);">
      <div style="padding:16px; border-bottom:1px solid var(--border-subtle); display:flex; justify-content:space-between; align-items:center;">
        <div>
          <h3 style="font-size:1.15rem; font-weight:800; color:var(--text-primary); margin:0 0 2px 0;">📑 Añadir a Playlist</h3>
          <p style="font-size:0.8rem; color:var(--text-muted); margin:0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; max-width:320px;">${escapeHtml(summaryTitle)}</p>
        </div>
        <button id="btnCloseAddToPlModal" style="background:none; border:none; color:var(--text-muted); font-size:1.3rem; cursor:pointer; padding:6px 10px;">✕</button>
      </div>

      <div style="padding:16px; overflow-y:auto; flex:1;">
        <!-- Crear nueva y añadir inmediatamente -->
        <div style="margin-bottom:18px; background:var(--bg-surface-elevated); padding:14px; border-radius:var(--radius-md); border:1px dashed var(--border-subtle);">
          <label style="font-size:0.75rem; font-weight:700; color:var(--accent-light); text-transform:uppercase; display:block; margin-bottom:8px;">
            Crear nueva playlist y añadir aquí:
          </label>
          <div style="display:flex; gap:8px;">
            <input type="text" id="inputNewPlInlineName" placeholder="Nombre de la nueva playlist..." 
                   style="flex:1; height:42px; border-radius:var(--radius-sm); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-primary); padding:0 12px; font-size:0.9rem; outline:none;"/>
            <button type="button" id="btnCreateAndAddInline" class="btn-primary" style="height:42px; padding:0 16px; font-size:0.85rem; font-weight:700; white-space:nowrap;">
              Crear y Añadir
            </button>
          </div>
        </div>

        <div style="font-size:0.75rem; font-weight:700; color:var(--text-muted); text-transform:uppercase; margin-bottom:10px;">
          O elige una playlist existente:
        </div>
        <div id="plItemsList">${plListHTML}</div>
      </div>
    </div>
  `;

  document.body.appendChild(modal);

  const closeModal = () => modal.remove();
  document.getElementById('btnCloseAddToPlModal')?.addEventListener('click', closeModal);
  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeModal();
  });

  // Manejador para crear nueva playlist y añadir
  document.getElementById('btnCreateAndAddInline')?.addEventListener('click', async () => {
    const input = document.getElementById('inputNewPlInlineName');
    const name = (input ? input.value : '').trim();
    if (!name) {
      showToast('Por favor escribe un nombre para la playlist');
      return;
    }
    try {
      const newPL = await api.createPlaylist(name, '');
      await api.addTracksToPlaylist(newPL.id, trackIDs);
      showToast(`Playlist "${newPL.name}" creada y canciones añadidas`);
      hasLoadedPlaylists = false;
      closeModal();
      if (state.ui.activeSubTab === 'playlists') {
        renderPlaylistsView(document.getElementById('libraryContent'), true);
      }
    } catch (err) {
      showToast(`Error: ${err.message}`);
    }
  });

  // Manejador de clic en cada playlist existente
  modal.querySelectorAll('.add-pl-item').forEach((item) => {
    item.addEventListener('click', async () => {
      const plId = item.dataset.plId;
      if (!plId) return;
      try {
        await api.addTracksToPlaylist(plId, trackIDs);
        const plName = item.querySelector('div')?.firstElementChild?.textContent || 'la playlist';
        showToast(`Añadida(s) a ${plName.trim()}`);
        hasLoadedPlaylists = false;
        closeModal();
      } catch (err) {
        showToast(`Error: ${err.message}`);
      }
    });
  });
}

// openNewPlaylistModal abre un diálogo modal para crear una playlist vacía desde la vista principal.
function openNewPlaylistModal() {
  const existing = document.getElementById('newPlaylistModal');
  if (existing) existing.remove();

  const modal = document.createElement('div');
  modal.id = 'newPlaylistModal';
  modal.style.cssText = 'position:fixed; inset:0; z-index:9999; background:rgba(0,0,0,0.85); backdrop-filter:blur(10px); display:flex; align-items:center; justify-content:center; padding:16px;';

  modal.innerHTML = `
    <div style="width:100%; max-width:440px; background:var(--bg-surface); border:1px solid var(--border-subtle); border-radius:var(--radius-xl); overflow:hidden; box-shadow:0 16px 40px rgba(0,0,0,0.7);">
      <div style="padding:16px; border-bottom:1px solid var(--border-subtle); display:flex; justify-content:space-between; align-items:center;">
        <h3 style="font-size:1.15rem; font-weight:800; color:var(--text-primary); margin:0;">➕ Nueva Playlist</h3>
        <button id="btnCloseNewPlModal" style="background:none; border:none; color:var(--text-muted); font-size:1.2rem; cursor:pointer;">✕</button>
      </div>
      <div style="padding:20px;">
        <label style="font-size:0.75rem; font-weight:700; color:var(--text-secondary); text-transform:uppercase; display:block; margin-bottom:6px;">Nombre de la lista:</label>
        <input type="text" id="inputNewPlName" placeholder="Ej: Favoritas Rock 80s" 
               style="width:100%; height:44px; border-radius:var(--radius-sm); background:var(--bg-surface-elevated); border:1px solid var(--border-subtle); color:var(--text-primary); padding:0 12px; font-size:0.95rem; outline:none; margin-bottom:14px;"/>

        <label style="font-size:0.75rem; font-weight:700; color:var(--text-secondary); text-transform:uppercase; display:block; margin-bottom:6px;">Descripción (opcional):</label>
        <textarea id="inputNewPlDesc" placeholder="Breve descripción o temática..." rows="3"
                  style="width:100%; border-radius:var(--radius-sm); background:var(--bg-surface-elevated); border:1px solid var(--border-subtle); color:var(--text-primary); padding:10px 12px; font-size:0.88rem; outline:none; resize:none; margin-bottom:18px;"></textarea>

        <div style="display:flex; justify-content:flex-end; gap:8px;">
          <button type="button" id="btnCancelNewPl" class="btn-secondary" style="padding:10px 16px;">Cancelar</button>
          <button type="button" id="btnSaveNewPl" class="btn-primary" style="padding:10px 20px; font-weight:700;">Crear Playlist</button>
        </div>
      </div>
    </div>
  `;

  document.body.appendChild(modal);

  const closeModal = () => modal.remove();
  document.getElementById('btnCloseNewPlModal')?.addEventListener('click', closeModal);
  document.getElementById('btnCancelNewPl')?.addEventListener('click', closeModal);
  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeModal();
  });

  document.getElementById('btnSaveNewPl')?.addEventListener('click', async () => {
    const nameInput = document.getElementById('inputNewPlName');
    const descInput = document.getElementById('inputNewPlDesc');
    const name = (nameInput ? nameInput.value : '').trim();
    const desc = descInput ? descInput.value.trim() : '';

    if (!name) {
      showToast('Por favor escribe un nombre para la playlist');
      return;
    }

    try {
      const pl = await api.createPlaylist(name, desc);
      showToast(`Playlist "${pl.name}" creada con éxito`);
      hasLoadedPlaylists = false;
      closeModal();
      if (state.ui.activeSubTab === 'playlists') {
        renderPlaylistsView(document.getElementById('libraryContent'), true);
      }
    } catch (err) {
      showToast(`Error: ${err.message}`);
    }
  });
}

// openEditPlaylistModal abre el diálogo para modificar el nombre o descripción de una lista existente.
function openEditPlaylistModal(pl) {
  const existing = document.getElementById('editPlaylistModal');
  if (existing) existing.remove();

  const modal = document.createElement('div');
  modal.id = 'editPlaylistModal';
  modal.style.cssText = 'position:fixed; inset:0; z-index:9999; background:rgba(0,0,0,0.85); backdrop-filter:blur(10px); display:flex; align-items:center; justify-content:center; padding:16px;';

  modal.innerHTML = `
    <div style="width:100%; max-width:440px; background:var(--bg-surface); border:1px solid var(--border-subtle); border-radius:var(--radius-xl); overflow:hidden; box-shadow:0 16px 40px rgba(0,0,0,0.7);">
      <div style="padding:16px; border-bottom:1px solid var(--border-subtle); display:flex; justify-content:space-between; align-items:center;">
        <h3 style="font-size:1.15rem; font-weight:800; color:var(--text-primary); margin:0;">✏️ Editar Playlist</h3>
        <button id="btnCloseEditPlModal" style="background:none; border:none; color:var(--text-muted); font-size:1.2rem; cursor:pointer;">✕</button>
      </div>
      <div style="padding:20px;">
        <label style="font-size:0.75rem; font-weight:700; color:var(--text-secondary); text-transform:uppercase; display:block; margin-bottom:6px;">Nombre de la lista:</label>
        <input type="text" id="inputEditPlName" value="${escapeHtml(pl.name)}" 
               style="width:100%; height:44px; border-radius:var(--radius-sm); background:var(--bg-surface-elevated); border:1px solid var(--border-subtle); color:var(--text-primary); padding:0 12px; font-size:0.95rem; outline:none; margin-bottom:14px;"/>

        <label style="font-size:0.75rem; font-weight:700; color:var(--text-secondary); text-transform:uppercase; display:block; margin-bottom:6px;">Descripción:</label>
        <textarea id="inputEditPlDesc" rows="3"
                  style="width:100%; border-radius:var(--radius-sm); background:var(--bg-surface-elevated); border:1px solid var(--border-subtle); color:var(--text-primary); padding:10px 12px; font-size:0.88rem; outline:none; resize:none; margin-bottom:18px;">${escapeHtml(pl.description || '')}</textarea>

        <div style="display:flex; justify-content:flex-end; gap:8px;">
          <button type="button" id="btnCancelEditPl" class="btn-secondary" style="padding:10px 16px;">Cancelar</button>
          <button type="button" id="btnSaveEditPl" class="btn-primary" style="padding:10px 20px; font-weight:700;">Guardar Cambios</button>
        </div>
      </div>
    </div>
  `;

  document.body.appendChild(modal);

  const closeModal = () => modal.remove();
  document.getElementById('btnCloseEditPlModal')?.addEventListener('click', closeModal);
  document.getElementById('btnCancelEditPl')?.addEventListener('click', closeModal);
  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeModal();
  });

  document.getElementById('btnSaveEditPl')?.addEventListener('click', async () => {
    const nameInput = document.getElementById('inputEditPlName');
    const descInput = document.getElementById('inputEditPlDesc');
    const name = (nameInput ? nameInput.value : '').trim();
    const desc = descInput ? descInput.value.trim() : '';

    if (!name) {
      showToast('El nombre de la playlist no puede estar vacío');
      return;
    }

    try {
      await api.updatePlaylist(pl.id, name, desc);
      showToast('Playlist actualizada');
      hasLoadedPlaylists = false;
      closeModal();
      if (state.ui.detailView && state.ui.detailView.type === 'playlist') {
        openPlaylistDetail(pl.id);
      } else {
        renderPlaylistsView(document.getElementById('libraryContent'), true);
      }
    } catch (err) {
      showToast(`Error: ${err.message}`);
    }
  });
}

// openPlaylistActionMenu despliega un menú flotante con acciones contextuales para una tarjeta de playlist.
function openPlaylistActionMenu(pl) {
  const existing = document.getElementById('playlistActionMenuModal');
  if (existing) existing.remove();

  const modal = document.createElement('div');
  modal.id = 'playlistActionMenuModal';
  modal.style.cssText = 'position:fixed; inset:0; z-index:9999; background:rgba(0,0,0,0.8); backdrop-filter:blur(6px); display:flex; align-items:flex-end; justify-content:center;';

  modal.innerHTML = `
    <div style="width:100%; max-width:480px; background:var(--bg-surface); border-top-left-radius:var(--radius-xl); border-top-right-radius:var(--radius-xl); border:1px solid var(--border-subtle); padding:16px; box-shadow:0 -10px 30px rgba(0,0,0,0.6);">
      <div style="font-weight:700; font-size:1.05rem; color:var(--text-primary); margin-bottom:12px; border-bottom:1px solid var(--border-subtle); padding-bottom:8px;">
        ${escapeHtml(pl.name)}
      </div>
      <div style="display:flex; flex-direction:column; gap:4px;">
        <button id="pmenuEdit" class="context-menu-action" style="padding:12px 10px; display:flex; align-items:center; gap:10px; border-radius:var(--radius-sm); border:none; background:none; color:var(--text-primary); cursor:pointer; width:100%; text-align:left;">
          ✏️ <span>Editar Nombre y Descripción</span>
        </button>
        <button id="pmenuExport" class="context-menu-action" style="padding:12px 10px; display:flex; align-items:center; gap:10px; border-radius:var(--radius-sm); border:none; background:none; color:var(--text-primary); cursor:pointer; width:100%; text-align:left;">
          💾 <span>Exportar Archivo M3U8</span>
        </button>
        <button id="pmenuDelete" class="context-menu-action" style="padding:12px 10px; display:flex; align-items:center; gap:10px; border-radius:var(--radius-sm); border:none; background:none; color:var(--color-danger); cursor:pointer; width:100%; text-align:left;">
          🗑️ <span>Eliminar Playlist</span>
        </button>
        <button id="pmenuCancel" class="btn-secondary" style="margin-top:10px; width:100%; padding:10px; justify-content:center;">
          Cancelar
        </button>
      </div>
    </div>
  `;

  document.body.appendChild(modal);

  const closeModal = () => modal.remove();
  document.getElementById('pmenuCancel')?.addEventListener('click', closeModal);
  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeModal();
  });

  document.getElementById('pmenuEdit')?.addEventListener('click', () => {
    closeModal();
    openEditPlaylistModal(pl);
  });

  document.getElementById('pmenuExport')?.addEventListener('click', () => {
    closeModal();
    triggerFileDownload(api.exportPlaylistURL(pl.id), `${pl.name || 'playlist'}.m3u8`);
    showToast(`Descargando M3U8 de "${pl.name}"`);
  });

  document.getElementById('pmenuDelete')?.addEventListener('click', async () => {
    closeModal();
    if (confirm(`¿Estás seguro de que deseas eliminar permanentemente la playlist "${pl.name}"?`)) {
      try {
        await api.deletePlaylist(pl.id);
        showToast(`Playlist "${pl.name}" eliminada`);
        hasLoadedPlaylists = false;
        renderPlaylistsView(document.getElementById('libraryContent'), true);
      } catch (err) {
        showToast(`Error al eliminar: ${err.message}`);
      }
    }
  });
}

// openImportM3UModal abre el cuadro de diálogo para subir o pegar archivos de lista de reproducción M3U.
function openImportM3UModal() {
  const existing = document.getElementById('importM3UModal');
  if (existing) existing.remove();

  const modal = document.createElement('div');
  modal.id = 'importM3UModal';
  modal.style.cssText = 'position:fixed; inset:0; z-index:9999; background:rgba(0,0,0,0.85); backdrop-filter:blur(10px); display:flex; align-items:center; justify-content:center; padding:16px;';

  modal.innerHTML = `
    <div style="width:100%; max-width:480px; background:var(--bg-surface); border:1px solid var(--border-subtle); border-radius:var(--radius-xl); overflow:hidden; box-shadow:0 16px 40px rgba(0,0,0,0.7);">
      <div style="padding:16px; border-bottom:1px solid var(--border-subtle); display:flex; justify-content:space-between; align-items:center;">
        <h3 style="font-size:1.15rem; font-weight:800; color:var(--text-primary); margin:0;">📥 Importar Lista M3U / M3U8</h3>
        <button id="btnCloseImportM3UModal" style="background:none; border:none; color:var(--text-muted); font-size:1.2rem; cursor:pointer;">✕</button>
      </div>
      <div style="padding:20px;">
        <p style="font-size:0.85rem; color:var(--text-secondary); line-height:1.4; margin:0 0 16px 0;">
          Selecciona un archivo .m3u o .m3u8 de tu dispositivo. AuraBox buscará las canciones coincidentes en tu almacenamiento local y NAS.
        </p>

        <label style="font-size:0.75rem; font-weight:700; color:var(--text-secondary); text-transform:uppercase; display:block; margin-bottom:6px;">Nombre de la lista (opcional):</label>
        <input type="text" id="inputImportM3UName" placeholder="Dejar vacío para usar el nombre del archivo..." 
               style="width:100%; height:44px; border-radius:var(--radius-sm); background:var(--bg-surface-elevated); border:1px solid var(--border-subtle); color:var(--text-primary); padding:0 12px; font-size:0.95rem; outline:none; margin-bottom:16px;"/>

        <div style="border:2px dashed var(--border-subtle); border-radius:var(--radius-md); padding:24px 16px; text-align:center; background:var(--bg-surface-elevated); margin-bottom:18px;">
          <input type="file" id="inputFileM3U" accept=".m3u,.m3u8,audio/x-mpegurl" style="display:none;"/>
          <button type="button" class="btn-secondary" id="btnTriggerFileM3U" style="padding:8px 18px; margin:0 auto 8px auto; border-radius:var(--radius-full);">
            📁 Seleccionar Archivo M3U
          </button>
          <div id="m3uSelectedFileName" style="font-size:0.82rem; color:var(--text-muted);">Ningún archivo seleccionado</div>
        </div>

        <div style="display:flex; justify-content:flex-end; gap:8px;">
          <button type="button" id="btnCancelImportM3U" class="btn-secondary" style="padding:10px 16px;">Cancelar</button>
          <button type="button" id="btnSubmitImportM3U" class="btn-primary" style="padding:10px 20px; font-weight:700;" disabled>
            Importar M3U
          </button>
        </div>
      </div>
    </div>
  `;

  document.body.appendChild(modal);

  const closeModal = () => modal.remove();
  document.getElementById('btnCloseImportM3UModal')?.addEventListener('click', closeModal);
  document.getElementById('btnCancelImportM3U')?.addEventListener('click', closeModal);
  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeModal();
  });

  const fileInput = document.getElementById('inputFileM3U');
  const triggerBtn = document.getElementById('btnTriggerFileM3U');
  const fileNameLabel = document.getElementById('m3uSelectedFileName');
  const submitBtn = document.getElementById('btnSubmitImportM3U');
  let selectedFile = null;

  triggerBtn?.addEventListener('click', () => {
    fileInput?.click();
  });

  fileInput?.addEventListener('change', () => {
    if (fileInput.files && fileInput.files[0]) {
      selectedFile = fileInput.files[0];
      if (fileNameLabel) fileNameLabel.textContent = selectedFile.name;
      if (submitBtn) submitBtn.disabled = false;
      const nameInput = document.getElementById('inputImportM3UName');
      if (nameInput && !nameInput.value) {
        nameInput.value = selectedFile.name.replace(/\.[^/.]+$/, '');
      }
    }
  });

  submitBtn?.addEventListener('click', async () => {
    if (!selectedFile) return;
    submitBtn.disabled = true;
    submitBtn.textContent = 'Importando...';

    const nameInput = document.getElementById('inputImportM3UName');
    const name = nameInput ? nameInput.value.trim() : '';

    try {
      const res = await api.importPlaylistM3U(name, selectedFile);
      showToast(`Playlist "${res.playlist?.name || 'Importada'}" creada con ${res.matched_tracks || 0} canciones`);
      hasLoadedPlaylists = false;
      closeModal();
      if (state.ui.activeSubTab === 'playlists') {
        renderPlaylistsView(document.getElementById('libraryContent'), true);
      }
    } catch (err) {
      submitBtn.disabled = false;
      submitBtn.textContent = 'Importar M3U';
      showToast(`Error al importar: ${err.message}`);
    }
  });
}


// Variables de estado del catálogo de Podcasts
let cachedPodcasts = [];
let hasLoadedPodcasts = false;
let podcastFilterQuery = '';
let podcastFavoritesOnly = false;
let episodeFilterMode = 'all'; // 'all', 'unplayed', 'favorites'
let episodeSortOrder = 'newest'; // 'newest', 'oldest'
let episodeFilterQuery = '';

// renderPodcastsView dibuja la barra de herramientas de podcasts una sola vez y delega la rejilla a renderPodcastsContent para conservar el foco de escritura.
async function renderPodcastsView(container, forceRefresh = false) {
  if (!hasLoadedPodcasts || forceRefresh || !cachedPodcasts) {
    container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Cargando catálogo de podcasts...</div>';
    try {
      cachedPodcasts = (await api.getPodcasts()) || [];
      hasLoadedPodcasts = true;
    } catch {
      container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--color-danger);">Error al cargar podcasts</div>';
      return;
    }
  }

  let filterEl = document.getElementById('podcastFilterInput');
  let contentArea = document.getElementById('podcastsContentArea');

  if (!filterEl || !contentArea) {
    const favTotalCount = cachedPodcasts.filter((p) => p.favorite).length;
    container.innerHTML = `
      <div class="podcasts-toolbar">
        <div class="podcast-filter-chips" style="display:flex; gap:6px; align-items:center;">
          <button type="button" class="podcast-filter-chip ${!podcastFavoritesOnly ? 'active' : ''}" id="btnPodFilterAll">
            Todos (${cachedPodcasts.length})
          </button>
          <button type="button" class="podcast-filter-chip ${podcastFavoritesOnly ? 'active' : ''}" id="btnPodFilterFav">
            ❤️ Favoritos (${favTotalCount})
          </button>
        </div>

        <input type="text" id="podcastFilterInput" placeholder="Filtrar podcasts por título o autor..." value="${escapeHtml(podcastFilterQuery)}" style="height:38px; padding:0 14px; font-size:0.85rem; border-radius:var(--radius-full); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-primary); outline:none; flex:1; min-width:180px;"/>
        <span class="badge-format" id="podcastCountBadge" style="background:var(--bg-surface); color:var(--text-secondary); font-size:0.75rem; white-space:nowrap;">0 programas</span>

        <button type="button" id="btnPodcastSearchOnline" class="btn-secondary" title="Buscar nuevos podcasts en la red" style="height:38px; padding:0 14px; font-size:0.82rem; border-radius:var(--radius-full); font-weight:700; white-space:nowrap; background:var(--accent); border-color:var(--accent); color:#ffffff;">
          🔍 Buscar en la Red
        </button>
        <button type="button" id="btnPodcastImportOPML" class="btn-secondary" title="Importar archivo OPML" style="height:38px; padding:0 12px; font-size:0.82rem; border-radius:var(--radius-full); font-weight:600; white-space:nowrap;">
          📥 Importar OPML
        </button>
        <button type="button" id="btnPodcastExportOPML" class="btn-secondary" title="Exportar mis suscripciones a archivo OPML" style="height:38px; padding:0 12px; font-size:0.82rem; border-radius:var(--radius-full); font-weight:600; white-space:nowrap;">
          📤 Exportar
        </button>
        <button type="button" id="btnPodcastRefresh" class="btn-secondary" title="Actualizar episodios de los feeds" style="height:38px; width:38px; padding:0; display:flex; align-items:center; justify-content:center; border-radius:var(--radius-full); font-size:0.9rem;">
          🔄
        </button>
      </div>

      <div id="podcastsContentArea"></div>
    `;

    filterEl = document.getElementById('podcastFilterInput');
    if (filterEl) {
      filterEl.addEventListener('input', (e) => {
        podcastFilterQuery = e.target.value;
        renderPodcastsContent(container);
      });
    }

    document.getElementById('btnPodFilterAll')?.addEventListener('click', () => {
      podcastFavoritesOnly = false;
      renderPodcastsContent(container);
    });
    document.getElementById('btnPodFilterFav')?.addEventListener('click', () => {
      podcastFavoritesOnly = true;
      renderPodcastsContent(container);
    });
    document.getElementById('btnPodcastSearchOnline')?.addEventListener('click', () => openPodcastSearchModal());
    document.getElementById('btnPodcastImportOPML')?.addEventListener('click', () => openPodcastOPMLModal());
    document.getElementById('btnPodcastExportOPML')?.addEventListener('click', () => {
      triggerFileDownload(api.exportOPMLURL(), 'aurabox-podcasts.opml');
      showToast('Descargando archivo OPML con tus suscripciones');
    });
    document.getElementById('btnPodcastRefresh')?.addEventListener('click', async () => {
      showToast('Actualizando feeds de podcasts...');
      try {
        await api.refreshPodcasts();
        showToast('Actualización de podcasts en curso');
        setTimeout(() => {
          renderPodcastsView(container, true);
        }, 1500);
      } catch {
        showToast('Error al refrescar podcasts');
      }
    });
  }

  renderPodcastsContent(container);
}

// renderPodcastsContent actualiza las tarjetas filtradas de podcasts sin reconstruir el input ni perder el foco al escribir.
function renderPodcastsContent(container) {
  const contentArea = document.getElementById('podcastsContentArea');
  if (!contentArea) return;

  const favTotalCount = cachedPodcasts.filter((p) => p.favorite).length;
  const allBtn = document.getElementById('btnPodFilterAll');
  const favBtn = document.getElementById('btnPodFilterFav');
  if (allBtn) {
    allBtn.classList.toggle('active', !podcastFavoritesOnly);
    allBtn.textContent = `Todos (${cachedPodcasts.length})`;
  }
  if (favBtn) {
    favBtn.classList.toggle('active', podcastFavoritesOnly);
    favBtn.textContent = `❤️ Favoritos (${favTotalCount})`;
  }

  let filtered = cachedPodcasts;
  if (podcastFavoritesOnly) {
    filtered = filtered.filter((p) => p.favorite);
  }

  const q = podcastFilterQuery.trim().toLowerCase();
  if (q) {
    filtered = filtered.filter((p) =>
      (p.title && p.title.toLowerCase().includes(q)) ||
      (p.author && p.author.toLowerCase().includes(q))
    );
  }

  const countBadge = document.getElementById('podcastCountBadge');
  if (countBadge) {
    countBadge.textContent = `${filtered.length} programas`;
  }

  if (filtered.length === 0) {
    contentArea.innerHTML = `
      <div class="empty-state-card" style="text-align:center; padding:48px 20px; background:var(--bg-surface); border:1px solid var(--border-subtle); border-radius:var(--radius-xl); margin-top:16px;">
        <div style="font-size:3rem; margin-bottom:12px;">🎙️</div>
        <h3 style="font-size:1.15rem; font-weight:700; margin-bottom:8px;">
          ${podcastFavoritesOnly ? 'No tienes canales de podcast marcados como favoritos aún' : (q ? 'No se encontraron podcasts con ese término' : 'Sin suscripciones a podcasts aún')}
        </h3>
        <p style="font-size:0.85rem; color:var(--text-secondary); max-width:440px; margin:0 auto 20px auto;">
          ${podcastFavoritesOnly ? 'Pulsa sobre el icono de corazón (❤️) en cualquier canal para agregarlo a tus favoritos.' : (q ? 'Prueba con otra palabra clave o busca directamente en la red.' : 'Descubre programas en la red con el buscador de podcasts o importa tus suscripciones desde un archivo OPML.')}
        </p>
        <div style="display:flex; justify-content:center; gap:10px; flex-wrap:wrap;">
          <button type="button" id="btnEmptySearchOnline" class="btn-secondary" style="background:var(--accent); border-color:var(--accent); color:#ffffff; font-weight:700;">
            🔍 Buscar en la Red
          </button>
          <button type="button" id="btnEmptyImportOPML" class="btn-secondary" style="font-weight:600;">
            📥 Importar Archivo OPML
          </button>
        </div>
      </div>
    `;
    document.getElementById('btnEmptySearchOnline')?.addEventListener('click', () => openPodcastSearchModal());
    document.getElementById('btnEmptyImportOPML')?.addEventListener('click', () => openPodcastOPMLModal());
    return;
  }

  contentArea.innerHTML = '<div class="podcasts-grid" id="podcastsGrid"></div>';
  const grid = document.getElementById('podcastsGrid');
  if (!grid) return;

  const fragment = document.createDocumentFragment();
  filtered.forEach((pod) => {
    const card = document.createElement('div');
    card.className = 'podcast-card';
    const cover = sanitizeCoverURL(pod.cover_url);
    card.innerHTML = `
      <img class="podcast-card-cover" src="${escapeHtml(cover)}" alt="${escapeHtml(pod.title)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg"/>
      <div class="podcast-card-info">
        <div class="podcast-card-title">${escapeHtml(pod.title)}</div>
        <div class="podcast-card-author">${escapeHtml(pod.author || 'Autor desconocido')}</div>
        <div class="podcast-card-meta">
          <span>🎙️ ${pod.episode_count || 0} capítulos</span>
          ${pod.favorite ? '<span style="color:#ff4b72; font-size:0.75rem;">❤️ Favorito</span>' : ''}
        </div>
      </div>
      <div class="podcast-card-actions">
        <button type="button" class="podcast-card-btn fav ${pod.favorite ? 'active' : ''}" title="${pod.favorite ? 'Quitar de favoritos' : 'Añadir a favoritos'}">
          ${pod.favorite ? '❤️' : '🤍'}
        </button>
        <button type="button" class="podcast-card-btn del" title="Eliminar / Cancelar suscripción">
          🗑
        </button>
      </div>
    `;

    card.addEventListener('click', () => openPodcastDetail(pod.id));

    const cardFavBtn = card.querySelector('.podcast-card-btn.fav');
    cardFavBtn?.addEventListener('click', async (e) => {
      e.stopPropagation();
      const prevFav = pod.favorite;
      pod.favorite = !prevFav;
      cardFavBtn.classList.toggle('active', pod.favorite);
      cardFavBtn.textContent = pod.favorite ? '❤️' : '🤍';
      try {
        const res = await api.togglePodcastFavorite(pod.id);
        pod.favorite = res.favorite;
        cardFavBtn.classList.toggle('active', pod.favorite);
        cardFavBtn.textContent = pod.favorite ? '❤️' : '🤍';
        showToast(pod.favorite ? `"${pod.title}" añadido a favoritos` : `"${pod.title}" quitado de favoritos`);
        if (podcastFavoritesOnly) {
          renderPodcastsContent(container);
        } else {
          const countFavEl = document.getElementById('btnPodFilterFav');
          if (countFavEl) {
            const count = cachedPodcasts.filter((p) => p.favorite).length;
            countFavEl.textContent = `❤️ Favoritos (${count})`;
          }
        }
      } catch (err) {
        pod.favorite = prevFav;
        cardFavBtn.classList.toggle('active', prevFav);
        cardFavBtn.textContent = prevFav ? '❤️' : '🤍';
        showToast(`Error al actualizar favorito: ${err.message}`);
      }
    });

    const delBtn = card.querySelector('.podcast-card-btn.del');
    delBtn?.addEventListener('click', async (e) => {
      e.stopPropagation();
      if (!confirm(`¿Eliminar suscripción del podcast "${pod.title}" y todos sus capítulos?`)) return;
      try {
        await api.unsubscribePodcast(pod.id);
        cachedPodcasts = cachedPodcasts.filter((p) => p.id !== pod.id);
        showToast(`Suscripción eliminada: "${pod.title}"`);
        renderPodcastsContent(container);
      } catch (err) {
        showToast(`Error al eliminar podcast: ${err.message}`);
      }
    });

    fragment.appendChild(card);
  });
  grid.appendChild(fragment);
}

// openPodcastDetail carga los datos del podcast y muestra la lista completa de episodios con filtros y acciones.
async function openPodcastDetail(podcastId) {
  state.ui.detailView = { type: 'podcast', id: podcastId };
  const container = document.getElementById('libraryContent');
  if (!container) return;

  container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Cargando episodios del podcast...</div>';

  try {
    const data = await api.getPodcastDetail(podcastId);
    const pod = data.podcast;
    const episodes = data.episodes || [];
    const cover = sanitizeCoverURL(pod.cover_url);

    // Conteo de estados de episodios
    const unplayedCount = episodes.filter((e) => !e.played).length;
    const favCount = episodes.filter((e) => e.favorite).length;

    container.innerHTML = `
      <div style="margin-bottom:16px;">
        <button id="btnBackToPodcasts" class="btn-secondary" style="margin-bottom:12px;">
          ← Volver a Podcasts
        </button>

        <div class="podcast-detail-header">
          <img class="podcast-detail-cover" src="${escapeHtml(cover)}" alt="${escapeHtml(pod.title)}" loading="lazy" decoding="async" data-fallback="/assets/default-cover.svg"/>
          <div style="flex:1; min-width:0;">
            <h2 style="font-size:1.3rem; font-weight:800; margin-bottom:4px; color:var(--text-primary);">${escapeHtml(pod.title)}</h2>
            <div style="font-size:0.85rem; color:var(--accent-light); margin-bottom:8px; font-weight:600;">${escapeHtml(pod.author || 'Autor desconocido')}</div>
            ${pod.description ? `
              <div style="font-size:0.82rem; color:var(--text-secondary); line-height:1.45; margin-bottom:12px; max-height:80px; overflow-y:auto;">
                ${escapeHtml(pod.description)}
              </div>
            ` : ''}
            <div style="display:flex; flex-wrap:wrap; gap:8px; align-items:center;">
              <span class="badge-format" style="background:var(--bg-surface-elevated); color:var(--text-muted); font-size:0.75rem;">
                ${episodes.length} episodios indexados
              </span>
              <button id="btnHeaderPodcastFav" class="btn-secondary ${pod.favorite ? 'podcast-ep-btn-fav active' : ''}" style="font-size:0.78rem; font-weight:600;">
                ${pod.favorite ? '❤️ En Favoritos' : '🤍 Añadir a Favoritos'}
              </button>
              <button id="btnHeaderPodcastRefresh" class="btn-secondary" style="font-size:0.78rem; font-weight:600;" title="Comprobar nuevos capítulos">
                🔄 Actualizar
              </button>
              <button id="btnUnsubscribePodcast" class="btn-secondary" style="font-size:0.78rem; color:var(--color-danger); border-color:rgba(239,68,68,0.3); font-weight:600;">
                🗑 Eliminar Canal
              </button>
            </div>
          </div>
        </div>

        <div class="podcast-episodes-toolbar">
          <div style="display:flex; gap:6px; flex-wrap:wrap; align-items:center;">
            <button type="button" class="podcast-filter-chip ${episodeFilterMode === 'all' ? 'active' : ''}" id="btnChipEpAll">
              Todos (${episodes.length})
            </button>
            <button type="button" class="podcast-filter-chip ${episodeFilterMode === 'unplayed' ? 'active' : ''}" id="btnChipEpUnplayed">
              ⚪ No escuchados (${unplayedCount})
            </button>
            <button type="button" class="podcast-filter-chip ${episodeFilterMode === 'favorites' ? 'active' : ''}" id="btnChipEpFav">
              ❤️ Favoritos (${favCount})
            </button>
          </div>
          <div style="display:flex; gap:8px; align-items:center; flex:1; min-width:240px; justify-content:flex-end;">
            <input type="text" id="episodeSearchInput" placeholder="Buscar en episodios..." value="${escapeHtml(episodeFilterQuery)}" style="height:34px; padding:0 12px; font-size:0.8rem; border-radius:var(--radius-full); background:var(--bg-surface-elevated); border:1px solid var(--border-subtle); color:var(--text-primary); outline:none; flex:1; max-width:260px;"/>
            <button type="button" id="btnSortEpisodes" class="btn-secondary" style="height:34px; padding:0 10px; font-size:0.75rem; white-space:nowrap;">
              ${episodeSortOrder === 'newest' ? '⬇️ Más recientes' : '⬆️ Más antiguos'}
            </button>
          </div>
        </div>

        <div class="tracks-list" id="podcastEpisodesList"></div>
      </div>
    `;

    const mainEl = document.querySelector('.main-content');
    if (mainEl && !state.ui.preserveScroll) mainEl.scrollTop = 0;

    // Volver a la lista general de podcasts
    document.getElementById('btnBackToPodcasts')?.addEventListener('click', () => {
      state.ui.detailView = null;
      renderActiveSubTab();
    });

    // Alternar favorito del podcast desde la cabecera
    const headerFavBtn = document.getElementById('btnHeaderPodcastFav');
    headerFavBtn?.addEventListener('click', async () => {
      const prevFav = pod.favorite;
      pod.favorite = !prevFav;
      headerFavBtn.classList.toggle('active', pod.favorite);
      headerFavBtn.textContent = pod.favorite ? '❤️ En Favoritos' : '🤍 Añadir a Favoritos';
      try {
        const res = await api.togglePodcastFavorite(pod.id);
        pod.favorite = res.favorite;
        headerFavBtn.classList.toggle('active', pod.favorite);
        headerFavBtn.textContent = pod.favorite ? '❤️ En Favoritos' : '🤍 Añadir a Favoritos';
        showToast(pod.favorite ? `"${pod.title}" añadido a favoritos` : `"${pod.title}" quitado de favoritos`);
        // Actualizar en caché
        const idx = cachedPodcasts.findIndex((p) => p.id === pod.id);
        if (idx !== -1) cachedPodcasts[idx].favorite = pod.favorite;
      } catch (err) {
        pod.favorite = prevFav;
        headerFavBtn.classList.toggle('active', prevFav);
        headerFavBtn.textContent = prevFav ? '❤️ En Favoritos' : '🤍 Añadir a Favoritos';
        showToast(`Error al marcar favorito: ${err.message}`);
      }
    });

    // Actualizar episodios del canal específico
    document.getElementById('btnHeaderPodcastRefresh')?.addEventListener('click', async () => {
      showToast(`Comprobando nuevos capítulos de "${pod.title}"...`);
      try {
        await api.refreshPodcasts(pod.id);
        showToast('Feed actualizado, refrescando episodios...');
        setTimeout(() => {
          openPodcastDetail(pod.id);
        }, 1200);
      } catch (err) {
        showToast(`Error al actualizar feed: ${err.message}`);
      }
    });

    // Eliminar podcast y cancelar suscripción
    document.getElementById('btnUnsubscribePodcast')?.addEventListener('click', async () => {
      if (!confirm(`¿Eliminar suscripción del podcast "${pod.title}" y todos sus capítulos?`)) return;
      try {
        await api.unsubscribePodcast(pod.id);
        showToast('Suscripción eliminada');
        cachedPodcasts = cachedPodcasts.filter((p) => p.id !== pod.id);
        hasLoadedPodcasts = false;
        state.ui.detailView = null;
        renderActiveSubTab();
      } catch (err) {
        showToast(`Error al cancelar la suscripción: ${err.message}`);
      }
    });

    // Función interna para dibujar la lista de episodios filtrada y ordenada
    const epList = document.getElementById('podcastEpisodesList');
    function renderFilteredEpisodes() {
      if (!epList) return;
      epList.innerHTML = '';

      let list = [...episodes];

      // Filtro por modo (todos / no escuchados / favoritos)
      if (episodeFilterMode === 'unplayed') {
        list = list.filter((e) => !e.played);
      } else if (episodeFilterMode === 'favorites') {
        list = list.filter((e) => e.favorite);
      }

      // Filtro por texto de búsqueda
      const eq = episodeFilterQuery.trim().toLowerCase();
      if (eq) {
        list = list.filter((e) =>
          (e.title && e.title.toLowerCase().includes(eq)) ||
          (e.description && e.description.toLowerCase().includes(eq))
        );
      }

      // Ordenación cronológica
      list.sort((a, b) => {
        const da = a.pub_date || '';
        const db = b.pub_date || '';
        if (episodeSortOrder === 'oldest') {
          return da.localeCompare(db) || (a.id - b.id);
        }
        return db.localeCompare(da) || (b.id - a.id);
      });

      if (list.length === 0) {
        epList.innerHTML = `
          <div style="text-align:center; padding:32px 10px; color:var(--text-muted); font-size:0.88rem;">
            ${eq ? 'No hay episodios que coincidan con la búsqueda' : (episodeFilterMode === 'favorites' ? 'No tienes episodios marcados como favoritos en este canal' : 'No hay episodios pendientes por escuchar')}
          </div>
        `;
        return;
      }

      list.forEach((ep) => {
        const item = document.createElement('div');
        item.className = `podcast-episode-item ${ep.played ? 'played' : ''}`;
        const durFormatted = ep.duration > 0 ? formatTime(ep.duration) : '';
        const dateStr = ep.pub_date ? ep.pub_date.substring(0, 16) : '';
        const hasProgress = (ep.progress > 5 && !ep.played);
        const progressFormatted = hasProgress ? formatTime(ep.progress) : '';
        const dur = ep.duration || 0;
        const progressPct = (hasProgress && dur > 0) ? Math.min(100, Math.round((ep.progress / dur) * 100)) : 0;
        const remainingFormatted = (hasProgress && dur > ep.progress) ? formatTime(dur - ep.progress) : '';

        item.innerHTML = `
          <div class="podcast-episode-top">
            <div style="flex:1; min-width:0;">
              <div class="podcast-episode-title">
                ${escapeHtml(ep.title)}
              </div>
              <div class="podcast-episode-meta">
                ${dateStr ? `<span>📅 ${escapeHtml(dateStr)}</span>` : ''}
                ${durFormatted ? `<span>⏱️ ${durFormatted}</span>` : ''}
                ${hasProgress ? `<span style="color:#38bdf8; font-weight:600;">⏱️ En ${progressFormatted}${remainingFormatted ? ` (restan ${remainingFormatted})` : ''}</span>` : ''}
                ${ep.played ? '<span style="color:#10b981; font-weight:600;">✓ Escuchado</span>' : ''}
                ${ep.favorite ? '<span style="color:#ff4b72; font-weight:600;">❤️ Favorito</span>' : ''}
              </div>
            </div>
          </div>
          ${hasProgress ? `
            <div class="podcast-episode-progress" title="Progreso: ${progressPct}%">
              <div class="podcast-episode-progress-fill" style="width: ${progressPct}%;"></div>
            </div>
          ` : ''}
          ${ep.description ? `
            <div class="podcast-episode-desc" id="epDesc-${ep.id}">
              ${escapeHtml(ep.description)}
            </div>
          ` : ''}
          <div class="podcast-episode-actions">
            <button type="button" class="btn-secondary btn-play-ep" style="background:var(--accent); border-color:var(--accent); color:#ffffff; font-weight:700; height:32px; padding:0 12px; font-size:0.78rem;">
              ${hasProgress ? `▶ Reanudar (${progressFormatted})` : '▶ Reproducir'}
            </button>
            ${hasProgress && ep.progress > 15 ? `
              <button type="button" class="btn-secondary btn-restart-ep" style="height:32px; padding:0 8px; font-size:0.75rem;" title="Reproducir desde el inicio">
                ↺ Inicio
              </button>
            ` : ''}
            <button type="button" class="btn-secondary btn-queue-next" style="height:32px; padding:0 10px; font-size:0.75rem;">
              + Siguiente
            </button>
            <button type="button" class="btn-secondary btn-queue-ep" style="height:32px; padding:0 10px; font-size:0.75rem;">
              + Encolar
            </button>
            <button type="button" class="btn-secondary btn-toggle-played ${ep.played ? 'podcast-ep-btn-played active' : ''}" style="height:32px; padding:0 10px; font-size:0.75rem;" title="Marcar como escuchado / no escuchado">
              ${ep.played ? '✓ Escuchado' : '⚪ Marcar Escuchado'}
            </button>
            <button type="button" class="btn-secondary btn-toggle-fav ${ep.favorite ? 'podcast-ep-btn-fav active' : ''}" style="height:32px; padding:0 10px; font-size:0.75rem;" title="${ep.favorite ? 'Quitar de favoritos' : 'Añadir a favoritos'}">
              ${ep.favorite ? '❤️ Favorito' : '🤍 Favorito'}
            </button>
            ${ep.description && ep.description.length > 100 ? `
              <button type="button" class="btn-secondary btn-toggle-desc" style="height:32px; padding:0 8px; font-size:0.72rem; color:var(--text-muted);">
                Más info
              </button>
            ` : ''}
          </div>
        `;

        // Reproducir / encolar
        item.querySelector('.btn-play-ep')?.addEventListener('click', () => {
          api.playPodcastEpisode(ep.id, 'replace', false);
          showToast(hasProgress ? `Reanudando: ${ep.title} (${progressFormatted})` : `Reproduciendo: ${ep.title}`);
        });
        item.querySelector('.btn-restart-ep')?.addEventListener('click', () => {
          api.playPodcastEpisode(ep.id, 'replace', true);
          showToast(`Reproduciendo desde el inicio: ${ep.title}`);
        });
        item.querySelector('.btn-queue-next')?.addEventListener('click', () => {
          api.playPodcastEpisode(ep.id, 'next');
          showToast(`Añadido como siguiente: ${ep.title}`);
        });
        item.querySelector('.btn-queue-ep')?.addEventListener('click', () => {
          api.playPodcastEpisode(ep.id, 'append');
          showToast(`Añadido a la cola: ${ep.title}`);
        });

        // Alternar estado de escuchado
        const playedBtn = item.querySelector('.btn-toggle-played');
        playedBtn?.addEventListener('click', async () => {
          const prev = ep.played;
          ep.played = !prev;
          try {
            const res = await api.toggleEpisodePlayed(ep.id);
            ep.played = res.played;
            showToast(ep.played ? 'Marcado como escuchado' : 'Marcado como no escuchado');
            updateBadgeCounters();
            if (episodeFilterMode === 'unplayed') {
              renderFilteredEpisodes();
            } else {
              item.classList.toggle('played', ep.played);
              playedBtn.classList.toggle('active', ep.played);
              playedBtn.textContent = ep.played ? '✓ Escuchado' : '⚪ Marcar Escuchado';
              const metaEl = item.querySelector('.podcast-episode-meta');
              if (metaEl) {
                renderEpisodeMetaContent(metaEl, ep, dateStr, durFormatted);
              }
            }
          } catch (err) {
            ep.played = prev;
            showToast(`Error al marcar estado: ${err.message}`);
          }
        });

        // Alternar favorito de episodio
        const favBtn = item.querySelector('.btn-toggle-fav');
        favBtn?.addEventListener('click', async () => {
          const prev = ep.favorite;
          ep.favorite = !prev;
          try {
            const res = await api.toggleEpisodeFavorite(ep.id);
            ep.favorite = res.favorite;
            showToast(ep.favorite ? 'Episodio añadido a favoritos' : 'Episodio quitado de favoritos');
            updateBadgeCounters();
            if (episodeFilterMode === 'favorites') {
              renderFilteredEpisodes();
            } else {
              favBtn.classList.toggle('active', ep.favorite);
              favBtn.textContent = ep.favorite ? '❤️ Favorito' : '🤍 Favorito';
              const metaEl = item.querySelector('.podcast-episode-meta');
              if (metaEl) {
                renderEpisodeMetaContent(metaEl, ep, dateStr, durFormatted);
              }
            }
          } catch (err) {
            ep.favorite = prev;
            showToast(`Error al marcar favorito: ${err.message}`);
          }
        });

        // Desplegar descripción completa
        item.querySelector('.btn-toggle-desc')?.addEventListener('click', (e) => {
          const descEl = document.getElementById(`epDesc-${ep.id}`);
          if (descEl) {
            const isExp = descEl.classList.toggle('expanded');
            e.currentTarget.textContent = isExp ? 'Menos info' : 'Más info';
          }
        });

        epList.appendChild(item);
      });
    }

    // Auxiliar para refrescar los metadatos visuales de un episodio
    function renderEpisodeMetaContent(metaEl, ep, dateStr, durFormatted) {
      metaEl.innerHTML = `
        ${dateStr ? `<span>📅 ${escapeHtml(dateStr)}</span>` : ''}
        ${durFormatted ? `<span>⏱️ ${durFormatted}</span>` : ''}
        ${ep.played ? '<span style="color:#10b981; font-weight:600;">✓ Escuchado</span>' : ''}
        ${ep.favorite ? '<span style="color:#ff4b72; font-weight:600;">❤️ Favorito</span>' : ''}
      `;
    }

    // Auxiliar para refrescar contadores en la barra superior
    function updateBadgeCounters() {
      const curUnplayed = episodes.filter((e) => !e.played).length;
      const curFav = episodes.filter((e) => e.favorite).length;
      const chipUnplayed = document.getElementById('btnChipEpUnplayed');
      const chipFav = document.getElementById('btnChipEpFav');
      if (chipUnplayed) chipUnplayed.textContent = `⚪ No escuchados (${curUnplayed})`;
      if (chipFav) chipFav.textContent = `❤️ Favoritos (${curFav})`;
    }

    // Eventos de barra de herramientas de episodios
    document.getElementById('btnChipEpAll')?.addEventListener('click', () => {
      episodeFilterMode = 'all';
      updateFilterChipActive('all');
      renderFilteredEpisodes();
    });
    document.getElementById('btnChipEpUnplayed')?.addEventListener('click', () => {
      episodeFilterMode = 'unplayed';
      updateFilterChipActive('unplayed');
      renderFilteredEpisodes();
    });
    document.getElementById('btnChipEpFav')?.addEventListener('click', () => {
      episodeFilterMode = 'favorites';
      updateFilterChipActive('favorites');
      renderFilteredEpisodes();
    });

    function updateFilterChipActive(mode) {
      document.getElementById('btnChipEpAll')?.classList.toggle('active', mode === 'all');
      document.getElementById('btnChipEpUnplayed')?.classList.toggle('active', mode === 'unplayed');
      document.getElementById('btnChipEpFav')?.classList.toggle('active', mode === 'favorites');
    }

    const epSearchEl = document.getElementById('episodeSearchInput');
    epSearchEl?.addEventListener('input', (e) => {
      episodeFilterQuery = e.target.value;
      renderFilteredEpisodes();
    });

    const sortBtn = document.getElementById('btnSortEpisodes');
    sortBtn?.addEventListener('click', () => {
      episodeSortOrder = (episodeSortOrder === 'newest') ? 'oldest' : 'newest';
      sortBtn.textContent = (episodeSortOrder === 'newest') ? '⬇️ Más recientes' : '⬆️ Más antiguos';
      renderFilteredEpisodes();
    });

    // Renderizado inicial de episodios
    renderFilteredEpisodes();
  } catch (err) {
    container.innerHTML = `<div style="text-align:center; padding:40px; color:var(--color-danger);">Error al cargar detalle del podcast: ${escapeHtml(err.message)}</div>`;
  }
}

// openPodcastSearchModal abre el diálogo interactivo para buscar programas en la red y registrar suscripciones.
function openPodcastSearchModal() {
  const existing = document.getElementById('podcastSearchModal');
  if (existing) existing.remove();

  const modal = document.createElement('div');
  modal.id = 'podcastSearchModal';
  modal.style.cssText = 'position:fixed; inset:0; z-index:9999; background:rgba(0,0,0,0.85); backdrop-filter:blur(10px); display:flex; align-items:center; justify-content:center; padding:16px;';

  modal.innerHTML = `
    <div style="width:100%; max-width:540px; max-height:85vh; background:var(--bg-surface); border:1px solid var(--border-subtle); border-radius:var(--radius-xl); display:flex; flex-direction:column; overflow:hidden; box-shadow:0 16px 40px rgba(0,0,0,0.7);">
      <div style="padding:16px; border-bottom:1px solid var(--border-subtle); display:flex; justify-content:space-between; align-items:center;">
        <h3 style="font-size:1.1rem; font-weight:800; color:var(--text-primary); margin:0;">🔍 Descubrir Podcasts en la Red</h3>
        <button id="btnClosePodcastSearch" style="background:transparent; border:none; color:var(--text-muted); font-size:1.4rem; cursor:pointer; padding:4px 8px;">✕</button>
      </div>

      <div style="padding:14px 16px; border-bottom:1px solid var(--border-subtle); background:var(--bg-surface-elevated);">
        <div style="position:relative;">
          <input type="text" id="onlinePodcastInput" placeholder="Buscar por tema, nombre o autor (ej. Historia, Radio Ambulante, Música)..." style="width:100%; height:42px; border-radius:var(--radius-full); background:var(--bg-surface); border:1px solid var(--border-subtle); color:var(--text-primary); padding:0 14px 0 38px; font-size:0.9rem; outline:none;"/>
          <span style="position:absolute; left:12px; top:11px; font-size:1rem; opacity:0.6; pointer-events:none;">🔍</span>
        </div>
        <div style="margin-top:8px; font-size:0.75rem; color:var(--text-muted);">
          Búsqueda directa en el directorio abierto de Apple Podcasts con más de 2 millones de programas.
        </div>
      </div>

      <div id="onlinePodcastResults" style="flex:1; overflow-y:auto; padding:12px 16px; min-height:200px;">
        <div style="text-align:center; padding:40px 10px; color:var(--text-muted); font-size:0.88rem;">
          Escribe una palabra clave para buscar podcasts en la red
        </div>
      </div>
    </div>
  `;

  document.body.appendChild(modal);

  const closeBtn = document.getElementById('btnClosePodcastSearch');
  closeBtn.addEventListener('click', () => modal.remove());
  modal.addEventListener('click', (e) => {
    if (e.target === modal) modal.remove();
  });

  const input = document.getElementById('onlinePodcastInput');
  const resultsContainer = document.getElementById('onlinePodcastResults');
  let debounceSearch = null;

  input.focus();
  input.addEventListener('input', () => {
    const val = input.value.trim();
    clearTimeout(debounceSearch);
    if (!val) {
      resultsContainer.innerHTML = '<div style="text-align:center; padding:40px 10px; color:var(--text-muted); font-size:0.88rem;">Escribe una palabra clave para buscar podcasts en la red</div>';
      return;
    }

    resultsContainer.innerHTML = '<div style="text-align:center; padding:40px 10px; color:var(--text-muted);">Buscando en la red...</div>';

    debounceSearch = setTimeout(async () => {
      try {
        const results = await api.searchPodcastsOnline(val);
        if (!results || results.length === 0) {
          resultsContainer.innerHTML = '<div style="text-align:center; padding:40px 10px; color:var(--text-muted);">No se encontraron podcasts para esa búsqueda</div>';
          return;
        }

        resultsContainer.innerHTML = '';
        results.forEach((res) => {
          const item = document.createElement('div');
          item.style.cssText = 'display:flex; align-items:center; gap:12px; padding:10px 0; border-bottom:1px solid var(--border-subtle);';
          const cover = sanitizeCoverURL(res.cover_url);
          item.innerHTML = `
            <img src="${escapeHtml(cover)}" alt="" style="width:52px; height:52px; min-width:52px; border-radius:var(--radius-md); object-fit:cover; background:rgba(255,255,255,0.05);" data-fallback="/assets/default-cover.svg"/>
            <div style="flex:1; min-width:0;">
              <div style="font-size:0.9rem; font-weight:700; color:var(--text-primary); white-space:nowrap; overflow:hidden; text-overflow:ellipsis;">${escapeHtml(res.title)}</div>
              <div style="font-size:0.78rem; color:var(--text-secondary); white-space:nowrap; overflow:hidden; text-overflow:ellipsis;">${escapeHtml(res.author || '')}</div>
              <div style="font-size:0.72rem; color:var(--text-muted); margin-top:2px;">${res.track_count ? `${res.track_count} episodios` : 'Podcast'}</div>
            </div>
            <button type="button" class="btn-secondary btn-sub-pod" style="height:32px; padding:0 12px; font-size:0.78rem; font-weight:700; background:var(--accent); border-color:var(--accent); color:#ffffff; white-space:nowrap;">
              + Suscribir
            </button>
          `;

          const subBtn = item.querySelector('.btn-sub-pod');
          subBtn.addEventListener('click', async () => {
            subBtn.disabled = true;
            subBtn.textContent = 'Suscribiendo...';
            try {
              await api.subscribePodcast(res.feed_url);
              subBtn.textContent = '✓ Suscrito';
              subBtn.style.background = 'var(--color-success)';
              subBtn.style.borderColor = 'var(--color-success)';
              showToast(`Suscrito a ${res.title}`);
              hasLoadedPodcasts = false;
              if (state.ui.activeSubTab === 'podcasts') {
                renderPodcastsView(document.getElementById('libraryContent'), true);
              }
            } catch {
              subBtn.disabled = false;
              subBtn.textContent = '+ Suscribir';
              showToast('Error al suscribir el podcast');
            }
          });

          resultsContainer.appendChild(item);
        });
      } catch {
        resultsContainer.innerHTML = '<div style="text-align:center; padding:40px 10px; color:var(--color-danger);">Error al consultar el directorio de podcasts</div>';
      }
    }, 450);
  });
}

// openPodcastOPMLModal abre el diálogo interactivo para importar archivos OPML en bloque.
function openPodcastOPMLModal() {
  const existing = document.getElementById('podcastOPMLModal');
  if (existing) existing.remove();

  const modal = document.createElement('div');
  modal.id = 'podcastOPMLModal';
  modal.style.cssText = 'position:fixed; inset:0; z-index:9999; background:rgba(0,0,0,0.85); backdrop-filter:blur(10px); display:flex; align-items:center; justify-content:center; padding:16px;';

  modal.innerHTML = `
    <div style="width:100%; max-width:500px; background:var(--bg-surface); border:1px solid var(--border-subtle); border-radius:var(--radius-xl); overflow:hidden; box-shadow:0 16px 40px rgba(0,0,0,0.7);">
      <div style="padding:16px; border-bottom:1px solid var(--border-subtle); display:flex; justify-content:space-between; align-items:center;">
        <h3 style="font-size:1.1rem; font-weight:800; color:var(--text-primary); margin:0;">📥 Importar Suscripciones OPML</h3>
        <button id="btnCloseOPMLModal" style="background:transparent; border:none; color:var(--text-muted); font-size:1.4rem; cursor:pointer; padding:4px 8px;">✕</button>
      </div>

      <div style="padding:20px;">
        <div class="opml-dropzone" id="opmlDropzone">
          <input type="file" id="opmlFileInput" accept=".opml,.xml,text/xml,application/xml" style="display:none;"/>
          <div style="font-size:2.2rem; margin-bottom:8px;">📁</div>
          <div style="font-weight:700; font-size:0.95rem; margin-bottom:4px; color:var(--text-primary);">Arrastra tu archivo .opml aquí</div>
          <div style="font-size:0.8rem; color:var(--text-secondary); margin-bottom:12px;">o haz clic para examinar en tu dispositivo</div>
          <button type="button" id="btnBrowseOPML" class="btn-secondary" style="font-size:0.8rem; height:34px; padding:0 16px;">
            Seleccionar archivo
          </button>
        </div>

        <div style="margin:16px 0; text-align:center; font-size:0.78rem; color:var(--text-muted); position:relative;">
          <span>— o pega el contenido XML directamente —</span>
        </div>

        <textarea id="opmlPasteText" placeholder="Pega aquí el contenido XML o código OPML..." style="width:100%; height:80px; border-radius:var(--radius-md); background:var(--bg-surface-elevated); border:1px solid var(--border-subtle); color:var(--text-primary); padding:10px; font-size:0.8rem; font-family:monospace; resize:none; outline:none; margin-bottom:16px;"></textarea>

        <div style="display:flex; justify-content:flex-end; gap:10px;">
          <button type="button" id="btnCancelOPML" class="btn-secondary" style="height:38px; padding:0 14px;">
            Cancelar
          </button>
          <button type="button" id="btnStartOPMLImport" class="btn-secondary" style="background:var(--accent); border-color:var(--accent); color:#ffffff; font-weight:700; height:38px; padding:0 18px;">
            Importar Feeds
          </button>
        </div>
      </div>
    </div>
  `;

  document.body.appendChild(modal);

  const closeBtn = document.getElementById('btnCloseOPMLModal');
  const cancelBtn = document.getElementById('btnCancelOPML');
  const closeModal = () => modal.remove();
  closeBtn.addEventListener('click', closeModal);
  cancelBtn.addEventListener('click', closeModal);
  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeModal();
  });

  const fileInput = document.getElementById('opmlFileInput');
  const dropzone = document.getElementById('opmlDropzone');
  const browseBtn = document.getElementById('btnBrowseOPML');
  const pasteArea = document.getElementById('opmlPasteText');
  const importBtn = document.getElementById('btnStartOPMLImport');

  browseBtn.addEventListener('click', (e) => {
    e.stopPropagation();
    fileInput.click();
  });
  dropzone.addEventListener('click', (e) => {
    if (e.target !== browseBtn && e.target !== fileInput) fileInput.click();
  });

  dropzone.addEventListener('dragover', (e) => {
    e.preventDefault();
    dropzone.classList.add('dragover');
  });
  dropzone.addEventListener('dragleave', () => dropzone.classList.remove('dragover'));
  dropzone.addEventListener('drop', (e) => {
    e.preventDefault();
    dropzone.classList.remove('dragover');
    if (e.dataTransfer.files && e.dataTransfer.files.length > 0) {
      fileInput.files = e.dataTransfer.files;
      const file = e.dataTransfer.files[0];
      dropzone.querySelector('div:nth-of-type(2)').textContent = `Archivo: ${file.name}`;
    }
  });

  fileInput.addEventListener('change', () => {
    if (fileInput.files && fileInput.files.length > 0) {
      const file = fileInput.files[0];
      dropzone.querySelector('div:nth-of-type(2)').textContent = `Archivo: ${file.name}`;
    }
  });

  importBtn.addEventListener('click', async () => {
    const file = fileInput.files && fileInput.files[0];
    const paste = pasteArea.value.trim();

    if (!file && !paste) {
      showToast('Selecciona un archivo o pega el contenido OPML');
      return;
    }

    importBtn.disabled = true;
    importBtn.textContent = 'Importando...';

    try {
      const target = file || paste;
      const res = await api.importOPML(target);
      showToast(res.message || `Descubiertos ${res.total_discovered} feeds. Importando en segundo plano...`);
      closeModal();
      hasLoadedPodcasts = false;
      if (state.ui.activeSubTab === 'podcasts') {
        renderPodcastsView(document.getElementById('libraryContent'), true);
      }
    } catch (err) {
      importBtn.disabled = false;
      importBtn.textContent = 'Importar Feeds';
      showToast(`Error en la importación: ${err.message}`);
    }
  });
}

// describeAudioOutput asigna una etiqueta legible y descripción técnica a cada interfaz detectada por MPD.
function describeAudioOutput(output) {
  const plugin = (output.plugin || '').toLowerCase();
  const nameLower = (output.name || '').toLowerCase();
  const activePreset = (state.player.dsp_presets && state.player.dsp_presets[output.name]) || '';
  const presetLabel = activePreset.startsWith('eq:') ? 'EQ Personalizado' : activePreset;
  const dspTag = plugin === 'pipe' ? (presetLabel ? ` • DSP SoX (${presetLabel})` : ' • DSP SoX activo') : '';

  if (plugin === 'httpd') {
    return {
      badge: 'STREAM',
      isDAC: false,
      description: 'Stream Hi-Fi 320kbps vía /api/stream'
    };
  }
  if (plugin === 'pulse') {
    return {
      badge: 'PULSE',
      isDAC: false,
      description: 'Servidor de audio PulseAudio del sistema'
    };
  }
  if (plugin === 'null') {
    return {
      badge: 'NULL',
      isDAC: false,
      description: 'Salida silenciosa de respaldo (sin tarjeta física)'
    };
  }
  if (nameLower.includes('i2s') || nameLower.includes('hifiberry') || nameLower.includes('allo') || nameLower.includes('iqaudio') || nameLower.includes('justboom') || nameLower.includes('pisound')) {
    return {
      badge: plugin === 'pipe' ? 'I2S • DSP' : 'I2S',
      isDAC: true,
      description: `DAC Hardware I2S HAT detectado en ALSA${dspTag}`
    };
  }
  if (nameLower.includes('usb') || nameLower.includes('dac') || nameLower.includes('codec') || nameLower.includes('topping') || nameLower.includes('fiio') || nameLower.includes('smsl')) {
    return {
      badge: plugin === 'pipe' ? 'USB • DSP' : 'USB',
      isDAC: true,
      description: `DAC USB externo Plug & Play detectado por ALSA${dspTag}`
    };
  }
  if (nameLower.includes('hdmi') || nameLower.includes('vc4')) {
    return {
      badge: plugin === 'pipe' ? 'HDMI • DSP' : 'HDMI',
      isDAC: false,
      description: `Salida de audio digital HDMI${dspTag}`
    };
  }
  if (nameLower.includes('jack') || nameLower.includes('bcm2835') || nameLower.includes('headphone') || nameLower.includes('analóg') || nameLower.includes('analog')) {
    return {
      badge: plugin === 'pipe' ? 'JACK • DSP' : 'JACK',
      isDAC: false,
      description: `Salida analógica integrada de hardware${dspTag}`
    };
  }
  if (plugin === 'pipe') {
    return {
      badge: 'DSP',
      isDAC: false,
      description: 'Salida ALSA procesada mediante perfil DSP SoX'
    };
  }
  return {
    badge: plugin ? plugin.toUpperCase() : 'ALSA',
    isDAC: false,
    description: 'Interfaz de audio detectada automáticamente'
  };
}

// renderAudioDiagnostics muestra ayuda contextual y tarjetas ALSA crudas si no se detecta ningún DAC externo/HAT.
function renderAudioDiagnostics(diag, outputs) {
  const diagEl = document.getElementById('audioOutputsDiagnostics');
  if (!diagEl) return;

  const list = Array.isArray(outputs) ? outputs : (state.player.audio_outputs || []);
  const hasDAC = (diag && typeof diag.has_dac === 'boolean')
    ? diag.has_dac
    : list.some((o) => describeAudioOutput(o).isDAC);

  if (hasDAC) {
    diagEl.innerHTML = '';
    return;
  }

  const rawLines = (diag && diag.alsa_raw)
    ? diag.alsa_raw.split('\n').filter((l) => l.startsWith('card ')).join('\n')
    : '';

  diagEl.innerHTML = `
    <div style="margin-top:8px; padding:10px 12px; border-radius:var(--radius-sm); background:rgba(255,255,255,0.03); border:1px dashed var(--border-subtle); font-size:0.78rem; color:var(--text-secondary); line-height:1.45;">
      <div style="font-weight:700; color:var(--text-primary); margin-bottom:4px;">¿No aparece tu DAC?</div>
      <div>• <b>DAC USB:</b> enciéndelo/conéctalo a la Raspberry Pi y pulsa <b>🔄 Redetectar DAC</b>.</div>
      <div>• <b>DAC I2S HAT</b> (HiFiBerry, Allo Boss, IQaudio…): en Raspberry Pi OS nuevo añade su <code>dtoverlay=</code> en <code>/boot/firmware/config.txt</code> y reinicia.</div>
      ${rawLines ? `<pre style="margin:8px 0 0; padding:6px 8px; border-radius:4px; background:rgba(0,0,0,0.28); font-size:0.7rem; color:var(--text-muted); white-space:pre-wrap; overflow-x:auto;">${escapeHtml(rawLines)}</pre>` : ''}
    </div>
  `;
}

// ensureAudioDiagnosticsLoaded consulta una sola vez (con caché de 15s) los detalles ALSA si no hay DAC visible.
async function ensureAudioDiagnosticsLoaded(outputs) {
  const hasDAC = (outputs || []).some((o) => describeAudioOutput(o).isDAC);
  if (hasDAC) {
    renderAudioDiagnostics(cachedDiagnostics, outputs);
    return;
  }

  renderAudioDiagnostics(cachedDiagnostics, outputs);
  const now = Date.now();
  if (now - lastDiagnosticsFetchAt < 15000) return;
  lastDiagnosticsFetchAt = now;

  try {
    cachedDiagnostics = await api.getAudioDiagnostics();
    renderAudioDiagnostics(cachedDiagnostics, state.player.audio_outputs);
  } catch (_) {
    // Silencioso en caso de reconexión transitoria
  }
}

// renderAudioOutputs dibuja dinámicamente las tarjetas de hardware real reportado por MPD sin IDs fijos.
function renderAudioOutputs(force = false) {
  if (document.visibilityState === 'hidden') return;
  const container = document.getElementById('audioOutputsList');
  if (!container) return;

  const outputs = Array.isArray(state.player.audio_outputs) ? state.player.audio_outputs : [];
  if (outputs.length === 0) {
    if (!force && container.dataset.sig === 'empty') return;
    container.dataset.sig = 'empty';
    container.innerHTML = `
      <div style="font-size:0.85rem; color:var(--text-muted); padding:6px 2px;">
        Buscando salidas de audio disponibles en MPD...
      </div>
    `;
    renderAudioDiagnostics(cachedDiagnostics, outputs);
    return;
  }

  const sig = JSON.stringify(outputs.map((o) => [o.id, o.name, o.plugin, !!o.enabled]));
  if (!force && container.dataset.sig === sig) {
    return;
  }
  container.dataset.sig = sig;
  container.innerHTML = '';

  outputs.forEach((output) => {
    const meta = describeAudioOutput(output);
    const opt = document.createElement('div');
    opt.className = `output-option ${output.enabled ? 'active' : ''}`;
    opt.dataset.outputid = String(output.id);
    opt.innerHTML = `
      <div style="min-width:0; padding-right:10px;">
        <div class="output-name">${escapeHtml(output.name)}</div>
        <div style="font-size:0.75rem; color:var(--text-muted);">${escapeHtml(meta.description)}</div>
      </div>
      <span class="badge-format">${escapeHtml(meta.badge)}</span>
    `;

    opt.addEventListener('click', async () => {
      if (outputSwitchInFlight) return;
      outputSwitchInFlight = true;
      try {
        const updatedState = await api.selectAudioOutput(output.id);
        if (updatedState) {
          updatePlayerState(updatedState);
          renderAudioOutputs(true);
        }
        showToast(`Salida conmutada a: ${output.name}`);
      } catch (err) {
        showToast(`No se pudo cambiar la salida: ${err.message}`);
      } finally {
        outputSwitchInFlight = false;
      }
    });

    container.appendChild(opt);
  });

  ensureAudioDiagnosticsLoaded(outputs);
}

// runForcedScan lanza un re-escaneo completo bloqueando pulsaciones repetidas mientras inicia.
async function runForcedScan(btn, startMsg) {
  if (btn && btn.disabled) return;
  if (btn) btn.disabled = true;
  showToast(startMsg);
  try {
    await api.triggerLibraryScan(true);
  } catch (err) {
    showToast(`Error al iniciar escaneo: ${err.message}`);
  } finally {
    if (btn) btn.disabled = false;
  }
}

// bindSettingsView gestiona selectores dinámicos de audio, salvaguarda de volumen y configuración del NAS.
function bindSettingsView() {
  // Renderizar inicialmente salidas de audio detectadas y sincronizar controles DSP
  renderAudioOutputs(true);
  syncSettingsAudioControls();
  bindAdminPinAndPartyControls();
  initSubsonicSettingsCard();
  bindStudioProFeatures();

  // Botón para redetectar DAC USB y salidas ALSA en caliente sin reiniciar Docker
  const btnRefreshOutputs = document.getElementById('btnRefreshOutputs');
  btnRefreshOutputs?.addEventListener('click', async () => {
    if (outputRefreshInFlight) return;
    outputRefreshInFlight = true;
    const origText = btnRefreshOutputs.textContent;
    btnRefreshOutputs.disabled = true;
    btnRefreshOutputs.textContent = 'Detectando...';
    try {
      const res = await api.refreshAudioOutputs();
      if (res && res.diagnostics) {
        cachedDiagnostics = res.diagnostics;
        lastDiagnosticsFetchAt = Date.now();
      }
      if (res && res.state) {
        updatePlayerState(res.state);
      }
      renderAudioOutputs(true);
      renderAudioDiagnostics(cachedDiagnostics, state.player.audio_outputs);
      const hasDAC = cachedDiagnostics ? cachedDiagnostics.has_dac : false;
      showToast(hasDAC ? 'DAC detectado y salidas actualizadas' : 'Salidas ALSA re-escaneadas');
    } catch (err) {
      showToast(`Error al redetectar salidas: ${err.message}`);
    } finally {
      btnRefreshOutputs.disabled = false;
      btnRefreshOutputs.textContent = origText;
      outputRefreshInFlight = false;
    }
  });

  // Escaneo completo manual de biblioteca
  const btnRescanLib = document.getElementById('btnRescanLibrary');
  btnRescanLib?.addEventListener('click', () => {
    runForcedScan(btnRescanLib, 'Iniciando re-escaneo completo de música...');
  });

  // Perfiles de ecualización / DSP y ecualizador gráfico de 5 bandas por salida activa
  const applyDSPSelection = async (presetOrEq, successLabel) => {
    if (dspSwitchInFlight) return;
    const activeOutput = state.player.active_output || '';
    if (!activeOutput || activeOutput === 'Detectando audio...') {
      showToast('Espera a que se detecte la salida de audio activa');
      return;
    }

    const dspButtons = document.querySelectorAll('#dspPresetSelector .dsp-opt');
    const btnApplyEQ = document.getElementById('btnApplyCustomEQ');
    const btnResetEQ = document.getElementById('btnResetEQ');

    dspSwitchInFlight = true;
    dspButtons.forEach((b) => { b.disabled = true; });
    if (btnApplyEQ) btnApplyEQ.disabled = true;
    if (btnResetEQ) btnResetEQ.disabled = true;

    const descEl = document.getElementById('dspPresetDesc');
    if (descEl) descEl.textContent = 'Aplicando ecualizador DSP en MPD...';

    // Actualización optimista inmediata en state.player para respuesta táctil instantánea
    state.player.dsp_preset = presetOrEq;
    if (!state.player.dsp_presets || typeof state.player.dsp_presets !== 'object') {
      state.player.dsp_presets = {};
    }
    state.player.dsp_presets[activeOutput] = presetOrEq;
    if (presetOrEq === 'flat') {
      renderEQSliders([0, 0, 0, 0, 0]);
    }

    try {
      const updatedState = await api.setOutputDSPPreset(activeOutput, presetOrEq);
      if (updatedState) {
        updatePlayerState(updatedState);
        renderAudioOutputs(true);
      }
      if (presetOrEq === 'flat') {
        renderEQSliders([0, 0, 0, 0, 0]);
      }
      showToast(successLabel || 'Ecualizador DSP aplicado');
    } catch (err) {
      showToast(`No se pudo aplicar DSP: ${err.message}`);
      updatePlayerState({});
    } finally {
      dspButtons.forEach((b) => { b.disabled = false; });
      if (btnApplyEQ) btnApplyEQ.disabled = false;
      if (btnResetEQ) btnResetEQ.disabled = false;
      dspSwitchInFlight = false;
    }
  };

  const getSliderBands = () => {
    const bands = [0, 0, 0, 0, 0];
    document.querySelectorAll('#eqBandsList .eq-band-slider').forEach((sl) => {
      const idx = parseInt(sl.dataset.band || '0', 10);
      const val = parseInt(sl.value || '0', 10);
      if (idx >= 0 && idx < 5 && !Number.isNaN(val)) {
        bands[idx] = Math.max(-12, Math.min(12, val));
      }
    });
    return bands;
  };

  const dspButtons = document.querySelectorAll('#dspPresetSelector .dsp-opt');
  dspButtons.forEach((btn) => {
    btn.addEventListener('click', () => {
      const key = btn.dataset.dsp || 'flat';
      if (key === 'custom') {
        const eqStr = formatEQPresetString(getSliderBands());
        applyDSPSelection(eqStr, 'Curva EQ personalizada aplicada');
        return;
      }
      // Actualizar visualmente de inmediato los deslizadores y selección de botón
      renderEQSliders(parseDSPBands(key));
      dspButtons.forEach((b) => {
        b.classList.toggle('active', b.dataset.dsp === key);
      });
      applyDSPSelection(key, `Perfil DSP aplicado: ${btn.textContent.trim()}`);
    });
  });

  document.querySelectorAll('#eqBandsList .eq-band-slider').forEach((slider) => {
    slider.addEventListener('input', () => {
      const idx = parseInt(slider.dataset.band || '0', 10);
      const val = parseInt(slider.value || '0', 10);
      const label = document.querySelector(`#eqBandsList [data-band-val="${idx}"]`);
      if (label) {
        label.textContent = `${val > 0 ? '+' : ''}${val} dB`;
      }
      dspButtons.forEach((b) => {
        b.classList.toggle('active', b.dataset.dsp === 'custom');
      });
    });
  });

  document.getElementById('btnApplyCustomEQ')?.addEventListener('click', () => {
    const eqStr = formatEQPresetString(getSliderBands());
    if (eqStr === 'flat') {
      renderEQSliders([0, 0, 0, 0, 0]);
      dspButtons.forEach((b) => {
        b.classList.toggle('active', b.dataset.dsp === 'flat');
      });
      applyDSPSelection('flat', 'Ecualizador restablecido a Plano Hi-Fi (Bit-Perfect)');
      return;
    }
    applyDSPSelection(eqStr, 'Curva EQ de 5 bandas aplicada');
  });

  document.getElementById('btnResetEQ')?.addEventListener('click', () => {
    renderEQSliders([0, 0, 0, 0, 0]);
    dspButtons.forEach((b) => {
      b.classList.toggle('active', b.dataset.dsp === 'flat');
    });
    applyDSPSelection('flat', 'Ecualizador restablecido a Plano Hi-Fi (Bit-Perfect)');
  });

  // Límite máximo de salvaguarda de volumen
  const maxVolSlider = document.getElementById('settingMaxVol');
  const maxVolLabel = document.getElementById('labelMaxVol');
  if (maxVolSlider) {
    const initialMax = state.player.max_volume_limit || 85;
    maxVolSlider.value = initialMax;
    if (maxVolLabel) maxVolLabel.textContent = `${initialMax}%`;

    maxVolSlider.addEventListener('input', () => {
      if (maxVolLabel) {
        maxVolLabel.textContent = `${maxVolSlider.value}%`;
      }
    });

    maxVolSlider.addEventListener('change', async () => {
      const limit = parseInt(maxVolSlider.value, 10);
      try {
        const updated = await api.setMaxVolumeLimit(limit);
        if (updated) updatePlayerState(updated);
        showToast(`Límite máximo de volumen ajustado al ${limit}%`);
      } catch (err) {
        showToast(`Error al ajustar límite: ${err.message}`);
      }
    });
  }

  // Crossfade en caliente (0..15 segundos)
  const crossfadeSlider = document.getElementById('settingCrossfade');
  const crossfadeLabel = document.getElementById('labelCrossfade');
  if (crossfadeSlider) {
    const initialCF = Number(state.player.crossfade || 0);
    crossfadeSlider.value = initialCF;
    if (crossfadeLabel) crossfadeLabel.textContent = `${initialCF}s`;

    crossfadeSlider.addEventListener('input', () => {
      if (crossfadeLabel) crossfadeLabel.textContent = `${crossfadeSlider.value}s`;
    });

    crossfadeSlider.addEventListener('change', async () => {
      const cf = parseInt(crossfadeSlider.value, 10);
      const rg = (state.player.replay_gain || 'auto').toLowerCase();
      try {
        const updated = await api.setAudioConfig(rg, cf);
        if (updated) updatePlayerState(updated);
        showToast(cf === 0 ? 'Crossfade desactivado (Gapless puro)' : `Crossfade ajustado a ${cf}s`);
      } catch (err) {
        showToast(`Error al ajustar Crossfade: ${err.message}`);
      }
    });
  }

  // Selector ReplayGain en vivo (auto / track / album / off)
  const rgButtons = document.querySelectorAll('#replayGainSelector .rg-opt');
  rgButtons.forEach((btn) => {
    btn.addEventListener('click', async () => {
      const rg = btn.dataset.rg || 'auto';
      const cf = Number(state.player.crossfade || 0);
      rgButtons.forEach((b) => b.classList.toggle('active', b === btn));
      try {
        const updated = await api.setAudioConfig(rg, cf);
        if (updated) updatePlayerState(updated);
        showToast(`ReplayGain ajustado a: ${btn.textContent}`);
      } catch (err) {
        showToast(`Error al cambiar ReplayGain: ${err.message}`);
      }
    });
  });

  // Interruptor Fade In / Fade Out suave al pausar y reanudar + duración configurable
  const softFadeCheckbox = document.getElementById('settingSoftFade');
  if (softFadeCheckbox) {
    if (typeof state.player.soft_fade === 'boolean') {
      softFadeCheckbox.checked = state.player.soft_fade;
    }
    softFadeCheckbox.addEventListener('change', async () => {
      const enabled = softFadeCheckbox.checked;
      const rg = (state.player.replay_gain || 'auto').toLowerCase();
      const cf = Number(state.player.crossfade || 0);
      try {
        const updated = await api.setAudioConfig(rg, cf, enabled);
        if (updated) updatePlayerState(updated);
        showToast(enabled ? 'Fade In / Fade Out en pausa activado' : 'Pausa instantánea (sin fade)');
      } catch (err) {
        softFadeCheckbox.checked = !enabled;
        showToast(`Error al actualizar fade en pausa: ${err.message}`);
      }
    });
  }

  const fadeDurationButtons = document.querySelectorAll('#softFadeDurationSelector .rg-opt');
  fadeDurationButtons.forEach((btn) => {
    btn.addEventListener('click', async () => {
      const ms = parseInt(btn.dataset.fadeMs || '1100', 10);
      const rg = (state.player.replay_gain || 'auto').toLowerCase();
      const cf = Number(state.player.crossfade || 0);
      fadeDurationButtons.forEach((b) => b.classList.toggle('active', b === btn));
      try {
        const updated = await api.setAudioConfig(rg, cf, undefined, ms);
        if (updated) updatePlayerState(updated);
        showToast(`Duración de fundido ajustada a ${(ms / 1000).toFixed(1)} s`);
      } catch (err) {
        showToast(`Error al cambiar duración de fundido: ${err.message}`);
      }
    });
  });

  // Interruptor Radio Infinita / Autoplay Inteligente al terminar la cola
  const autoplayCheckbox = document.getElementById('settingAutoplaySimilar');
  if (autoplayCheckbox) {
    if (typeof state.player.autoplay_similar === 'boolean') {
      autoplayCheckbox.checked = state.player.autoplay_similar;
    }
    autoplayCheckbox.addEventListener('change', async () => {
      const enabled = autoplayCheckbox.checked;
      try {
        const updated = await api.setAutoplay(enabled);
        if (updated) updatePlayerState(updated);
        showToast(enabled ? 'Radio Infinita activada (añade música similar al terminar)' : 'Radio Infinita desactivada (se detiene al terminar el disco)');
      } catch (err) {
        autoplayCheckbox.checked = !enabled;
        showToast(`Error al configurar Radio Infinita: ${err.message}`);
      }
    });
  }

  // Temporizador de apagado (Sleep Timer)
  const sleepButtons = document.querySelectorAll('.btn-sleep-timer');
  sleepButtons.forEach((btn) => {
    btn.addEventListener('click', async () => {
      try {
        if (btn.dataset.sleepMode === 'track_end') {
          const updated = await api.setSleepAfterTrack();
          if (updated) updatePlayerState(updated);
          renderSleepTimerUI();
          showToast('La música se pausará al terminar la canción actual');
        } else {
          const mins = parseInt(btn.dataset.minutes, 10);
          const updated = await api.setSleepTimer(mins);
          if (updated) updatePlayerState(updated);
          renderSleepTimerUI();
          if (mins > 0) {
            showToast(`Temporizador programado para apagarse en ${mins} minutos`);
          } else {
            showToast('Temporizador de apagado desactivado');
          }
        }
      } catch (err) {
        showToast(err.message || 'No se pudo configurar el temporizador');
      }
    });
  });
  renderSleepTimerUI();

  // Cargar emisoras de radio, configuración del NAS, estado HTTPS e integración Alexa
  loadRadioStations();
  loadNASConfig();
  loadSecurityStatus();
  loadAlexaStatus();

  // Guardar configuración del NAS
  document.getElementById('btnSaveNAS')?.addEventListener('click', async () => {
    const alias = document.getElementById('nasInputAlias')?.value.trim();
    const host = document.getElementById('nasInputHost')?.value.trim();
    const share = document.getElementById('nasInputShare')?.value.trim();
    const username = document.getElementById('nasInputUser')?.value.trim();
    const password = document.getElementById('nasInputPass')?.value.trim();
    const options = document.getElementById('nasInputOptions')?.value.trim();

    showToast('Guardando configuración y conectando al NAS...');
    try {
      await api.saveNASConfig({ alias, host, share, username, password, options });
      showToast('Configuración NAS guardada. Re-escaneando...');
      loadNASConfig();
    } catch (err) {
      showToast(`Error: ${err.message}`);
    }
  });

  // Re-escanear NAS completo
  const btnRescanNAS = document.getElementById('btnRescanNAS');
  btnRescanNAS?.addEventListener('click', () => {
    runForcedScan(btnRescanNAS, 'Iniciando re-escaneo completo del almacenamiento NAS...');
  });
}

// loadNASConfig lee la configuración activa del NAS y actualiza la tarjeta de estado.
async function loadNASConfig() {
  try {
    const data = await api.getNASConfig();
    if (!data) return;

    if (data.alias && document.getElementById('nasInputAlias')) {
      document.getElementById('nasInputAlias').value = data.alias;
      document.getElementById('nasCardAlias').textContent = data.alias;
    }
    if (data.host && document.getElementById('nasInputHost')) {
      document.getElementById('nasInputHost').value = data.host;
    }
    if (data.share && document.getElementById('nasInputShare')) {
      document.getElementById('nasInputShare').value = data.share;
    }
    if (data.username && document.getElementById('nasInputUser')) {
      document.getElementById('nasInputUser').value = data.username;
    }
    if (data.options && document.getElementById('nasInputOptions')) {
      document.getElementById('nasInputOptions').value = data.options;
    }
    if (data.path && document.getElementById('nasCardPath')) {
      document.getElementById('nasCardPath').textContent = data.path;
    }

    const statusCard = document.getElementById('nasStatusCard');
    if (statusCard && data.mounted) {
      statusCard.style.borderColor = 'var(--color-success)';
    }
  } catch (err) {
    console.warn('[NAS] No se pudo leer configuración:', err);
  }
}

// loadSecurityStatus consulta el estado HTTPS del servidor y actualiza los controles de certificado/redirección.
async function loadSecurityStatus() {
  const titleEl = document.getElementById('securityStatusTitle');
  const badgeEl = document.getElementById('securityProtocolBadge');
  const descEl = document.getElementById('securityStatusDesc');
  const cardEl = document.getElementById('securityStatusCard');
  const btnOpenHTTPS = document.getElementById('btnOpenHTTPS');
  const btnDownloadCA = document.getElementById('btnDownloadCACert');
  if (!titleEl || !badgeEl || !descEl) return;

  try {
    const sec = await api.getSecurityStatus();
    if (!sec) return;

    const isHTTPS = window.location.protocol === 'https:' || Boolean(sec.request_is_https);
    if (isHTTPS) {
      titleEl.textContent = 'Conexión cifrada activa (HTTPS)';
      badgeEl.textContent = 'HTTPS 🔒';
      badgeEl.style.background = 'rgba(16,185,129,0.15)';
      badgeEl.style.color = 'var(--color-success)';
      badgeEl.style.borderColor = 'rgba(16,185,129,0.3)';
      if (cardEl) cardEl.style.borderLeft = '4px solid var(--color-success)';
      descEl.innerHTML = 'Tu tráfico y credenciales del NAS viajan cifrados por TLS. ' +
        'Para eliminar el aviso inicial del navegador y permitir instalación PWA completa, instala el certificado raíz <code>aurabox-ca.crt</code> como CA de confianza en este dispositivo.';
      if (btnOpenHTTPS) btnOpenHTTPS.style.display = 'none';
    } else if (sec.https_enabled && sec.https_url) {
      const safeHTTPS = sanitizeHTTPSRedirectURL(sec.https_url);
      titleEl.textContent = 'Conectado por HTTP sin cifrar';
      badgeEl.textContent = 'HTTP';
      if (cardEl) cardEl.style.borderLeft = '4px solid var(--accent)';
      descEl.innerHTML = `AuraBox ya escucha por HTTPS en <code>${escapeHtml(safeHTTPS || sec.https_url)}</code>. ` +
        'Para entrar poniendo solo la IP de la Raspberry Pi (<code>80/443 → 4080/4443</code>), ejecuta <code>./scripts/setup-https-pi.sh</code> en la Pi.';
      if (btnOpenHTTPS && safeHTTPS) {
        btnOpenHTTPS.href = safeHTTPS;
        btnOpenHTTPS.style.display = 'flex';
      } else if (btnOpenHTTPS) {
        btnOpenHTTPS.style.display = 'none';
      }
    } else {
      titleEl.textContent = 'Modo solo HTTP activo (sin HTTPS)';
      badgeEl.textContent = 'HTTP';
      if (cardEl) cardEl.style.borderLeft = '4px solid var(--text-muted)';
      descEl.innerHTML = 'Estás entrando directamente por HTTP sin cifrado ni avisos de certificado. ' +
        'Si quieres reactivar HTTPS cifrado e instalación PWA, ejecuta <code>./scripts/setup-https-pi.sh</code> en la Raspberry Pi.';
      if (btnOpenHTTPS) btnOpenHTTPS.style.display = 'none';
    }

    if (btnDownloadCA) {
      btnDownloadCA.style.display = sec.ca_ready ? 'flex' : 'none';
    }
  } catch (err) {
    console.warn('[Security] No se pudo consultar estado HTTPS:', err);
  }
}

// loadAlexaStatus consulta el estado de la Skill privada de Amazon Alexa y muestra una guía rápida en Ajustes.
async function loadAlexaStatus() {
  const cardEl = document.getElementById('alexaStatusCard');
  const titleEl = document.getElementById('alexaStatusTitle');
  const badgeEl = document.getElementById('alexaStatusBadge');
  const descEl = document.getElementById('alexaStatusDesc');
  if (!titleEl || !badgeEl || !descEl) return;

  try {
    const status = await api.getAlexaStatus();
    if (!status) return;

    const alexaPort = escapeHtml(String(status.alexa_port || '4083'));
    const devicesCount = Number(status.active_echo_devices) || 0;
    const publicURL = typeof status.public_url === 'string' ? status.public_url.trim() : '';

    if (status.enabled && status.skill_id_configured && publicURL) {
      titleEl.textContent = 'Pasarela Alexa conectada';
      badgeEl.textContent = devicesCount > 0 ? `${devicesCount} Echo activo${devicesCount === 1 ? '' : 's'}` : 'Lista';
      badgeEl.style.background = 'rgba(16,185,129,0.15)';
      badgeEl.style.color = 'var(--color-success)';
      badgeEl.style.borderColor = 'rgba(16,185,129,0.3)';
      if (cardEl) cardEl.style.borderLeft = '4px solid var(--color-success)';
      descEl.innerHTML =
        `Tu Echo Dot puede pedir música tanto para sonar en la <strong>Raspberry Pi</strong> como en el propio altavoz <strong>Echo</strong>. ` +
        `Endpoint aislado en <code>127.0.0.1:${alexaPort}</code> publicado vía <code>${escapeHtml(publicURL)}</code>` +
        (status.verify_signature ? ' con verificación criptográfica Amazon activa.' : ' (advertencia: verificación de firma desactivada).');
    } else if (status.enabled) {
      titleEl.textContent = 'Pasarela lista — falta configurar el túnel o Skill ID';
      badgeEl.textContent = 'Pendiente';
      badgeEl.style.background = 'rgba(245,158,11,0.14)';
      badgeEl.style.color = '#f59e0b';
      badgeEl.style.borderColor = 'rgba(245,158,11,0.35)';
      if (cardEl) cardEl.style.borderLeft = '4px solid var(--accent)';
      descEl.innerHTML =
        `El puerto aislado <code>127.0.0.1:${alexaPort}</code> ya escucha localmente. ` +
        `Para vincular tu Echo Dot, añade <code>ALEXA_SKILL_ID</code> y <code>ALEXA_PUBLIC_URL</code> en tu <code>.env</code> y expón el puerto <code>${alexaPort}</code> mediante Tailscale Funnel o Cloudflare Tunnel (ver guía en <code>docs/alexa.md</code>).`;
    } else {
      titleEl.textContent = 'Control por voz Alexa desactivado';
      badgeEl.textContent = 'Inactivo';
      if (cardEl) cardEl.style.borderLeft = '4px solid var(--text-muted)';
      descEl.innerHTML =
        'Activa <code>ALEXA_PORT=4083</code> en el entorno de AuraBox y sigue <code>docs/alexa.md</code> para controlar tu música desde cualquier Echo Dot.';
    }
  } catch (err) {
    console.warn('[Alexa] No se pudo consultar el estado de la integración Alexa:', err);
  }
}

// loadRadioStations carga emisoras web destacadas (priorizando España) y accesos rápidos en Ajustes.
async function loadRadioStations() {
  const container = document.getElementById('radioStationsList');
  if (!container) return;

  try {
    const radios = (await api.getRadios()) || [];
    cachedRadios = radios;
    hasLoadedRadios = true;
    const spanishRadios = radios.filter(isSpanishRadio);

    const priorityNames = [
      'RNE Radio Nacional',
      'RNE Radio 3',
      'RNE Radio Clásica',
      'Cadena SER',
      'COPE Nacional',
      'Onda Cero',
      'LOS40',
      'Rock FM España'
    ];
    const preview = [];
    const seenIds = new Set();
    priorityNames.forEach((targetName) => {
      const match = radios.find((r) => r.name === targetName);
      if (match && !seenIds.has(match.stream_url)) {
        seenIds.add(match.stream_url);
        preview.push(match);
      }
    });
    spanishRadios.forEach((r) => {
      if (preview.length < 8 && !seenIds.has(r.stream_url)) {
        seenIds.add(r.stream_url);
        preview.push(r);
      }
    });
    radios.forEach((r) => {
      if (preview.length < 8 && !seenIds.has(r.stream_url)) {
        seenIds.add(r.stream_url);
        preview.push(r);
      }
    });

    container.innerHTML = `
      <div style="font-size:0.85rem; color:var(--text-secondary); margin-bottom:10px; line-height:1.45;">
        <b>${radios.length}</b> emisoras de alta fidelidad configuradas (<b>${spanishRadios.length}</b> de España).
      </div>
      <div style="display:flex; flex-wrap:wrap; gap:8px; margin-bottom:12px;">
        <button type="button" id="btnSettingsOpenSpanishRadios" class="btn-secondary" style="flex:1; min-width:140px; height:36px; justify-content:center; font-size:0.78rem;">
          🇪🇸 Ver emisoras España (${spanishRadios.length})
        </button>
        <button type="button" id="btnSettingsOpenAllRadios" class="btn-secondary" style="flex:1; min-width:140px; height:36px; justify-content:center; font-size:0.78rem;">
          📻 Catálogo completo
        </button>
      </div>
    `;

    document.getElementById('btnSettingsOpenSpanishRadios')?.addEventListener('click', () => {
      openRadiosCatalog('🇪🇸 España');
    });
    document.getElementById('btnSettingsOpenAllRadios')?.addEventListener('click', () => {
      openRadiosCatalog('Todos');
    });

    preview.forEach((r) => {
      const card = document.createElement('div');
      card.className = 'output-option';
      const flagPrefix = isSpanishRadio(r) ? '🇪🇸 ' : '';
      card.innerHTML = `
        <div style="display:flex; align-items:center; gap:10px; min-width:0;">
          <div style="font-size:1.3rem;">📻</div>
          <div style="min-width:0;">
            <div class="output-name">${flagPrefix}${escapeHtml(r.name)}</div>
            <div style="font-size:0.75rem; color:var(--text-muted);">${escapeHtml(r.genre)} • ${escapeHtml(r.format || 'STREAM')} ${escapeHtml(r.bitrate)}k</div>
          </div>
        </div>
        <button type="button" class="btn-secondary" style="padding:4px 10px; font-size:0.75rem;">▶ Sintonizar</button>
      `;
      card.addEventListener('click', (e) => {
        e.preventDefault();
        tuneRadioStation(r);
      });
      container.appendChild(card);
    });
  } catch (err) {
    console.error('[Radios] Error:', err);
  }
}

// bindContextMenu conecta las acciones rápidas del Bottom Sheet (⋯).
function bindContextMenu() {
  const modal = document.getElementById('contextMenuModal');
  const btnClose = document.getElementById('btnCloseContextMenu');
  if (!modal) return;

  if (btnClose) {
    btnClose.addEventListener('click', closeContextMenu);
  }

  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeContextMenu();
  });

  // Acciones
  document.getElementById('cmenuPlayNow')?.addEventListener('click', () => {
    if (state.ui.contextMenuTarget) {
      if (isPartyGuestMode()) {
        requestPartyTrack(state.ui.contextMenuTarget);
      } else {
        api.addToQueue({ track_ids: [state.ui.contextMenuTarget.id], mode: 'play_now' });
        showToast('Reproduciendo pista ahora');
      }
    }
    closeContextMenu();
  });

  document.getElementById('cmenuPlayNext')?.addEventListener('click', () => {
    if (state.ui.contextMenuTarget) {
      if (isPartyGuestMode()) {
        requestPartyTrack(state.ui.contextMenuTarget);
      } else {
        api.addToQueue({ track_ids: [state.ui.contextMenuTarget.id], mode: 'play_next' });
        showToast('Pista añadida a continuación');
      }
    }
    closeContextMenu();
  });

  document.getElementById('cmenuAppend')?.addEventListener('click', () => {
    if (state.ui.contextMenuTarget) {
      if (isPartyGuestMode()) {
        requestPartyTrack(state.ui.contextMenuTarget);
      } else {
        api.addToQueue({ track_ids: [state.ui.contextMenuTarget.id], mode: 'append' });
        showToast('Pista encolada al final');
      }
    }
    closeContextMenu();
  });

  document.getElementById('cmenuAddToPlaylist')?.addEventListener('click', () => {
    if (state.ui.contextMenuTarget) {
      openAddToPlaylistModal(state.ui.contextMenuTarget);
    }
    closeContextMenu();
  });

  document.getElementById('cmenuSmartMix')?.addEventListener('click', () => {
    if (state.ui.contextMenuTarget) {
      triggerSmartMix(state.ui.contextMenuTarget.artist);
    }
    closeContextMenu();
  });

  document.getElementById('cmenuToggleFav')?.addEventListener('click', async () => {
    if (state.ui.contextMenuTarget) {
      const target = state.ui.contextMenuTarget;
      try {
        const res = await api.toggleFavorite(target.id);
        target.favorite = res.favorite;
        showToast(res.favorite ? 'Añadida a canciones favoritas ♥' : 'Quitada de favoritas');
        if (state.ui.activeSubTab === 'favorites') {
          const container = document.getElementById('libraryContent');
          if (container) renderFavoritesView(container);
        }
      } catch (err) {
        showToast('Error al actualizar favorita', true);
      }
    }
    closeContextMenu();
  });
}

// openContextMenu despliega el menú contextual de opciones para una pista.
function openContextMenu(track) {
  state.ui.contextMenuTarget = track;
  const modal = document.getElementById('contextMenuModal');
  const title = document.getElementById('contextMenuTitle');
  const favText = document.getElementById('cmenuToggleFavText');
  const favIcon = document.getElementById('cmenuFavIcon');

  if (modal && title) {
    title.textContent = `${track.title} - ${track.artist}`;
    if (favText) {
      favText.textContent = track.favorite ? 'Quitar de favoritas' : 'Marcar como favorita';
    }
    if (favIcon) {
      favIcon.textContent = track.favorite ? '💔' : '♥';
    }
    modal.classList.add('active');
  }
}

// closeContextMenu cierra el menú contextual inferior.
function closeContextMenu() {
  const modal = document.getElementById('contextMenuModal');
  if (modal) {
    modal.classList.remove('active');
    state.ui.contextMenuTarget = null;
  }
}



// renderStatsBarList dibuja una lista de barras horizontales proporcionales en HTML/CSS puro para el panel de estadísticas.
function renderStatsBarList(items, emptyText) {
  if (!Array.isArray(items) || items.length === 0) {
    return `<div style="color:var(--text-muted); font-size:0.82rem; padding:12px 0;">${escapeHtml(emptyText)}</div>`;
  }
  const maxVal = Math.max(1, ...items.map((it) => Number(it.value || 0)));
  return items.map((it) => {
    const val = Number(it.value || 0);
    const pct = Math.max(4, Math.round((val / maxVal) * 100));
    const sub = it.subtitle ? ` — ${it.subtitle}` : '';
    return `
      <div class="stats-bar-row">
        <div class="stats-bar-meta">
          <span>${escapeHtml(it.label || 'Desconocido')}${escapeHtml(sub)}</span>
          <strong>${val}</strong>
        </div>
        <div class="stats-bar-track">
          <div class="stats-bar-fill" style="width:${pct}%"></div>
        </div>
      </div>
    `;
  }).join('');
}

// renderStatsView consulta /api/stats y presenta «Tu Resumen Musical» con KPIs Hi-Fi y rankings de escucha.
async function renderStatsView(container) {
  if (!container) return;
  container.innerHTML = '<div style="text-align:center; padding:40px; color:var(--text-muted);">Calculando tu resumen musical...</div>';

  try {
    const stats = await api.getStats(statsSelectedDays);
    const totalHours = Number(stats?.total_duration_hours || 0).toFixed(1);
    const hiresRatio = stats?.total_tracks > 0
      ? Math.round(((Number(stats.flac_tracks || 0)) / Number(stats.total_tracks)) * 100)
      : 0;

    const topArtists = (stats?.top_artists || []).map((a) => ({ label: a.name, value: a.play_count }));
    const topAlbums = (stats?.top_albums || []).map((a) => ({ label: a.title, subtitle: a.artist, value: a.play_count }));
    const topTracks = (stats?.top_tracks || []).map((t) => ({ label: t.title, subtitle: t.artist, value: t.play_count }));
    const topGenres = (stats?.top_genres || []).map((g) => ({ label: g.name, value: g.play_count > 0 ? g.play_count : g.track_count }));
    const decades = (stats?.decades || []).map((d) => ({ label: `${d.decade}s`, value: d.play_count > 0 ? d.play_count : d.track_count }));

    container.innerHTML = `
      <div class="stats-header-bar">
        <div>
          <h2 style="font-size:1.2rem; font-weight:800; margin:0;">📊 Tu Resumen Musical</h2>
          <div style="font-size:0.78rem; color:var(--text-muted);">Métricas locales privadas almacenadas en tu Raspberry Pi</div>
        </div>
        <div style="display:flex; gap:6px;" id="statsPeriodSelector" role="group" aria-label="Periodo de estadísticas">
          <button type="button" class="filter-pill-btn ${statsSelectedDays === 7 ? 'active' : ''}" data-days="7">7 días</button>
          <button type="button" class="filter-pill-btn ${statsSelectedDays === 30 ? 'active' : ''}" data-days="30">30 días</button>
          <button type="button" class="filter-pill-btn ${statsSelectedDays === 0 ? 'active' : ''}" data-days="0">Todo</button>
        </div>
      </div>

      <div class="stats-kpi-grid">
        <div class="stats-kpi-card">
          <span class="stats-kpi-value">${Number(stats?.total_plays || 0).toLocaleString('es-ES')}</span>
          <span class="stats-kpi-label">Reproducciones</span>
        </div>
        <div class="stats-kpi-card">
          <span class="stats-kpi-value">${totalHours} h</span>
          <span class="stats-kpi-label">Duración biblioteca</span>
        </div>
        <div class="stats-kpi-card">
          <span class="stats-kpi-value">${Number(stats?.total_tracks || 0).toLocaleString('es-ES')}</span>
          <span class="stats-kpi-label">Pistas (${Number(stats?.total_albums || 0)} álbumes)</span>
        </div>
        <div class="stats-kpi-card">
          <span class="stats-kpi-value">${hiresRatio}%</span>
          <span class="stats-kpi-label">Lossless (${Number(stats?.hires_tracks || 0)} Hi-Res)</span>
        </div>
        <div class="stats-kpi-card">
          <span class="stats-kpi-value">${Number(stats?.favorites_count || 0)}</span>
          <span class="stats-kpi-label">Favoritas ♥</span>
        </div>
      </div>

      <div class="stats-sections-grid">
        <div class="stats-card">
          <div class="stats-card-title">🎤 Artistas más escuchados</div>
          ${renderStatsBarList(topArtists, 'Aún no hay suficientes reproducciones registradas')}
        </div>
        <div class="stats-card">
          <div class="stats-card-title">💿 Álbumes más escuchados</div>
          ${renderStatsBarList(topAlbums, 'Aún no hay álbumes reproducidos en este periodo')}
        </div>
        <div class="stats-card">
          <div class="stats-card-title">🎵 Canciones favoritas del periodo</div>
          ${renderStatsBarList(topTracks, 'Reproduce música para ver tus temas destacados')}
        </div>
        <div class="stats-card">
          <div class="stats-card-title">🎸 Géneros y Décadas</div>
          ${renderStatsBarList(topGenres, 'Sin datos de géneros todavía')}
          ${decades.length > 0 ? `
            <div style="margin-top:14px; padding-top:10px; border-top:1px solid var(--border-subtle);">
              <div style="font-size:0.8rem; font-weight:700; color:var(--text-secondary); margin-bottom:8px;">Distribución por décadas</div>
              ${renderStatsBarList(decades, '')}
            </div>
          ` : ''}
        </div>
      </div>
    `;

    document.querySelectorAll('#statsPeriodSelector .filter-pill-btn').forEach((btn) => {
      btn.addEventListener('click', () => {
        statsSelectedDays = parseInt(btn.dataset.days || '0', 10) || 0;
        renderStatsView(container);
      });
    });
  } catch (err) {
    container.innerHTML = `<div style="text-align:center; padding:40px; color:var(--color-danger);">No se pudieron cargar las estadísticas: ${escapeHtml(err.message)}</div>`;
  }
}

// openAlbumEditorModal abre el editor web de metadatos y carátula personalizada para un álbum sin tocar ficheros NAS.
function openAlbumEditorModal(album, defaultGenre = '', backContext = null) {
  const modal = document.getElementById('albumEditorModal');
  const form = document.getElementById('formAlbumEditor');
  if (!modal || !form || !album) return;

  const idInput = document.getElementById('editAlbumId');
  const titleInput = document.getElementById('editAlbumTitle');
  const artistInput = document.getElementById('editAlbumArtist');
  const yearInput = document.getElementById('editAlbumYear');
  const genreInput = document.getElementById('editAlbumGenre');
  const fileInput = document.getElementById('editAlbumCoverFile');
  const saveBtn = document.getElementById('btnSaveAlbumEditor');

  idInput.value = album.id || '';
  titleInput.value = album.title || '';
  artistInput.value = album.artist || '';
  yearInput.value = album.year > 0 ? String(album.year) : '';
  genreInput.value = defaultGenre || '';
  if (fileInput) fileInput.value = '';

  const closeEditor = () => modal.classList.remove('active');
  document.getElementById('btnCloseAlbumEditor').onclick = closeEditor;
  document.getElementById('btnCancelAlbumEditor').onclick = closeEditor;
  modal.onclick = (e) => {
    if (e.target === modal) closeEditor();
  };

  form.onsubmit = async (e) => {
    e.preventDefault();
    if (saveBtn) {
      saveBtn.disabled = true;
      saveBtn.textContent = 'Guardando...';
    }
    try {
      const payload = {
        album_id: parseInt(idInput.value, 10),
        title: titleInput.value.trim(),
        artist: artistInput.value.trim(),
        genre: genreInput.value.trim(),
        year: parseInt(yearInput.value || '0', 10) || 0
      };
      await api.updateAlbumMetadata(payload);

      if (fileInput && fileInput.files && fileInput.files[0]) {
        await api.uploadAlbumCover(idInput.value, fileInput.files[0]);
      }

      closeEditor();
      showToast('Álbum actualizado correctamente');
      await loadLibraryData({ skipRender: true });
      openAlbumDetail(idInput.value, backContext);
    } catch (err) {
      showToast(`Error al guardar cambios: ${err.message}`);
    } finally {
      if (saveBtn) {
        saveBtn.disabled = false;
        saveBtn.textContent = 'Guardar cambios';
      }
    }
  };

  modal.classList.add('active');
}


let partyGuestEnabled = false;

// isPartyGuestMode indica si el navegador actual se abrió mediante el código QR de invitado (?party=1).
function isPartyGuestMode() {
  return partyGuestEnabled;
}

// requestPartyTrack añade una canción al final de la cola en Modo Fiesta mostrando la cuota restante y sincronizando la cola.
async function requestPartyTrack(track) {
  if (!track || !track.id) return;
  try {
    const res = await api.partyAddTrack(track.id);
    showToast(`🎉 En cola: ${track.title} (te quedan ${res.guest_remaining})`);
    const quotaEl = document.getElementById('partyGuestQuotaText');
    if (quotaEl) {
      quotaEl.textContent = `Canción añadida a la cola • Te quedan ${res.guest_remaining} peticiones disponibles.`;
    }
    Promise.all([
      api.getQueue().then((q) => {
        if (q && Array.isArray(q.queue)) updateQueueState(q.queue);
      }),
      api.getStatus().then((st) => {
        if (st) updatePlayerState(st);
      })
    ]).catch(() => {});
  } catch (err) {
    showToast(err.message || 'No se pudo añadir la canción en Modo Fiesta');
  }
}

// refreshPartyGuestBanner consulta /api/party/status y actualiza el aviso superior del invitado.
async function refreshPartyGuestBanner() {
  try {
    const st = await api.getPartyStatus();
    const quotaEl = document.getElementById('partyGuestQuotaText');
    if (quotaEl) {
      quotaEl.textContent = st.enabled
        ? `Toca cualquier canción para añadirla a la cola (quedan ${st.guest_remaining} de ${st.max_tracks} cada ${st.window_minutes} min).`
        : '⚠️ El anfitrión tiene desactivado el Modo Fiesta en este momento.';
    }
  } catch (_) {}
}

// initPartyGuestMode detecta ?party=1 en la URL y activa la vista restringida para invitados de fiesta.
async function initPartyGuestMode() {
  const params = new URLSearchParams(window.location.search);
  if (params.get('party') !== '1') return;

  partyGuestEnabled = true;
  document.body.classList.add('party-guest');
  const banner = document.getElementById('partyGuestBanner');
  if (banner) banner.classList.remove('hidden');

  await refreshPartyGuestBanner();

  subscribe((event) => {
    if (event === 'party_updated') {
      refreshPartyGuestBanner();
    }
  });

  document.getElementById('btnExitPartyGuest')?.addEventListener('click', () => {
    const cleanUrl = window.location.pathname + window.location.hash;
    window.location.href = cleanUrl;
  });
}

// openAdminPinModal abre el modal para desbloquear la sesión de administrador o configurar un PIN.
function openAdminPinModal(mode = 'config') {
  const modal = document.getElementById('adminPinModal');
  const form = document.getElementById('formAdminPin');
  if (!modal || !form) return;

  const titleEl = document.getElementById('adminPinModalTitle');
  const descEl = document.getElementById('adminPinModeDesc');
  const curGroup = document.getElementById('adminCurrentPinGroup');
  const newGroup = document.getElementById('adminNewPinGroup');
  const curInput = document.getElementById('inputCurrentAdminPin');
  const newInput = document.getElementById('inputNewAdminPin');

  curInput.value = '';
  newInput.value = '';

  if (mode === 'unlock') {
    if (titleEl) titleEl.textContent = '🔓 Desbloquear Administrador';
    if (descEl) descEl.textContent = 'Introduce el PIN de administrador para modificar ajustes protegidos.';
    if (curGroup) curGroup.style.display = 'flex';
    if (newGroup) newGroup.style.display = 'none';
  } else {
    if (titleEl) titleEl.textContent = '🔐 Configurar PIN de Administrador';
    if (descEl) descEl.textContent = 'Protege ajustes del NAS, borrados, metadatos y tope de volumen. Déjalo vacío para desactivar.';
    if (curGroup) curGroup.style.display = modal.dataset.pinEnabled === 'true' ? 'flex' : 'none';
    if (newGroup) newGroup.style.display = 'flex';
  }

  const close = () => modal.classList.remove('active');
  document.getElementById('btnCloseAdminPinModal').onclick = close;
  document.getElementById('btnCancelAdminPin').onclick = close;
  modal.onclick = (e) => {
    if (e.target === modal) close();
  };

  form.onsubmit = async (e) => {
    e.preventDefault();
    try {
      if (mode === 'unlock') {
        await api.loginAdmin(curInput.value);
        showToast('Sesión de administrador desbloqueada');
      } else {
        await api.setAdminPIN(curInput.value, newInput.value);
        showToast(newInput.value.trim() ? 'PIN de administrador guardado' : 'PIN de administrador desactivado');
      }
      close();
      refreshAdminPinCard();
    } catch (err) {
      showToast(`Error de autenticación: ${err.message}`);
    }
  };

  modal.classList.add('active');
  setTimeout(() => (mode === 'unlock' ? curInput : newInput).focus(), 50);
}

// refreshAdminPinCard actualiza el estado visual del PIN de administrador en Ajustes.
async function refreshAdminPinCard() {
  try {
    const st = await api.getAuthStatus();
    const modal = document.getElementById('adminPinModal');
    const textEl = document.getElementById('adminPinStatusText');
    const badgeEl = document.getElementById('adminPinBadge');
    const lockBtn = document.getElementById('btnLockAdminSession');

    if (modal) modal.dataset.pinEnabled = st.pin_enabled ? 'true' : 'false';
    if (badgeEl) {
      badgeEl.textContent = !st.pin_enabled ? 'Libre' : (st.unlocked ? 'Desbloqueado' : 'Bloqueado');
    }
    if (textEl) {
      textEl.textContent = !st.pin_enabled
        ? 'Sin PIN configurado (cualquier dispositivo en el Wi-Fi puede editar ajustes).'
        : (st.unlocked ? 'PIN activo — sesión actual autorizada.' : 'PIN activo — introduce el PIN para cambios críticos.');
    }
    if (lockBtn) {
      lockBtn.classList.toggle('hidden', !st.pin_enabled || !st.unlocked);
    }
  } catch (_) {}
}

// bindAdminPinAndPartyControls conecta los controles de PIN, Modo Fiesta y generador QR en Ajustes.
function bindAdminPinAndPartyControls() {
  refreshAdminPinCard();

  document.getElementById('btnOpenAdminPinModal')?.addEventListener('click', () => openAdminPinModal('config'));
  document.getElementById('btnLockAdminSession')?.addEventListener('click', async () => {
    await api.logoutAdmin().catch(() => {});
    refreshAdminPinCard();
    showToast('Sesión de administrador bloqueada');
  });

  const chkParty = document.getElementById('settingPartyEnabled');
  const selLimit = document.getElementById('settingPartyLimit');

  // resolveSmartPartyURL obtiene la URL Wi-Fi escaneable por móviles sustituyendo localhost por la IP LAN del servidor.
  const resolveSmartPartyURL = async () => {
    const loc = window.location;
    const host = loc.hostname;
    const portSuffix = loc.port ? `:${loc.port}` : '';
    if (host !== 'localhost' && host !== '127.0.0.1' && host !== '::1') {
      return `${loc.origin}/?party=1`;
    }
    try {
      const sec = await api.getSecurityStatus();
      const hosts = Array.isArray(sec?.san_hosts) ? sec.san_hosts : [];
      const pick =
        hosts.find((h) => /^192\.168\.\d+\.\d+$/.test(h)) ||
        hosts.find((h) => /^10\.\d+\.\d+\.\d+$/.test(h)) ||
        hosts.find((h) => h === 'aurabox.local') ||
        hosts.find((h) => typeof h === 'string' && h.endsWith('.local') && h !== 'localhost' && !/^[0-9a-f]{12}\.local$/i.test(h));
      if (pick) {
        return `${loc.protocol}//${pick}${portSuffix}/?party=1`;
      }
    } catch (_) {}
    return `${loc.origin}/?party=1`;
  };

  const syncPartyUI = async () => {
    try {
      const st = await api.getPartyStatus();
      if (chkParty) chkParty.checked = Boolean(st.enabled);
      if (selLimit && st.max_tracks) selLimit.value = String(st.max_tracks);
    } catch (_) {}
  };
  syncPartyUI();

  subscribe((event, payload) => {
    if (event === 'party_updated' && payload) {
      if (chkParty) chkParty.checked = Boolean(payload.enabled);
      if (selLimit && payload.max_tracks) selLimit.value = String(payload.max_tracks);
    }
  });

  const saveParty = async (silentToast = false) => {
    const enabled = Boolean(chkParty?.checked);
    const limit = parseInt(selLimit?.value || '3', 10) || 3;
    try {
      await api.setPartyConfig(enabled, limit, 15);
      if (!silentToast) {
        showToast(enabled ? '🎉 Modo Fiesta activado' : 'Modo Fiesta desactivado');
      }
      return true;
    } catch (err) {
      showToast(`No se pudo actualizar Modo Fiesta: ${err.message}`);
      syncPartyUI();
      return false;
    }
  };
  chkParty?.addEventListener('change', () => saveParty(false));
  selLimit?.addEventListener('change', () => saveParty(false));

  // ensurePartyActive activa automáticamente el Modo Fiesta al mostrar o copiar el QR para que los invitados puedan encolar.
  const ensurePartyActive = async () => {
    if (chkParty && !chkParty.checked) {
      chkParty.checked = true;
      const ok = await saveParty(true);
      if (ok) {
        showToast('🎉 Modo Fiesta activado automáticamente');
      }
      return ok;
    }
    return true;
  };

  const copyPartyLink = async (customUrl = '') => {
    const ok = await ensurePartyActive();
    if (!ok) return;
    const url = customUrl || (await resolveSmartPartyURL());
    try {
      await navigator.clipboard.writeText(url);
      showToast('Enlace de Modo Fiesta copiado al portapapeles');
    } catch (_) {
      showToast(url);
    }
  };

  document.getElementById('btnCopyPartyURL')?.addEventListener('click', () => copyPartyLink(''));

  const urlInput = document.getElementById('partyQrUrlInput');
  const svgBox = document.getElementById('partyQrSvgBox');
  const hintEl = document.getElementById('partyQrHint');

  const updateQrFromInput = () => {
    if (!svgBox || !urlInput) return;
    const val = urlInput.value.trim() || `${window.location.origin}/?party=1`;
    svgBox.innerHTML = renderQRCodeSVG(val, 220);
    if (hintEl) {
      if (val.includes('localhost') || val.includes('127.0.0.1')) {
        hintEl.textContent = '⚠️ Estás usando "localhost". Sustituye localhost arriba por la IP Wi-Fi de tu AuraBox (ej. 192.168.1.50) para que otros móviles puedan entrar.';
        hintEl.style.color = 'var(--color-warning)';
      } else {
        hintEl.textContent = 'Tus invitados deben estar en el mismo Wi-Fi. Escanea el código con la cámara del móvil para pedir canciones.';
        hintEl.style.color = 'var(--text-muted)';
      }
    }
  };

  urlInput?.addEventListener('input', updateQrFromInput);

  document.getElementById('btnCopyPartyQrModal')?.addEventListener('click', () => {
    copyPartyLink(urlInput?.value?.trim() || '');
  });

  document.getElementById('btnShowPartyQR')?.addEventListener('click', async () => {
    const modal = document.getElementById('partyQrModal');
    if (!modal || !svgBox) return;

    const ok = await ensurePartyActive();
    if (!ok) return;

    const url = await resolveSmartPartyURL();
    if (urlInput) {
      urlInput.value = url;
    }
    updateQrFromInput();

    const close = () => modal.classList.remove('active');
    const closeBtn = document.getElementById('btnClosePartyQrModal');
    if (closeBtn) closeBtn.onclick = close;
    modal.onclick = (e) => {
      if (e.target === modal) close();
    };
    modal.classList.add('active');
  });
}

// initSubsonicSettingsCard carga la URL y credenciales de Android Auto / OpenSubsonic en Ajustes.
async function initSubsonicSettingsCard() {
  const urlEl = document.getElementById('subsonicServerURL');
  const userEl = document.getElementById('subsonicUserInput');
  const passEl = document.getElementById('subsonicPassInput');
  const hintEl = document.getElementById('subsonicPassHint');
  const badgeEl = document.getElementById('subsonicStatusBadge');
  if (urlEl) urlEl.textContent = window.location.origin;

  try {
    const st = await api.getSubsonicStatus();
    if (userEl && st.username) userEl.value = st.username;
    if (hintEl) hintEl.textContent = st.has_password ? 'Contraseña configurada' : 'Sin contraseña aún';
    if (badgeEl) badgeEl.textContent = st.enabled ? 'Activo' : 'Desactivado';
  } catch (_) {}

  document.getElementById('btnSaveSubsonicConfig')?.addEventListener('click', async () => {
    const u = (userEl?.value || '').trim() || 'aurabox';
    const p = passEl?.value || '';
    try {
      const res = await api.setSubsonicConfig(u, p, true);
      if (passEl) passEl.value = '';
      if (hintEl) hintEl.textContent = res.has_password ? 'Contraseña guardada' : 'Sin contraseña';
      showToast('Acceso Android Auto / OpenSubsonic guardado');
    } catch (err) {
      showToast(`Error guardando acceso: ${err.message}`);
    }
  });
}


let kioskAnimId = null;
let kioskClockTimer = null;

// isBitPerfectPureActive comprueba si ReplayGain, Crossfade y DSP están simultáneamente en bypass directo.
function isBitPerfectPureActive() {
  const rg = (state.player.replay_gain || 'auto').toLowerCase();
  const cf = Number(state.player.crossfade || 0);
  const activeOut = state.player.active_output || '';
  const presetMap = state.player.dsp_presets || {};
  const dsp = (presetMap[activeOut] || state.player.dsp_preset || 'flat').toLowerCase();
  return rg === 'off' && cf === 0 && dsp === 'flat';
}

// toggleBitPerfectMode alterna en 1 toque entre entrega Bit-Perfect pura al DAC y los ajustes previos de escucha.
async function toggleBitPerfectMode() {
  const activeOut = state.player.active_output || '';
  try {
    if (!isBitPerfectPureActive()) {
      const prev = {
        rg: state.player.replay_gain || 'auto',
        cf: Number(state.player.crossfade || 0),
        dsp: (state.player.dsp_presets && state.player.dsp_presets[activeOut]) || state.player.dsp_preset || 'flat'
      };
      safeSetStorage('aurabox_prev_audio_chain', JSON.stringify(prev));
      await api.setAudioConfig('off', 0);
      if (activeOut) {
        const st = await api.setOutputDSPPreset(activeOut, 'flat');
        if (st) updatePlayerState(st);
      }
      showToast('⚡ Modo Bit-Perfect Puro activado (Bypass directo al DAC)');
    } else {
      let prev = { rg: 'auto', cf: 0, dsp: 'flat' };
      try {
        prev = JSON.parse(safeGetStorage('aurabox_prev_audio_chain', '{}') || '{}');
      } catch (_) {}
      await api.setAudioConfig(prev.rg || 'auto', Number(prev.cf || 0));
      if (activeOut && prev.dsp && prev.dsp !== 'flat') {
        const st = await api.setOutputDSPPreset(activeOut, prev.dsp);
        if (st) updatePlayerState(st);
      }
      showToast('Procesamiento acústico restaurado');
    }
    syncSettingsAudioControls();
    renderSignalPathDetails();
  } catch (err) {
    showToast(`No se pudo conmutar modo Bit-Perfect: ${err.message}`);
  }
}

// renderSignalPathDetails actualiza los eslabones de la cadena acústica dentro del modal Signal Path.
function renderSignalPathDetails() {
  const banner = document.getElementById('signalPathQualityBanner');
  const stepsEl = document.getElementById('signalPathSteps');
  const btnBP = document.getElementById('btnModalBitPerfect');
  if (!banner || !stepsEl) return;

  const tr = state.player.current_track;
  const fmt = (tr?.format || 'PCM').toUpperCase();
  const srKhz = tr?.sample_rate ? `${(tr.sample_rate / 1000).toFixed(1).replace(/\.0$/, '')} kHz` : '44.1 kHz';
  const brText = tr?.bitrate ? `${tr.bitrate} kbps` : '';
  const isLossless = ['FLAC', 'ALAC', 'WAV', 'DSD', 'APE'].includes(fmt);

  const rg = (state.player.replay_gain || 'auto').toLowerCase();
  const cf = Number(state.player.crossfade || 0);
  const activeOut = state.player.active_output || 'Salida ALSA';
  const dsp = ((state.player.dsp_presets && state.player.dsp_presets[activeOut]) || state.player.dsp_preset || 'flat').toLowerCase();
  const bitPerfect = isBitPerfectPureActive();

  if (btnBP) {
    btnBP.textContent = bitPerfect ? '✓ Bit-Perfect Puro Activo (Restaurar DSP)' : '⚡ Activar Modo Bit-Perfect Puro';
  }

  if (isLossless && bitPerfect) {
    banner.textContent = '🟢 Ruta Lossless Bit-Perfect — Señal digital íntegra sin alteración de muestras';
    banner.style.borderColor = 'rgba(16, 185, 129, 0.5)';
  } else if (isLossless) {
    banner.textContent = '🔵 Ruta de Estudio Alta Precisión — Procesamiento 32-bit punto flotante';
    banner.style.borderColor = 'rgba(56, 189, 248, 0.5)';
  } else {
    banner.textContent = '🟡 Ruta Estándar — Fuente comprimida o transmisión en directo';
    banner.style.borderColor = 'rgba(245, 158, 11, 0.5)';
  }

  const rows = [
    {
      color: isLossless ? '#10b981' : '#f59e0b',
      title: `1. Fuente: ${tr ? `${fmt} • ${srKhz}${brText ? ` • ${brText}` : ''}` : 'En espera'}`,
      sub: tr ? (tr.source || 'biblioteca local').toUpperCase() : 'Selecciona una pista'
    },
    {
      color: rg === 'off' && cf === 0 ? '#10b981' : '#38bdf8',
      title: `2. Nivelación y Transición: ${rg === 'off' ? 'Bypass (0 dB)' : `ReplayGain (${rg})`}`,
      sub: cf > 0 ? `Crossfade activo (${cf}s)` : 'Gapless nativo sin solapamiento'
    },
    {
      color: dsp === 'flat' ? '#10b981' : '#38bdf8',
      title: `3. Motor Acústico DSP: ${dsp === 'flat' ? 'Bit-Perfect Bypass' : `SoX 32-bit (${dsp})`}`,
      sub: dsp === 'flat' ? 'Sin ecualización ni remuestreo adicional' : 'Filtrado de fase mínima con headroom anti-clipping'
    },
    {
      color: '#10b981',
      title: `4. Salida de Hardware: ${activeOut}`,
      sub: `Volumen maestro: ${state.player.volume ?? 0}% (Tope protección: ${state.player.max_volume_limit ?? 100}%)`
    }
  ];

  stepsEl.innerHTML = rows.map((r) => `
    <div class="signal-step-row">
      <span class="signal-step-dot" style="background:${r.color}; box-shadow:0 0 8px ${r.color};"></span>
      <div>
        <div style="font-size:0.84rem; font-weight:700; color:var(--text-primary);">${escapeHtml(r.title)}</div>
        <div style="font-size:0.75rem; color:var(--text-muted);">${escapeHtml(r.sub)}</div>
      </div>
    </div>
  `).join('');
}

// openSignalPathModal despliega el inspector de Ruta de Señal al tocar el badge Hi-Res.
function openSignalPathModal() {
  const modal = document.getElementById('signalPathModal');
  if (!modal) return;
  renderSignalPathDetails();
  const close = () => modal.classList.remove('active');
  document.getElementById('btnCloseSignalPath').onclick = close;
  document.getElementById('btnCloseSignalPathBottom').onclick = close;
  modal.onclick = (e) => {
    if (e.target === modal) close();
  };
  modal.classList.add('active');
}

// syncKioskVuMetadata refresca portada, título y reloj de la vista Kiosco / Vúmetros.
function syncKioskVuMetadata() {
  const modal = document.getElementById('kioskVuModal');
  if (!modal || modal.classList.contains('hidden')) return;

  const tr = state.player.current_track;
  const coverEl = document.getElementById('kioskCoverImg');
  const titleEl = document.getElementById('kioskTrackTitle');
  const artistEl = document.getElementById('kioskTrackArtist');
  const badgeEl = document.getElementById('kioskSignalBadge');
  const playBtn = document.getElementById('kioskBtnPlay');

  if (coverEl) coverEl.src = tr ? sanitizeMediumCoverURL(tr.cover_url) : '/assets/default-cover.svg';
  if (titleEl) titleEl.textContent = tr?.title || 'AuraBox Studio';
  if (artistEl) artistEl.textContent = tr ? `${tr.artist || 'Artista'}${tr.year ? ` (${tr.year})` : ''}` : 'Sin reproducción activa';
  if (badgeEl) {
    badgeEl.textContent = tr?.format ? `${tr.format.toUpperCase()} ${tr.sample_rate ? `${Math.round(tr.sample_rate / 1000)}kHz` : ''}` : 'HI-FI STUDIO';
  }
  if (playBtn) {
    playBtn.textContent = state.player.status === 'play' ? '⏸ Pausa' : '▶ Play';
  }
}

// openKioskVuModal abre la pantalla dedicada Kiosco con vúmetros analógicos estéreo animados a 60 fps ligeros.
function openKioskVuModal() {
  const modal = document.getElementById('kioskVuModal');
  if (!modal) return;
  modal.classList.remove('hidden');
  syncKioskVuMetadata();

  const updateClock = () => {
    const el = document.getElementById('kioskClockText');
    if (el) {
      const now = new Date();
      el.textContent = now.toLocaleTimeString('es-ES', { hour: '2-digit', minute: '2-digit' });
    }
  };
  updateClock();
  clearInterval(kioskClockTimer);
  kioskClockTimer = setInterval(updateClock, 15000);

  let angleL = -48;
  let angleR = -48;
  const needleL = document.getElementById('vuNeedleLeft');
  const needleR = document.getElementById('vuNeedleRight');
  const dbL = document.getElementById('vuDbLeft');
  const dbR = document.getElementById('vuDbRight');

  const stepVU = (ts) => {
    if (modal.classList.contains('hidden')) {
      kioskAnimId = null;
      return;
    }
    const playing = state.player.status === 'play';
    const volScale = Math.max(0.15, (Number(state.player.volume || 65)) / 100);
    let targetL = -48;
    let targetR = -48;
    if (playing) {
      // Dinámica balística realista de aguja VU (-48 deg = -20dB, +42 deg = +3dB)
      const t = ts * 0.0065;
      const envL = 0.52 + 0.28 * Math.sin(t * 1.7) + 0.18 * Math.sin(t * 4.3 + 0.8);
      const envR = 0.52 + 0.28 * Math.sin(t * 1.6 + 0.5) + 0.18 * Math.cos(t * 3.9);
      targetL = -46 + Math.min(86, Math.max(4, envL * volScale * 84));
      targetR = -46 + Math.min(86, Math.max(4, envR * volScale * 84));
    }
    angleL += (targetL - angleL) * (targetL > angleL ? 0.28 : 0.12);
    angleR += (targetR - angleR) * (targetR > angleR ? 0.28 : 0.12);

    if (needleL) needleL.setAttribute('transform', `rotate(${angleL.toFixed(1)} 120 116)`);
    if (needleR) needleR.setAttribute('transform', `rotate(${angleR.toFixed(1)} 120 116)`);
    if (dbL) dbL.textContent = playing ? `${Math.round(((angleL + 48) / 90) * 23 - 20)} dB` : '-20 dB';
    if (dbR) dbR.textContent = playing ? `${Math.round(((angleR + 48) / 90) * 23 - 20)} dB` : '-20 dB';

    kioskAnimId = requestAnimationFrame(stepVU);
  };

  if (!kioskAnimId) {
    kioskAnimId = requestAnimationFrame(stepVU);
  }
}

// closeKioskVuModal cierra la pantalla Kiosco deteniendo el bucle de animación de agujas VU.
function closeKioskVuModal() {
  const modal = document.getElementById('kioskVuModal');
  if (modal) modal.classList.add('hidden');
  if (kioskAnimId) {
    cancelAnimationFrame(kioskAnimId);
    kioskAnimId = null;
  }
  if (kioskClockTimer) {
    clearInterval(kioskClockTimer);
    kioskClockTimer = null;
  }
}

// bindStudioProFeatures enlaza Backup 1-clic, AutoEQ, Signal Path, Bit-Perfect y Modo Kiosco VU.
function bindStudioProFeatures() {
  // 1. Backup & Restore en 1 clic
  document.getElementById('btnExportBackup')?.addEventListener('click', () => {
    triggerFileDownload(api.exportBackupURL(), 'aurabox-backup.json');
    showToast('Descargando copia de seguridad de AuraBox');
  });

  const backupInput = document.getElementById('inputBackupFile');
  document.getElementById('btnImportBackup')?.addEventListener('click', () => backupInput?.click());
  backupInput?.addEventListener('change', async () => {
    const file = backupInput.files && backupInput.files[0];
    if (!file) return;
    try {
      const res = await api.importBackupFile(file);
      const r = res.restored || {};
      showToast(`Backup restaurado (${r.playlists || 0} playlists, ${r.favorites || 0} favs, ${r.podcasts || 0} podcasts)`);
      loadLibraryData();
    } catch (err) {
      showToast(`Error al restaurar backup: ${err.message}`);
    } finally {
      backupInput.value = '';
    }
  });

  // 2. Selector AutoEQ para auriculares y cajas acústicas
  const autoEqSel = document.getElementById('autoEqPresetSelect');
  autoEqSel?.addEventListener('change', async () => {
    const curve = autoEqSel.value;
    if (!curve) return;
    const activeOut = state.player.active_output || '';
    try {
      renderEQSliders(parseDSPBands(curve));
      const updated = await api.setOutputDSPPreset(activeOut, curve);
      if (updated) updatePlayerState(updated);
      showToast(`Perfil AutoEQ aplicado en ${activeOut || 'salida activa'}`);
    } catch (err) {
      showToast(`No se pudo aplicar perfil AutoEQ: ${err.message}`);
    }
  });

  // 3. Inspector Signal Path y Modo Bit-Perfect Puro
  document.getElementById('npHifiBadge')?.addEventListener('click', openSignalPathModal);
  document.getElementById('btnToggleBitPerfect')?.addEventListener('click', toggleBitPerfectMode);
  document.getElementById('btnModalBitPerfect')?.addEventListener('click', toggleBitPerfectMode);

  // 4. Modo Kiosco / Vúmetros Analógicos VU
  document.getElementById('btnHeaderKioskVU')?.addEventListener('click', openKioskVuModal);
  document.getElementById('npBtnKioskVU')?.addEventListener('click', openKioskVuModal);
  document.getElementById('btnCloseKioskVU')?.addEventListener('click', closeKioskVuModal);
  document.getElementById('kioskBtnPrev')?.addEventListener('click', () => api.prev());
  document.getElementById('kioskBtnNext')?.addEventListener('click', () => api.next());
  document.getElementById('kioskBtnPlay')?.addEventListener('click', () => api.toggle());

  subscribe((event) => {
    if (event === 'player_updated') {
      syncKioskVuMetadata();
    }
  });
}
