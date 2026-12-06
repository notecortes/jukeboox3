package db

import (
	"fmt"
	"strings"
)

// StatArtistEntry resume un artista destacado en el panel de estadísticas personales.
type StatArtistEntry struct {
	Name       string `json:"name"`
	PlayCount  int    `json:"play_count"`
	TrackCount int    `json:"track_count"`
}

// StatAlbumEntry resume un álbum destacado en el panel de estadísticas personales.
type StatAlbumEntry struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Artist    string `json:"artist"`
	Year      int    `json:"year"`
	CoverURL  string `json:"cover_url"`
	PlayCount int    `json:"play_count"`
}

// StatGenreEntry resume un género musical destacado en la biblioteca o historial.
type StatGenreEntry struct {
	Name       string `json:"name"`
	TrackCount int    `json:"track_count"`
	PlayCount  int    `json:"play_count"`
}

// StatDecadeEntry agrupa pistas y reproducciones por década.
type StatDecadeEntry struct {
	Decade     int `json:"decade"`
	TrackCount int `json:"track_count"`
	PlayCount  int `json:"play_count"`
}

// LibraryStats agrupa las métricas personales de escucha y catálogo Hi-Fi de AuraBox.
type LibraryStats struct {
	PeriodDays         int               `json:"period_days"`
	TotalTracks        int               `json:"total_tracks"`
	TotalAlbums        int               `json:"total_albums"`
	TotalArtists       int               `json:"total_artists"`
	TotalPlays         int               `json:"total_plays"`
	TotalDurationHours float64           `json:"total_duration_hours"`
	FLACTracks         int               `json:"flac_tracks"`
	HiResTracks        int               `json:"hires_tracks"`
	FavoritesCount     int               `json:"favorites_count"`
	TopArtists         []StatArtistEntry `json:"top_artists"`
	TopAlbums          []StatAlbumEntry  `json:"top_albums"`
	TopTracks          []Track           `json:"top_tracks"`
	TopGenres          []StatGenreEntry  `json:"top_genres"`
	Decades            []StatDecadeEntry `json:"decades"`
}

