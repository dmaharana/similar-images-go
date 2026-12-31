package faces

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"

	"similar-images/pkg/cache"
)

func TestDescriptorRoundTripAndErrors(t *testing.T) {
	orig := Descriptor{
		Gabor: []float32{0.1, 0.25, 0.5, 0.75},
		LBP:   []float32{0.0, 0.3, 0.7},
	}
	encoded := orig.Encode()
	decoded, err := DecodeDescriptor(encoded)
	if err != nil {
		t.Fatalf("DecodeDescriptor failed: %v", err)
	}
	if len(decoded.Gabor) != len(orig.Gabor) || len(decoded.LBP) != len(orig.LBP) {
		t.Fatalf("decoded length mismatch: %+v vs %+v", decoded, orig)
	}
	for i := range orig.Gabor {
		if decoded.Gabor[i] != orig.Gabor[i] {
			t.Errorf("Gabor[%d] = %v, want %v", i, decoded.Gabor[i], orig.Gabor[i])
		}
	}
	for i := range orig.LBP {
		if decoded.LBP[i] != orig.LBP[i] {
			t.Errorf("LBP[%d] = %v, want %v", i, decoded.LBP[i], orig.LBP[i])
		}
	}

	if _, err := DecodeDescriptor([]byte{1, 2}); err == nil {
		t.Errorf("expected error for short buffer")
	}
	badVer := append([]byte(nil), encoded...)
	badVer[0] = 99
	if _, err := DecodeDescriptor(badVer); err == nil {
		t.Errorf("expected error for unknown version")
	}
}

func TestDescriptorSimilarityAndExtraction(t *testing.T) {
	imgA := makePatternImage(128, 128, 1.0)
	imgB := makePatternImage(128, 128, 1.05) // slightly brighter (same structure)
	imgC := makeCheckerImage(128, 128)       // completely different texture

	box := FaceBox{X: 16, Y: 16, W: 96, H: 96}
	dA := ExtractDescriptor(imgA, box)
	dB := ExtractDescriptor(imgB, box)
	dC := ExtractDescriptor(imgC, box)

	if len(dA.Gabor) != gaborTotalLen || len(dA.LBP) != lbpTotalLen {
		t.Fatalf("unexpected descriptor dimensions: gabor=%d lbp=%d", len(dA.Gabor), len(dA.LBP))
	}

	selfSim := Similarity(dA, dA)
	if math.Abs(float64(selfSim-100.0)) > 0.05 {
		t.Errorf("expected self similarity ~100, got %.2f", selfSim)
	}

	brightSim := Similarity(dA, dB)
	diffSim := Similarity(dA, dC)
	if brightSim <= diffSim {
		t.Errorf("expected brightness-shifted same pattern (%.2f) > different pattern (%.2f)", brightSim, diffSim)
	}
}

