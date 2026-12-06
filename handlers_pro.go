package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"aurabox/internal/db"
)

// ensureMediumCover genera y cachea en disco una versión optimizada de 800x800 JPEG (calidad 85) para Now Playing y Detalle de Álbum.
func (s *Server) ensureMediumCover(ctx context.Context, rawFilename string) (string, bool, bool) {
	origPath := filepath.Join(s.coversDir, rawFilename)
	origInfo, err := os.Stat(origPath)
	if err != nil || origInfo.IsDir() {
		return "", false, false
	}

	// Si la carátula original ya es ligera (<= 350 KB), servirla directamente sin recomprimir.
	if origInfo.Size() <= 350<<10 {
		return origPath, false, true
	}

	hdDir := filepath.Join(s.coversDir, "hd")
	_ = os.MkdirAll(hdDir, 0755)

	baseNoExt := strings.TrimSuffix(rawFilename, filepath.Ext(rawFilename))
	hdPath := filepath.Join(hdDir, baseNoExt+".jpg")

	if info, err := os.Stat(hdPath); err == nil && info.Size() > 0 {
		return hdPath, true, true
	}

	// Respetar el límite de concurrencia de decodificación de imágenes para proteger la RAM de la RPi.
	select {
	case s.thumbSem <- struct{}{}:
		defer func() { <-s.thumbSem }()
	case <-ctx.Done():
		return "", false, false
	}

	if info, err := os.Stat(hdPath); err == nil && info.Size() > 0 {
		return hdPath, true, true
	}

	if origInfo.Size() > 25<<20 {
		return origPath, false, true
	}

	origFile, err := os.Open(origPath)
	if err != nil {
		return "", false, false
	}
	defer origFile.Close()

	cfg, _, cfgErr := image.DecodeConfig(origFile)
	if cfgErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8000 || cfg.Height > 8000 || int64(cfg.Width)*int64(cfg.Height) > 36_000_000 {
		return origPath, false, true
	}
	if _, seekErr := origFile.Seek(0, io.SeekStart); seekErr != nil {
		return origPath, false, true
	}

	img, _, err := image.Decode(origFile)
	if err != nil {
		return origPath, false, true
	}

	hdImg := resizeToThumbnail(img, 800)
	tmpFile, err := os.CreateTemp(hdDir, "hd_*.tmp")
	if err == nil {
		tmpPath := tmpFile.Name()
		if encErr := jpeg.Encode(tmpFile, hdImg, &jpeg.Options{Quality: 85}); encErr == nil {
			_ = tmpFile.Close()
			_ = os.Rename(tmpPath, hdPath)
		} else {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}

	if info, err := os.Stat(hdPath); err == nil && info.Size() > 0 {
		return hdPath, true, true
	}
	return origPath, false, true
}

// handleStats devuelve las estadísticas personales de escucha («Tu Resumen Musical») filtrables por días (?days=7|30|365|0).
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	days := 0
	if rawDays := strings.TrimSpace(r.URL.Query().Get("days")); rawDays != "" {
		parsed, err := strconv.Atoi(rawDays)
		if err != nil || parsed < 0 || parsed > 3650 {
			http.Error(w, "parámetro days inválido (0..3650)", http.StatusBadRequest)
			return
		}
		days = parsed
	}

	stats, err := s.database.GetListeningStats(days)
	if err != nil {
		http.Error(w, "error calculando estadísticas musicales", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, http.StatusOK, stats)
}

// albumMetadataUpdateRequest representa la carga útil para editar metadatos de un álbum desde la interfaz web.
type albumMetadataUpdateRequest struct {
	AlbumID json.Number `json:"album_id"`
	Title   string      `json:"title"`
	Artist  string      `json:"artist"`
	Genre   string      `json:"genre"`
	Year    int         `json:"year"`
}

// handleUpdateAlbumMetadata actualiza título, artista, género y año de un álbum en SQLite sin modificar ficheros NAS de solo lectura.
func (s *Server) handleUpdateAlbumMetadata(w http.ResponseWriter, r *http.Request) {
	var req albumMetadataUpdateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "cuerpo JSON inválido", http.StatusBadRequest)
		return
	}
	albumID, err := strconv.ParseInt(strings.TrimSpace(req.AlbumID.String()), 10, 64)
	if err != nil || albumID <= 0 {
		http.Error(w, "album_id inválido o requerido", http.StatusBadRequest)
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.Artist = strings.TrimSpace(req.Artist)
	req.Genre = strings.TrimSpace(req.Genre)
	if len(req.Title) > 250 || len(req.Artist) > 250 || len(req.Genre) > 120 {
		http.Error(w, "longitud de metadatos excedida", http.StatusBadRequest)
		return
	}
	if req.Year < 0 || req.Year > 2100 {
		http.Error(w, "año fuera de rango válido (0..2100)", http.StatusBadRequest)
		return
	}

	if err := s.database.UpdateAlbumMetadata(albumID, req.Title, req.Artist, req.Genre, req.Year, req.Year == 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.eventsHub.Broadcast("library_updated", map[string]interface{}{
		"source":   "metadata_editor",
		"album_id": albumID,
	})
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":   "ok",
		"album_id": albumID,
	})
}

