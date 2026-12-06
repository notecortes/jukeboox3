package db

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"
)

type fuzzyArtistEntry struct {
	artist Artist
	norm   string
}

type fuzzyAlbumEntry struct {
	album     Album
	normTitle string
	normArt   string
}

type fuzzyTrackEntry struct {
	id              int64
	playCount       int
	normTitle       string
	normTitleArtist string
}

type fuzzySearchCache struct {
	mu           sync.RWMutex
	builtVersion int64
	artists      []fuzzyArtistEntry
	albums       []fuzzyAlbumEntry
	tracks       []fuzzyTrackEntry
}

// NormalizeSearchText elimina tildes, signos y mayúsculas para permitir búsquedas tolerantes a acentos y errores.
func NormalizeSearchText(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		mapped := foldLatinRune(r)
		if unicode.IsLetter(mapped) || unicode.IsDigit(mapped) {
			b.WriteRune(mapped)
			prevSpace = false
		} else if !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// foldLatinRune convierte vocales acentuadas y letras latinas comunes a su equivalente ASCII base.
func foldLatinRune(r rune) rune {
	switch r {
	case 'á', 'à', 'ä', 'â', 'ã', 'å':
		return 'a'
	case 'é', 'è', 'ë', 'ê':
		return 'e'
	case 'í', 'ì', 'ï', 'î':
		return 'i'
	case 'ó', 'ò', 'ö', 'ô', 'õ', 'ø':
		return 'o'
	case 'ú', 'ù', 'ü', 'û':
		return 'u'
	case 'ñ':
		return 'n'
	case 'ç':
		return 'c'
	case 'ý', 'ÿ':
		return 'y'
	default:
		return r
	}
}

// levenshteinBounded calcula la distancia de edición entre dos cadenas deteniéndose al superar maxDist.
func levenshteinBounded(a, b string, maxDist int) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	diff := la - lb
	if diff < 0 {
		diff = -diff
	}
	if diff > maxDist {
		return maxDist + 1
	}

	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		rowMin := curr[0]
		for j := 1; j <= lb; j++ {
			cost := 0
			if ra[i-1] != rb[j-1] {
				cost = 1
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			v := del
			if ins < v {
				v = ins
			}
			if sub < v {
				v = sub
			}
			curr[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > maxDist {
			return maxDist + 1
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

// fuzzyMatchScore puntúa la similitud entre una consulta normalizada y un texto candidato (0 si no hay coincidencia).
func fuzzyMatchScore(queryNorm, targetNorm string) int {
	if queryNorm == "" || targetNorm == "" {
		return 0
	}
	if queryNorm == targetNorm {
		return 100
	}
	if strings.HasPrefix(targetNorm, queryNorm) {
		return 90
	}
	if strings.Contains(targetNorm, queryNorm) {
		return 80
	}

	qWords := strings.Fields(queryNorm)
	tWords := strings.Fields(targetNorm)
	if len(qWords) == 0 || len(tWords) == 0 {
		return 0
	}

	// Distancia sobre cadena completa para consultas cortas o de una palabra (ej. "cuin" vs "queen")
	if len(qWords) == 1 && len([]rune(queryNorm)) >= 3 {
		maxDist := 1
		if len([]rune(queryNorm)) >= 6 {
			maxDist = 2
		}
		best := 0
		for _, tw := range tWords {
			if strings.HasPrefix(tw, queryNorm) {
				if 85 > best {
					best = 85
				}
				continue
			}
			d := levenshteinBounded(queryNorm, tw, maxDist)
			if d <= maxDist {
				score := 70 - d*15
				if score > best {
					best = score
				}
			}
		}
		return best
	}

	// Para varias palabras, exigir que todas las palabras relevantes coincidan exacta o difusamente
	matched := 0
	scoreSum := 0
	for _, qw := range qWords {
		if len([]rune(qw)) <= 1 {
			continue
		}
		maxDist := 1
		if len([]rune(qw)) >= 6 {
			maxDist = 2
		}
		wordBest := 0
		for _, tw := range tWords {
			if tw == qw {
				wordBest = 90
				break
			}
			if strings.HasPrefix(tw, qw) {
				if 80 > wordBest {
					wordBest = 80
				}
				continue
			}
			if len([]rune(qw)) >= 3 {
				d := levenshteinBounded(qw, tw, maxDist)
				if d <= maxDist {
					s := 68 - d*14
					if s > wordBest {
						wordBest = s
					}
				}
			}
		}
		if wordBest == 0 {
			return 0
		}
		matched++
		scoreSum += wordBest
	}
	if matched == 0 {
		return 0
	}
	return scoreSum / matched
}

// ensureFuzzyCache construye o reutiliza el índice normalizado en memoria sincronizado con LibraryVersion().
func (d *DB) ensureFuzzyCache() ([]fuzzyArtistEntry, []fuzzyAlbumEntry, []fuzzyTrackEntry) {
	curVer := d.LibraryVersion()
	d.fuzzyCache.mu.RLock()
	if d.fuzzyCache.builtVersion == curVer && curVer > 0 && d.fuzzyCache.tracks != nil {
		arts, albs, trs := d.fuzzyCache.artists, d.fuzzyCache.albums, d.fuzzyCache.tracks
		d.fuzzyCache.mu.RUnlock()
		return arts, albs, trs
	}
	d.fuzzyCache.mu.RUnlock()

	d.fuzzyCache.mu.Lock()
	defer d.fuzzyCache.mu.Unlock()
	if d.fuzzyCache.builtVersion == curVer && curVer > 0 && d.fuzzyCache.tracks != nil {
		return d.fuzzyCache.artists, d.fuzzyCache.albums, d.fuzzyCache.tracks
	}

	var arts []fuzzyArtistEntry
	if allArtists, err := d.GetArtists(); err == nil {
		arts = make([]fuzzyArtistEntry, 0, len(allArtists))
		for _, ar := range allArtists {
			arts = append(arts, fuzzyArtistEntry{artist: ar, norm: NormalizeSearchText(ar.Name)})
		}
	}

	var albs []fuzzyAlbumEntry
	if allAlbums, err := d.GetAlbumsFiltered(0); err == nil {
		albs = make([]fuzzyAlbumEntry, 0, len(allAlbums))
		for _, alb := range allAlbums {
			albs = append(albs, fuzzyAlbumEntry{
				album:     alb,
				normTitle: NormalizeSearchText(alb.Title),
				normArt:   NormalizeSearchText(alb.Artist),
			})
		}
	}

	var trs []fuzzyTrackEntry
	rows, err := d.reader().Query(`SELECT id, title, artist, play_count FROM tracks ORDER BY play_count DESC LIMIT 30000`)
	if err == nil {
		for rows.Next() {
			var id int64
			var title, artist string
			var pc int
			if rows.Scan(&id, &title, &artist, &pc) == nil {
				trs = append(trs, fuzzyTrackEntry{
					id:              id,
					playCount:       pc,
					normTitle:       NormalizeSearchText(title),
					normTitleArtist: NormalizeSearchText(title + " " + artist),
				})
			}
		}
		_ = rows.Close()
	}

	d.fuzzyCache.artists = arts
	d.fuzzyCache.albums = albs
	d.fuzzyCache.tracks = trs
	d.fuzzyCache.builtVersion = curVer
	return arts, albs, trs
}

// FuzzyFallbackSearch complementa Search tolerando tildes omitidas y erratas usando un índice normalizado en RAM (< 2 ms).
func (d *DB) FuzzyFallbackSearch(rawQuery string) ([]Track, []Album, []Artist) {
	qNorm := NormalizeSearchText(rawQuery)
	if len([]rune(qNorm)) < 2 {
		return nil, nil, nil
	}

	cachedArtists, cachedAlbums, cachedTracks := d.ensureFuzzyCache()

	type scoredArtist struct {
		art   Artist
		score int
	}
	type scoredAlbum struct {
		alb   Album
		score int
	}
	type scoredTrackID struct {
		id        int64
		playCount int
		score     int
	}

	// 1. Artistas con coincidencia difusa en memoria
	var matchedArtists []scoredArtist
	for _, ar := range cachedArtists {
		sc := fuzzyMatchScore(qNorm, ar.norm)
		if sc > 0 {
			matchedArtists = append(matchedArtists, scoredArtist{art: ar.artist, score: sc})
		}
	}
	sort.Slice(matchedArtists, func(i, j int) bool {
		if matchedArtists[i].score != matchedArtists[j].score {
			return matchedArtists[i].score > matchedArtists[j].score
		}
		return matchedArtists[i].art.TrackCount > matchedArtists[j].art.TrackCount
	})
	if len(matchedArtists) > 10 {
		matchedArtists = matchedArtists[:10]
	}

	// 2. Álbumes con coincidencia difusa (título o artista)
	var matchedAlbums []scoredAlbum
	for _, alb := range cachedAlbums {
		sc := fuzzyMatchScore(qNorm, alb.normTitle)
		if scArt := fuzzyMatchScore(qNorm, alb.normArt); scArt > sc {
			sc = scArt
		}
		if sc > 0 {
			matchedAlbums = append(matchedAlbums, scoredAlbum{alb: alb.album, score: sc})
		}
	}
	sort.Slice(matchedAlbums, func(i, j int) bool {
		if matchedAlbums[i].score != matchedAlbums[j].score {
			return matchedAlbums[i].score > matchedAlbums[j].score
		}
		return matchedAlbums[i].alb.TrackCount > matchedAlbums[j].alb.TrackCount
	})
	if len(matchedAlbums) > 12 {
		matchedAlbums = matchedAlbums[:12]
	}

	artistsOut := make([]Artist, 0, len(matchedArtists))
	for _, sa := range matchedArtists {
		artistsOut = append(artistsOut, sa.art)
	}
	albumsOut := make([]Album, 0, len(matchedAlbums))
	for _, sa := range matchedAlbums {
		albumsOut = append(albumsOut, sa.alb)
	}

	// 3. Pistas: buscar en el índice RAM completo y recuperar solo los 20 registros ganadores de SQLite
	var matchedIDs []scoredTrackID
	seenID := make(map[int64]bool, 32)
	for _, tr := range cachedTracks {
		sc := fuzzyMatchScore(qNorm, tr.normTitle)
		if sc == 0 {
			sc = fuzzyMatchScore(qNorm, tr.normTitleArtist)
		}
		if sc > 0 {
			seenID[tr.id] = true
			matchedIDs = append(matchedIDs, scoredTrackID{id: tr.id, playCount: tr.playCount, score: sc})
		}
	}

	sort.Slice(matchedIDs, func(i, j int) bool {
		if matchedIDs[i].score != matchedIDs[j].score {
			return matchedIDs[i].score > matchedIDs[j].score
		}
		return matchedIDs[i].playCount > matchedIDs[j].playCount
	})
	if len(matchedIDs) > 20 {
		matchedIDs = matchedIDs[:20]
	}

	tracksOut := make([]Track, 0, len(matchedIDs))
	if len(matchedIDs) > 0 {
		placeholders := make([]string, len(matchedIDs))
		args := make([]interface{}, len(matchedIDs))
		orderMap := make(map[int64]int, len(matchedIDs))
		for i, m := range matchedIDs {
			placeholders[i] = "?"
			args[i] = m.id
			orderMap[m.id] = i
		}
		q := fmt.Sprintf(`
			SELECT id, path, filename, title, artist, album, album_artist, genre,
			       year, duration, track_number, bitrate, sample_rate, format,
			       source, cover_url, favorite, play_count, bpm, created_at
			FROM tracks
			WHERE id IN (%s)
		`, strings.Join(placeholders, ","))
		if rows, err := d.reader().Query(q, args...); err == nil {
			byID := make(map[int64]Track, len(matchedIDs))
			for rows.Next() {
				var t Track
				var fav int
				var createdAt string
				if rows.Scan(
					&t.ID, &t.Path, &t.Filename, &t.Title, &t.Artist, &t.Album, &t.AlbumArtist, &t.Genre,
					&t.Year, &t.Duration, &t.TrackNumber, &t.Bitrate, &t.SampleRate, &t.Format,
					&t.Source, &t.CoverURL, &fav, &t.PlayCount, &t.BPM, &createdAt,
				) == nil {
					t.Favorite = (fav == 1)
					byID[t.ID] = t
				}
			}
			_ = rows.Close()
			for _, m := range matchedIDs {
				if tr, ok := byID[m.id]; ok {
					tracksOut = append(tracksOut, tr)
				}
			}
		}
	}

	if len(tracksOut) < 8 && len(artistsOut) > 0 {
		for i := 0; i < len(artistsOut) && i < 2 && len(tracksOut) < 20; i++ {
			if trs, err := d.GetTracksByArtist(artistsOut[i].Name); err == nil {
				for _, tr := range trs {
					if seenID[tr.ID] {
						continue
					}
					seenID[tr.ID] = true
					tracksOut = append(tracksOut, tr)
					if len(tracksOut) >= 20 {
						break
					}
				}
			}
		}
	}

	return tracksOut, albumsOut, artistsOut
}
