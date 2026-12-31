package faces

import (
	"encoding/binary"
	"fmt"
	"image"
	"math"
)

const (
	descriptorVersion byte = 1

	alignedSize = 64

	// Gabor jet parameters (Neven Vision / EBGM inspired)
	gaborGridDim      = 4
	gaborScales       = 3
	gaborOrientations = 4
	gaborJetLen       = gaborScales * gaborOrientations
	gaborTotalLen     = gaborGridDim * gaborGridDim * gaborJetLen // 192

	// Spatial uniform LBP parameters (4x4 grid x 59 uniform bins)
	lbpGridDim  = 4
	lbpNumBins  = 59
	lbpTotalLen = lbpGridDim * lbpGridDim * lbpNumBins // 944
)

// Descriptor stores the extracted facial feature vector (Gabor wavelet jets + spatial uniform LBP).
type Descriptor struct {
	Gabor []float32
	LBP   []float32
}

// Encode serializes the descriptor to a compact binary BLOB for SQLite storage.
func (d Descriptor) Encode() []byte {
	total := 1 + 2 + 2 + (len(d.Gabor)+len(d.LBP))*4
	buf := make([]byte, total)
	buf[0] = descriptorVersion
	binary.LittleEndian.PutUint16(buf[1:3], uint16(len(d.Gabor)))
	binary.LittleEndian.PutUint16(buf[3:5], uint16(len(d.LBP)))
	off := 5
	for _, v := range d.Gabor {
		binary.LittleEndian.PutUint32(buf[off:off+4], math.Float32bits(v))
		off += 4
	}
	for _, v := range d.LBP {
		binary.LittleEndian.PutUint32(buf[off:off+4], math.Float32bits(v))
		off += 4
	}
	return buf
}

