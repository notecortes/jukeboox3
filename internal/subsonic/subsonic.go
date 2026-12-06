package subsonic

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"aurabox/internal/db"
)

const (
	apiVersion           = "1.16.1"
	settingSubEnabled    = "subsonic_enabled"
	settingSubUser       = "subsonic_username"
	settingSubPassword   = "subsonic_password"
	defaultSubsonicUser  = "aurabox"
)

// Service expone la API OpenSubsonic / Subsonic (/rest/*.view) para clientes Android Auto y CarPlay (Symfonium, Ultrasonic, Amperfy).
type Service struct {
	database   *db.DB
	coversDir  string
	isSafePath func(string) bool
	mu         sync.RWMutex
	enabled    bool
	username   string
	password   string
}

// NewService inicializa el servidor OpenSubsonic leyendo las credenciales desde entorno o SQLite.
func NewService(database *db.DB, coversDir string, isSafePath func(string) bool) *Service {
	enabled := database.GetSetting(settingSubEnabled, "true") != "false"
	user := strings.TrimSpace(database.GetSetting(settingSubUser, ""))
	if user == "" {
		user = strings.TrimSpace(os.Getenv("SUBSONIC_USER"))
	}
	if user == "" {
		user = defaultSubsonicUser
	}
	pass := database.GetSetting(settingSubPassword, "")
	if pass == "" {
		pass = os.Getenv("SUBSONIC_PASSWORD")
	}

	return &Service{
		database:   database,
		coversDir:  coversDir,
		isSafePath: isSafePath,
		enabled:    enabled,
		username:   user,
		password:   pass,
	}
}

// StatusSnapshot devuelve el estado público de configuración sin exponer la contraseña.
func (s *Service) StatusSnapshot() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return map[string]interface{}{
		"enabled":      s.enabled,
		"username":     s.username,
		"has_password": s.password != "",
		"api_version":  apiVersion,
	}
}

// UpdateConfig actualiza usuario, contraseña y activación de la pasarela OpenSubsonic.
func (s *Service) UpdateConfig(username, password string, enabled bool) error {
	cleanUser := strings.TrimSpace(username)
	if cleanUser == "" {
		cleanUser = defaultSubsonicUser
	}

	s.mu.Lock()
	s.enabled = enabled
	s.username = cleanUser
	if strings.TrimSpace(password) != "" {
		s.password = password
		_ = s.database.SetSetting(settingSubPassword, password)
	}
	s.mu.Unlock()

	_ = s.database.SetSetting(settingSubEnabled, strconv.FormatBool(enabled))
	return s.database.SetSetting(settingSubUser, cleanUser)
}

// RegisterRoutes registra todos los endpoints estándar /rest/*.view y /rest/* en el multiplexor HTTP principal.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/rest/", s.handleRest)
}

