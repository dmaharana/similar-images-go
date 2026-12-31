package faces

import (
	"image"
	"image/color"
	"math"
	"sync"

	pigo "github.com/esimov/pigo/pkg"

	"similar-images/pkg/engine"
)

const (
	// MaxDetectDim caps detection image size so PICO runs rapidly on high-res photos.
	MaxDetectDim = 1024
	// DefaultMinConfidence filters weak PICO false positives (non-face textures, flags, art).
	DefaultMinConfidence = float32(15.0)
	// HighConfidenceThreshold allows faces without localized pupils (e.g. very small group faces).
	highConfidenceNoEyes = float32(30.0)
	// puplocPerturbs matches pigo's internal maxPerturbation (100) to avoid sorting stale pool entries.
	puplocPerturbs = 100
)

// FaceBox holds a detected face bounding box and optional localized eye pupil coordinates
// in the original image coordinate space.
type FaceBox struct {
	X          int
	Y          int
	W          int
	H          int
	Confidence float32
	LeftEyeX   int
	LeftEyeY   int
	RightEyeX  int
	RightEyeY  int
	HasEyes    bool
}

// DetectedFace pairs a detected face box with its extracted Neven-style descriptor.
type DetectedFace struct {
	Box        FaceBox
	Descriptor Descriptor
}

// Detector performs pure-Go face detection (PICO) and pupil localization (puploc).
type Detector struct {
	classifier *pigo.Pigo
	puploc     *pigo.PuplocCascade
	initErr    error
}

var (
	defaultDetectorOnce sync.Once
	defaultDetector     *Detector
)

// DefaultDetector returns the shared lazy-initialized PICO face detector.
func DefaultDetector() (*Detector, error) {
	defaultDetectorOnce.Do(func() {
		clf := pigo.UnpackCascade()
		plc, err := pigo.UnpackPlc()
		defaultDetector = &Detector{
			classifier: clf,
			puploc:     plc,
			initErr:    err,
		}
	})
	if defaultDetector.initErr != nil {
		return nil, defaultDetector.initErr
	}
	return defaultDetector, nil
}