// DecodeDescriptor parses a serialized descriptor BLOB.
func DecodeDescriptor(data []byte) (Descriptor, error) {
	if len(data) < 5 {
		return Descriptor{}, fmt.Errorf("descriptor data too short: %d bytes", len(data))
	}
	if data[0] != descriptorVersion {
		return Descriptor{}, fmt.Errorf("unsupported descriptor version: %d", data[0])
	}
	gLen := int(binary.LittleEndian.Uint16(data[1:3]))
	lLen := int(binary.LittleEndian.Uint16(data[3:5]))
	expected := 5 + (gLen+lLen)*4
	if len(data) != expected {
		return Descriptor{}, fmt.Errorf("descriptor length mismatch: got %d, want %d", len(data), expected)
	}
	gabor := make([]float32, gLen)
	lbp := make([]float32, lLen)
	off := 5
	for i := 0; i < gLen; i++ {
		gabor[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 4
	}
	for i := 0; i < lLen; i++ {
		lbp[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 4
	}
	return Descriptor{Gabor: gabor, LBP: lbp}, nil
}

// Similarity computes a 0..100 similarity score between two face descriptors
// combining per-node Gabor jet cosine similarity (EBGM/Neven Vision) and spatial LBP intersection.
func Similarity(a, b Descriptor) float32 {
	if len(a.Gabor) != len(b.Gabor) || len(a.Gabor) == 0 {
		return 0
	}

	// 1. Average cosine similarity across the 4x4 fiducial Gabor jets
	numNodes := len(a.Gabor) / gaborJetLen
	var jetSum float64
	var validNodes int
	for n := 0; n < numNodes; n++ {
		start := n * gaborJetLen
		var dot, normA, normB float64
		for k := 0; k < gaborJetLen; k++ {
			va := float64(a.Gabor[start+k])
			vb := float64(b.Gabor[start+k])
			dot += va * vb
			normA += va * va
			normB += vb * vb
		}
		if normA > 0 && normB > 0 {
			jetSum += dot / math.Sqrt(normA*normB)
			validNodes++
		}
	}
	var gaborSim float64
	if validNodes > 0 {
		gaborSim = jetSum / float64(validNodes)
	}
	if gaborSim < 0 {
		gaborSim = 0
	}
	if gaborSim > 1 {
		gaborSim = 1
	}

	// 2. Spatial LBP histogram similarity (Bhattacharyya coefficient per cell)
	var lbpSim float64
	if len(a.LBP) == len(b.LBP) && len(a.LBP) > 0 {
		cells := len(a.LBP) / lbpNumBins
		for c := 0; c < cells; c++ {
			start := c * lbpNumBins
			var bc float64
			for k := 0; k < lbpNumBins; k++ {
				va := float64(a.LBP[start+k])
				vb := float64(b.LBP[start+k])
				if va > 0 && vb > 0 {
					bc += math.Sqrt(va * vb)
				}
			}
			lbpSim += bc
		}
		lbpSim /= float64(cells)
	}
	if lbpSim < 0 {
		lbpSim = 0
	}
	if lbpSim > 1 {
		lbpSim = 1
	}

	// Gabor jets carry higher weight (60%) matching Neven Vision's EBGM lineage.
	score := (0.60*gaborSim + 0.40*lbpSim) * 100.0
	if score > 100.0 {
		score = 100.0
	}
	return float32(score)
}

type gaborKernel struct {
	radius int
	size   int
	cos    []float64
	sin    []float64
}

var (
	gaborKernels = buildGaborBank()
	lbpLUT       = buildUniformLBPLUT()
)

func buildGaborBank() []gaborKernel {
	kernels := make([]gaborKernel, 0, gaborScales*gaborOrientations)
	wavelengths := [gaborScales]float64{4.0, 7.0, 12.0}
	sigmas := [gaborScales]float64{2.2, 3.8, 6.2}

	for s := 0; s < gaborScales; s++ {
		lambda := wavelengths[s]
		sigma := sigmas[s]
		radius := int(math.Ceil(2.0 * sigma))
		if radius > 10 {
			radius = 10
		}
		size := 2*radius + 1
		freq := 2.0 * math.Pi / lambda

		for o := 0; o < gaborOrientations; o++ {
			theta := float64(o) * math.Pi / float64(gaborOrientations)
			cosT := math.Cos(theta)
			sinT := math.Sin(theta)

			cosK := make([]float64, size*size)
			sinK := make([]float64, size*size)
			var cosMean, sinMean float64

			for dy := -radius; dy <= radius; dy++ {
				for dx := -radius; dx <= radius; dx++ {
					xp := float64(dx)*cosT + float64(dy)*sinT
					yp := -float64(dx)*sinT + float64(dy)*cosT
					env := math.Exp(-(xp*xp + yp*yp) / (2.0 * sigma * sigma))
					idx := (dy+radius)*size + (dx + radius)
					cv := env * math.Cos(freq*xp)
					sv := env * math.Sin(freq*xp)
					cosK[idx] = cv
					sinK[idx] = sv
					cosMean += cv
					sinMean += sv
				}
			}
			// Zero-DC kernels for illumination invariance
			n := float64(size * size)
			cosMean /= n
			sinMean /= n
			for i := range cosK {
				cosK[i] -= cosMean
				sinK[i] -= sinMean
			}
			kernels = append(kernels, gaborKernel{
				radius: radius,
				size:   size,
				cos:    cosK,
				sin:    sinK,
			})
		}
	}
	return kernels
}

// buildUniformLBPLUT maps 8-bit LBP codes to 58 uniform bins (0..57) plus 1 non-uniform bin (58).
func buildUniformLBPLUT() [256]uint8 {
	var lut [256]uint8
	bin := uint8(0)
	for v := 0; v < 256; v++ {
		transitions := 0
		for b := 0; b < 8; b++ {
			bit0 := (v >> b) & 1
			bit1 := (v >> ((b + 1) & 7)) & 1
			if bit0 != bit1 {
				transitions++
			}
		}
		if transitions <= 2 {
			lut[v] = bin
			bin++
		} else {
			lut[v] = 58
		}
	}
	return lut
}

// ExtractDescriptor aligns the detected face patch, normalizes illumination, and extracts
// the Neven-style Gabor wavelet jet grid and spatial uniform LBP histogram.
func ExtractDescriptor(img image.Image, box FaceBox) Descriptor {
	patch := extractAlignedPatch(img, box)
	norm := normalizePatch(patch)

	// Compute Gabor jet magnitudes on a 4x4 fiducial grid inside the inner face area (margin 10..54).
	gabor := make([]float32, gaborTotalLen)
	nodeCoords := [gaborGridDim]int{14, 26, 38, 50}
	outIdx := 0
	for gy := 0; gy < gaborGridDim; gy++ {
		cy := nodeCoords[gy]
		for gx := 0; gx < gaborGridDim; gx++ {
			cx := nodeCoords[gx]
			start := outIdx
			var normSq float64
			for _, k := range gaborKernels {
				var re, im float64
				for dy := -k.radius; dy <= k.radius; dy++ {
					py := cy + dy
					if py < 0 {
						py = 0
					} else if py >= alignedSize {
						py = alignedSize - 1
					}
					kRow := (dy + k.radius) * k.size
					pRow := py * alignedSize
					for dx := -k.radius; dx <= k.radius; dx++ {
						px := cx + dx
						if px < 0 {
							px = 0
						} else if px >= alignedSize {
							px = alignedSize - 1
						}
						val := norm[pRow+px]
						ki := kRow + (dx + k.radius)
						re += val * k.cos[ki]
						im += val * k.sin[ki]
					}
				}
				mag := math.Sqrt(re*re + im*im)
				gabor[outIdx] = float32(mag)
				normSq += mag * mag
				outIdx++
			}
			// L2-normalize each fiducial jet
			if normSq > 0 {
				inv := float32(1.0 / math.Sqrt(normSq))
				for i := start; i < outIdx; i++ {
					gabor[i] *= inv
				}
			}
		}
	}

	// Compute 4x4 spatial uniform LBP histograms
	lbp := make([]float32, lbpTotalLen)
	cellSize := alignedSize / lbpGridDim // 16
	for y := 1; y < alignedSize-1; y++ {
		cy := y / cellSize
		if cy >= lbpGridDim {
			cy = lbpGridDim - 1
		}
		for x := 1; x < alignedSize-1; x++ {
			cx := x / cellSize
			if cx >= lbpGridDim {
				cx = lbpGridDim - 1
			}
			center := patch[y*alignedSize+x]
			var code uint8
			if patch[(y-1)*alignedSize+(x-1)] >= center {
				code |= 1 << 7
			}
			if patch[(y-1)*alignedSize+x] >= center {
				code |= 1 << 6
			}
			if patch[(y-1)*alignedSize+(x+1)] >= center {
				code |= 1 << 5
			}
			if patch[y*alignedSize+(x+1)] >= center {
				code |= 1 << 4
			}
			if patch[(y+1)*alignedSize+(x+1)] >= center {
				code |= 1 << 3
			}
			if patch[(y+1)*alignedSize+x] >= center {
				code |= 1 << 2
			}
			if patch[(y+1)*alignedSize+(x-1)] >= center {
				code |= 1 << 1
			}
			if patch[y*alignedSize+(x-1)] >= center {
				code |= 1 << 0
			}
			bin := lbpLUT[code]
			lbp[(cy*lbpGridDim+cx)*lbpNumBins+int(bin)]++
		}
	}
	// Normalize each cell histogram to sum to 1
	for c := 0; c < lbpGridDim*lbpGridDim; c++ {
		start := c * lbpNumBins
		var sum float32
		for k := 0; k < lbpNumBins; k++ {
			sum += lbp[start+k]
		}
		if sum > 0 {
			inv := 1.0 / sum
			for k := 0; k < lbpNumBins; k++ {
				lbp[start+k] *= inv
			}
		}
	}

	return Descriptor{Gabor: gabor, LBP: lbp}
}

// extractAlignedPatch produces a 64x64 grayscale patch aligned by eye landmarks when valid.
func extractAlignedPatch(img image.Image, box FaceBox) []float64 {
	bounds := img.Bounds()
	out := make([]float64, alignedSize*alignedSize)

	useEyes := false
	var lx, ly, rx, ry float64
	if box.HasEyes {
		lx, ly = float64(box.LeftEyeX), float64(box.LeftEyeY)
		rx, ry = float64(box.RightEyeX), float64(box.RightEyeY)
		// Ensure left eye has smaller X
		if lx > rx {
			lx, rx = rx, lx
			ly, ry = ry, ly
		}
		dx := rx - lx
		dy := ry - ly
		dist := math.Hypot(dx, dy)
		angle := math.Abs(math.Atan2(dy, dx))
		if dist >= 0.15*float64(box.W) && dist <= 0.78*float64(box.W) && angle < 0.61 { // ~35 deg
			useEyes = true
		}
	}

	if useEyes {
		// Canonical destination: left eye at (20, 22), right eye at (44, 22) in 64x64 patch
		dx := rx - lx
		dy := ry - ly
		dist := math.Hypot(dx, dy)
		scale := dist / 24.0
		theta := math.Atan2(dy, dx)
		cosT := math.Cos(theta) * scale
		sinT := math.Sin(theta) * scale

		const dstMidX = 32.0
		const dstMidY = 22.0
		srcMidX := (lx + rx) / 2.0
		srcMidY := (ly + ry) / 2.0

		for y := 0; y < alignedSize; y++ {
			oy := float64(y) - dstMidY
			for x := 0; x < alignedSize; x++ {
				ox := float64(x) - dstMidX
				sx := srcMidX + ox*cosT - oy*sinT
				sy := srcMidY + ox*sinT + oy*cosT
				out[y*alignedSize+x] = sampleLumaBilinear(img, bounds, sx, sy)
			}
		}
		return out
	}

	// Fallback: direct square crop from bounding box
	xScale := float64(box.W) / float64(alignedSize)
	yScale := float64(box.H) / float64(alignedSize)
	for y := 0; y < alignedSize; y++ {
		sy := float64(box.Y) + (float64(y)+0.5)*yScale
		for x := 0; x < alignedSize; x++ {
			sx := float64(box.X) + (float64(x)+0.5)*xScale
			out[y*alignedSize+x] = sampleLumaBilinear(img, bounds, sx, sy)
		}
	}
	return out
}

func sampleLumaBilinear(img image.Image, bounds image.Rectangle, sx, sy float64) float64 {
	if sx < 0 {
		sx = 0
	}
	maxX := float64(bounds.Dx() - 1)
	if sx > maxX {
		sx = maxX
	}
	if sy < 0 {
		sy = 0
	}
	maxY := float64(bounds.Dy() - 1)
	if sy > maxY {
		sy = maxY
	}
	x0 := int(math.Floor(sx))
	y0 := int(math.Floor(sy))
	x1 := x0 + 1
	if x1 >= bounds.Dx() {
		x1 = bounds.Dx() - 1
	}
	y1 := y0 + 1
	if y1 >= bounds.Dy() {
		y1 = bounds.Dy() - 1
	}
	wx := sx - float64(x0)
	wy := sy - float64(y0)

	p00 := pixelLuma(img, bounds.Min.X+x0, bounds.Min.Y+y0)
	p10 := pixelLuma(img, bounds.Min.X+x1, bounds.Min.Y+y0)
	p01 := pixelLuma(img, bounds.Min.X+x0, bounds.Min.Y+y1)
	p11 := pixelLuma(img, bounds.Min.X+x1, bounds.Min.Y+y1)

	top := p00*(1-wx) + p10*wx
	bot := p01*(1-wx) + p11*wx
	return top*(1-wy) + bot*wy
}

func pixelLuma(img image.Image, x, y int) float64 {
	r, g, b, _ := img.At(x, y).RGBA()
	return (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) / 256.0
}

// normalizePatch applies global zero-mean unit-variance normalization for lighting invariance.
func normalizePatch(patch []float64) []float64 {
	n := float64(len(patch))
	var sum float64
	for _, v := range patch {
		sum += v
	}
	mean := sum / n
	var varSum float64
	for _, v := range patch {
		d := v - mean
		varSum += d * d
	}
	std := math.Sqrt(varSum / n)
	if std < 1e-6 {
		std = 1.0
	}
	out := make([]float64, len(patch))
	for i, v := range patch {
		out[i] = (v - mean) / std
	}
	return out
}