// handleRest despacha las llamadas Subsonic validando autenticación estándar (p o token t+s).
func (s *Service) handleRest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodHead {
		http.Error(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
	}

	q := r.Form
	if len(q) == 0 {
		q = r.URL.Query()
	}
	format := strings.ToLower(strings.TrimSpace(q.Get("f")))
	callback := strings.TrimSpace(q.Get("callback"))

	s.mu.RLock()
	enabled := s.enabled
	expectedUser := s.username
	expectedPass := s.password
	s.mu.RUnlock()

	if !enabled {
		s.writeError(w, format, callback, 50, "OpenSubsonic API desactivada en ajustes de AuraBox")
		return
	}

	if !s.authenticate(q.Get("u"), q.Get("p"), q.Get("t"), q.Get("s"), expectedUser, expectedPass) {
		s.writeError(w, format, callback, 40, "Usuario o contraseña incorrectos (configura tu acceso en Ajustes > Android Auto)")
		return
	}

	ep := strings.TrimPrefix(r.URL.Path, "/rest/")
	ep = strings.TrimSuffix(ep, ".view")
	ep = strings.Trim(ep, "/")

	switch ep {
	case "ping":
		s.writeOK(w, format, callback, nil)
	case "getLicense":
		s.writeOK(w, format, callback, map[string]interface{}{
			"license": map[string]interface{}{
				"valid": true,
				"email": "aurabox@local",
			},
		})
	case "getOpenSubsonicExtensions":
		s.writeOK(w, format, callback, map[string]interface{}{
			"openSubsonicExtensions": []map[string]interface{}{
				{"name": "transcodeOffset", "versions": []int{1}},
			},
		})
	case "getMusicFolders":
		s.writeOK(w, format, callback, map[string]interface{}{
			"musicFolders": map[string]interface{}{
				"musicFolder": []map[string]interface{}{
					{"id": 1, "name": "AuraBox Biblioteca"},
				},
			},
		})
	case "getArtists", "getIndexes":
		s.handleArtists(w, format, callback, ep == "getIndexes")
	case "getArtist":
		s.handleArtist(w, q.Get("id"), format, callback)
	case "getMusicDirectory":
		s.handleMusicDirectory(w, q.Get("id"), format, callback)
	case "getUser":
		s.writeOK(w, format, callback, map[string]interface{}{
			"user": map[string]interface{}{
				"username":            expectedUser,
				"scrobblingEnabled":   true,
				"adminRole":           false,
				"settingsRole":        false,
				"downloadRole":        true,
				"uploadRole":          false,
				"playlistRole":        true,
				"coverArtRole":        true,
				"commentRole":         false,
				"podcastRole":         false,
				"streamRole":          true,
				"jukeboxRole":         false,
				"shareRole":           false,
				"videoConversionRole": false,
				"folder":              []int{1},
			},
		})
	case "getScanStatus":
		s.writeOK(w, format, callback, map[string]interface{}{
			"scanStatus": map[string]interface{}{
				"scanning": false,
				"count":    0,
			},
		})
	case "getAlbum":
		s.handleAlbum(w, q.Get("id"), format, callback)
	case "getAlbumList", "getAlbumList2":
		s.handleAlbumList(w, q, format, callback, ep == "getAlbumList2")
	case "getGenres":
		s.handleGenres(w, format, callback)
	case "getSongsByGenre":
		s.handleSongsByGenre(w, q, format, callback)
	case "getRandomSongs":
		s.handleRandomSongs(w, q, format, callback)
	case "getSong":
		s.handleSong(w, q.Get("id"), format, callback)
	case "search2", "search3":
		s.handleSearch(w, q, format, callback, ep == "search3")
	case "getPlaylists":
		s.handlePlaylists(w, format, callback)
	case "getPlaylist":
		s.handlePlaylist(w, q.Get("id"), format, callback)
	case "getStarred", "getStarred2":
		s.handleStarred(w, format, callback, ep == "getStarred2")
	case "star", "unstar":
		s.handleStar(w, q, ep == "star", format, callback)
	case "scrobble":
		s.handleScrobble(w, q, format, callback)
	case "getCoverArt":
		s.handleCoverArt(w, r, q.Get("id"))
	case "stream", "download":
		s.handleStream(w, r, q.Get("id"))
	default:
		s.writeError(w, format, callback, 70, "Endpoint OpenSubsonic no soportado: "+ep)
	}
}

// authenticate verifica usuario y contraseña (en claro, hex enc:... o token MD5(pass+salt)) en tiempo constante.
func (s *Service) authenticate(u, p, t, salt, expUser, expPass string) bool {
	if expPass == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(u)), []byte(expUser)) != 1 {
		return false
	}
	if t != "" && salt != "" {
		sum := md5.Sum([]byte(expPass + salt))
		expectedToken := hex.EncodeToString(sum[:])
		return subtle.ConstantTimeCompare([]byte(strings.ToLower(t)), []byte(expectedToken)) == 1
	}
	if p != "" {
		rawPass := p
		if strings.HasPrefix(p, "enc:") {
			if decoded, err := hex.DecodeString(strings.TrimPrefix(p, "enc:")); err == nil {
				rawPass = string(decoded)
			}
		}
		return subtle.ConstantTimeCompare([]byte(rawPass), []byte(expPass)) == 1
	}
	return false
}