func TestClusterFacesGroupingAndLabels(t *testing.T) {
	// Build two orthogonal synthetic descriptors
	dAlice := Descriptor{Gabor: make([]float32, gaborTotalLen), LBP: make([]float32, lbpTotalLen)}
	dBob := Descriptor{Gabor: make([]float32, gaborTotalLen), LBP: make([]float32, lbpTotalLen)}
	for n := 0; n < gaborGridDim*gaborGridDim; n++ {
		dAlice.Gabor[n*gaborJetLen] = 1.0
		dBob.Gabor[n*gaborJetLen+1] = 1.0
	}
	for c := 0; c < lbpGridDim*lbpGridDim; c++ {
		dAlice.LBP[c*lbpNumBins] = 1.0
		dBob.LBP[c*lbpNumBins+1] = 1.0
	}

	records := []FaceRecord{
		{ID: 1, Path: "/p1.jpg", Box: FaceBox{X: 1, Y: 1, W: 50, H: 50, Confidence: 10}, Descriptor: dAlice, ClusterLabel: "Alice"},
		{ID: 2, Path: "/p2.jpg", Box: FaceBox{X: 1, Y: 1, W: 50, H: 50, Confidence: 9}, Descriptor: dAlice},
		{ID: 3, Path: "/p3.jpg", Box: FaceBox{X: 1, Y: 1, W: 50, H: 50, Confidence: 8}, Descriptor: dAlice},
		{ID: 4, Path: "/p1.jpg", Box: FaceBox{X: 80, Y: 1, W: 50, H: 50, Confidence: 11}, Descriptor: dBob},
	}

	clusters := ClusterFaces(records, 45.0)
	if len(clusters) != 2 {
		t.Fatalf("expected 2 clusters, got %d", len(clusters))
	}
	// Sorted by distinct image count descending: Alice (3 images) then Person #1 (1 image)
	if clusters[0].Name != "Alice" || !clusters[0].IsNamed || len(clusters[0].Images) != 3 {
		t.Errorf("unexpected first cluster: name=%q named=%v images=%d", clusters[0].Name, clusters[0].IsNamed, len(clusters[0].Images))
	}
	if clusters[1].Name != "Person #1" || clusters[1].IsNamed || len(clusters[1].Images) != 1 {
		t.Errorf("unexpected second cluster: name=%q named=%v images=%d", clusters[1].Name, clusters[1].IsNamed, len(clusters[1].Images))
	}

	// Cannot-link: two identical-looking faces in the SAME image must stay separated.
	sameImgRecords := []FaceRecord{
		{ID: 10, Path: "/group.jpg", Box: FaceBox{X: 10, Y: 10, W: 50, H: 50, Confidence: 10}, Descriptor: dAlice},
		{ID: 11, Path: "/group.jpg", Box: FaceBox{X: 90, Y: 10, W: 50, H: 50, Confidence: 9}, Descriptor: dAlice},
	}
	sameImgClusters := ClusterFaces(sameImgRecords, 10.0)
	if len(sameImgClusters) != 2 {
		t.Errorf("expected cannot-link to keep 2 faces from same image separate, got %d cluster(s)", len(sameImgClusters))
	}
}

func TestMirrorPoseMatching(t *testing.T) {
	// Asymmetric face descriptor turned left vs its horizontal mirror (turned right).
	dLeft := Descriptor{Gabor: make([]float32, gaborTotalLen), LBP: make([]float32, lbpTotalLen)}
	dRight := Descriptor{Gabor: make([]float32, gaborTotalLen), LBP: make([]float32, lbpTotalLen)}
	dOther := Descriptor{Gabor: make([]float32, gaborTotalLen), LBP: make([]float32, lbpTotalLen)}

	// Put strong asymmetric energy in column 0 with 45-degree orientation (o=1) on dLeft,
	// and mirrored in column 3 with 135-degree orientation (o=3) on dRight.
	dLeft.Gabor[(1*gaborGridDim+0)*gaborJetLen+1] = 1.0
	dRight.Gabor[(1*gaborGridDim+3)*gaborJetLen+3] = 1.0
	dOther.Gabor[(2*gaborGridDim+2)*gaborJetLen+2] = 1.0

	dLeft.LBP[(1*gaborGridDim+0)*lbpNumBins+5] = 1.0
	dRight.LBP[(1*gaborGridDim+3)*lbpNumBins+5] = 1.0
	dOther.LBP[(2*gaborGridDim+2)*lbpNumBins+20] = 1.0

	records := []FaceRecord{
		{ID: 1, Path: "/left.jpg", Box: FaceBox{X: 1, Y: 1, W: 50, H: 50, Confidence: 10}, Descriptor: dLeft},
		{ID: 2, Path: "/right.jpg", Box: FaceBox{X: 1, Y: 1, W: 50, H: 50, Confidence: 9}, Descriptor: dRight},
		{ID: 3, Path: "/other.jpg", Box: FaceBox{X: 1, Y: 1, W: 50, H: 50, Confidence: 8}, Descriptor: dOther},
	}

	clusters := ClusterFaces(records, DefaultClusterThreshold)
	if len(clusters) != 2 {
		t.Fatalf("expected left and mirrored-right poses to merge into 1 cluster separate from other (total 2), got %d", len(clusters))
	}
	if len(clusters[0].Images) != 2 {
		t.Errorf("expected mirrored pair cluster of 2 images, got %d", len(clusters[0].Images))
	}
}