// Detect locates faces in img and maps coordinates back to the original image dimensions.
func (d *Detector) Detect(img image.Image, minConfidence float32) []FaceBox {
	if minConfidence <= 0 {
		minConfidence = DefaultMinConfidence
	}
	bounds := img.Bounds()
	origW := bounds.Dx()
	origH := bounds.Dy()
	if origW < 24 || origH < 24 {
		return nil
	}

	// Downscale large images for fast detection
	detW, detH := origW, origH
	scale := 1.0
	if origW > MaxDetectDim || origH > MaxDetectDim {
		if origW >= origH {
			scale = float64(origW) / float64(MaxDetectDim)
			detW = MaxDetectDim
			detH = int(math.Round(float64(origH) / scale))
		} else {
			scale = float64(origH) / float64(MaxDetectDim)
			detH = MaxDetectDim
			detW = int(math.Round(float64(origW) / scale))
		}
	}
	if detW < 24 || detH < 24 {
		return nil
	}

	gray := engine.ResizeGrayscale(img, detW, detH)
	imgParams := pigo.ImageParams{
		Pixels: gray,
		Rows:   detH,
		Cols:   detW,
		Dim:    detW,
	}

	minDim := detW
	if detH < minDim {
		minDim = detH
	}
	minSize := 28
	if minDim/20 > minSize {
		minSize = minDim / 20
	}
	if minSize > minDim-4 {
		return nil
	}

	cp := pigo.CascadeParams{
		MinSize:     minSize,
		MaxSize:     minDim,
		ShiftFactor: 0.1,
		ScaleFactor: 1.1,
		ImageParams: imgParams,
	}

	raw := d.classifier.RunClassifier(&cp, 0.0)
	dets := d.classifier.ClusterDetections(raw, 0.2)

	var boxes []FaceBox
	for _, det := range dets {
		if det.Q < minConfidence || det.Scale <= 0 {
			continue
		}
		// Square face box centered at (det.Col, det.Row)
		half := det.Scale / 2
		x0 := det.Col - half
		y0 := det.Row - half
		x1 := x0 + det.Scale
		y1 := y0 + det.Scale
		if x0 < 0 {
			x0 = 0
		}
		if y0 < 0 {
			y0 = 0
		}
		if x1 > detW {
			x1 = detW
		}
		if y1 > detH {
			y1 = detH
		}
		if x1-x0 < 20 || y1-y0 < 20 {
			continue
		}

		box := FaceBox{
			X:          int(math.Round(float64(x0) * scale)),
			Y:          int(math.Round(float64(y0) * scale)),
			W:          int(math.Round(float64(x1-x0) * scale)),
			H:          int(math.Round(float64(y1-y0) * scale)),
			Confidence: det.Q,
		}

		// Localize left & right eye pupils for face alignment and false-positive rejection
		if d.puploc != nil && det.Scale >= 40 {
			leftInit := &pigo.Puploc{
				Row:      det.Row - int(0.075*float64(det.Scale)),
				Col:      det.Col - int(0.175*float64(det.Scale)),
				Scale:    float32(det.Scale) * 0.25,
				Perturbs: puplocPerturbs,
			}
			rightInit := &pigo.Puploc{
				Row:      det.Row - int(0.075*float64(det.Scale)),
				Col:      det.Col + int(0.185*float64(det.Scale)),
				Scale:    float32(det.Scale) * 0.25,
				Perturbs: puplocPerturbs,
			}
			lp := d.puploc.RunClassifier(leftInit, &imgParams, 0.0, false)
			rp := d.puploc.RunClassifier(rightInit, &imgParams, 0.0, false)
			if lp != nil && rp != nil &&
				lp.Col >= 0 && lp.Col < detW && lp.Row >= 0 && lp.Row < detH &&
				rp.Col >= 0 && rp.Col < detW && rp.Row >= 0 && rp.Row < detH {
				lx := int(math.Round(float64(lp.Col) * scale))
				ly := int(math.Round(float64(lp.Row) * scale))
				rx := int(math.Round(float64(rp.Col) * scale))
				ry := int(math.Round(float64(rp.Row) * scale))
				if hasValidEyeGeometry(box, lx, ly, rx, ry) {
					box.LeftEyeX = lx
					box.LeftEyeY = ly
					box.RightEyeX = rx
					box.RightEyeY = ry
					box.HasEyes = true
				}
			}
		}

		// Clamp mapped box to original image bounds
		if box.X < 0 {
			box.X = 0
		}
		if box.Y < 0 {
			box.Y = 0
		}
		if box.X+box.W > origW {
			box.W = origW - box.X
		}
		if box.Y+box.H > origH {
			box.H = origH - box.Y
		}

		// Reject marginal detections that lack anatomically plausible eyes.
		if !box.HasEyes && box.Confidence < highConfidenceNoEyes {
			continue
		}
		boxes = append(boxes, box)
	}

	return suppressOverlappingBoxes(boxes)
}

func hasValidEyeGeometry(box FaceBox, lx, ly, rx, ry int) bool {
	if lx > rx {
		lx, rx = rx, lx
		ly, ry = ry, ly
	}
	dx := float64(rx - lx)
	dy := float64(ry - ly)
	dist := math.Hypot(dx, dy)
	w := float64(box.W)
	h := float64(box.H)
	if w <= 0 || h <= 0 {
		return false
	}
	if dist < 0.16*w || dist > 0.72*w {
		return false
	}
	angle := math.Abs(math.Atan2(dy, dx))
	if angle > 0.52 { // ~30 deg
		return false
	}
	meanEyeY := (float64(ly+ry)/2.0 - float64(box.Y)) / h
	if meanEyeY < 0.15 || meanEyeY > 0.60 {
		return false
	}
	return true
}

