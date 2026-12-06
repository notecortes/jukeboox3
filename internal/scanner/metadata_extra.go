package scanner

import (
	"bytes"
	"encoding/binary"
	"io"
	"strconv"
	"strings"
)

// readOggOrOpusTags extrae Vorbis Comments y frecuencia de muestreo de archivos OGG Vorbis y Opus sin dependencias externas.
func readOggOrOpusTags(r io.ReadSeeker, fileSize int64) *RawMetadata {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	// Leer cabecera inicial acotada (64 KB) donde residen las páginas de identificación y comentarios Vorbis/Opus
	buf := make([]byte, 65536)
	n, err := io.ReadFull(r, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil
	}
	data := buf[:n]
	if len(data) < 32 || string(data[0:4]) != "OggS" {
		return nil
	}

	meta := &RawMetadata{}

	// Detectar sample rate desde cabecera de identificación Vorbis ("\x01vorbis") u Opus ("OpusHead")
	if idx := bytes.Index(data, []byte("\x01vorbis")); idx >= 0 && idx+16 <= len(data) {
		sr := int(binary.LittleEndian.Uint32(data[idx+12 : idx+16]))
		if sr >= 8000 && sr <= 384000 {
			meta.SampleRate = sr
		}
		if idx+24 <= len(data) {
			nomBr := int(binary.LittleEndian.Uint32(data[idx+20 : idx+24]))
			if nomBr > 0 && nomBr <= 2000000 {
				meta.Bitrate = nomBr / 1000
			}
		}
	} else if bytes.Contains(data, []byte("OpusHead")) {
		meta.SampleRate = 48000
	}

	// Extraer bloque de comentarios Vorbis ("\x03vorbis") o Opus ("OpusTags")
	commentStart := -1
	if idx := bytes.Index(data, []byte("\x03vorbis")); idx >= 0 {
		commentStart = idx + 7
	} else if idx := bytes.Index(data, []byte("OpusTags")); idx >= 0 {
		commentStart = idx + 8
	}
	if commentStart > 0 && commentStart < len(data) {
		parseVorbisComments(data[commentStart:], meta)
	}

	if meta.Duration == 0 && fileSize > 32 && meta.SampleRate > 0 {
		if dur := estimateOggGranuleDuration(r, fileSize, meta.SampleRate); dur > 0 {
			meta.Duration = dur
		}
	}
	if meta.Duration > 0 && fileSize > 0 && meta.Bitrate == 0 {
		meta.Bitrate = int((float64(fileSize) * 8.0 / meta.Duration) / 1000.0)
	} else if meta.Bitrate > 0 && fileSize > 0 && meta.Duration == 0 {
		meta.Duration = float64(fileSize*8) / float64(meta.Bitrate*1000)
	}
	return meta
}

// estimateOggGranuleDuration lee el último encabezado OggS del archivo para calcular la duración exacta en Opus/Ogg VBR.
func estimateOggGranuleDuration(r io.ReadSeeker, fileSize int64, sampleRate int) float64 {
	if sampleRate <= 0 || fileSize <= 32 {
		return 0
	}
	tailSize := int64(65536)
	if fileSize < tailSize {
		tailSize = fileSize
	}
	if _, err := r.Seek(fileSize-tailSize, io.SeekStart); err != nil {
		return 0
	}
	tail := make([]byte, tailSize)
	n, err := io.ReadFull(r, tail)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return 0
	}
	tail = tail[:n]
	idx := bytes.LastIndex(tail, []byte("OggS"))
	if idx < 0 || idx+14 > len(tail) {
		return 0
	}
	granule := binary.LittleEndian.Uint64(tail[idx+6 : idx+14])
	if granule == 0 || granule == ^uint64(0) {
		return 0
	}
	return float64(granule) / float64(sampleRate)
}

// extractMP4EmbeddedCover extrae la carátula incrustada (átomo covr) de archivos MP4/M4A/ALAC validando cabecera mágica.
func extractMP4EmbeddedCover(r io.ReadSeeker, maxBytes int) ([]byte, string) {
	if maxBytes <= 0 {
		maxBytes = defaultMaxEmbeddedCoverBytes
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, ""
	}
	var imgData []byte
	var imgExt string
	walkMP4Cover(r, 0, 256*1024*1024, 0, maxBytes, &imgData, &imgExt)
	return imgData, imgExt
}