func TestSuppressOverlappingBoxesAndEyeGeometry(t *testing.T) {
	boxes := []FaceBox{
		{X: 100, Y: 100, W: 100, H: 100, Confidence: 200}, // primary
		{X: 105, Y: 104, W: 96, H: 96, Confidence: 150},   // duplicate shifted slightly
		{X: 120, Y: 120, W: 50, H: 50, Confidence: 40},    // nested inside primary
		{X: 260, Y: 100, W: 100, H: 100, Confidence: 120}, // distinct face
	}
	kept := suppressOverlappingBoxes(boxes)
	if len(kept) != 2 {
		t.Fatalf("expected 2 non-overlapping boxes kept, got %d: %+v", len(kept), kept)
	}
	if kept[0].Confidence != 200 || kept[1].Confidence != 120 {
		t.Errorf("unexpected kept boxes: %+v", kept)
	}

	face := FaceBox{X: 100, Y: 100, W: 100, H: 100}
	if !hasValidEyeGeometry(face, 130, 138, 170, 140) {
		t.Errorf("expected valid eye geometry to pass")
	}
	if hasValidEyeGeometry(face, 145, 138, 150, 138) {
		t.Errorf("expected eyes too close together to fail")
	}
	if hasValidEyeGeometry(face, 130, 185, 170, 185) {
		t.Errorf("expected eyes in lower chin area to fail")
	}
}

func TestScanDirectoryRescansOlderDetectorVersion(t *testing.T) {
	tmpDir := t.TempDir()
	imgPath := filepath.Join(tmpDir, "old.png")
	writePNG(t, imgPath, makePatternImage(64, 64, 1.0))
	fi, err := os.Stat(imgPath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}

	c, err := cache.OpenInMemory()
	if err != nil {
		t.Fatalf("failed to open in-memory cache: %v", err)
	}
	defer c.Close()

	// Seed an older detector_version=1 scan record
	if err := c.SaveFaceScansBatch([]cache.FaceScanRecord{
		{
			CanonicalPath:   imgPath,
			FileSize:        fi.Size(),
			Mtime:           fi.ModTime().Unix(),
			Width:           64,
			Height:          64,
			DetectorVersion: 1,
		},
	}); err != nil {
		t.Fatalf("seed v1 failed: %v", err)
	}

	opts := ScanOptions{TargetDir: tmpDir, Recursive: true, Threshold: DefaultClusterThreshold, UseCache: true}
	r1, err := ScanDirectory(context.Background(), opts, c, nil)
	if err != nil {
		t.Fatalf("scan after v1 failed: %v", err)
	}
	if r1.NewlyScanned != 1 || r1.CacheHits != 0 {
		t.Fatalf("expected v1 record to trigger rescan, got %+v", r1)
	}

	r2, err := ScanDirectory(context.Background(), opts, c, nil)
	if err != nil {
		t.Fatalf("second scan failed: %v", err)
	}
	if r2.CacheHits != 1 || r2.NewlyScanned != 0 {
		t.Fatalf("expected upgraded v2 record to hit cache, got %+v", r2)
	}
}

func TestScanDirectoryUsesSQLiteCacheOnSecondIteration(t *testing.T) {
	tmpDir := t.TempDir()
	// Create two small PNG files
	writePNG(t, filepath.Join(tmpDir, "img1.png"), makePatternImage(64, 64, 1.0))
	writePNG(t, filepath.Join(tmpDir, "img2.png"), makeCheckerImage(64, 64))

	c, err := cache.OpenInMemory()
	if err != nil {
		t.Fatalf("failed to open in-memory cache: %v", err)
	}
	defer c.Close()

	opts := ScanOptions{
		TargetDir: tmpDir,
		Recursive: true,
		Threshold: DefaultClusterThreshold,
		UseCache:  true,
	}

	// First scan: all files newly scanned
	r1, err := ScanDirectory(context.Background(), opts, c, nil)
	if err != nil {
		t.Fatalf("first scan failed: %v", err)
	}
	if r1.TotalImages != 2 || r1.NewlyScanned != 2 || r1.CacheHits != 0 {
		t.Fatalf("unexpected first scan stats: %+v", r1)
	}

	// Second scan: all files served from SQLite cache
	r2, err := ScanDirectory(context.Background(), opts, c, nil)
	if err != nil {
		t.Fatalf("second scan failed: %v", err)
	}
	if r2.TotalImages != 2 || r2.CacheHits != 2 || r2.NewlyScanned != 0 {
		t.Fatalf("expected 2 cache hits and 0 newly scanned on second scan, got %+v", r2)
	}
}

