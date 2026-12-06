// =====================================================================
// AuraBox - REST API Client for Go Backend
// =====================================================================

const API_BASE = '/api';

// requestHelper ejecuta peticiones HTTP fetch con manejo de errores, preservando cabeceras personalizadas y JSON parsing.
async function requestHelper(endpoint, options = {}) {
  try {
    const mergedHeaders = {
      'Content-Type': 'application/json',
      ...(options.headers || {})
    };
    const res = await fetch(`${API_BASE}${endpoint}`, {
      ...options,
      headers: mergedHeaders
    });
    if (!res.ok) {
      const errText = await res.text();
      if (res.status === 401 && typeof window !== 'undefined') {
        window.dispatchEvent(new CustomEvent('aurabox:pin-required', { detail: { endpoint } }));
      }
      throw new Error(`API Error [${res.status}]: ${errText}`);
    }
    return await res.json();
  } catch (err) {
    console.error(`[API] Fallo en ${endpoint}:`, err);
    throw err;
  }
}

// getStatus consulta el estado general del reproductor.
export function getStatus() {
  return requestHelper('/status');
}

// play inicia o reanuda la reproducción.
export function play() {
  return requestHelper('/player/play', { method: 'POST' });
}

// pause pausa la reproducción de audio.
export function pause() {
  return requestHelper('/player/pause', { method: 'POST' });
}

// toggle conmuta entre reproducir y pausar de forma instantánea.
export function toggle() {
  return requestHelper('/player/toggle', { method: 'POST' });
}

// next avanza a la siguiente canción en la cola.
export function next() {
  return requestHelper('/player/next', { method: 'POST' });
}

// prev salta a la canción anterior o reinicia la actual.
export function prev() {
  return requestHelper('/player/prev', { method: 'POST' });
}

// seek desplaza el cabezal de reproducción al segundo indicado.
export function seek(seconds) {
  return requestHelper(`/player/seek?seconds=${encodeURIComponent(seconds)}`, { method: 'POST' });
}

// setRepeat activa o desactiva el modo de repetición de la cola en el servidor.
export function setRepeat(enabled) {
  return requestHelper(`/player/repeat?enabled=${enabled ? 'true' : 'false'}`, { method: 'POST' });
}

// setVolume ajusta el volumen general respetando la salvaguarda de volumen.
export function setVolume(value) {
  return requestHelper(`/player/volume?value=${encodeURIComponent(value)}`, { method: 'POST' });
}

// stepVolume sube o baja el volumen por pasos directos (+/- delta).
export function stepVolume(delta) {
  return requestHelper(`/player/volume/step?delta=${encodeURIComponent(delta)}`, { method: 'POST' });
}

// setMaxVolumeLimit configura el tope de ganancia de protección auditiva.
export function setMaxVolumeLimit(limit) {
  return requestHelper(`/player/volume/max?limit=${encodeURIComponent(limit)}`, { method: 'POST' });
}

// selectAudioOutput conmuta la salida activa (Jack 3.5mm, USB DAC, I2S HAT, Stream).
export function selectAudioOutput(outputId) {
  return requestHelper(`/player/output?id=${encodeURIComponent(outputId)}`, { method: 'POST' });
}

// refreshAudioOutputs fuerza a MPD a re-escanear tarjetas ALSA / DAC USB conectados tras el arranque.
export function refreshAudioOutputs() {
  return requestHelper('/player/outputs/refresh', { method: 'POST' });
}

// setOutputDSPPreset asigna un perfil DSP/ecualizador SoX por salida de audio y recarga MPD si está activa.
export function setOutputDSPPreset(outputName, preset) {
  return requestHelper('/player/dsp', {
    method: 'POST',
    body: JSON.stringify({
      output: outputName || '',
      preset: preset || 'flat'
    })
  });
}

// getAudioDiagnostics consulta las salidas actuales en MPD y la lista ALSA (aplay -l) del contenedor.
export function getAudioDiagnostics() {
  return requestHelper('/player/outputs/diagnostics');
}

