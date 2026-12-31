package cache

import (
	"bytes"
	"testing"
)

func TestFaceScansCRUDInvalidationAndLabels(t *testing.T) {
	c, err := OpenInMemory()
	if err != nil {
		t.Fatalf("failed to open in-memory cache: %v", err)
	}
	defer c.Close()

	desc1 := []byte{1, 2, 3, 4, 5}
	desc2 := []byte{6, 7, 8, 9, 10}
	scans := []FaceScanRecord{
		{
			CanonicalPath: "/photos/a.jpg",
			FileSize:      1000,
			Mtime:         1700000001,
			Width:         800,
			Height:        600,
			Faces: []CachedFace{
				{
					CanonicalPath: "/photos/a.jpg",
					X:             10, Y: 20, W: 100, H: 100,
					Confidence: 12.5,
					LeftEyeX:   35, LeftEyeY: 50,
					RightEyeX:  75, RightEyeY: 50,
					HasEyes:    true,
					Descriptor: desc1,
				},
				{
					CanonicalPath: "/photos/a.jpg",
					X:             200, Y: 20, W: 90, H: 90,
					Confidence: 8.2,
					Descriptor: desc2,
				},
			},
		},
		{
			CanonicalPath: "/photos/empty.jpg",
			FileSize:      500,
			Mtime:         1700000002,
			Width:         640,
			Height:        480,
		},
	}

	if err := c.SaveFaceScansBatch(scans); err != nil {
		t.Fatalf("SaveFaceScansBatch failed: %v", err)
	}

	// Hit matching size/mtime, miss on stale size
	got, err := c.GetFaceScansBatch(
		[]string{"/photos/a.jpg", "/photos/empty.jpg", "/photos/a.jpg"},
		[]int64{1000, 500, 9999},
		[]int64{1700000001, 1700000002, 1700000001},
	)
	if err != nil {
		t.Fatalf("GetFaceScansBatch failed: %v", err)
	}
	if _, ok := got["/photos/empty.jpg"]; !ok {
		t.Fatalf("expected zero-face scan to be cached")
	}

	// Re-check valid batch alone
	got, err = c.GetFaceScansBatch(
		[]string{"/photos/a.jpg", "/photos/empty.jpg"},
		[]int64{1000, 500},
		[]int64{1700000001, 1700000002},
	)
	if err != nil {
		t.Fatalf("GetFaceScansBatch failed: %v", err)
	}
	recA, ok := got["/photos/a.jpg"]
	if !ok || len(recA.Faces) != 2 {
		t.Fatalf("expected 2 cached faces for a.jpg, got ok=%v count=%d", ok, len(recA.Faces))
	}
	if !bytes.Equal(recA.Faces[0].Descriptor, desc1) || !recA.Faces[0].HasEyes {
		t.Errorf("unexpected first face record: %+v", recA.Faces[0])
	}
	if recA.Faces[1].HasEyes {
		t.Errorf("expected second face HasEyes=false")
	}

	// Update label
	if err := c.UpdateFaceLabels([]int64{recA.Faces[0].ID}, "Alice"); err != nil {
		t.Fatalf("UpdateFaceLabels failed: %v", err)
	}
	got, err = c.GetFaceScansBatch([]string{"/photos/a.jpg"}, []int64{1000}, []int64{1700000001})
	if err != nil {
		t.Fatalf("GetFaceScansBatch after label update failed: %v", err)
	}
	if got["/photos/a.jpg"].Faces[0].ClusterLabel != "Alice" {
		t.Errorf("expected label Alice, got %q", got["/photos/a.jpg"].Faces[0].ClusterLabel)
	}

	// Stats include face scan & face counts
	stats, err := c.Stats()
	if err != nil {
		t.Fatalf("Stats failed: %v", err)
	}
	if stats.TotalFaceScans != 2 || stats.TotalFaces != 2 {
		t.Errorf("expected 2 face scans and 2 faces, got %+v", stats)
	}

	// Stale mtime returns miss
	stale, err := c.GetFaceScansBatch([]string{"/photos/a.jpg"}, []int64{1000}, []int64{1700000099})
	if err != nil || len(stale) != 0 {
		t.Errorf("expected cache miss on mtime change, got %d entries (err=%v)", len(stale), err)
	}

	// Invalidate deletes face_scans and faces too
	if err := c.Invalidate("/photos/a.jpg"); err != nil {
		t.Fatalf("Invalidate failed: %v", err)
	}
	stats, err = c.Stats()
	if err != nil {
		t.Fatalf("Stats after invalidate failed: %v", err)
	}
	if stats.TotalFaceScans != 1 || stats.TotalFaces != 0 {
		t.Errorf("expected 1 face scan and 0 faces after invalidate, got %+v", stats)
	}
}
