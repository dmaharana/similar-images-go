package search

import (
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// TimelineItem represents a discovered image along with its capture or modification timestamp and size.
type TimelineItem struct {
	Path     string
	Date     time.Time
	FileSize int64
}

// TimelineGroup collects images belonging to a specific Year and Month.
type TimelineGroup struct {
	Key   string // "YYYY-MM"
	Title string // e.g. "November 2024"
	Year  int
	Month time.Month
	Items []TimelineItem
}

// ReadImageTimestamp attempts to read the EXIF capture timestamp from the image file.
// If missing, unparseable, or for non-JPEG/TIFF images, it falls back to the file modification time.
func ReadImageTimestamp(path string) (time.Time, int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}, 0, err
	}
	fileSize := fi.Size()
	modTime := fi.ModTime()

	f, err := os.Open(path)
	if err != nil {
		return modTime, fileSize, nil
	}
	defer f.Close()

	// Read up to 64KB for EXIF headers
	buf := make([]byte, 65536)
	n, _ := f.Read(buf)
	buf = buf[:n]

	if t, ok := parseExifTime(buf); ok && !t.IsZero() {
		return t, fileSize, nil
	}

	return modTime, fileSize, nil
}

// parseExifTime scans byte buffer for EXIF metadata in JPEG or TIFF containers.
func parseExifTime(buf []byte) (time.Time, bool) {
	if len(buf) < 8 {
		return time.Time{}, false
	}

	// 1. JPEG container check (SOI 0xFFD8)
	if buf[0] == 0xFF && buf[1] == 0xD8 {
		for i := 2; i+4 <= len(buf); {
			if buf[i] != 0xFF {
				break
			}
			marker := buf[i+1]
			// Start of Scan (SOS) or End of Image (EOI) means header is over
			if marker == 0xDA || marker == 0xD9 {
				break
			}
			size := int(binary.BigEndian.Uint16(buf[i+2:]))
			if size < 2 || i+2+size > len(buf) {
				break
			}
			// APP1 marker (0xE1) carries EXIF
			if marker == 0xE1 && size >= 8 {
				seg := buf[i+4 : i+2+size]
				if len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
					if t, ok := parseTiffExifTime(seg[6:]); ok {
						return t, true
					}
				}
			}
			i += 2 + size
		}
		return time.Time{}, false
	}

	// 2. Direct TIFF container check
	return parseTiffExifTime(buf)
}

// parseTiffExifTime parses TIFF-structured IFDs for DateTimeOriginal, DateTimeDigitized, or DateTime tags.
func parseTiffExifTime(t []byte) (time.Time, bool) {
	if len(t) < 8 {
		return time.Time{}, false
	}

	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return time.Time{}, false
	}

	// TIFF magic 42
	if bo.Uint16(t[2:4]) != 42 {
		return time.Time{}, false
	}

	ifd0Offset := int(bo.Uint32(t[4:8]))
	if ifd0Offset < 8 || ifd0Offset+2 > len(t) {
		return time.Time{}, false
	}

	var exifSubIFDOffset int
	var ifd0Date string

	// Parse IFD0
	numEntries := int(bo.Uint16(t[ifd0Offset:]))
	curr := ifd0Offset + 2
	for i := 0; i < numEntries && curr+12 <= len(t); i, curr = i+1, curr+12 {
		tag := bo.Uint16(t[curr:])
		count := bo.Uint32(t[curr+4:])
		valOffset := bo.Uint32(t[curr+8:])

		if tag == 0x8769 { // ExifSubIFD Pointer
			exifSubIFDOffset = int(valOffset)
		} else if tag == 0x0132 { // DateTime in IFD0
			if str := readTiffString(t, count, valOffset); str != "" {
				ifd0Date = str
			}
		}
	}

	// Check ExifSubIFD if present (contains DateTimeOriginal: 0x9003, DateTimeDigitized: 0x9004)
	if exifSubIFDOffset > 0 && exifSubIFDOffset+2 <= len(t) {
		subEntries := int(bo.Uint16(t[exifSubIFDOffset:]))
		subCurr := exifSubIFDOffset + 2
		for i := 0; i < subEntries && subCurr+12 <= len(t); i, subCurr = i+1, subCurr+12 {
			tag := bo.Uint16(t[subCurr:])
			count := bo.Uint32(t[subCurr+4:])
			valOffset := bo.Uint32(t[subCurr+8:])

			if tag == 0x9003 { // DateTimeOriginal
				if str := readTiffString(t, count, valOffset); str != "" {
					if parsed, ok := parseDateString(str); ok {
						return parsed, true
					}
				}
			} else if tag == 0x9004 { // DateTimeDigitized
				if str := readTiffString(t, count, valOffset); str != "" {
					if parsed, ok := parseDateString(str); ok {
						return parsed, true
					}
				}
			}
		}
	}

	if ifd0Date != "" {
		if parsed, ok := parseDateString(ifd0Date); ok {
			return parsed, true
		}
	}

	return time.Time{}, false
}

