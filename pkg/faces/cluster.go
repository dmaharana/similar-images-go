package faces

import (
	"fmt"
	"math"
	"sort"
)

// FaceRecord represents a detected face instance belonging to an image file.
type FaceRecord struct {
	ID           int64
	Path         string
	ImageWidth   int
	ImageHeight  int
	FileSize     int64
	Box          FaceBox
	Descriptor   Descriptor
	ClusterLabel string
}

// FaceImageMatch represents an image where a clustered face was found.
type FaceImageMatch struct {
	Path        string
	FileSize    int64
	ImageWidth  int
	ImageHeight int
	Face        FaceBox
	Score       float32
	FaceCount   int // how many detections in this image matched this cluster
}

// FaceCluster represents a grouped person / unnamed face stack (Picasa "People" model).
type FaceCluster struct {
	ID             int
	Name           string
	IsNamed        bool
	Representative FaceRecord
	Faces          []FaceRecord
	Images         []FaceImageMatch
}

// innerFaceWeights emphasizes inner facial landmarks (eyes, nose, mouth) and
// down-weights corners that are dominated by changing backgrounds across angles.
var innerFaceWeights = [gaborGridDim * gaborGridDim]float64{
	0.5, 0.9, 0.9, 0.5,
	0.8, 1.3, 1.3, 0.8,
	0.8, 1.3, 1.3, 0.8,
	0.5, 1.0, 1.0, 0.5,
}

const mirrorMatchScale = float32(0.94)

// buildPoseVector constructs an inner-face-weighted, multi-scale (4x4 + 2x2 pooled)
// feature vector from a face descriptor, optionally horizontally mirrored so left/right
// head turns and selfie flips can match.
func buildPoseVector(d Descriptor, flip bool) []float64 {
	gLen := len(d.Gabor)
	lLen := len(d.LBP)
	hasGrid := gLen == gaborTotalLen && lLen == lbpTotalLen
	if !hasGrid {
		// Generic fallback for non-standard/synthetic descriptors in tests.
		gW := math.Sqrt(0.60)
		lW := math.Sqrt(0.40)
		v := make([]float64, gLen+lLen)
		for k, x := range d.Gabor {
			v[k] = float64(x) * gW
		}
		for k, x := range d.LBP {
			if x > 0 {
				v[gLen+k] = math.Sqrt(float64(x)) * lW
			}
		}
		return v
	}

	const poolGaborLen = 4 * gaborJetLen
	const poolLBPLen = 4 * lbpNumBins
	dim := gLen + lLen + poolGaborLen + poolLBPLen
	v := make([]float64, dim)

	gBaseW := math.Sqrt(0.60)
	lBaseW := math.Sqrt(0.40)

	for gy := 0; gy < gaborGridDim; gy++ {
		for gx := 0; gx < gaborGridDim; gx++ {
			dstNode := gy*gaborGridDim + gx
			srcGx := gx
			if flip {
				srcGx = (gaborGridDim - 1) - gx
			}
			srcNode := gy*gaborGridDim + srcGx

			gW := innerFaceWeights[dstNode] * gBaseW
			for k := 0; k < gaborJetLen; k++ {
				sk := k
				if flip {
					// Horizontal mirror maps orientation o -> (4 - o) % 4 (0°->0°, 45°->135°, 90°->90°, 135°->45°).
					s := k / gaborOrientations
					o := k % gaborOrientations
					mo := (gaborOrientations - o) % gaborOrientations
					sk = s*gaborOrientations + mo
				}
				v[dstNode*gaborJetLen+k] = float64(d.Gabor[srcNode*gaborJetLen+sk]) * gW
			}

			lW := innerFaceWeights[dstNode] * lBaseW
			for k := 0; k < lbpNumBins; k++ {
				lv := float64(d.LBP[srcNode*lbpNumBins+k])
				if lv > 0 {
					v[gLen+dstNode*lbpNumBins+k] = math.Sqrt(lv) * lW
				}
			}
		}
	}

	// 2x2 coarse spatial pooling tolerates slight yaw/pitch feature shifts (EBGM-style elasticity).
	const poolScale = 0.25 * 1.2
	off := gLen + lLen
	for py := 0; py < 2; py++ {
		for px := 0; px < 2; px++ {
			pNode := py*2 + px
			for k := 0; k < gaborJetLen; k++ {
				var sum float64
				for dy := 0; dy < 2; dy++ {
					for dx := 0; dx < 2; dx++ {
						n := (py*2+dy)*gaborGridDim + (px*2 + dx)
						sum += v[n*gaborJetLen+k]
					}
				}
				v[off+pNode*gaborJetLen+k] = sum * poolScale
			}
			for k := 0; k < lbpNumBins; k++ {
				var sum float64
				for dy := 0; dy < 2; dy++ {
					for dx := 0; dx < 2; dx++ {
						n := (py*2+dy)*gaborGridDim + (px*2 + dx)
						sum += v[gLen+n*lbpNumBins+k]
					}
				}
				v[off+poolGaborLen+pNode*lbpNumBins+k] = sum * poolScale
			}
		}
	}
	return v
}