// walkMP4Cover recorre átomos MP4 hasta encontrar el átomo covr/data sin leer mdat en memoria.
func walkMP4Cover(r io.ReadSeeker, start, end int64, depth, maxBytes int, outData *[]byte, outExt *string) {
	if depth > 6 || start >= end || len(*outData) > 0 {
		return
	}
	pos := start
	hdr := make([]byte, 8)
	for pos+8 <= end && len(*outData) == 0 {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return
		}
		if _, err := io.ReadFull(r, hdr); err != nil {
			return
		}
		size := int64(binary.BigEndian.Uint32(hdr[0:4]))
		atomType := string(hdr[4:8])
		headerSize := int64(8)
		if size == 1 {
			if pos+16 > end {
				return
			}
			ext := make([]byte, 8)
			if _, err := io.ReadFull(r, ext); err != nil {
				return
			}
			size = int64(binary.BigEndian.Uint64(ext))
			headerSize = 16
		} else if size == 0 {
			size = end - pos
		}
		if size < headerSize || pos+size > end {
			return
		}
		payloadStart := pos + headerSize
		payloadEnd := pos + size

		switch atomType {
		case "moov", "udta", "ilst":
			walkMP4Cover(r, payloadStart, payloadEnd, depth+1, maxBytes, outData, outExt)
		case "meta":
			if payloadStart+4 < payloadEnd {
				walkMP4Cover(r, payloadStart+4, payloadEnd, depth+1, maxBytes, outData, outExt)
			}
		case "covr":
			length := payloadEnd - payloadStart
			if length > 16 && length <= int64(maxBytes)+32 {
				buf := make([]byte, length)
				if _, err := r.Seek(payloadStart, io.SeekStart); err == nil {
					if _, err := io.ReadFull(r, buf); err == nil {
						if idx := bytes.Index(buf, []byte("data")); idx >= 0 && idx+12 < len(buf) {
							raw := buf[idx+12:]
							if len(raw) <= maxBytes {
								if ext, ok := detectEmbeddedImageExt(raw); ok && ext != "" {
									*outData = raw
									*outExt = ext
									return
								}
							}
						}
					}
				}
			}
		}
		pos = payloadEnd
	}
}

// readMP4Tags lee átomos MP4/M4A/ALAC (moov/mvhd para duración y moov/udta/meta/ilst para título, artista, álbum y año).
func readMP4Tags(r io.ReadSeeker, fileSize int64) *RawMetadata {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	meta := &RawMetadata{}
	limit := fileSize
	if limit <= 0 {
		limit = 256 * 1024 * 1024
	}
	walkMP4Atoms(r, 0, limit, 0, meta)
	if meta.Duration > 0 && fileSize > 0 && meta.Bitrate == 0 {
		meta.Bitrate = int((float64(fileSize) * 8.0 / meta.Duration) / 1000.0)
	}
	return meta
}

// walkMP4Atoms recorre de forma acotada los contenedores MP4 relevantes sin cargar el audio mdat en memoria.
func walkMP4Atoms(r io.ReadSeeker, start, end int64, depth int, meta *RawMetadata) {
	if depth > 6 || start >= end {
		return
	}
	pos := start
	hdr := make([]byte, 8)
	for pos+8 <= end {
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return
		}
		if _, err := io.ReadFull(r, hdr); err != nil {
			return
		}
		size := int64(binary.BigEndian.Uint32(hdr[0:4]))
		atomType := string(hdr[4:8])
		headerSize := int64(8)

		if size == 1 {
			if pos+16 > end {
				return
			}
			ext := make([]byte, 8)
			if _, err := io.ReadFull(r, ext); err != nil {
				return
			}
			size = int64(binary.BigEndian.Uint64(ext))
			headerSize = 16
		} else if size == 0 {
			size = end - pos
		}
		if size < headerSize || pos+size > end {
			return
		}

		payloadStart := pos + headerSize
		payloadEnd := pos + size

		switch atomType {
		case "moov", "udta", "ilst", "trak", "mdia":
			walkMP4Atoms(r, payloadStart, payloadEnd, depth+1, meta)
		case "meta":
			// FullBox: 4 bytes de versión/flags antes de los sub-átomos
			if payloadStart+4 < payloadEnd {
				walkMP4Atoms(r, payloadStart+4, payloadEnd, depth+1, meta)
			}
		case "mvhd":
			parseMP4Mvhd(r, payloadStart, payloadEnd, meta)
		case "mdhd":
			parseMP4Mdhd(r, payloadStart, payloadEnd, meta)
		case "\xa9nam", "\xa9ART", "\xa9alb", "aART", "\xa9day", "\xa9gen", "trkn":
			parseMP4IlstItem(r, atomType, payloadStart, payloadEnd, meta)
		}
		pos = payloadEnd
	}
}