// setAudioConfig ajusta parámetros audiófilos de ReplayGain, Crossfade, Fade en pausa y Autoplay de música similar.
export function setAudioConfig(replayGain, crossfade, softFade = undefined, softFadeMs = undefined, autoplaySimilar = undefined) {
  let qs = `replay_gain=${encodeURIComponent(replayGain)}&crossfade=${encodeURIComponent(crossfade)}`;
  if (typeof softFade === 'boolean') {
    qs += `&soft_fade=${softFade ? 'true' : 'false'}`;
  }
  if (typeof softFadeMs === 'number' && Number.isFinite(softFadeMs) && softFadeMs >= 300) {
    qs += `&soft_fade_ms=${encodeURIComponent(Math.round(softFadeMs))}`;
  }
  if (typeof autoplaySimilar === 'boolean') {
    qs += `&autoplay_similar=${autoplaySimilar ? 'true' : 'false'}`;
  }
  return requestHelper(`/player/config?${qs}`, { method: 'POST' });
}

// setAutoplay activa o desactiva la adición automática de música similar al terminar la cola (Radio Infinita).
export function setAutoplay(enabled) {
  return requestHelper('/player/autoplay', {
    method: 'POST',
    body: JSON.stringify({ enabled: Boolean(enabled) })
  });
}

// setSleepTimer programa el apagado automático de la música en N minutos.
export function setSleepTimer(minutes) {
  return requestHelper(`/player/sleeptimer?minutes=${encodeURIComponent(minutes)}`, { method: 'POST' });
}

// setSleepAfterTrack programa la pausa automática justo al finalizar la pista actual.
export function setSleepAfterTrack() {
  return requestHelper('/player/sleeptimer?mode=track_end', { method: 'POST' });
}

// getQueue obtiene la cola de reproducción actual.
export function getQueue() {
  return requestHelper('/queue');
}

// addToQueue añade canciones a la cola (play_now, play_next, append, replace).
export function addToQueue(payload) {
  return requestHelper('/queue/add', {
    method: 'POST',
    body: JSON.stringify(payload)
  });
}

// playQueueIndex salta directamente a reproducir la pista en el índice indicado de la cola.
export function playQueueIndex(index) {
  return requestHelper(`/queue/play?index=${encodeURIComponent(index)}`, { method: 'POST' });
}

// moveInQueue reordena una pista dentro de la lista (Drag & Drop táctil).
export function moveInQueue(from, to) {
  return requestHelper(`/queue/move?from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`, { method: 'POST' });
}

// removeFromQueue elimina una canción de la cola (Swipe-to-delete).
export function removeFromQueue(index) {
  return requestHelper(`/queue/remove?index=${encodeURIComponent(index)}`, { method: 'POST' });
}

// clearQueue vacía completamente la cola de reproducción.
export function clearQueue() {
  return requestHelper('/queue/clear', { method: 'POST' });
}

// shuffleQueue baraja la cola con algoritmo anti-repetición de artista.
export function shuffleQueue() {
  return requestHelper('/queue/shuffle', { method: 'POST' });
}

// getLibraryTracks consulta el listado de todas las canciones indexadas.
export function getLibraryTracks() {
  return requestHelper('/library/tracks');
}

// getLibraryRecent consulta las canciones recientes, escuchadas o más reproducidas según el modo indicado.
export function getLibraryRecent(limit = 30, mode = 'added') {
  return requestHelper(`/library/recent?limit=${encodeURIComponent(limit)}&mode=${encodeURIComponent(mode)}`);
}

// getLibraryAlbums obtiene el catálogo de álbumes discográficos (por defecto LPs > 5 temas).
export function getLibraryAlbums(includeAll = false) {
  const query = includeAll ? '?include_all=true' : '';
  return requestHelper(`/library/albums${query}`);
}