// trackToSubsonic convierte una pista de AuraBox al objeto Child estándar de Subsonic.
func trackToSubsonic(t db.Track) map[string]interface{} {
	mime := mimeFromFormat(t.Format, t.Path)
	suffix := strings.ToLower(strings.TrimPrefix(filepath.Ext(t.Path), "."))
	if suffix == "" {
		suffix = strings.ToLower(t.Format)
	}
	coverID := ""
	if t.CoverURL != "" && !strings.Contains(t.CoverURL, "default-cover") {
		coverID = "tr-" + strconv.FormatInt(t.ID, 10)
	}
	item := map[string]interface{}{
		"id":          "tr-" + strconv.FormatInt(t.ID, 10),
		"parent":      "al-" + strconv.FormatInt(t.ID, 10),
		"isDir":       false,
		"title":       t.Title,
		"album":       t.Album,
		"artist":      t.Artist,
		"track":       t.TrackNumber,
		"year":        t.Year,
		"genre":       t.Genre,
		"coverArt":    coverID,
		"duration":    int(t.Duration),
		"bitRate":     t.Bitrate,
		"suffix":      suffix,
		"contentType": mime,
		"isVideo":     false,
		"type":        "music",
		"albumId":     "al-" + strconv.FormatInt(t.ID, 10),
		"artistId":    "ar-" + encodeArtistID(t.Artist),
	}
	if t.Favorite {
		item["starred"] = time.Now().UTC().Format(time.RFC3339)
	}
	return item
}

// albumToSubsonic convierte un álbum de AuraBox al formato AlbumID3 / Child de Subsonic.
func albumToSubsonic(a db.Album) map[string]interface{} {
	idStr := strconv.FormatInt(a.ID, 10)
	coverID := ""
	if a.CoverURL != "" && !strings.Contains(a.CoverURL, "default-cover") {
		coverID = "al-" + idStr
	}
	return map[string]interface{}{
		"id":        "al-" + idStr,
		"name":      a.Title,
		"title":     a.Title,
		"artist":    a.Artist,
		"artistId":  "ar-" + encodeArtistID(a.Artist),
		"coverArt":  coverID,
		"songCount": a.TrackCount,
		"duration":  0,
		"year":      a.Year,
		"genre":     a.Genre,
	}
}

// encodeArtistID codifica el nombre del artista en hexadecimal reversible para IDs seguros en URL.
func encodeArtistID(name string) string {
	return hex.EncodeToString([]byte(name))
}

// decodeArtistID recupera el nombre del artista a partir de un ID "ar-<hex>".
func decodeArtistID(id string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(id), "ar-")
	b, err := hex.DecodeString(clean)
	if err != nil {
		return clean
	}
	return string(b)
}

// parseNumericID extrae el ID entero desde prefijos "tr-123", "al-123" o "123".
func parseNumericID(raw string) int64 {
	clean := strings.TrimSpace(raw)
	for _, p := range []string{"tr-", "al-", "pl-"} {
		clean = strings.TrimPrefix(clean, p)
	}
	id, _ := strconv.ParseInt(clean, 10, 64)
	return id
}

// mimeFromFormat devuelve el Content-Type correcto para cada formato soportado.
func mimeFromFormat(format, path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".flac":
		return "audio/flac"
	case ".m4a", ".alac", ".mp4":
		return "audio/mp4"
	case ".ogg":
		return "audio/ogg"
	case ".opus":
		return "audio/opus"
	case ".wav":
		return "audio/wav"
	default:
		if strings.EqualFold(format, "FLAC") {
			return "audio/flac"
		}
		return "audio/mpeg"
	}
}

func (s *Service) handleArtists(w http.ResponseWriter, format, callback string, asIndexes bool) {
	artists, err := s.database.GetArtists()
	if err != nil {
		s.writeError(w, format, callback, 0, "error consultando artistas")
		return
	}

	buckets := make(map[string][]map[string]interface{})
	for _, ar := range artists {
		if strings.TrimSpace(ar.Name) == "" {
			continue
		}
		first := strings.ToUpper(string([]rune(ar.Name)[0]))
		if first < "A" || first > "Z" {
			first = "#"
		}
		entry := map[string]interface{}{
			"id":         "ar-" + encodeArtistID(ar.Name),
			"name":       ar.Name,
			"albumCount": ar.AlbumCount,
		}
		buckets[first] = append(buckets[first], entry)
	}

	letters := make([]string, 0, len(buckets))
	for k := range buckets {
		letters = append(letters, k)
	}
	sort.Strings(letters)

	indexes := make([]map[string]interface{}, 0, len(letters))
	for _, l := range letters {
		indexes = append(indexes, map[string]interface{}{
			"name":   l,
			"artist": buckets[l],
		})
	}

	if asIndexes {
		s.writeOK(w, format, callback, map[string]interface{}{
			"indexes": map[string]interface{}{
				"lastModified": time.Now().UnixMilli(),
				"index":        indexes,
			},
		})
		return
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"artists": map[string]interface{}{
			"index": indexes,
		},
	})
}