// parseMP4Mvhd extrae la duración total desde el átomo mvhd (versión 0 o 1).
func parseMP4Mvhd(r io.ReadSeeker, start, end int64, meta *RawMetadata) {
	if end-start < 20 || meta.Duration > 0 {
		return
	}
	buf := make([]byte, 32)
	toRead := end - start
	if toRead > int64(len(buf)) {
		toRead = int64(len(buf))
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return
	}
	if _, err := io.ReadFull(r, buf[:toRead]); err != nil {
		return
	}
	version := buf[0]
	if version == 0 && toRead >= 20 {
		scale := binary.BigEndian.Uint32(buf[12:16])
		dur := binary.BigEndian.Uint32(buf[16:20])
		if scale > 0 && dur > 0 {
			meta.Duration = float64(dur) / float64(scale)
		}
	} else if version == 1 && toRead >= 32 {
		scale := binary.BigEndian.Uint32(buf[20:24])
		dur := binary.BigEndian.Uint64(buf[24:32])
		if scale > 0 && dur > 0 {
			meta.Duration = float64(dur) / float64(scale)
		}
	}
}

// parseMP4Mdhd extrae el timescale de pista de audio (frecuencia de muestreo habitual en M4A/ALAC).
func parseMP4Mdhd(r io.ReadSeeker, start, end int64, meta *RawMetadata) {
	if end-start < 20 || meta.SampleRate > 0 {
		return
	}
	buf := make([]byte, 24)
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return
	}
	if _, err := io.ReadFull(r, buf[:20]); err != nil {
		return
	}
	if buf[0] == 0 {
		sr := int(binary.BigEndian.Uint32(buf[12:16]))
		if sr >= 8000 && sr <= 384000 {
			meta.SampleRate = sr
		}
	}
}

// parseMP4IlstItem decodifica el sub-átomo "data" de una etiqueta iTunes/MP4 acotada a 4 KB.
func parseMP4IlstItem(r io.ReadSeeker, atomType string, start, end int64, meta *RawMetadata) {
	length := end - start
	if length < 16 || length > 4096 {
		return
	}
	buf := make([]byte, length)
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return
	}
	if _, err := io.ReadFull(r, buf); err != nil {
		return
	}
	idx := bytes.Index(buf, []byte("data"))
	if idx < 0 || idx+12 > len(buf) {
		return
	}
	payload := buf[idx+12:]
	if len(payload) == 0 {
		return
	}

	if atomType == "trkn" {
		if len(payload) >= 4 {
			if tn := int(binary.BigEndian.Uint16(payload[2:4])); tn > 0 && meta.TrackNumber == 0 {
				meta.TrackNumber = tn
			}
		}
		return
	}

	val := cleanString(string(payload))
	if val == "" {
		return
	}
	switch atomType {
	case "\xa9nam":
		if meta.Title == "" {
			meta.Title = val
		}
	case "\xa9ART":
		if meta.Artist == "" {
			meta.Artist = val
		}
	case "\xa9alb":
		if meta.Album == "" {
			meta.Album = val
		}
	case "aART":
		if meta.AlbumArtist == "" {
			meta.AlbumArtist = val
		}
	case "\xa9gen":
		if meta.Genre == "" {
			meta.Genre = val
		}
	case "\xa9day":
		if meta.Year == 0 && len(val) >= 4 {
			if y, err := strconv.Atoi(strings.TrimSpace(val[:4])); err == nil && y >= 1900 && y <= 2100 {
				meta.Year = y
			}
		}
	}
}