// handleUploadAlbumCover permite subir una carátula personalizada (JPEG/PNG hasta 5 MiB) para un álbum y cachearla localmente.
func (s *Server) handleUploadAlbumCover(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 5<<20)
	if err := r.ParseMultipartForm(5 << 20); err != nil {
		http.Error(w, "imagen demasiado grande o formulario inválido (máx. 5 MB)", http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	albumID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("album_id")), 10, 64)
	if err != nil || albumID <= 0 {
		http.Error(w, "album_id inválido o requerido", http.StatusBadRequest)
		return
	}

	album, _, err := s.database.GetAlbumByID(albumID)
	if err != nil || album == nil {
		http.Error(w, "álbum no encontrado", http.StatusNotFound)
		return
	}

	file, _, err := r.FormFile("cover")
	if err != nil {
		http.Error(w, "campo de archivo 'cover' requerido", http.StatusBadRequest)
		return
	}
	defer file.Close()

	rawBytes, err := io.ReadAll(io.LimitReader(file, (5<<20)+1))
	if err != nil || len(rawBytes) == 0 || len(rawBytes) > 5<<20 {
		http.Error(w, "archivo de imagen inválido o superior a 5 MB", http.StatusBadRequest)
		return
	}

	// Validar que el archivo sea una imagen decodificable y con dimensiones seguras.
	cfg, _, cfgErr := image.DecodeConfig(bytes.NewReader(rawBytes))
	if cfgErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 6000 || cfg.Height > 6000 || int64(cfg.Width)*int64(cfg.Height) > 25_000_000 {
		http.Error(w, "formato de imagen no soportado o dimensiones excesivas (use JPG o PNG)", http.StatusBadRequest)
		return
	}

	img, _, decErr := image.Decode(bytes.NewReader(rawBytes))
	if decErr != nil {
		http.Error(w, "no se pudo decodificar la imagen", http.StatusBadRequest)
		return
	}

	// Normalizar a máximo 1000x1000 JPEG calidad 86 para excelente nitidez y bajo peso en disco.
	normalized := resizeToThumbnail(img, 1000)
	var outBuf bytes.Buffer
	if err := jpeg.Encode(&outBuf, normalized, &jpeg.Options{Quality: 86}); err != nil {
		http.Error(w, "error procesando imagen", http.StatusInternalServerError)
		return
	}

	sum := sha256.Sum256(outBuf.Bytes())
	filename := fmt.Sprintf("custom_%s.jpg", hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(s.coversDir, 0755); err != nil {
		http.Error(w, "no se pudo acceder al directorio de carátulas", http.StatusInternalServerError)
		return
	}
	targetPath := filepath.Join(s.coversDir, filename)
	if err := os.WriteFile(targetPath, outBuf.Bytes(), 0644); err != nil {
		http.Error(w, "no se pudo guardar la carátula en disco", http.StatusInternalServerError)
		return
	}

	// Limpiar posibles miniaturas previas con el mismo nombre para refresco inmediato.
	_ = os.Remove(filepath.Join(s.coversDir, "thumb", filename))
	_ = os.Remove(filepath.Join(s.coversDir, "hd", filename))

	coverURL := "/api/covers/" + filename
	prevCover, err := s.database.UpdateAlbumCoverByID(albumID, coverURL)
	if err != nil {
		http.Error(w, "error guardando referencia de carátula en base de datos", http.StatusInternalServerError)
		return
	}

	// Eliminar carátula personalizada anterior huérfana si existía para no desperdiciar microSD
	if strings.HasPrefix(prevCover, "/api/covers/custom_") && prevCover != coverURL {
		oldName := filepath.Base(strings.Split(prevCover, "?")[0])
		if oldName != "" && oldName != filename {
			_ = os.Remove(filepath.Join(s.coversDir, oldName))
			_ = os.Remove(filepath.Join(s.coversDir, "thumb", oldName))
			_ = os.Remove(filepath.Join(s.coversDir, "hd", oldName))
		}
	}

	s.eventsHub.Broadcast("library_updated", map[string]interface{}{
		"source":    "cover_upload",
		"album_id":  albumID,
		"cover_url": coverURL,
	})
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":    "ok",
		"cover_url": coverURL,
	})
}


// handleBackupExport descarga en 1 clic una copia de seguridad JSON completa de AuraBox (sin claves secretas).
func (s *Server) handleBackupExport(w http.ResponseWriter, r *http.Request) {
	bundle, err := s.database.ExportBackup()
	if err != nil {
		http.Error(w, "error generando copia de seguridad", http.StatusInternalServerError)
		return
	}
	filename := fmt.Sprintf("aurabox-backup-%s.json", time.Now().Format("20060102"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(bundle)
}

// handleBackupImport restaura una copia de seguridad JSON subida como cuerpo directo o archivo multipart.
func (s *Server) handleBackupImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20)

	var raw []byte
	var err error
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if pErr := r.ParseMultipartForm(10 << 20); pErr != nil {
			http.Error(w, "archivo de copia inválido", http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		f, _, fErr := r.FormFile("file")
		if fErr != nil {
			http.Error(w, "campo 'file' requerido", http.StatusBadRequest)
			return
		}
		defer f.Close()
		raw, err = io.ReadAll(io.LimitReader(f, (10<<20)+1))
	} else {
		raw, err = io.ReadAll(io.LimitReader(r.Body, (10<<20)+1))
	}
	if err != nil || len(raw) == 0 || len(raw) > 10<<20 {
		http.Error(w, "contenido de copia vacío o demasiado grande (máx. 10 MB)", http.StatusBadRequest)
		return
	}

	var bundle db.BackupBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		http.Error(w, "formato JSON de copia inválido", http.StatusBadRequest)
		return
	}

	counts, err := s.database.ImportBackup(&bundle)
	if err != nil {
		http.Error(w, "error restaurando copia: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.eventsHub.Broadcast("library_updated", map[string]interface{}{"source": "backup_import"})
	s.eventsHub.Broadcast("playlists_updated", map[string]interface{}{"source": "backup_import"})
	s.eventsHub.Broadcast("podcasts_updated", map[string]interface{}{"source": "backup_import"})

	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":   "ok",
		"restored": counts,
	})
}