// GetListeningStats calcula el resumen musical (totales Hi-Fi, artistas, discos, géneros y décadas más escuchadas).
func (d *DB) GetListeningStats(days int) (*LibraryStats, error) {
	rDB := d.reader()
	stats := &LibraryStats{
		PeriodDays: days,
		TopArtists: make([]StatArtistEntry, 0),
		TopAlbums:  make([]StatAlbumEntry, 0),
		TopTracks:  make([]Track, 0),
		TopGenres:  make([]StatGenreEntry, 0),
		Decades:    make([]StatDecadeEntry, 0),
	}

	var totalDurSec float64
	_ = rDB.QueryRow(`
		SELECT
			COUNT(*),
			COALESCE(SUM(duration), 0),
			COALESCE(SUM(CASE WHEN UPPER(format) = 'FLAC' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN sample_rate > 48000 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN favorite = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(play_count), 0)
		FROM tracks
	`).Scan(&stats.TotalTracks, &totalDurSec, &stats.FLACTracks, &stats.HiResTracks, &stats.FavoritesCount, &stats.TotalPlays)
	stats.TotalDurationHours = totalDurSec / 3600.0

	_ = rDB.QueryRow(`SELECT COUNT(DISTINCT LOWER(album)) FROM tracks WHERE album != ''`).Scan(&stats.TotalAlbums)
	_ = rDB.QueryRow(`SELECT COUNT(DISTINCT LOWER(artist)) FROM tracks WHERE artist != ''`).Scan(&stats.TotalArtists)

	// Si se filtra por periodo (p. ej. últimos 30 días), usar playback_history; si no, acumulados en tracks
	if days > 0 {
		sinceExpr := fmt.Sprintf("-%d days", days)
		_ = rDB.QueryRow(`SELECT COUNT(*) FROM playback_history WHERE played_at >= datetime('now', ?)`, sinceExpr).Scan(&stats.TotalPlays)

		if rows, err := rDB.Query(`
			SELECT t.artist, COUNT(h.id) as plays, COUNT(DISTINCT t.id) as tracks
			FROM playback_history h
			JOIN tracks t ON t.id = h.track_id
			WHERE h.played_at >= datetime('now', ?) AND t.artist != ''
			GROUP BY t.artist COLLATE NOCASE
			ORDER BY plays DESC, t.artist ASC
			LIMIT 8
		`, sinceExpr); err == nil {
			for rows.Next() {
				var e StatArtistEntry
				if rows.Scan(&e.Name, &e.PlayCount, &e.TrackCount) == nil {
					stats.TopArtists = append(stats.TopArtists, e)
				}
			}
			_ = rows.Close()
		}

		if rows, err := rDB.Query(`
			SELECT MIN(t.id), t.album, MAX(t.artist), MAX(t.year), COALESCE(MAX(NULLIF(t.cover_url, '')), ''), COUNT(h.id) as plays
			FROM playback_history h
			JOIN tracks t ON t.id = h.track_id
			WHERE h.played_at >= datetime('now', ?) AND t.album != ''
			GROUP BY t.album COLLATE NOCASE
			ORDER BY plays DESC, t.album ASC
			LIMIT 8
		`, sinceExpr); err == nil {
			for rows.Next() {
				var e StatAlbumEntry
				if rows.Scan(&e.ID, &e.Title, &e.Artist, &e.Year, &e.CoverURL, &e.PlayCount) == nil {
					stats.TopAlbums = append(stats.TopAlbums, e)
				}
			}
			_ = rows.Close()
		}

		if rows, err := rDB.Query(`
			SELECT t.id, t.path, t.filename, t.title, t.artist, t.album, t.album_artist, t.genre,
			       t.year, t.duration, t.track_number, t.bitrate, t.sample_rate, t.format,
			       t.source, t.cover_url, t.favorite, COUNT(h.id) as plays, t.bpm, t.created_at
			FROM playback_history h
			JOIN tracks t ON t.id = h.track_id
			WHERE h.played_at >= datetime('now', ?)
			GROUP BY t.id
			ORDER BY plays DESC, t.title ASC
			LIMIT 10
		`, sinceExpr); err == nil {
			if trs, scanErr := scanTracksFromRows(rows); scanErr == nil {
				stats.TopTracks = trs
			}
			_ = rows.Close()
		}
	} else {
		if rows, err := rDB.Query(`
			SELECT artist, COALESCE(SUM(play_count), 0) as plays, COUNT(*) as tracks
			FROM tracks
			WHERE artist != '' AND play_count > 0
			GROUP BY artist COLLATE NOCASE
			ORDER BY plays DESC, tracks DESC
			LIMIT 8
		`); err == nil {
			for rows.Next() {
				var e StatArtistEntry
				if rows.Scan(&e.Name, &e.PlayCount, &e.TrackCount) == nil {
					stats.TopArtists = append(stats.TopArtists, e)
				}
			}
			_ = rows.Close()
		}

		if rows, err := rDB.Query(`
			SELECT MIN(id), album, MAX(artist), MAX(year), COALESCE(MAX(NULLIF(cover_url, '')), ''), COALESCE(SUM(play_count), 0) as plays
			FROM tracks
			WHERE album != '' AND play_count > 0
			GROUP BY album COLLATE NOCASE
			ORDER BY plays DESC, album ASC
			LIMIT 8
		`); err == nil {
			for rows.Next() {
				var e StatAlbumEntry
				if rows.Scan(&e.ID, &e.Title, &e.Artist, &e.Year, &e.CoverURL, &e.PlayCount) == nil {
					stats.TopAlbums = append(stats.TopAlbums, e)
				}
			}
			_ = rows.Close()
		}

		if trs, err := d.GetMostPlayedTracks(10); err == nil {
			stats.TopTracks = trs
		}
	}

	if rows, err := rDB.Query(`
		SELECT TRIM(genre) as g, COUNT(*) as cnt, COALESCE(SUM(play_count), 0) as plays
		FROM tracks
		WHERE TRIM(genre) != ''
		GROUP BY LOWER(TRIM(genre))
		ORDER BY plays DESC, cnt DESC
		LIMIT 8
	`); err == nil {
		for rows.Next() {
			var e StatGenreEntry
			if rows.Scan(&e.Name, &e.TrackCount, &e.PlayCount) == nil {
				stats.TopGenres = append(stats.TopGenres, e)
			}
		}
		_ = rows.Close()
	}

	if rows, err := rDB.Query(`
		SELECT (year / 10) * 10 as dec, COUNT(*) as cnt, COALESCE(SUM(play_count), 0) as plays
		FROM tracks
		WHERE year >= 1950 AND year <= 2039
		GROUP BY dec
		ORDER BY dec DESC
	`); err == nil {
		for rows.Next() {
			var e StatDecadeEntry
			if rows.Scan(&e.Decade, &e.TrackCount, &e.PlayCount) == nil {
				stats.Decades = append(stats.Decades, e)
			}
		}
		_ = rows.Close()
	}

	return stats, nil
}