// getLibraryAlbumDetail obtiene pistas y datos detallados de un álbum por su ID.
export function getLibraryAlbumDetail(id) {
  return requestHelper(`/library/album?id=${encodeURIComponent(id)}`);
}

// fetchAlbumCoverOnline busca y descarga la portada de un álbum desde Cover Art Archive sin alterar el NAS.
export function fetchAlbumCoverOnline(albumId) {
  return requestHelper(`/library/album/cover/fetch?album_id=${encodeURIComponent(albumId)}`, {
    method: 'POST'
  });
}

// getLibraryArtists obtiene los artistas de la colección con conteo de temas.
export function getLibraryArtists() {
  return requestHelper('/library/artists');
}

// getLibraryArtistDetail obtiene discografía y pistas completas de un artista por nombre.
export function getLibraryArtistDetail(artistName) {
  return requestHelper(`/library/artist?name=${encodeURIComponent(artistName)}`);
}

// getLibraryArtistTracks obtiene todas las pistas de un artista por nombre.
export function getLibraryArtistTracks(artistName) {
  return requestHelper(`/library/artist/tracks?name=${encodeURIComponent(artistName)}`);
}

// getLibraryGenres obtiene el resumen navegable de géneros y décadas disponibles.
export function getLibraryGenres() {
  return requestHelper('/library/genres');
}

// getLibraryGenreAlbums devuelve los álbumes filtrados por un género musical o década.
export function getLibraryGenreAlbums(type, value) {
  return requestHelper(`/library/genres/albums?type=${encodeURIComponent(type)}&value=${encodeURIComponent(value)}`);
}

// getLibraryFolders explora el árbol de carpetas de almacenamiento (Local, NAS, USB).
export function getLibraryFolders(path = '') {
  return requestHelper(`/library/folders?path=${encodeURIComponent(path)}`);
}

// playFolder reproduce inmediatamente todo el contenido de una carpeta (reemplaza o reproduce ya).
export function playFolder(folderPath, shuffle = false) {
  return addToQueue({
    folder: folderPath,
    mode: 'replace',
    clear_first: true,
    shuffle: shuffle
  });
}

// enqueueFolder añade todas las canciones de una carpeta al final de la cola activa.
export function enqueueFolder(folderPath, shuffle = false) {
  return addToQueue({
    folder: folderPath,
    mode: 'append',
    shuffle: shuffle
  });
}

// playFile reproduce de inmediato un archivo de audio específico en disco.
export function playFile(filePath) {
  return addToQueue({
    path: filePath,
    mode: 'play_now'
  });
}

// enqueueFile añade un archivo de audio específico al final de la cola activa.
export function enqueueFile(filePath) {
  return addToQueue({
    path: filePath,
    mode: 'append'
  });
}

// triggerLibraryScan solicita un re-escaneo reactivo (incremental o forzado) de las carpetas de música.
export function triggerLibraryScan(force = false) {
  const query = force ? '?force=true' : '';
  return requestHelper(`/library/scan${query}`, { method: 'POST' });
}

// toggleFavorite alterna el marcado de favorito (corazón) de una pista.
export function toggleFavorite(trackId) {
  return requestHelper(`/library/favorite?id=${encodeURIComponent(trackId)}`, { method: 'POST' });
}

// getFavorites obtiene todas las pistas marcadas como favoritas en la biblioteca.
export function getFavorites() {
  return requestHelper('/library/favorites');
}

// playFavorites encola o reproduce la colección completa de favoritas con o sin barajado.
export function playFavorites(shuffle = false, mode = 'play_now') {
  return requestHelper('/library/favorites/play', {
    method: 'POST',
    body: JSON.stringify({ mode, shuffle })
  });
}

// search ejecuta búsquedas instantáneas en pistas, álbumes y artistas.
export function search(query) {
  return requestHelper(`/search?q=${encodeURIComponent(query)}`);
}

