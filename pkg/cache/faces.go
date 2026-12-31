package cache

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// CachedFace represents a single detected face and its feature descriptor stored in SQLite.
type CachedFace struct {
	ID            int64
	CanonicalPath string
	X             int
	Y             int
	W             int
	H             int
	Confidence    float32
	LeftEyeX      int
	LeftEyeY      int
	RightEyeX     int
	RightEyeY     int
	HasEyes       bool
	Descriptor    []byte
	ClusterLabel  string
}

// FaceScanRecord records that an image file (at a specific size and mtime) was scanned for faces.
type FaceScanRecord struct {
	CanonicalPath   string
	FileSize        int64
	Mtime           int64
	Width           int
	Height          int
	FaceCount       int
	DetectorVersion int
	ScannedAt       int64
	Faces           []CachedFace
}

func (c *Cache) initFacesSchema() error {
	schema := `
	CREATE TABLE IF NOT EXISTS face_scans (
		canonical_path TEXT PRIMARY KEY,
		file_size INTEGER NOT NULL,
		mtime INTEGER NOT NULL,
		width INTEGER,
		height INTEGER,
		face_count INTEGER NOT NULL DEFAULT 0,
		detector_version INTEGER NOT NULL DEFAULT 1,
		scanned_at INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS faces (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		canonical_path TEXT NOT NULL,
		x INTEGER NOT NULL,
		y INTEGER NOT NULL,
		w INTEGER NOT NULL,
		h INTEGER NOT NULL,
		confidence REAL NOT NULL,
		left_eye_x INTEGER,
		left_eye_y INTEGER,
		right_eye_x INTEGER,
		right_eye_y INTEGER,
		descriptor BLOB NOT NULL,
		cluster_label TEXT
	);
	CREATE INDEX IF NOT EXISTS idx_faces_path ON faces(canonical_path);
	`
	_, err := c.db.Exec(schema)
	if err != nil {
		return fmt.Errorf("failed to initialize faces schema: %w", err)
	}
	// Migrate older databases created before detector_version existed.
	_, _ = c.db.Exec(`ALTER TABLE face_scans ADD COLUMN detector_version INTEGER NOT NULL DEFAULT 1;`)
	return nil
}

// GetFaceScansBatch fetches cached face scan records and detected faces for files whose (file_size, mtime) still match.
func (c *Cache) GetFaceScansBatch(paths []string, fileSizes []int64, mtimes []int64) (map[string]FaceScanRecord, error) {
	result := make(map[string]FaceScanRecord, len(paths))
	if len(paths) == 0 {
		return result, nil
	}

	raw := make(map[string]FaceScanRecord, len(paths))
	const chunkSize = 200
	for i := 0; i < len(paths); i += chunkSize {
		end := i + chunkSize
		if end > len(paths) {
			end = len(paths)
		}
		chunk := paths[i:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, len(chunk))
		for idx, p := range chunk {
			args[idx] = p
		}

		query := fmt.Sprintf(`
		SELECT canonical_path, file_size, mtime, width, height, face_count, detector_version, scanned_at
		FROM face_scans
		WHERE canonical_path IN (%s);
		`, placeholders)
		rows, err := c.db.Query(query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rec FaceScanRecord
			var w, h sql.NullInt32
			if err := rows.Scan(&rec.CanonicalPath, &rec.FileSize, &rec.Mtime, &w, &h, &rec.FaceCount, &rec.DetectorVersion, &rec.ScannedAt); err != nil {
				rows.Close()
				return nil, err
			}
			if w.Valid {
				rec.Width = int(w.Int32)
			}
			if h.Valid {
				rec.Height = int(h.Int32)
			}
			raw[rec.CanonicalPath] = rec
		}
		rows.Close()
	}

	// Keep only records matching current file size and mtime
	var validPaths []string
	for idx, p := range paths {
		rec, ok := raw[p]
		if !ok {
			continue
		}
		if rec.FileSize == fileSizes[idx] && rec.Mtime == mtimes[idx] {
			result[p] = rec
			if rec.FaceCount > 0 {
				validPaths = append(validPaths, p)
			}
		}
	}

	// Load face rows for valid paths with FaceCount > 0
	for i := 0; i < len(validPaths); i += chunkSize {
		end := i + chunkSize
		if end > len(validPaths) {
			end = len(validPaths)
		}
		chunk := validPaths[i:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, len(chunk))
		for idx, p := range chunk {
			args[idx] = p
		}

		query := fmt.Sprintf(`
		SELECT id, canonical_path, x, y, w, h, confidence,
		       left_eye_x, left_eye_y, right_eye_x, right_eye_y,
		       descriptor, cluster_label
		FROM faces
		WHERE canonical_path IN (%s)
		ORDER BY id ASC;
		`, placeholders)
		rows, err := c.db.Query(query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var f CachedFace
			var lex, ley, rex, rey sql.NullInt32
			var label sql.NullString
			if err := rows.Scan(
				&f.ID, &f.CanonicalPath, &f.X, &f.Y, &f.W, &f.H, &f.Confidence,
				&lex, &ley, &rex, &rey, &f.Descriptor, &label,
			); err != nil {
				rows.Close()
				return nil, err
			}
			if lex.Valid && ley.Valid && rex.Valid && rey.Valid {
				f.LeftEyeX = int(lex.Int32)
				f.LeftEyeY = int(ley.Int32)
				f.RightEyeX = int(rex.Int32)
				f.RightEyeY = int(rey.Int32)
				f.HasEyes = true
			}
			if label.Valid {
				f.ClusterLabel = label.String
			}
			rec := result[f.CanonicalPath]
			rec.Faces = append(rec.Faces, f)
			result[f.CanonicalPath] = rec
		}
		rows.Close()
	}

	return result, nil
}

