package db

import (
	"strings"
	"time"
)

// BackupTrackEdit almacena los metadatos editados manualmente por el usuario para una pista identificada por su ruta.
type BackupTrackEdit struct {
	Path        string `json:"path"`
	Album       string `json:"album"`
	Artist      string `json:"artist"`
	AlbumArtist string `json:"album_artist"`
	Genre       string `json:"genre"`
	Year        int    `json:"year"`
	CoverURL    string `json:"cover_url"`
}

// BackupPlaylist almacena una lista de reproducción personalizada junto a las rutas de sus pistas en orden.
type BackupPlaylist struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	TrackPaths  []string `json:"track_paths"`
}

// BackupRadio almacena una emisora personalizada o favorita para exportación.
type BackupRadio struct {
	Name        string `json:"name"`
	StreamURL   string `json:"stream_url"`
	LogoURL     string `json:"logo_url"`
	Genre       string `json:"genre"`
	Broadcaster string `json:"broadcaster"`
	Country     string `json:"country"`
	Bitrate     string `json:"bitrate"`
	Format      string `json:"format"`
	Favorite    bool   `json:"favorite"`
	IsDefault   bool   `json:"is_default"`
}

// BackupPodcast almacena una suscripción de podcast para exportación.
type BackupPodcast struct {
	Title       string `json:"title"`
	Author      string `json:"author"`
	FeedURL     string `json:"feed_url"`
	Description string `json:"description"`
	CoverURL    string `json:"cover_url"`
	Link        string `json:"link"`
	Favorite    bool   `json:"favorite"`
}

// BackupBundle representa la copia de seguridad portátil completa de AuraBox (sin secretos criptográficos).
type BackupBundle struct {
	Version       int               `json:"version"`
	ExportedAt    string            `json:"exported_at"`
	FavoritePaths []string          `json:"favorite_paths"`
	Playlists     []BackupPlaylist  `json:"playlists"`
	Radios        []BackupRadio     `json:"radios"`
	Podcasts      []BackupPodcast   `json:"podcasts"`
	EditedTracks  []BackupTrackEdit `json:"edited_tracks"`
	Settings      map[string]string `json:"settings"`
}

// ExportBackup construye un paquete JSON portable con playlists, favoritos, radios, podcasts, ajustes y ediciones.
func (d *DB) ExportBackup() (*BackupBundle, error) {
	rDB := d.reader()
	bundle := &BackupBundle{
		Version:       1,
		ExportedAt:    time.Now().UTC().Format(time.RFC3339),
		FavoritePaths: make([]string, 0),
		Playlists:     make([]BackupPlaylist, 0),
		Radios:        make([]BackupRadio, 0),
		Podcasts:      make([]BackupPodcast, 0),
		EditedTracks:  make([]BackupTrackEdit, 0),
		Settings:      make(map[string]string),
	}

	// 1. Pistas favoritas
	if rows, err := rDB.Query(`SELECT path FROM tracks WHERE favorite = 1 ORDER BY path ASC`); err == nil {
		for rows.Next() {
			var p string
			if rows.Scan(&p) == nil && p != "" {
				bundle.FavoritePaths = append(bundle.FavoritePaths, p)
			}
		}
		_ = rows.Close()
	}

	// 2. Playlists personalizadas con rutas ordenadas
	if pls, err := d.GetAllPlaylists(); err == nil {
		for _, pl := range pls {
			detail, err := d.GetPlaylistByID(pl.ID)
			if err != nil || detail == nil {
				continue
			}
			paths := make([]string, 0, len(detail.Tracks))
			for _, tr := range detail.Tracks {
				if tr.Path != "" {
					paths = append(paths, tr.Path)
				}
			}
			bundle.Playlists = append(bundle.Playlists, BackupPlaylist{
				Name:        detail.Name,
				Description: detail.Description,
				TrackPaths:  paths,
			})
		}
	}

	// 3. Radios personalizadas o marcadas como favoritas
	if rows, err := rDB.Query(`
		SELECT name, stream_url, logo_url, genre, broadcaster, country, bitrate, format, favorite, is_default
		FROM radio_stations
		WHERE is_default = 0 OR favorite = 1
		ORDER BY name ASC
	`); err == nil {
		for rows.Next() {
			var br BackupRadio
			var fav, def int
			if rows.Scan(&br.Name, &br.StreamURL, &br.LogoURL, &br.Genre, &br.Broadcaster, &br.Country, &br.Bitrate, &br.Format, &fav, &def) == nil {
				br.Favorite = fav == 1
				br.IsDefault = def == 1
				bundle.Radios = append(bundle.Radios, br)
			}
		}
		_ = rows.Close()
	}

	// 4. Suscripciones de podcasts
	if rows, err := rDB.Query(`
		SELECT title, author, feed_url, description, cover_url, link, favorite
		FROM podcasts
		ORDER BY title ASC
	`); err == nil {
		for rows.Next() {
			var bp BackupPodcast
			var fav int
			if rows.Scan(&bp.Title, &bp.Author, &bp.FeedURL, &bp.Description, &bp.CoverURL, &bp.Link, &fav) == nil {
				bp.Favorite = fav == 1
				bundle.Podcasts = append(bundle.Podcasts, bp)
			}
		}
		_ = rows.Close()
	}

	// 5. Metadatos editados por el usuario (user_edited = 1)
	if rows, err := rDB.Query(`
		SELECT path, album, artist, COALESCE(album_artist, ''), COALESCE(genre, ''), year, COALESCE(cover_url, '')
		FROM tracks
		WHERE user_edited = 1
	`); err == nil {
		for rows.Next() {
			var ed BackupTrackEdit
			if rows.Scan(&ed.Path, &ed.Album, &ed.Artist, &ed.AlbumArtist, &ed.Genre, &ed.Year, &ed.CoverURL) == nil {
				bundle.EditedTracks = append(bundle.EditedTracks, ed)
			}
		}
		_ = rows.Close()
	}

	// 6. Ajustes seguros (excluyendo secretos de autenticación y contraseñas)
	if rows, err := rDB.Query(`SELECT key, value FROM app_settings`); err == nil {
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				lower := strings.ToLower(k)
				if strings.Contains(lower, "secret") || strings.Contains(lower, "pin") || strings.Contains(lower, "pass") {
					continue
				}
				bundle.Settings[k] = v
			}
		}
		_ = rows.Close()
	}

	return bundle, nil
}

