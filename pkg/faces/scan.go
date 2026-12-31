package faces

import (
	"context"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"similar-images/pkg/cache"
	"similar-images/pkg/search"
)

// DefaultClusterThreshold is the default centered-cosine similarity cutoff (0..100) for grouping faces.
const DefaultClusterThreshold = float32(46.0)

// CurrentDetectorVersion bumps whenever detection/NMS/filtering rules change
// so stale cached face_scans entries are automatically re-scanned once.
const CurrentDetectorVersion = 2

// ScanOptions configures directory face scanning and clustering.
type ScanOptions struct {
	TargetDir     string
	Recursive     bool
	Threshold     float32
	MinConfidence float32
	UseCache      bool
	Concurrency   int
}

// FaceReport holds the results and timing/cache telemetry for a directory face scan.
type FaceReport struct {
	TargetDir    string
	TotalImages  int
	CacheHits    int
	NewlyScanned int
	TotalFaces   int
	Threshold    float32
	DurationMs   int64
	AllFaces     []FaceRecord
	Clusters     []FaceCluster
}

// Recluster regroups all discovered faces at a new similarity threshold without re-scanning images.
func (r *FaceReport) Recluster(threshold float32) {
	if r == nil {
		return
	}
	r.Threshold = threshold
	r.Clusters = ClusterFaces(r.AllFaces, threshold)
}

type fileEntry struct {
	path     string
	fileSize int64
	mtime    int64
}