func (s *Service) handleArtist(w http.ResponseWriter, rawID, format, callback string) {
	name := decodeArtistID(rawID)
	albums, err := s.database.GetAlbumsByArtist(name)
	if err != nil {
		s.writeError(w, format, callback, 70, "artista no encontrado")
		return
	}
	subAlbums := make([]map[string]interface{}, 0, len(albums))
	for _, a := range albums {
		subAlbums = append(subAlbums, albumToSubsonic(a))
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"artist": map[string]interface{}{
			"id":         "ar-" + encodeArtistID(name),
			"name":       name,
			"albumCount": len(subAlbums),
			"album":      subAlbums,
		},
	})
}

// handleMusicDirectory soporta navegación por carpetas de artista o álbum para clientes Android Auto clásicos (Ultrasonic / DSub).
func (s *Service) handleMusicDirectory(w http.ResponseWriter, rawID, format, callback string) {
	clean := strings.TrimSpace(rawID)
	if strings.HasPrefix(clean, "ar-") {
		name := decodeArtistID(clean)
		albums, err := s.database.GetAlbumsByArtist(name)
		if err != nil {
			s.writeError(w, format, callback, 70, "directorio de artista no encontrado")
			return
		}
		children := make([]map[string]interface{}, 0, len(albums))
		for _, a := range albums {
			ch := albumToSubsonic(a)
			ch["isDir"] = true
			ch["parent"] = "ar-" + encodeArtistID(name)
			children = append(children, ch)
		}
		s.writeOK(w, format, callback, map[string]interface{}{
			"directory": map[string]interface{}{
				"id":    "ar-" + encodeArtistID(name),
				"name":  name,
				"child": children,
			},
		})
		return
	}

	id := parseNumericID(clean)
	album, tracks, err := s.database.GetAlbumByID(id)
	if err != nil || album == nil {
		s.writeError(w, format, callback, 70, "directorio de álbum no encontrado")
		return
	}
	children := make([]map[string]interface{}, 0, len(tracks))
	for _, tr := range tracks {
		children = append(children, trackToSubsonic(tr))
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"directory": map[string]interface{}{
			"id":     "al-" + strconv.FormatInt(album.ID, 10),
			"parent": "ar-" + encodeArtistID(album.Artist),
			"name":   album.Title,
			"artist": album.Artist,
			"child":  children,
		},
	})
}

func (s *Service) handleAlbum(w http.ResponseWriter, rawID, format, callback string) {
	id := parseNumericID(rawID)
	album, tracks, err := s.database.GetAlbumByID(id)
	if err != nil || album == nil {
		s.writeError(w, format, callback, 70, "álbum no encontrado")
		return
	}
	songs := make([]map[string]interface{}, 0, len(tracks))
	totalDur := 0
	for _, tr := range tracks {
		songs = append(songs, trackToSubsonic(tr))
		totalDur += int(tr.Duration)
	}
	obj := albumToSubsonic(*album)
	obj["duration"] = totalDur
	obj["song"] = songs
	s.writeOK(w, format, callback, map[string]interface{}{"album": obj})
}

func (s *Service) handleAlbumList(w http.ResponseWriter, q map[string][]string, format, callback string, v2 bool) {
	listType := strings.ToLower(strings.TrimSpace(firstQ(q, "type")))
	size, _ := strconv.Atoi(firstQ(q, "size"))
	if size <= 0 || size > 200 {
		size = 40
	}
	offset, _ := strconv.Atoi(firstQ(q, "offset"))
	if offset < 0 {
		offset = 0
	}

	albums, err := s.database.GetAlbumsFiltered(0)
	if err != nil {
		s.writeError(w, format, callback, 0, "error listando álbumes")
		return
	}

	switch listType {
	case "alphabeticalbyartist":
		sort.Slice(albums, func(i, j int) bool {
			return strings.ToLower(albums[i].Artist) < strings.ToLower(albums[j].Artist)
		})
	case "newest", "recent":
		sort.Slice(albums, func(i, j int) bool { return albums[i].AddedSeq > albums[j].AddedSeq })
	case "frequent":
		sort.Slice(albums, func(i, j int) bool { return albums[i].PlayCount > albums[j].PlayCount })
	case "byyear":
		fromY, _ := strconv.Atoi(firstQ(q, "fromYear"))
		toY, _ := strconv.Atoi(firstQ(q, "toYear"))
		filtered := albums[:0]
		for _, a := range albums {
			if (fromY == 0 || a.Year >= fromY) && (toY == 0 || a.Year <= toY) {
				filtered = append(filtered, a)
			}
		}
		albums = filtered
	}

	if offset >= len(albums) {
		albums = nil
	} else {
		end := offset + size
		if end > len(albums) {
			end = len(albums)
		}
		albums = albums[offset:end]
	}

	out := make([]map[string]interface{}, 0, len(albums))
	for _, a := range albums {
		out = append(out, albumToSubsonic(a))
	}
	if v2 {
		s.writeOK(w, format, callback, map[string]interface{}{
			"albumList2": map[string]interface{}{"album": out},
		})
		return
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"albumList": map[string]interface{}{"album": out},
	})
}