// suppressOverlappingBoxes performs greedy NMS ordered by confidence descending.
// It removes duplicate PICO boxes around the same face (including nested boxes).
func suppressOverlappingBoxes(boxes []FaceBox) []FaceBox {
	if len(boxes) <= 1 {
		return boxes
	}
	// Copy and sort highest confidence first
	sorted := make([]FaceBox, len(boxes))
	copy(sorted, boxes)
	for i := 0; i < len(sorted); i++ {
		best := i
		for j := i + 1; j < len(sorted); j++ {
			if sorted[j].Confidence > sorted[best].Confidence {
				best = j
			}
		}
		if best != i {
			sorted[i], sorted[best] = sorted[best], sorted[i]
		}
	}

	kept := make([]FaceBox, 0, len(sorted))
	for _, cand := range sorted {
		dup := false
		for _, prev := range kept {
			if boxesOverlap(cand, prev) {
				dup = true
				break
			}
		}
		if !dup {
			kept = append(kept, cand)
		}
	}
	return kept
}

func boxesOverlap(a, b FaceBox) bool {
	x0 := a.X
	if b.X > x0 {
		x0 = b.X
	}
	y0 := a.Y
	if b.Y > y0 {
		y0 = b.Y
	}
	x1 := a.X + a.W
	if b.X+b.W < x1 {
		x1 = b.X + b.W
	}
	y1 := a.Y + a.H
	if b.Y+b.H < y1 {
		y1 = b.Y + b.H
	}
	if x1 <= x0 || y1 <= y0 {
		return false
	}
	inter := float64((x1 - x0) * (y1 - y0))
	areaA := float64(a.W * a.H)
	areaB := float64(b.W * b.H)
	union := areaA + areaB - inter
	if union > 0 && inter/union > 0.35 {
		return true
	}
	minArea := areaA
	if areaB < minArea {
		minArea = areaB
	}
	return minArea > 0 && inter/minArea > 0.55
}

// DetectAndDescribe detects faces in img and computes the Gabor-jet + LBP descriptor for each.
func (d *Detector) DetectAndDescribe(img image.Image, minConfidence float32) []DetectedFace {
	boxes := d.Detect(img, minConfidence)
	if len(boxes) == 0 {
		return nil
	}
	out := make([]DetectedFace, len(boxes))
	for i, box := range boxes {
		out[i] = DetectedFace{
			Box:        box,
			Descriptor: ExtractDescriptor(img, box),
		}
	}
	return out
}

// CreateFaceCrop extracts a padded square portrait thumbnail centered on the detected face.
func CreateFaceCrop(img image.Image, box FaceBox, targetSize int) *image.RGBA {
	bounds := img.Bounds()
	origW := bounds.Dx()
	origH := bounds.Dy()
	if origW <= 0 || origH <= 0 || targetSize <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}

	// Add ~25% padding around face box for natural avatar framing
	padX := box.W / 4
	padY := box.H / 4
	x0 := box.X - padX
	y0 := box.Y - padY
	x1 := box.X + box.W + padX
	y1 := box.Y + box.H + padY
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > origW {
		x1 = origW
	}
	if y1 > origH {
		y1 = origH
	}
	cropW := x1 - x0
	cropH := y1 - y0
	if cropW <= 0 || cropH <= 0 {
		return image.NewRGBA(image.Rect(0, 0, targetSize, targetSize))
	}

	type subImager interface {
		SubImage(r image.Rectangle) image.Image
	}
	var crop image.Image
	rect := image.Rect(bounds.Min.X+x0, bounds.Min.Y+y0, bounds.Min.X+x1, bounds.Min.Y+y1)
	if si, ok := img.(subImager); ok {
		crop = si.SubImage(rect)
	} else {
		rgba := image.NewRGBA(image.Rect(0, 0, cropW, cropH))
		for y := 0; y < cropH; y++ {
			for x := 0; x < cropW; x++ {
				rgba.Set(x, y, img.At(rect.Min.X+x, rect.Min.Y+y))
			}
		}
		crop = rgba
	}

	rgb := engine.ResizeRGB(crop, targetSize, targetSize)
	thumb := image.NewRGBA(image.Rect(0, 0, targetSize, targetSize))
	for y := 0; y < targetSize; y++ {
		for x := 0; x < targetSize; x++ {
			idx := (y*targetSize + x) * 3
			thumb.SetRGBA(x, y, color.RGBA{R: rgb[idx], G: rgb[idx+1], B: rgb[idx+2], A: 255})
		}
	}
	return thumb
}