// buildCenteredVectors builds mean-face-centered, L2-normalized direct and
// horizontally mirrored pose vectors for every face in the collection.
func buildCenteredVectors(records []FaceRecord) (direct, mirrored [][]float32, ok bool) {
	if len(records) < 3 {
		return nil, nil, false
	}
	gLen := len(records[0].Descriptor.Gabor)
	lLen := len(records[0].Descriptor.LBP)
	if gLen+lLen == 0 {
		return nil, nil, false
	}
	for _, r := range records[1:] {
		if len(r.Descriptor.Gabor) != gLen || len(r.Descriptor.LBP) != lLen {
			return nil, nil, false
		}
	}

	dvRaw := make([][]float64, len(records))
	mvRaw := make([][]float64, len(records))
	dvRaw[0] = buildPoseVector(records[0].Descriptor, false)
	mvRaw[0] = buildPoseVector(records[0].Descriptor, true)
	dim := len(dvRaw[0])
	mean := make([]float64, dim)
	for k := 0; k < dim; k++ {
		mean[k] += dvRaw[0][k] + mvRaw[0][k]
	}

	for i := 1; i < len(records); i++ {
		dvRaw[i] = buildPoseVector(records[i].Descriptor, false)
		mvRaw[i] = buildPoseVector(records[i].Descriptor, true)
		for k := 0; k < dim; k++ {
			mean[k] += dvRaw[i][k] + mvRaw[i][k]
		}
	}

	inv2N := 1.0 / float64(2*len(records))
	for k := 0; k < dim; k++ {
		mean[k] *= inv2N
	}

	normalize := func(in [][]float64) [][]float32 {
		out := make([][]float32, len(in))
		for i, v := range in {
			var normSq float64
			for k := 0; k < dim; k++ {
				v[k] -= mean[k]
				normSq += v[k] * v[k]
			}
			var inv float64
			if normSq > 1e-12 {
				inv = 1.0 / math.Sqrt(normSq)
			}
			fv := make([]float32, dim)
			for k := 0; k < dim; k++ {
				fv[k] = float32(v[k] * inv)
			}
			out[i] = fv
		}
		return out
	}

	return normalize(dvRaw), normalize(mvRaw), true
}

func dotCos(a, b []float32) float32 {
	var dot float32
	for i := range a {
		dot += a[i] * b[i]
	}
	return dot
}