func (s *Service) handleGenres(w http.ResponseWriter, format, callback string) {
	genres, _, err := s.database.GetCategoriesOverview()
	if err != nil {
		s.writeError(w, format, callback, 0, "error listando géneros")
		return
	}
	out := make([]map[string]interface{}, 0, len(genres))
	for _, g := range genres {
		out = append(out, map[string]interface{}{
			"songCount":  g.TrackCount,
			"albumCount": g.AlbumCount,
			"value":      g.Label,
		})
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"genres": map[string]interface{}{"genre": out},
	})
}

func (s *Service) handleSongsByGenre(w http.ResponseWriter, q map[string][]string, format, callback string) {
	genre := firstQ(q, "genre")
	count, _ := strconv.Atoi(firstQ(q, "count"))
	if count <= 0 || count > 200 {
		count = 50
	}
	tracks, err := s.database.GetTracksByGenre(genre, count)
	if err != nil {
		s.writeError(w, format, callback, 0, "error consultando género")
		return
	}
	songs := make([]map[string]interface{}, 0, len(tracks))
	for _, tr := range tracks {
		songs = append(songs, trackToSubsonic(tr))
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"songsByGenre": map[string]interface{}{"song": songs},
	})
}

func (s *Service) handleRandomSongs(w http.ResponseWriter, q map[string][]string, format, callback string) {
	size, _ := strconv.Atoi(firstQ(q, "size"))
	if size <= 0 || size > 100 {
		size = 25
	}
	tracks, err := s.database.GetRandomTracks(size)
	if err != nil {
		s.writeError(w, format, callback, 0, "error obteniendo canciones aleatorias")
		return
	}
	songs := make([]map[string]interface{}, 0, len(tracks))
	for _, tr := range tracks {
		songs = append(songs, trackToSubsonic(tr))
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"randomSongs": map[string]interface{}{"song": songs},
	})
}

func (s *Service) handleSong(w http.ResponseWriter, rawID, format, callback string) {
	id := parseNumericID(rawID)
	tr, err := s.database.GetTrackByID(id)
	if err != nil || tr == nil {
		s.writeError(w, format, callback, 70, "canción no encontrada")
		return
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"song": trackToSubsonic(*tr),
	})
}

func (s *Service) handleSearch(w http.ResponseWriter, q map[string][]string, format, callback string, v3 bool) {
	query := strings.TrimSpace(firstQ(q, "query"))
	tracks, albums, artists, err := s.database.Search(query)
	if err != nil {
		s.writeError(w, format, callback, 0, "error en búsqueda")
		return
	}
	subArtists := make([]map[string]interface{}, 0, len(artists))
	for _, ar := range artists {
		subArtists = append(subArtists, map[string]interface{}{
			"id":         "ar-" + encodeArtistID(ar.Name),
			"name":       ar.Name,
			"albumCount": ar.AlbumCount,
		})
	}
	subAlbums := make([]map[string]interface{}, 0, len(albums))
	for _, a := range albums {
		subAlbums = append(subAlbums, albumToSubsonic(a))
	}
	subSongs := make([]map[string]interface{}, 0, len(tracks))
	for _, tr := range tracks {
		subSongs = append(subSongs, trackToSubsonic(tr))
	}
	key := "searchResult2"
	if v3 {
		key = "searchResult3"
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		key: map[string]interface{}{
			"artist": subArtists,
			"album":  subAlbums,
			"song":   subSongs,
		},
	})
}