// UpdateAlbumMetadata actualiza título, artista, año y género de un álbum en SQLite sin modificar archivos en NAS de solo lectura.
func (d *DB) UpdateAlbumMetadata(albumID int64, newTitle, newArtist, newGenre string, newYear int) error {
	if albumID <= 0 {
		return fmt.Errorf("id de álbum inválido")
	}

	var oldAlbum, oldAlbumArtist string
	err := d.reader().QueryRow(`SELECT album, COALESCE(album_artist, '') FROM tracks WHERE id = ?`, albumID).Scan(&oldAlbum, &oldAlbumArtist)
	if err != nil || strings.TrimSpace(oldAlbum) == "" {
		return fmt.Errorf("álbum no encontrado")
	}

	cleanTitle := strings.TrimSpace(newTitle)
	cleanArtist := strings.TrimSpace(newArtist)
	cleanGenre := strings.TrimSpace(newGenre)
	if cleanTitle == "" {
		cleanTitle = oldAlbum
	}
	if newYear < 0 || newYear > 2100 {
		return fmt.Errorf("año fuera de rango válido")
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()

	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if strings.TrimSpace(oldAlbumArtist) != "" {
		_, err = tx.Exec(`
			UPDATE tracks
			SET album = ?,
			    artist = CASE WHEN ? != '' THEN ? ELSE artist END,
			    album_artist = CASE WHEN ? != '' THEN ? ELSE album_artist END,
			    genre = CASE WHEN ? != '' THEN ? ELSE genre END,
			    year = CASE WHEN ? > 0 THEN ? ELSE year END
			WHERE album = ? COLLATE NOCASE AND TRIM(COALESCE(album_artist, '')) = ? COLLATE NOCASE
		`, cleanTitle, cleanArtist, cleanArtist, cleanArtist, cleanArtist, cleanGenre, cleanGenre, newYear, newYear, oldAlbum, strings.TrimSpace(oldAlbumArtist))
	} else {
		_, err = tx.Exec(`
			UPDATE tracks
			SET album = ?,
			    artist = CASE WHEN ? != '' THEN ? ELSE artist END,
			    album_artist = CASE WHEN ? != '' THEN ? ELSE album_artist END,
			    genre = CASE WHEN ? != '' THEN ? ELSE genre END,
			    year = CASE WHEN ? > 0 THEN ? ELSE year END
			WHERE album = ? COLLATE NOCASE
		`, cleanTitle, cleanArtist, cleanArtist, cleanArtist, cleanArtist, cleanGenre, cleanGenre, newYear, newYear, oldAlbum)
	}
	if err != nil {
		return err
	}

	_, _ = tx.Exec(`
		UPDATE albums
		SET title = ?,
		    artist = CASE WHEN ? != '' THEN ? ELSE artist END,
		    genre = CASE WHEN ? != '' THEN ? ELSE genre END,
		    year = CASE WHEN ? > 0 THEN ? ELSE year END
		WHERE title = ? COLLATE NOCASE
	`, cleanTitle, cleanArtist, cleanArtist, cleanGenre, cleanGenre, newYear, newYear, oldAlbum)

	if cleanArtist != "" {
		_, _ = tx.Exec(`INSERT OR IGNORE INTO artists (name, genre) VALUES (?, ?)`, cleanArtist, cleanGenre)
	}

	return tx.Commit()
}