// ScanDirectory discovers images in opts.TargetDir, loads unchanged face scan results from SQLite,
// detects faces and computes Gabor+LBP descriptors for uncached images, persists them, and clusters faces.
func ScanDirectory(
	ctx context.Context,
	opts ScanOptions,
	c *cache.Cache,
	progressFn func(done, total int, phase string),
) (*FaceReport, error) {
	start := time.Now()
	threshold := opts.Threshold
	if threshold <= 0 {
		threshold = DefaultClusterThreshold
	}
	minConf := opts.MinConfidence
	if minConf <= 0 {
		minConf = DefaultMinConfidence
	}
	workers := opts.Concurrency
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	if workers < 1 {
		workers = 1
	}

	paths, err := search.DiscoverCandidatePaths(opts.TargetDir, opts.Recursive)
	if err != nil {
		return nil, err
	}

	report := &FaceReport{
		TargetDir:   opts.TargetDir,
		TotalImages: len(paths),
		Threshold:   threshold,
	}
	if len(paths) == 0 {
		report.DurationMs = time.Since(start).Milliseconds()
		return report, nil
	}

	entries := make([]fileEntry, 0, len(paths))
	allPaths := make([]string, 0, len(paths))
	allSizes := make([]int64, 0, len(paths))
	allMtimes := make([]int64, 0, len(paths))
	sizeByPath := make(map[string]int64, len(paths))

	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		fe := fileEntry{
			path:     p,
			fileSize: fi.Size(),
			mtime:    fi.ModTime().Unix(),
		}
		entries = append(entries, fe)
		allPaths = append(allPaths, fe.path)
		allSizes = append(allSizes, fe.fileSize)
		allMtimes = append(allMtimes, fe.mtime)
		sizeByPath[fe.path] = fe.fileSize
	}

	// Load cached face scans for unchanged files
	var cached map[string]cache.FaceScanRecord
	if opts.UseCache && c != nil && len(allPaths) > 0 {
		cached, _ = c.GetFaceScansBatch(allPaths, allSizes, allMtimes)
	}

	var (
		allFaces []FaceRecord
		toScan   []fileEntry
	)

	for _, fe := range entries {
		if rec, ok := cached[fe.path]; ok && rec.DetectorVersion >= CurrentDetectorVersion {
			decoded := make([]FaceRecord, 0, len(rec.Faces))
			valid := true
			for _, cf := range rec.Faces {
				desc, err := DecodeDescriptor(cf.Descriptor)
				if err != nil {
					valid = false
					break
				}
				decoded = append(decoded, FaceRecord{
					ID:          cf.ID,
					Path:        fe.path,
					ImageWidth:  rec.Width,
					ImageHeight: rec.Height,
					FileSize:    fe.fileSize,
					Box: FaceBox{
						X:          cf.X,
						Y:          cf.Y,
						W:          cf.W,
						H:          cf.H,
						Confidence: cf.Confidence,
						LeftEyeX:   cf.LeftEyeX,
						LeftEyeY:   cf.LeftEyeY,
						RightEyeX:  cf.RightEyeX,
						RightEyeY:  cf.RightEyeY,
						HasEyes:    cf.HasEyes,
					},
					Descriptor:   desc,
					ClusterLabel: cf.ClusterLabel,
				})
			}
			if valid {
				report.CacheHits++
				allFaces = append(allFaces, decoded...)
				continue
			}
		}
		toScan = append(toScan, fe)
	}

	total := len(entries)
	doneCount := int32(report.CacheHits)
	if progressFn != nil {
		progressFn(int(doneCount), total, "loading cache")
	}

	// Scan uncached or changed files concurrently
	if len(toScan) > 0 {
		detector, err := DefaultDetector()
		if err != nil {
			return nil, err
		}

		jobs := make(chan fileEntry, len(toScan))
		for _, fe := range toScan {
			jobs <- fe
		}
		close(jobs)

		var (
			mu        sync.Mutex
			newScans  []cache.FaceScanRecord
			newFaces  []FaceRecord
			wg        sync.WaitGroup
			saveBatch []cache.FaceScanRecord
		)

		flushCache := func(batch []cache.FaceScanRecord) {
			if opts.UseCache && c != nil && len(batch) > 0 {
				_ = c.SaveFaceScansBatch(batch)
			}
		}

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for fe := range jobs {
					select {
					case <-ctx.Done():
						return
					default:
					}

					img, meta, err := search.OpenImage(fe.path)
					if err != nil {
						atomic.AddInt32(&doneCount, 1)
						if progressFn != nil {
							progressFn(int(atomic.LoadInt32(&doneCount)), total, "detecting faces")
						}
						continue
					}

					detected := detector.DetectAndDescribe(img, minConf)
					cachedFaces := make([]cache.CachedFace, len(detected))
					localRecords := make([]FaceRecord, len(detected))
					for i, df := range detected {
						blob := df.Descriptor.Encode()
						cachedFaces[i] = cache.CachedFace{
							CanonicalPath: fe.path,
							X:             df.Box.X,
							Y:             df.Box.Y,
							W:             df.Box.W,
							H:             df.Box.H,
							Confidence:    df.Box.Confidence,
							LeftEyeX:      df.Box.LeftEyeX,
							LeftEyeY:      df.Box.LeftEyeY,
							RightEyeX:     df.Box.RightEyeX,
							RightEyeY:     df.Box.RightEyeY,
							HasEyes:       df.Box.HasEyes,
							Descriptor:    blob,
						}
						localRecords[i] = FaceRecord{
							Path:        fe.path,
							ImageWidth:  meta.Width,
							ImageHeight: meta.Height,
							FileSize:    sizeByPath[fe.path],
							Box:         df.Box,
							Descriptor:  df.Descriptor,
						}
					}

					scanRec := cache.FaceScanRecord{
						CanonicalPath:   fe.path,
						FileSize:        fe.fileSize,
						Mtime:           fe.mtime,
						Width:           meta.Width,
						Height:          meta.Height,
						FaceCount:       len(cachedFaces),
						DetectorVersion: CurrentDetectorVersion,
						ScannedAt:       time.Now().Unix(),
						Faces:           cachedFaces,
					}

					var toFlush []cache.FaceScanRecord
					mu.Lock()
					newScans = append(newScans, scanRec)
					newFaces = append(newFaces, localRecords...)
					saveBatch = append(saveBatch, scanRec)
					if len(saveBatch) >= 20 {
						toFlush = saveBatch
						saveBatch = nil
					}
					mu.Unlock()

					if len(toFlush) > 0 {
						flushCache(toFlush)
					}

					done := atomic.AddInt32(&doneCount, 1)
					if progressFn != nil {
						progressFn(int(done), total, "detecting faces")
					}
				}
			}()
		}
		wg.Wait()

		if len(saveBatch) > 0 {
			flushCache(saveBatch)
		}

		// Reload newly saved face IDs from cache so renaming works immediately on first scan
		if opts.UseCache && c != nil && len(newScans) > 0 {
			nPaths := make([]string, len(newScans))
			nSizes := make([]int64, len(newScans))
			nMtimes := make([]int64, len(newScans))
			for i, s := range newScans {
				nPaths[i] = s.CanonicalPath
				nSizes[i] = s.FileSize
				nMtimes[i] = s.Mtime
			}
			if reloaded, err := c.GetFaceScansBatch(nPaths, nSizes, nMtimes); err == nil {
				idMap := make(map[string][]int64, len(reloaded))
				for p, rec := range reloaded {
					ids := make([]int64, len(rec.Faces))
					for i, f := range rec.Faces {
						ids[i] = f.ID
					}
					idMap[p] = ids
				}
				seenPerPath := make(map[string]int, len(reloaded))
				for i := range newFaces {
					p := newFaces[i].Path
					idx := seenPerPath[p]
					if ids := idMap[p]; idx < len(ids) {
						newFaces[i].ID = ids[idx]
					}
					seenPerPath[p] = idx + 1
				}
			}
		}

		report.NewlyScanned = len(newScans)
		allFaces = append(allFaces, newFaces...)
	}

	report.AllFaces = allFaces
	report.TotalFaces = len(allFaces)
	report.Clusters = ClusterFaces(allFaces, threshold)
	report.DurationMs = time.Since(start).Milliseconds()

	if progressFn != nil {
		progressFn(total, total, "done")
	}
	return report, nil
}