func (s *Service) handlePlaylists(w http.ResponseWriter, format, callback string) {
	pls, err := s.database.GetAllPlaylists()
	if err != nil {
		s.writeError(w, format, callback, 0, "error listando playlists")
		return
	}
	out := make([]map[string]interface{}, 0, len(pls))
	for _, pl := range pls {
		out = append(out, map[string]interface{}{
			"id":        "pl-" + strconv.FormatInt(pl.ID, 10),
			"name":      pl.Name,
			"comment":   pl.Description,
			"songCount": pl.TrackCount,
			"duration":  0,
			"public":    true,
		})
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"playlists": map[string]interface{}{"playlist": out},
	})
}

func (s *Service) handlePlaylist(w http.ResponseWriter, rawID, format, callback string) {
	id := parseNumericID(rawID)
	detail, err := s.database.GetPlaylistByID(id)
	if err != nil || detail == nil {
		s.writeError(w, format, callback, 70, "playlist no encontrada")
		return
	}
	songs := make([]map[string]interface{}, 0, len(detail.Tracks))
	totalDur := 0
	for _, tr := range detail.Tracks {
		songs = append(songs, trackToSubsonic(tr))
		totalDur += int(tr.Duration)
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		"playlist": map[string]interface{}{
			"id":        "pl-" + strconv.FormatInt(detail.ID, 10),
			"name":      detail.Name,
			"comment":   detail.Description,
			"songCount": len(songs),
			"duration":  totalDur,
			"entry":     songs,
		},
	})
}

func (s *Service) handleStarred(w http.ResponseWriter, format, callback string, v2 bool) {
	tracks, err := s.database.GetFavorites()
	if err != nil {
		s.writeError(w, format, callback, 0, "error obteniendo favoritas")
		return
	}
	songs := make([]map[string]interface{}, 0, len(tracks))
	for _, tr := range tracks {
		songs = append(songs, trackToSubsonic(tr))
	}
	key := "starred"
	if v2 {
		key = "starred2"
	}
	s.writeOK(w, format, callback, map[string]interface{}{
		key: map[string]interface{}{"song": songs},
	})
}

func (s *Service) handleStar(w http.ResponseWriter, q map[string][]string, star bool, format, callback string) {
	for _, rawID := range q["id"] {
		id := parseNumericID(rawID)
		if id > 0 {
			if tr, err := s.database.GetTrackByID(id); err == nil && tr != nil && tr.Favorite != star {
				_, _ = s.database.ToggleFavorite(id)
			}
		}
	}
	s.writeOK(w, format, callback, nil)
}

func (s *Service) handleScrobble(w http.ResponseWriter, q map[string][]string, format, callback string) {
	id := parseNumericID(firstQ(q, "id"))
	if id > 0 && firstQ(q, "submission") != "false" {
		_ = s.database.RecordPlayback(id)
	}
	s.writeOK(w, format, callback, nil)
}

func (s *Service) handleCoverArt(w http.ResponseWriter, r *http.Request, rawID string) {
	id := parseNumericID(rawID)
	var coverURL string
	if id > 0 {
		if tr, err := s.database.GetTrackByID(id); err == nil && tr != nil {
			coverURL = tr.CoverURL
		}
	}
	if strings.HasPrefix(coverURL, "/api/covers/") && s.coversDir != "" {
		filename := filepath.Base(strings.Split(coverURL, "?")[0])
		if filename != "" && filename != "." && !strings.Contains(filename, "..") {
			hdPath := filepath.Join(s.coversDir, "hd", strings.TrimSuffix(filename, filepath.Ext(filename))+".jpg")
			if info, err := os.Stat(hdPath); err == nil && info.Size() > 0 {
				w.Header().Set("Content-Type", "image/jpeg")
				http.ServeFile(w, r, hdPath)
				return
			}
			origPath := filepath.Join(s.coversDir, filename)
			if info, err := os.Stat(origPath); err == nil && !info.IsDir() {
				http.ServeFile(w, r, origPath)
				return
			}
		}
	}
	http.ServeFile(w, r, filepath.Join("web", "assets", "default-cover.svg"))
}