// ImportBackup restaura de manera idempotente favoritos, playlists, radios, podcasts y ediciones de usuario.
func (d *DB) ImportBackup(bundle *BackupBundle) (map[string]int, error) {
	counts := map[string]int{
		"favorites": 0,
		"playlists": 0,
		"radios":    0,
		"podcasts":  0,
		"edits":     0,
	}
	if bundle == nil {
		return counts, nil
	}

	d.writeMu.Lock()
	tx, err := d.conn.Begin()
	if err != nil {
		d.writeMu.Unlock()
		return counts, err
	}

	for _, p := range bundle.FavoritePaths {
		if res, err := tx.Exec(`UPDATE tracks SET favorite = 1 WHERE path = ?`, p); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				counts["favorites"]++
			}
		}
	}

	for _, ed := range bundle.EditedTracks {
		if ed.Path == "" {
			continue
		}
		if res, err := tx.Exec(`
			UPDATE tracks
			SET album = CASE WHEN ? != '' THEN ? ELSE album END,
			    artist = CASE WHEN ? != '' THEN ? ELSE artist END,
			    album_artist = ?,
			    genre = ?,
			    year = ?,
			    cover_url = CASE WHEN ? != '' THEN ? ELSE cover_url END,
			    user_edited = 1
			WHERE path = ?
		`, ed.Album, ed.Album, ed.Artist, ed.Artist, ed.AlbumArtist, ed.Genre, ed.Year, ed.CoverURL, ed.CoverURL, ed.Path); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				counts["edits"]++
			}
		}
	}

	for _, r := range bundle.Radios {
		if strings.TrimSpace(r.StreamURL) == "" || strings.TrimSpace(r.Name) == "" {
			continue
		}
		fav := boolToInt(r.Favorite)
		if r.IsDefault {
			_, _ = tx.Exec(`UPDATE radio_stations SET favorite = ? WHERE stream_url = ?`, fav, r.StreamURL)
		} else {
			_, _ = tx.Exec(`
				INSERT INTO radio_stations (name, stream_url, logo_url, genre, broadcaster, country, bitrate, format, favorite, is_default)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
				ON CONFLICT(stream_url) DO UPDATE SET favorite = excluded.favorite, name = excluded.name
			`, r.Name, r.StreamURL, r.LogoURL, r.Genre, r.Broadcaster, r.Country, r.Bitrate, r.Format, fav)
		}
		counts["radios"]++
	}

	for _, pod := range bundle.Podcasts {
		if strings.TrimSpace(pod.FeedURL) == "" || strings.TrimSpace(pod.Title) == "" {
			continue
		}
		fav := boolToInt(pod.Favorite)
		_, _ = tx.Exec(`
			INSERT INTO podcasts (title, author, feed_url, description, cover_url, link, favorite)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(feed_url) DO UPDATE SET favorite = excluded.favorite
		`, pod.Title, pod.Author, pod.FeedURL, pod.Description, pod.CoverURL, pod.Link, fav)
		counts["podcasts"]++
	}

	for k, v := range bundle.Settings {
		lower := strings.ToLower(k)
		if strings.Contains(lower, "secret") || strings.Contains(lower, "pin") || strings.Contains(lower, "pass") {
			continue
		}
		_, _ = tx.Exec(`
			INSERT INTO app_settings (key, value, updated_at) VALUES (?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP
		`, k, v)
	}

	err = tx.Commit()
	d.writeMu.Unlock()
	if err != nil {
		return counts, err
	}

	// Restaurar playlists usando las APIs existentes de DB fuera del bloqueo writeMu
	for _, bpl := range bundle.Playlists {
		name := strings.TrimSpace(bpl.Name)
		if name == "" {
			continue
		}
		pl, err := d.CreatePlaylist(name, bpl.Description)
		if err != nil || pl == nil {
			// Buscar playlist existente con ese nombre si ya estaba creada
			if all, gErr := d.GetAllPlaylists(); gErr == nil {
				for i := range all {
					if strings.EqualFold(all[i].Name, name) {
						pl = &all[i]
						break
					}
				}
			}
		}
		if pl == nil {
			continue
		}
		var trackIDs []int64
		for _, p := range bpl.TrackPaths {
			if tr, err := d.GetTrackByPath(p); err == nil && tr != nil {
				trackIDs = append(trackIDs, tr.ID)
			}
		}
		if len(trackIDs) > 0 {
			_, _ = d.AddTracksToPlaylist(pl.ID, trackIDs)
		}
		counts["playlists"]++
	}

	d.BumpLibraryVersion()
	return counts, nil
}