// generateSmartMix solicita un mix balanceado de un artista semilla (40/60).
export function generateSmartMix(artist, count = 20, playNow = true) {
  return requestHelper('/smartmix', {
    method: 'POST',
    body: JSON.stringify({ artist, count, play_now: playNow })
  });
}

// getSmartMixThemes obtiene los géneros y décadas locales para mixes temáticos 100% offline.
export function getSmartMixThemes() {
  return requestHelper('/smartmix/themes');
}

// generateThemeMix genera una sesión Smart Mix offline por género o década.
export function generateThemeMix(themeType, themeValue, count = 30, playNow = true) {
  return requestHelper('/smartmix', {
    method: 'POST',
    body: JSON.stringify({
      theme_type: themeType,
      theme_value: themeValue,
      count,
      play_now: playNow
    })
  });
}

// getLyrics consulta letras sincronizadas en la API abierta LRCLIB.
export function getLyrics(title, artist, album = '', duration = 0, path = '') {
  const params = { title, artist, album, duration: Math.round(duration) };
  if (path) params.path = path;
  const q = new URLSearchParams(params);
  return requestHelper(`/lyrics?${q.toString()}`);
}

// getRadios obtiene las emisoras de radio por internet configuradas.
export function getRadios() {
  return requestHelper('/radios');
}

// addRadio guarda una nueva emisora personalizada (.mp3, .aac, .m3u, .pls, .m3u8) en el catálogo.
export function addRadio(radio) {
  return requestHelper('/radios', {
    method: 'POST',
    body: JSON.stringify(radio)
  });
}

// deleteRadio elimina una emisora personalizada añadida por el usuario según su ID.
export function deleteRadio(id) {
  return requestHelper(`/radios?id=${encodeURIComponent(id)}`, { method: 'DELETE' });
}

// toggleRadioFavorite conmuta el estado de favorita de una emisora en el servidor.
export function toggleRadioFavorite(id) {
  return requestHelper('/radios/favorite', {
    method: 'POST',
    body: JSON.stringify({ id })
  });
}

// playRadio arranca la reproducción de una emisora web.
export function playRadio(radio) {
  return requestHelper('/radios/play', {
    method: 'POST',
    body: JSON.stringify(radio)
  });
}

// getSettings lee las configuraciones persistentes del reproductor.
export function getSettings() {
  return requestHelper('/settings');
}

// saveSettings guarda parámetros de configuración en el servidor.
export function saveSettings(settingsMap) {
  return requestHelper('/settings', {
    method: 'POST',
    body: JSON.stringify(settingsMap)
  });
}

// getNASConfig consulta el estado y credenciales actuales del recurso de red NAS.
export function getNASConfig() {
  return requestHelper('/settings/nas');
}

// saveNASConfig guarda credenciales del NAS e inicia re-escaneo de música en red.
export function saveNASConfig(nasPayload) {
  return requestHelper('/settings/nas', {
    method: 'POST',
    body: JSON.stringify(nasPayload)
  });
}

// getSecurityStatus consulta el estado TLS/HTTPS, la URL segura disponible y la CA descargable.
export function getSecurityStatus() {
  return requestHelper('/security/status');
}

// getAlexaStatus consulta si la pasarela Alexa Skill (puerto 4083) está configurada y cuántos Echo han conectado.
export function getAlexaStatus() {
  return requestHelper('/alexa/status');
}

// autoFetchCurrentCover solicita al servidor buscar y descargar automáticamente la portada para la pista actual o por trackId.
export function autoFetchCurrentCover(trackId = 0) {
  const url = trackId > 0 ? `/player/cover/auto-fetch?track_id=${encodeURIComponent(trackId)}` : '/player/cover/auto-fetch';
  return requestHelper(url, { method: 'POST' });
}

// getPodcasts obtiene todos los podcasts suscritos en AuraBox, con opción de filtrar solo favoritos.
export function getPodcasts(favoritesOnly = false) {
  const query = favoritesOnly ? '?favorites=true' : '';
  return requestHelper(`/podcasts${query}`);
}