func TestDetectOnPigoSampleImage(t *testing.T) {
	samplePath := "/home/titu/apps/gopath/pkg/mod/github.com/esimov/pigo@v1.6.0/testdata/sample.jpg"
	f, err := os.Open(samplePath)
	if err != nil {
		t.Skipf("pigo sample image not available: %v", err)
	}
	defer f.Close()

	img, _, err := image.Decode(f)
	if err != nil {
		t.Fatalf("failed to decode sample image: %v", err)
	}

	det, err := DefaultDetector()
	if err != nil {
		t.Fatalf("DefaultDetector failed: %v", err)
	}
	found := det.DetectAndDescribe(img, DefaultMinConfidence)
	if len(found) == 0 {
		t.Fatalf("expected at least 1 face detected in pigo sample.jpg")
	}

	// Verify descriptor encoding and caching end-to-end
	tmpDir := t.TempDir()
	dst := filepath.Join(tmpDir, "sample.png")
	writePNG(t, dst, img)
	dst2 := filepath.Join(tmpDir, "sample_copy.png")
	writePNG(t, dst2, img)

	c, err := cache.OpenInMemory()
	if err != nil {
		t.Fatalf("failed to open cache: %v", err)
	}
	defer c.Close()

	report, err := ScanDirectory(context.Background(), ScanOptions{
		TargetDir: tmpDir,
		Recursive: true,
		Threshold: DefaultClusterThreshold,
		UseCache:  true,
	}, c, nil)
	if err != nil {
		t.Fatalf("ScanDirectory failed: %v", err)
	}
	if report.TotalFaces < 2 || len(report.Clusters) == 0 {
		t.Fatalf("expected repeated faces to be clustered, got totalFaces=%d clusters=%d", report.TotalFaces, len(report.Clusters))
	}
	// At least one cluster must contain both identical images
	foundBoth := false
	for _, cl := range report.Clusters {
		if len(cl.Images) == 2 {
			foundBoth = true
			break
		}
	}
	if !foundBoth {
		t.Errorf("expected a face cluster matching both copies of sample.png, got %d clusters", len(report.Clusters))
	}

	// Crop helper sanity
	crop := CreateFaceCrop(img, found[0].Box, 128)
	if crop.Bounds().Dx() != 128 || crop.Bounds().Dy() != 128 {
		t.Errorf("expected 128x128 crop, got %v", crop.Bounds())
	}

	// Second scan must hit cache for both images and keep same cluster count
	report2, err := ScanDirectory(context.Background(), ScanOptions{
		TargetDir: tmpDir,
		Recursive: true,
		Threshold: DefaultClusterThreshold,
		UseCache:  true,
	}, c, nil)
	if err != nil {
		t.Fatalf("second ScanDirectory failed: %v", err)
	}
	if report2.CacheHits != 2 || report2.NewlyScanned != 0 {
		t.Errorf("expected 2 cache hits, 0 new; got hits=%d new=%d", report2.CacheHits, report2.NewlyScanned)
	}
	if len(report2.Clusters) != len(report.Clusters) {
		t.Errorf("cluster count changed after cache load: %d vs %d", len(report2.Clusters), len(report.Clusters))
	}
}

func makePatternImage(w, h int, gain float64) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := 128 + 60*math.Sin(float64(x)/6.0) + 50*math.Cos(float64(y)/8.0)
			v *= gain
			if v < 0 {
				v = 0
			}
			if v > 255 {
				v = 255
			}
			c := uint8(v)
			img.SetRGBA(x, y, color.RGBA{R: c, G: c, B: c, A: 255})
		}
	}
	return img
}

func makeCheckerImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var c uint8
			if ((x/4)+(y/4))%2 == 0 {
				c = 240
			} else {
				c = 15
			}
			img.SetRGBA(x, y, color.RGBA{R: c, G: c, B: c, A: 255})
		}
	}
	return img
}

func writePNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
}