// SaveFaceScansBatch stores image face scan records and their detected faces in one transaction.
func (c *Cache) SaveFaceScansBatch(scans []FaceScanRecord) error {
	if len(scans) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin face scan transaction: %w", err)
	}
	defer tx.Rollback()

	upsertScan, err := tx.PrepareContext(ctx, `
	INSERT INTO face_scans (canonical_path, file_size, mtime, width, height, face_count, detector_version, scanned_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(canonical_path) DO UPDATE SET
		file_size = excluded.file_size,
		mtime = excluded.mtime,
		width = excluded.width,
		height = excluded.height,
		face_count = excluded.face_count,
		detector_version = excluded.detector_version,
		scanned_at = excluded.scanned_at;
	`)
	if err != nil {
		return fmt.Errorf("failed to prepare face_scans upsert: %w", err)
	}
	defer upsertScan.Close()

	deleteFaces, err := tx.PrepareContext(ctx, `DELETE FROM faces WHERE canonical_path = ?;`)
	if err != nil {
		return fmt.Errorf("failed to prepare faces delete: %w", err)
	}
	defer deleteFaces.Close()

	insertFace, err := tx.PrepareContext(ctx, `
	INSERT INTO faces (
		canonical_path, x, y, w, h, confidence,
		left_eye_x, left_eye_y, right_eye_x, right_eye_y,
		descriptor, cluster_label
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`)
	if err != nil {
		return fmt.Errorf("failed to prepare faces insert: %w", err)
	}
	defer insertFace.Close()

	now := time.Now().Unix()
	for _, s := range scans {
		scannedAt := s.ScannedAt
		if scannedAt == 0 {
			scannedAt = now
		}
		var w, h any
		if s.Width > 0 {
			w = s.Width
		}
		if s.Height > 0 {
			h = s.Height
		}
		ver := s.DetectorVersion
		if ver <= 0 {
			ver = 1
		}
		if _, err := upsertScan.ExecContext(ctx, s.CanonicalPath, s.FileSize, s.Mtime, w, h, len(s.Faces), ver, scannedAt); err != nil {
			return fmt.Errorf("failed to upsert face scan %s: %w", s.CanonicalPath, err)
		}
		if _, err := deleteFaces.ExecContext(ctx, s.CanonicalPath); err != nil {
			return fmt.Errorf("failed to clear faces for %s: %w", s.CanonicalPath, err)
		}
		for _, f := range s.Faces {
			var lex, ley, rex, rey any
			if f.HasEyes {
				lex = f.LeftEyeX
				ley = f.LeftEyeY
				rex = f.RightEyeX
				rey = f.RightEyeY
			}
			var label any
			if f.ClusterLabel != "" {
				label = f.ClusterLabel
			}
			if _, err := insertFace.ExecContext(ctx,
				s.CanonicalPath, f.X, f.Y, f.W, f.H, f.Confidence,
				lex, ley, rex, rey,
				f.Descriptor, label,
			); err != nil {
				return fmt.Errorf("failed to insert face for %s: %w", s.CanonicalPath, err)
			}
		}
	}

	return tx.Commit()
}

// UpdateFaceLabels assigns a person label to the specified face database IDs.
func (c *Cache) UpdateFaceLabels(faceIDs []int64, label string) error {
	if len(faceIDs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var val any
	if strings.TrimSpace(label) != "" {
		val = strings.TrimSpace(label)
	}

	const chunkSize = 200
	for i := 0; i < len(faceIDs); i += chunkSize {
		end := i + chunkSize
		if end > len(faceIDs) {
			end = len(faceIDs)
		}
		chunk := faceIDs[i:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, 0, len(chunk)+1)
		args = append(args, val)
		for _, id := range chunk {
			args = append(args, id)
		}
		query := fmt.Sprintf(`UPDATE faces SET cluster_label = ? WHERE id IN (%s);`, placeholders)
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}