// getPodcastDetail obtiene los detalles de un podcast y todos sus episodios indexados.
export function getPodcastDetail(id) {
  return requestHelper(`/podcasts/episodes?podcast_id=${encodeURIComponent(id)}`);
}

// subscribePodcast suscribe un nuevo feed RSS de podcast y descarga sus capítulos iniciales.
export function subscribePodcast(feedUrl) {
  return requestHelper('/podcasts/subscribe', {
    method: 'POST',
    body: JSON.stringify({ feed_url: feedUrl })
  });
}

// unsubscribePodcast cancela la suscripción y elimina un podcast y sus episodios.
export function unsubscribePodcast(id) {
  return requestHelper(`/podcasts/unsubscribe?id=${encodeURIComponent(id)}`, { method: 'DELETE' });
}

// togglePodcastFavorite conmuta el estado de favorito de un canal de podcast.
export function togglePodcastFavorite(id) {
  return requestHelper('/podcasts/favorite', {
    method: 'POST',
    body: JSON.stringify({ id: Number(id) })
  });
}

// toggleEpisodeFavorite conmuta el estado de favorito de un episodio específico.
export function toggleEpisodeFavorite(episodeId) {
  return requestHelper('/podcasts/episodes/favorite', {
    method: 'POST',
    body: JSON.stringify({ episode_id: Number(episodeId) })
  });
}

// toggleEpisodePlayed conmuta o actualiza el estado de reproducción de un episodio.
export function toggleEpisodePlayed(episodeId, played = null) {
  const payload = { episode_id: Number(episodeId) };
  if (played !== null && played !== undefined) {
    payload.played = Boolean(played);
  }
  return requestHelper('/podcasts/episodes/played', {
    method: 'POST',
    body: JSON.stringify(payload)
  });
}

// playPodcastEpisode reproduce o encola un episodio en el motor MPD con soporte para reanudación de posición.
export function playPodcastEpisode(episodeId, mode = 'replace', fromStart = false, position = 0) {
  const payload = {
    episode_id: Number(episodeId),
    mode,
    from_start: Boolean(fromStart)
  };
  if (position > 0) {
    payload.position = Number(position);
  }
  return requestHelper('/podcasts/play', {
    method: 'POST',
    body: JSON.stringify(payload)
  });
}

// searchPodcastsOnline busca programas de podcast en el directorio abierto de Apple Podcasts.
export function searchPodcastsOnline(query) {
  return requestHelper(`/podcasts/search?q=${encodeURIComponent(query)}`);
}

// importOPML envía un archivo o contenido XML OPML para importar feeds en segundo plano.
export function importOPML(fileOrXML) {
  if (fileOrXML instanceof File || fileOrXML instanceof Blob) {
    const formData = new FormData();
    formData.append('file', fileOrXML);
    return fetch('/api/podcasts/opml/import', {
      method: 'POST',
      body: formData
    }).then(async (res) => {
      if (!res.ok) {
        const text = await res.text();
        throw new Error(text || `Error ${res.status}`);
      }
      return res.json();
    });
  }
  return requestHelper('/podcasts/opml/import', {
    method: 'POST',
    body: JSON.stringify({ opml: fileOrXML })
  });
}

// exportOPMLURL devuelve la URL directa para descargar el archivo OPML con las suscripciones actuales.
export function exportOPMLURL() {
  return '/api/podcasts/opml/export';
}

// refreshPodcasts solicita al servidor actualizar los episodios de todos los podcasts o de uno específico.
export function refreshPodcasts(id = null) {
  if (id) {
    return requestHelper(`/podcasts/refresh?id=${encodeURIComponent(id)}`, { method: 'POST' });
  }
  return requestHelper('/podcasts/refresh', { method: 'POST' });
}

