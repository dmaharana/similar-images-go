package desktop

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"similar-images/pkg/cache"
	"similar-images/pkg/faces"
)

func TestFacesTabClickShowsAllMatchingImagesAndRenamePersists(t *testing.T) {
	c, err := cache.OpenInMemory()
	if err != nil {
		t.Fatalf("failed to open in-memory cache: %v", err)
	}
	defer c.Close()

	// Seed cache so UpdateFaceLabels persists
	if err := c.SaveFaceScansBatch([]cache.FaceScanRecord{
		{
			CanonicalPath: "/photos/one.jpg",
			FileSize:      100,
			Mtime:         1,
			Width:         800,
			Height:        600,
			Faces: []cache.CachedFace{
				{CanonicalPath: "/photos/one.jpg", X: 10, Y: 10, W: 80, H: 80, Confidence: 10, Descriptor: []byte{1}},
			},
		},
		{
			CanonicalPath: "/photos/two.jpg",
			FileSize:      200,
			Mtime:         2,
			Width:         800,
			Height:        600,
			Faces: []cache.CachedFace{
				{CanonicalPath: "/photos/two.jpg", X: 20, Y: 20, W: 80, H: 80, Confidence: 9, Descriptor: []byte{1}},
			},
		},
	}); err != nil {
		t.Fatalf("SaveFaceScansBatch failed: %v", err)
	}
	saved, err := c.GetFaceScansBatch([]string{"/photos/one.jpg", "/photos/two.jpg"}, []int64{100, 200}, []int64{1, 2})
	if err != nil {
		t.Fatalf("GetFaceScansBatch failed: %v", err)
	}
	id1 := saved["/photos/one.jpg"].Faces[0].ID
	id2 := saved["/photos/two.jpg"].Faces[0].ID

	app := NewDesktopApp()
	app.cache = c
	app.activeTab = 6
	app.facesDir = "/photos"
	app.facesReport = &faces.FaceReport{
		TargetDir:   "/photos",
		TotalImages: 2,
		TotalFaces:  2,
		Threshold:   72.0,
		AllFaces: []faces.FaceRecord{
			{ID: id1, Path: "/photos/one.jpg", FileSize: 100, ImageWidth: 800, ImageHeight: 600, Box: faces.FaceBox{X: 10, Y: 10, W: 80, H: 80, Confidence: 10}},
			{ID: id2, Path: "/photos/two.jpg", FileSize: 200, ImageWidth: 800, ImageHeight: 600, Box: faces.FaceBox{X: 20, Y: 20, W: 80, H: 80, Confidence: 9}},
		},
		Clusters: []faces.FaceCluster{
			{
				ID:             1,
				Name:           "Person #1",
				Representative: faces.FaceRecord{ID: id1, Path: "/photos/one.jpg", Box: faces.FaceBox{X: 10, Y: 10, W: 80, H: 80, Confidence: 10}},
				Faces: []faces.FaceRecord{
					{ID: id1, Path: "/photos/one.jpg"},
					{ID: id2, Path: "/photos/two.jpg"},
				},
				Images: []faces.FaceImageMatch{
					{Path: "/photos/one.jpg", FileSize: 100, ImageWidth: 800, ImageHeight: 600, Score: 100.0},
					{Path: "/photos/two.jpg", FileSize: 200, ImageWidth: 800, ImageHeight: 600, Score: 92.5},
				},
			},
		},
	}

	// Render Faces overview grid and click the face cluster
	tester := ui.NewTester(app.view, 1100, 780)
	if !tester.HasText("Person #1") || !tester.HasText("2 images") {
		t.Fatalf("expected Person #1 card with '2 images', got: %v", tester.Texts())
	}
	if err := tester.Click("Person #1"); err != nil {
		t.Fatalf("Click Person #1 failed: %v (texts=%v)", err, tester.Texts())
	}

	if app.selectedFaceID != 1 {
		t.Fatalf("expected selectedFaceID == 1 after clicking face, got %d", app.selectedFaceID)
	}

	// Detail view lists all images where the face was found
	detail := ui.NewTester(app.view, 1100, 780)
	if !detail.HasText("one.jpg") || !detail.HasText("two.jpg") {
		t.Errorf("expected both one.jpg and two.jpg to be listed, got: %v", detail.Texts())
	}

	// Rename persists in SQLite
	app.faceRenameInput = "Bob"
	app.saveSelectedFaceName()
	reloaded, err := c.GetFaceScansBatch([]string{"/photos/one.jpg", "/photos/two.jpg"}, []int64{100, 200}, []int64{1, 2})
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if reloaded["/photos/one.jpg"].Faces[0].ClusterLabel != "Bob" || reloaded["/photos/two.jpg"].Faces[0].ClusterLabel != "Bob" {
		t.Errorf("expected label Bob persisted on both faces, got %q and %q",
			reloaded["/photos/one.jpg"].Faces[0].ClusterLabel, reloaded["/photos/two.jpg"].Faces[0].ClusterLabel)
	}

	// Re-render after rename and click Back to return to Faces overview
	afterRename := ui.NewTester(app.view, 1100, 780)
	if !afterRename.HasText("Bob") {
		t.Errorf("expected renamed label Bob in detail view, got: %v", afterRename.Texts())
	}
	if err := afterRename.Click("← Back to Faces"); err != nil {
		t.Fatalf("Click Back failed: %v (texts=%v)", err, afterRename.Texts())
	}
	if app.selectedFaceID != 0 {
		t.Errorf("expected selectedFaceID == 0 after clicking back, got %d (texts=%v)", app.selectedFaceID, afterRename.Texts())
	}
}