func (s *Service) handleStream(w http.ResponseWriter, r *http.Request, rawID string) {
	id := parseNumericID(rawID)
	tr, err := s.database.GetTrackByID(id)
	if err != nil || tr == nil {
		http.Error(w, "pista no encontrada", http.StatusNotFound)
		return
	}
	if s.isSafePath != nil && !s.isSafePath(tr.Path) {
		http.Error(w, "ruta no permitida", http.StatusForbidden)
		return
	}
	info, err := os.Lstat(tr.Path)
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "archivo no disponible", http.StatusNotFound)
		return
	}
	f, err := os.Open(tr.Path)
	if err != nil {
		http.Error(w, "no se pudo abrir archivo", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", mimeFromFormat(tr.Format, tr.Path))
	http.ServeContent(w, r, filepath.Base(tr.Path), info.ModTime(), f)
}

func firstQ(q map[string][]string, key string) string {
	vals := q[key]
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

// writeOK serializa una respuesta OpenSubsonic exitosa en JSON, JSONP o XML estándar.
func (s *Service) writeOK(w http.ResponseWriter, format, callback string, extra map[string]interface{}) {
	resp := map[string]interface{}{
		"status":        "ok",
		"version":       apiVersion,
		"type":          "AuraBox",
		"serverVersion": "1.0.0",
		"openSubsonic":  true,
	}
	for k, v := range extra {
		resp[k] = v
	}
	s.writePayload(w, format, callback, resp)
}

// writeError serializa un error estándar Subsonic (código + mensaje).
func (s *Service) writeError(w http.ResponseWriter, format, callback string, code int, msg string) {
	resp := map[string]interface{}{
		"status":  "failed",
		"version": apiVersion,
		"error": map[string]interface{}{
			"code":    code,
			"message": msg,
		},
	}
	s.writePayload(w, format, callback, resp)
}

func (s *Service) writePayload(w http.ResponseWriter, format, callback string, subsonicBody map[string]interface{}) {
	envelope := map[string]interface{}{
		"subsonic-response": subsonicBody,
	}
	if format == "json" || format == "jsonp" {
		b, _ := json.Marshal(envelope)
		if format == "jsonp" && callback != "" {
			safeCB := strings.Map(func(r rune) rune {
				if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' {
					return r
				}
				return -1
			}, callback)
			if safeCB != "" {
				w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
				_, _ = io.WriteString(w, safeCB+"("+string(b)+");")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(b)
		return
	}

	// XML estándar por defecto (Subsonic 1.16.1)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	var buf strings.Builder
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	writeXMLElement(&buf, "subsonic-response", subsonicBody, `xmlns="http://subsonic.org/restapi"`)
	_, _ = io.WriteString(w, buf.String())
}

// writeXMLElement serializa recursivamente mapas y slices en XML compatible con clientes Subsonic clásicos.
func writeXMLElement(buf *strings.Builder, tag string, val interface{}, rootNS string) {
	m, ok := val.(map[string]interface{})
	if !ok {
		buf.WriteString("<" + tag + ">")
		_ = xml.EscapeText(buf, []byte(fmt.Sprint(val)))
		buf.WriteString("</" + tag + ">")
		return
	}

	var attrs []string
	if rootNS != "" {
		attrs = append(attrs, rootNS)
	}
	var childrenKeys []string
	var textVal string
	hasText := false

	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		v := m[k]
		if v == nil {
			continue
		}
		if k == "value" {
			textVal = fmt.Sprint(v)
			hasText = true
			continue
		}
		switch typed := v.(type) {
		case map[string]interface{}, []map[string]interface{}, []interface{}:
			childrenKeys = append(childrenKeys, k)
		default:
			var esc strings.Builder
			_ = xml.EscapeText(&esc, []byte(fmt.Sprint(typed)))
			attrs = append(attrs, fmt.Sprintf(`%s="%s"`, k, esc.String()))
		}
	}

	buf.WriteString("<" + tag)
	for _, a := range attrs {
		buf.WriteString(" " + a)
	}
	if len(childrenKeys) == 0 && !hasText {
		buf.WriteString("/>")
		return
	}
	buf.WriteString(">")
	if hasText {
		_ = xml.EscapeText(buf, []byte(textVal))
	}
	for _, ck := range childrenKeys {
		switch cv := m[ck].(type) {
		case map[string]interface{}:
			writeXMLElement(buf, ck, cv, "")
		case []map[string]interface{}:
			for _, item := range cv {
				writeXMLElement(buf, ck, item, "")
			}
		case []interface{}:
			for _, item := range cv {
				writeXMLElement(buf, ck, item, "")
			}
		}
	}
	buf.WriteString("</" + tag + ">")
}