// updatePodcastProgress actualiza el avance y estado de escuchado de un capítulo.
export function updatePodcastProgress(episodeId, progress, played = null) {
  const payload = { episode_id: episodeId, progress };
  if (played !== null) payload.played = played;
  return requestHelper('/podcasts/progress', {
    method: 'POST',
    body: JSON.stringify(payload)
  });
}

// ---------------------------------------------------------------------------
// GESTIÓN DE PLAYLISTS DE USUARIO (M3U)
// ---------------------------------------------------------------------------

// getPlaylists obtiene la lista completa de listas de reproducción del usuario.
export function getPlaylists() {
  return requestHelper('/playlists');
}

// createPlaylist registra una nueva lista de reproducción en el sistema.
export function createPlaylist(name, description = '') {
  return requestHelper('/playlists', {
    method: 'POST',
    body: JSON.stringify({ name, description })
  });
}

// getPlaylistDetail consulta la cabecera y el listado de pistas ordenadas de una playlist.
export function getPlaylistDetail(id) {
  return requestHelper(`/playlists/detail?id=${encodeURIComponent(id)}`);
}

// updatePlaylist actualiza el título y la descripción de una playlist.
export function updatePlaylist(id, name, description = '') {
  return requestHelper('/playlists/update', {
    method: 'POST',
    body: JSON.stringify({ id: Number(id), name, description })
  });
}

// deletePlaylist elimina permanentemente una lista de reproducción.
export function deletePlaylist(id) {
  return requestHelper(`/playlists/delete?id=${encodeURIComponent(id)}`, {
    method: 'POST'
  });
}

// addTracksToPlaylist vincula una o más canciones al final de una playlist.
export function addTracksToPlaylist(playlistId, trackIds) {
  const ids = Array.isArray(trackIds) ? trackIds.map(Number) : [Number(trackIds)];
  return requestHelper('/playlists/tracks/add', {
    method: 'POST',
    body: JSON.stringify({ playlist_id: Number(playlistId), track_ids: ids })
  });
}

// removeTrackFromPlaylist retira una canción de la playlist por su índice de posición.
export function removeTrackFromPlaylist(playlistId, position) {
  return requestHelper('/playlists/tracks/remove', {
    method: 'POST',
    body: JSON.stringify({ playlist_id: Number(playlistId), position: Number(position) })
  });
}

// reorderPlaylistTrack mueve una pista de una posición de origen a una de destino.
export function reorderPlaylistTrack(playlistId, from, to) {
  return requestHelper('/playlists/tracks/reorder', {
    method: 'POST',
    body: JSON.stringify({ playlist_id: Number(playlistId), from: Number(from), to: Number(to) })
  });
}

// playPlaylist inicia la reproducción de una lista completa en modo directo o encolado.
export function playPlaylist(id, mode = 'play_now', shuffle = false) {
  return requestHelper('/playlists/play', {
    method: 'POST',
    body: JSON.stringify({ id: Number(id), mode, shuffle: Boolean(shuffle) })
  });
}

// exportPlaylistURL genera la URL para descargar directamente el archivo .m3u8 de la playlist.
export function exportPlaylistURL(id) {
  return `/api/playlists/export?id=${encodeURIComponent(id)}`;
}

// importPlaylistM3U sube un archivo .m3u o envía su texto para importar una lista de reproducción.
export function importPlaylistM3U(name, fileOrContent) {
  if (fileOrContent instanceof File || fileOrContent instanceof Blob) {
    const formData = new FormData();
    formData.append('file', fileOrContent);
    if (name) {
      formData.append('name', name);
    }
    return fetch('/api/playlists/import', {
      method: 'POST',
      body: formData
    }).then(async (res) => {
      if (!res.ok) {
        const text = await res.text();
        throw new Error(text || `Error ${res.status}`);
      }
      return res.json();
    });
  }
  return requestHelper('/playlists/import', {
    method: 'POST',
    body: JSON.stringify({ name, content: fileOrContent })
  });
}