// ClusterFaces groups detected face descriptors into person clusters using
// population-mean centered cosine similarity over inner-face-weighted, multi-scale
// (4x4 + 2x2 pooled) pose vectors with horizontal-mirror matching, seed-guarded
// average linkage, and a cannot-link constraint for distinct faces in the same image.
func ClusterFaces(records []FaceRecord, threshold float32) []FaceCluster {
	if len(records) == 0 {
		return nil
	}
	if threshold <= 0 {
		threshold = DefaultClusterThreshold
	}

	// Sort strongest frontal detections first so clean faces seed clusters.
	sorted := make([]FaceRecord, len(records))
	copy(sorted, records)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Box.HasEyes != sorted[j].Box.HasEyes {
			return sorted[i].Box.HasEyes
		}
		if sorted[i].Box.Confidence != sorted[j].Box.Confidence {
			return sorted[i].Box.Confidence > sorted[j].Box.Confidence
		}
		if sorted[i].Path != sorted[j].Path {
			return sorted[i].Path < sorted[j].Path
		}
		return sorted[i].Box.X < sorted[j].Box.X
	})

	direct, mirrored, useCentered := buildCenteredVectors(sorted)
	simBetween := func(i, j int) float32 {
		if i == j {
			return 100.0
		}
		if useCentered {
			s := dotCos(direct[i], direct[j])
			if ms := mirrorMatchScale * dotCos(direct[i], mirrored[j]); ms > s {
				s = ms
			}
			if s <= 0 {
				return 0
			}
			if s >= 1 {
				return 100
			}
			return s * 100
		}
		return Similarity(sorted[i].Descriptor, sorted[j].Descriptor)
	}

	type group struct {
		memberIdxs []int
		paths      map[string]bool
	}
	var groups []group

	for idx, rec := range sorted {
		bestIdx := -1
		bestScore := float32(-1)

		for gi := range groups {
			g := &groups[gi]
			// Cannot-link constraint: distinct non-overlapping faces in the same image
			// are almost always different people.
			if g.paths[rec.Path] {
				continue
			}
			// Avoid chaining: require minimum similarity against the cluster seed
			seedSim := simBetween(idx, g.memberIdxs[0])
			if seedSim < threshold-6.0 {
				continue
			}

			// Average similarity across up to the top 8 members of the cluster
			limit := len(g.memberIdxs)
			if limit > 8 {
				limit = 8
			}
			var sum float32
			for mi := 0; mi < limit; mi++ {
				sum += simBetween(idx, g.memberIdxs[mi])
			}
			avgSim := sum / float32(limit)
			if avgSim >= threshold && avgSim > bestScore {
				bestScore = avgSim
				bestIdx = gi
			}
		}

		if bestIdx >= 0 {
			groups[bestIdx].memberIdxs = append(groups[bestIdx].memberIdxs, idx)
			groups[bestIdx].paths[rec.Path] = true
		} else {
			groups = append(groups, group{
				memberIdxs: []int{idx},
				paths:      map[string]bool{rec.Path: true},
			})
		}
	}

	clusters := make([]FaceCluster, 0, len(groups))
	for _, g := range groups {
		repIdx := pickRepresentativeIdx(sorted, g.memberIdxs)
		rep := sorted[repIdx]
		members := make([]FaceRecord, len(g.memberIdxs))
		for i, mi := range g.memberIdxs {
			members[i] = sorted[mi]
		}
		images := buildImageMatches(sorted, g.memberIdxs, repIdx, simBetween)
		label, named := pickClusterLabel(members)

		clusters = append(clusters, FaceCluster{
			Name:           label,
			IsNamed:        named,
			Representative: rep,
			Faces:          members,
			Images:         images,
		})
	}

	// Sort clusters by number of distinct images descending, then total faces descending.
	sort.Slice(clusters, func(i, j int) bool {
		if len(clusters[i].Images) != len(clusters[j].Images) {
			return len(clusters[i].Images) > len(clusters[j].Images)
		}
		if len(clusters[i].Faces) != len(clusters[j].Faces) {
			return len(clusters[i].Faces) > len(clusters[j].Faces)
		}
		return clusters[i].Representative.Box.Confidence > clusters[j].Representative.Box.Confidence
	})

	unnamedNum := 1
	for i := range clusters {
		clusters[i].ID = i + 1
		if !clusters[i].IsNamed {
			clusters[i].Name = fmt.Sprintf("Person #%d", unnamedNum)
			unnamedNum++
		}
	}

	return clusters
}

func pickRepresentativeIdx(sorted []FaceRecord, idxs []int) int {
	bestIdx := idxs[0]
	best := sorted[bestIdx]
	for _, idx := range idxs[1:] {
		m := sorted[idx]
		if m.Box.HasEyes != best.Box.HasEyes {
			if m.Box.HasEyes {
				bestIdx = idx
				best = m
			}
			continue
		}
		scoreM := m.Box.Confidence * float32(m.Box.W*m.Box.H)
		scoreB := best.Box.Confidence * float32(best.Box.W*best.Box.H)
		if scoreM > scoreB {
			bestIdx = idx
			best = m
		}
	}
	return bestIdx
}

func pickClusterLabel(members []FaceRecord) (string, bool) {
	counts := make(map[string]int)
	for _, m := range members {
		if m.ClusterLabel != "" {
			counts[m.ClusterLabel]++
		}
	}
	if len(counts) == 0 {
		return "", false
	}
	var bestLabel string
	var bestCount int
	for lbl, cnt := range counts {
		if cnt > bestCount || (cnt == bestCount && lbl < bestLabel) {
			bestLabel = lbl
			bestCount = cnt
		}
	}
	return bestLabel, true
}

func buildImageMatches(sorted []FaceRecord, idxs []int, repIdx int, simFn func(i, j int) float32) []FaceImageMatch {
	byPath := make(map[string]FaceImageMatch)
	for _, idx := range idxs {
		m := sorted[idx]
		sim := simFn(idx, repIdx)
		existing, ok := byPath[m.Path]
		if !ok {
			byPath[m.Path] = FaceImageMatch{
				Path:        m.Path,
				FileSize:    m.FileSize,
				ImageWidth:  m.ImageWidth,
				ImageHeight: m.ImageHeight,
				Face:        m.Box,
				Score:       sim,
				FaceCount:   1,
			}
			continue
		}
		existing.FaceCount++
		if sim > existing.Score {
			existing.Score = sim
			existing.Face = m.Box
		}
		byPath[m.Path] = existing
	}

	out := make([]FaceImageMatch, 0, len(byPath))
	for _, im := range byPath {
		out = append(out, im)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Path < out[j].Path
	})
	return out
}