func readTiffString(t []byte, count uint32, valOffset uint32) string {
	if count == 0 {
		return ""
	}
	if count <= 4 {
		// Stored in the offset bytes directly
		b := make([]byte, 4)
		binary.LittleEndian.PutUint32(b, valOffset)
		return strings.TrimRight(string(b[:count]), "\x00 ")
	}
	off := int(valOffset)
	end := off + int(count)
	if off >= 0 && end <= len(t) && end > off {
		return strings.TrimRight(string(t[off:end]), "\x00 ")
	}
	return ""
}

func parseDateString(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	formats := []string{
		"2006:01:02 15:04:05",
		"2006-01-02 15:04:05",
		"2006:01:02",
		"2006-01-02",
	}
	for _, layout := range formats {
		if t, err := time.Parse(layout, s); err == nil && !t.IsZero() {
			return t, true
		}
	}
	return time.Time{}, false
}

// ScanTimeline scans a directory, parses dates from images, sorts them, and groups by Year and Month.
func ScanTimeline(dir string, recursive bool, newestFirst bool) ([]TimelineGroup, int, error) {
	paths, err := DiscoverCandidatePaths(dir, recursive)
	if err != nil {
		return nil, 0, err
	}
	if len(paths) == 0 {
		return nil, 0, nil
	}

	items := make([]TimelineItem, 0, len(paths))
	for _, p := range paths {
		t, size, err := ReadImageTimestamp(p)
		if err != nil {
			continue
		}
		items = append(items, TimelineItem{
			Path:     p,
			Date:     t,
			FileSize: size,
		})
	}

	if len(items) == 0 {
		return nil, 0, nil
	}

	// Sort items
	if newestFirst {
		sort.Slice(items, func(i, j int) bool {
			if items[i].Date.Equal(items[j].Date) {
				return items[i].Path < items[j].Path
			}
			return items[i].Date.After(items[j].Date)
		})
	} else {
		sort.Slice(items, func(i, j int) bool {
			if items[i].Date.Equal(items[j].Date) {
				return items[i].Path < items[j].Path
			}
			return items[i].Date.Before(items[j].Date)
		})
	}

	// Group by Year and Month
	groupMap := make(map[string]*TimelineGroup)
	var groupKeys []string

	for _, it := range items {
		key := fmt.Sprintf("%04d-%02d", it.Date.Year(), it.Date.Month())
		grp, exists := groupMap[key]
		if !exists {
			grp = &TimelineGroup{
				Key:   key,
				Title: fmt.Sprintf("%s %d", it.Date.Month().String(), it.Date.Year()),
				Year:  it.Date.Year(),
				Month: it.Date.Month(),
			}
			groupMap[key] = grp
			groupKeys = append(groupKeys, key)
		}
		grp.Items = append(grp.Items, it)
	}

	// Sort group keys
	if newestFirst {
		sort.Slice(groupKeys, func(i, j int) bool {
			return groupKeys[i] > groupKeys[j]
		})
	} else {
		sort.Slice(groupKeys, func(i, j int) bool {
			return groupKeys[i] < groupKeys[j]
		})
	}

	groups := make([]TimelineGroup, len(groupKeys))
	for i, k := range groupKeys {
		groups[i] = *groupMap[k]
	}

	return groups, len(items), nil
}