// getStats consulta las estadísticas personales de escucha («Tu Resumen Musical») filtradas por días (0 = todo el historial).
export function getStats(days = 0) {
  const qs = days > 0 ? `?days=${encodeURIComponent(days)}` : '';
  return requestHelper(`/stats${qs}`);
}

// updateAlbumMetadata actualiza título, artista, género y año de un álbum en SQLite sin tocar ficheros de solo lectura.
export function updateAlbumMetadata(payload) {
  return requestHelper('/library/album/metadata', {
    method: 'POST',
    body: JSON.stringify(payload)
  });
}

// uploadAlbumCover sube una carátula personalizada (JPEG/PNG hasta 5 MB) para un álbum en el servidor.
export async function uploadAlbumCover(albumId, file) {
  const formData = new FormData();
  formData.append('album_id', albumId);
  formData.append('cover', file);
  const res = await fetch(`${API_BASE}/library/album/cover`, {
    method: 'POST',
    body: formData
  });
  if (!res.ok) {
    const text = await res.text();
    throw new Error(text || `Error ${res.status}`);
  }
  return res.json();
}

// getAuthStatus consulta si el PIN de administrador está activo y si la sesión actual está desbloqueada.
export function getAuthStatus() {
  return requestHelper('/auth/status');
}

// loginAdmin valida el PIN de administrador y establece la cookie de sesión HttpOnly.
export function loginAdmin(pin) {
  return requestHelper('/auth/login', {
    method: 'POST',
    body: JSON.stringify({ pin })
  });
}

// logoutAdmin cierra la sesión de administrador actual.
export function logoutAdmin() {
  return requestHelper('/auth/logout', { method: 'POST' });
}

// setAdminPIN activa, cambia o desactiva el PIN de administrador.
export function setAdminPIN(currentPin, newPin) {
  return requestHelper('/auth/pin', {
    method: 'POST',
    body: JSON.stringify({ current_pin: currentPin || '', new_pin: newPin || '' })
  });
}

// getPartyStatus consulta si el Modo Fiesta está activo y la cuota restante del invitado.
export function getPartyStatus() {
  return requestHelper('/party/status');
}

// setPartyConfig activa o ajusta las reglas anti-caos del Modo Fiesta (requiere sesión admin si hay PIN).
export function setPartyConfig(enabled, maxTracks = 3, windowMinutes = 15) {
  return requestHelper('/party/config', {
    method: 'POST',
    body: JSON.stringify({ enabled, max_tracks: maxTracks, window_minutes: windowMinutes })
  });
}

// partyAddTrack permite a un invitado añadir una canción al final de la cola respetando su cuota.
export function partyAddTrack(trackId) {
  return requestHelper('/party/add', {
    method: 'POST',
    body: JSON.stringify({ track_id: trackId })
  });
}

// getSubsonicStatus consulta la URL y estado de compatibilidad Android Auto / OpenSubsonic.
export function getSubsonicStatus() {
  return requestHelper('/subsonic/status');
}

// setSubsonicConfig guarda las credenciales de acceso remoto para Android Auto / OpenSubsonic.
export function setSubsonicConfig(username, password, enabled) {
  return requestHelper('/subsonic/config', {
    method: 'POST',
    body: JSON.stringify({ username, password, enabled })
  });
}






// exportBackupURL devuelve la ruta de descarga en 1 clic de la copia de seguridad JSON.
export function exportBackupURL() {
  return `${API_BASE}/backup/export`;
}

// importBackupFile sube un archivo JSON de copia de seguridad para restaurar favoritos, playlists, radios y ajustes.
export async function importBackupFile(file) {
  const formData = new FormData();
  formData.append('file', file);
  const res = await fetch(`${API_BASE}/backup/import`, {
    method: 'POST',
    body: formData
  });
  if (!res.ok) {
    if (res.status === 401 && typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('aurabox:pin-required', { detail: { endpoint: '/backup/import' } }));
    }
    const text = await res.text();
    throw new Error(text || `Error ${res.status}`);
  }
  return res.json();
}
