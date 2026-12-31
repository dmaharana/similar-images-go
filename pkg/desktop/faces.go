package desktop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"similar-images/pkg/faces"
	"similar-images/pkg/search"
)

func faceCropKey(path string, box faces.FaceBox) string {
	return fmt.Sprintf("%s#%d,%d,%d,%d", path, box.X, box.Y, box.W, box.H)
}

func (a *DesktopApp) setFacesDir(p string) {
	p = expandPath(p)
	if p == "" {
		return
	}
	st, err := os.Stat(p)
	if err == nil && !st.IsDir() {
		p = filepath.Dir(p)
	}
	a.mu.Lock()
	a.lastBrowsedDir = p
	a.mu.Unlock()
	updateFn := func() {
		a.facesDir = p
	}
	if a.win != nil {
		a.win.Update(updateFn)
	} else {
		updateFn()
	}
}

func (a *DesktopApp) pickFacesDir() {
	defPath := a.facesDir
	if defPath == "" {
		defPath = a.searchDir
	}
	if defPath == "" {
		defPath = a.getLastBrowsedDir()
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:       "Choose Target Directory for Face Identification",
		Directory:   true,
		DefaultPath: defPath,
	})
	if err == nil && len(paths) > 0 {
		a.setFacesDir(paths[0])
	}
}

func (a *DesktopApp) executeFacesScan() {
	dir := expandPath(strings.TrimSpace(a.facesDir))
	if dir == "" {
		a.setFacesStatus("Please specify a target directory first.")
		return
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		a.setFacesStatus(fmt.Sprintf("Directory not found: %s", dir))
		return
	}

	updateStart := func() {
		a.facesRunning = true
		a.facesStatus = "Scanning directory for faces..."
		a.facesReport = nil
		a.selectedFaceID = 0
		a.faceRenameInput = ""
	}
	if a.win != nil {
		a.win.Update(updateStart)
	} else {
		updateStart()
	}

	opts := faces.ScanOptions{
		TargetDir: dir,
		Recursive: a.facesRecursive,
		Threshold: float32(a.facesThreshold),
		UseCache:  a.cache != nil,
	}

	var lastProgress time.Time
	report, err := faces.ScanDirectory(context.Background(), opts, a.cache, func(done, total int, phase string) {
		if a.win == nil || total <= 0 {
			return
		}
		if done == total || time.Since(lastProgress) > 120*time.Millisecond {
			lastProgress = time.Now()
			msg := fmt.Sprintf("%s: %d/%d images...", phase, done, total)
			a.win.Update(func() {
				a.facesStatus = msg
			})
		}
	})

	updateEnd := func() {
		a.facesRunning = false
		if err != nil {
			a.facesStatus = fmt.Sprintf("Face scan error: %v", err)
			return
		}
		a.facesReport = report
		a.facesLastThreshold = a.facesThreshold
		a.facesStatus = fmt.Sprintf(
			"Scanned %d images (%d cached, %d new). Found %d face(s) in %d group(s) in %dms.",
			report.TotalImages, report.CacheHits, report.NewlyScanned,
			report.TotalFaces, len(report.Clusters), report.DurationMs,
		)
	}
	if a.win != nil {
		a.win.Update(updateEnd)
		a.refreshCacheStats()
	} else {
		updateEnd()
	}

	if report != nil && len(report.Clusters) > 0 {
		go a.preloadFaceCrops(report.Clusters)
	}
}

func (a *DesktopApp) setFacesStatus(msg string) {
	if a.win != nil {
		a.win.Update(func() {
			a.facesStatus = msg
		})
	} else {
		a.facesStatus = msg
	}
}

func (a *DesktopApp) reclusterFaces() {
	if a.facesReport == nil {
		return
	}
	a.facesReport.Recluster(float32(a.facesThreshold))
	a.facesLastThreshold = a.facesThreshold
	a.selectedFaceID = 0
	a.faceRenameInput = ""
	a.facesStatus = fmt.Sprintf(
		"Regrouped %d face(s) into %d group(s) at %.0f%% similarity.",
		a.facesReport.TotalFaces, len(a.facesReport.Clusters), a.facesThreshold,
	)
	if len(a.facesReport.Clusters) > 0 {
		go a.preloadFaceCrops(a.facesReport.Clusters)
	}
}

func (a *DesktopApp) selectFaceCluster(cl faces.FaceCluster) {
	a.selectedFaceID = cl.ID
	a.faceRenameInput = cl.Name
	go a.preloadFaceImages(cl.Images)
}

func (a *DesktopApp) getSelectedFaceCluster() *faces.FaceCluster {
	if a.facesReport == nil || a.selectedFaceID <= 0 {
		return nil
	}
	for i := range a.facesReport.Clusters {
		if a.facesReport.Clusters[i].ID == a.selectedFaceID {
			return &a.facesReport.Clusters[i]
		}
	}
	return nil
}

func (a *DesktopApp) saveSelectedFaceName() {
	cl := a.getSelectedFaceCluster()
	if cl == nil {
		return
	}
	name := strings.TrimSpace(a.faceRenameInput)
	if name == "" {
		return
	}
	var ids []int64
	for i := range cl.Faces {
		cl.Faces[i].ClusterLabel = name
		if cl.Faces[i].ID > 0 {
			ids = append(ids, cl.Faces[i].ID)
		}
	}
	// Also update AllFaces so reclustering retains the label
	if a.facesReport != nil {
		idSet := make(map[int64]bool, len(ids))
		for _, id := range ids {
			idSet[id] = true
		}
		for i := range a.facesReport.AllFaces {
			if idSet[a.facesReport.AllFaces[i].ID] {
				a.facesReport.AllFaces[i].ClusterLabel = name
			}
		}
	}
	cl.Name = name
	cl.IsNamed = true
	if a.cache != nil && len(ids) > 0 {
		_ = a.cache.UpdateFaceLabels(ids, name)
	}
	a.facesStatus = fmt.Sprintf("Saved label %q for %d face instance(s).", name, len(cl.Faces))
}

func (a *DesktopApp) preloadFaceCrops(clusters []faces.FaceCluster) {
	for _, cl := range clusters {
		rep := cl.Representative
		key := faceCropKey(rep.Path, rep.Box)
		a.thumbMu.RLock()
		_, exists := a.faceCropThumbs[key]
		a.thumbMu.RUnlock()
		if exists {
			continue
		}

		img, _, err := search.OpenImage(rep.Path)
		if err != nil {
			continue
		}
		crop := faces.CreateFaceCrop(img, rep.Box, 160)
		bm := ui.NewBitmap(crop)

		a.thumbMu.Lock()
		a.faceCropThumbs[key] = bm
		a.thumbMu.Unlock()

		if a.win != nil {
			a.win.Update(func() {})
		}
	}
}

func (a *DesktopApp) preloadFaceImages(images []faces.FaceImageMatch) {
	for _, im := range images {
		p := im.Path
		a.thumbMu.RLock()
		_, exists := a.faceImageThumbs[p]
		a.thumbMu.RUnlock()
		if exists {
			continue
		}

		img, _, err := search.OpenImage(p)
		if err != nil {
			continue
		}
		thumb := search.CreateThumbnail(img, 260)
		bm := ui.NewBitmap(thumb)

		a.thumbMu.Lock()
		a.faceImageThumbs[p] = bm
		a.thumbMu.Unlock()

		if a.win != nil {
			a.win.Update(func() {})
		}
	}
}

func (a *DesktopApp) faceCandidates() []string {
	cl := a.getSelectedFaceCluster()
	if cl == nil {
		return nil
	}
	paths := make([]string, len(cl.Images))
	for i, im := range cl.Images {
		paths[i] = im.Path
	}
	return paths
}

func (a *DesktopApp) viewFacesTab(c *ui.Context) {
	t := c.Theme()

	ui.Column(c).Fill().Gap(14).Children(func() {
		// Target Directory & Controls Card
		facesCard := ui.Column(c).Padding(14).Radius(8).Background(t.Surface).Border(1, t.Border).Gap(12)
		if dropped := facesCard.DroppedFiles(); len(dropped) > 0 {
			a.setFacesDir(dropped[0])
		}
		if facesCard.FileDragOver() {
			var dragBg ui.Color
			if t.Dark {
				dragBg = ui.Hex("#052e16")
			} else {
				dragBg = ui.Hex("#f0fdf4")
			}
			facesCard.Border(2, ui.Hex("#16a34a")).Background(dragBg)
		}
		facesCard.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Column(c).Gap(2).Children(func() {
					ui.Text(c, "Face Identification (Picasa / Neven-Gabor Pipeline)").FontSize(15).Bold().TextColor(t.Text)
					ui.Text(c, "Detects faces with PICO + eye alignment, matches with Gabor jets and spatial LBP, and caches descriptors in SQLite.").FontSize(11).TextColor(t.TextMuted)
				})
				if ui.Button(c, "Choose Directory...").Clicked() {
					go a.pickFacesDir()
				}
			})

			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.TextInput(c, &a.facesDir).Placeholder("Type or paste directory path (e.g. ~/Pictures)...").Grow(1)
			})

			dirTrim := strings.TrimSpace(a.facesDir)
			if dirTrim == "" {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "Key in directory path above, click Choose Directory, or drag & drop folder here").FontSize(11).TextColor(t.TextMuted)
				})
			} else {
				resolved := expandPath(dirTrim)
				st, err := os.Stat(resolved)
				if err == nil && st.IsDir() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "✓").Bold().FontSize(12).TextColor(ui.Hex("#16a34a"))
						ui.Text(c, "Ready:").Bold().FontSize(11).TextColor(ui.Hex("#16a34a"))
						ui.Text(c, resolved).FontSize(11).TextColor(t.Text)
					})
				} else {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "Directory not found: "+resolved).FontSize(11).TextColor(ui.Hex("#ef4444"))
					})
				}
			}

			ui.Row(c).AlignItems(ui.Center).Gap(14).Children(func() {
				ui.Text(c, fmt.Sprintf("Match Cutoff: %.0f%%", a.facesThreshold)).Bold().FontSize(12).TextColor(t.Text)
				ui.Slider(c, &a.facesThreshold, 25.0, 95.0).Width(130)

				if a.facesReport != nil && a.facesThreshold != a.facesLastThreshold {
					if ui.Button(c, "Regroup").Height(24).Clicked() {
						a.reclusterFaces()
					}
				}

				ui.Checkbox(c, &a.facesRecursive, "Recursive")

				ui.Row(c).Grow(1)

				btn := ui.PrimaryButton(c, "Scan Faces")
				if a.facesRunning {
					btn.Disabled(true)
				} else if btn.Clicked() {
					go a.executeFacesScan()
				}
			})

			if a.facesStatus != "" {
				ui.Row(c).PaddingX(8).PaddingY(4).Radius(4).Background(t.Background).Children(func() {
					ui.Text(c, a.facesStatus).FontSize(11).TextColor(t.TextMuted)
				})
			}
		})

		if a.facesReport == nil {
			return
		}

		// Selected face detail view: list all images where the face was found
		if selected := a.getSelectedFaceCluster(); selected != nil {
			cl := *selected
			a.viewSelectedFaceImages(c, cl)
			return
		}

		// Empty state when no faces were detected
		if len(a.facesReport.Clusters) == 0 {
			ui.Column(c).Padding(32).Radius(8).Background(t.Surface).Border(1, t.Border).AlignItems(ui.Center).Justify(ui.Center).Gap(8).Children(func() {
				ui.Text(c, "No Faces Found").Bold().FontSize(14).TextColor(t.Text)
				ui.Text(c, "No frontal faces were detected in the scanned images.").FontSize(12).TextColor(t.TextMuted)
			})
			return
		}

		// Overview header
		ui.Row(c).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, fmt.Sprintf("Discovered %d face group(s) across %d image(s). Click a face to list all images where it appears.",
				len(a.facesReport.Clusters), a.facesReport.TotalImages)).Bold().FontSize(13).TextColor(t.Text)
		})

		// People / Faces Grid
		ui.Row(c).Wrap().Gap(14).Children(func() {
			for _, clusterItem := range a.facesReport.Clusters {
				cl := clusterItem
				cropKey := faceCropKey(cl.Representative.Path, cl.Representative.Box)
				a.thumbMu.RLock()
				cropThumb := a.faceCropThumbs[cropKey]
				a.thumbMu.RUnlock()

				card := ui.Column(c).Width(158).Radius(8).Background(t.Surface).Border(1, t.Border).Padding(8).Gap(6).AlignItems(ui.Center)
				if card.Hovered() {
					card.Background(t.SurfaceHover).Border(1, t.Accent)
				}
				if card.Clicked() {
					a.selectFaceCluster(cl)
				}
				card.Children(func() {
					ui.Row(c).Size(140, 140).Radius(6).Background(t.Background).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
						if cropThumb != nil {
							ui.Image(c, cropThumb).Size(140, 140).Radius(6).Fit(ui.Cover)
						} else {
							ui.Text(c, "Loading...").FontSize(11).TextColor(t.TextMuted)
						}
					})
					ui.Text(c, cl.Name).Bold().FontSize(12).TextColor(t.Text)
					countLabel := fmt.Sprintf("%d image", len(cl.Images))
					if len(cl.Images) != 1 {
						countLabel += "s"
					}
					if len(cl.Faces) > len(cl.Images) {
						countLabel += fmt.Sprintf(" (%d faces)", len(cl.Faces))
					}
					ui.Text(c, countLabel).FontSize(11).TextColor(t.TextMuted)
				})
			}
		})
	})
}

func (a *DesktopApp) viewSelectedFaceImages(c *ui.Context, cl faces.FaceCluster) {
	t := c.Theme()

	// Header with Back button, avatar, rename input, and summary
	ui.Row(c).Padding(12).Radius(8).Background(t.Surface).Border(1, t.Border).AlignItems(ui.Center).Gap(12).Children(func() {
		if ui.Button(c, "← Back to Faces").Clicked() {
			a.selectedFaceID = 0
			a.faceRenameInput = ""
		}

		cropKey := faceCropKey(cl.Representative.Path, cl.Representative.Box)
		a.thumbMu.RLock()
		cropThumb := a.faceCropThumbs[cropKey]
		a.thumbMu.RUnlock()

		ui.Row(c).Size(52, 52).Radius(6).Background(t.Background).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if cropThumb != nil {
				ui.Image(c, cropThumb).Size(52, 52).Radius(6).Fit(ui.Cover)
			} else {
				ui.Text(c, "👤").FontSize(22)
			}
		})

		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, cl.Name).Bold().FontSize(15).TextColor(t.Text)
			ui.Text(c, fmt.Sprintf("Found in %d image(s) (%d detection(s))", len(cl.Images), len(cl.Faces))).FontSize(11).TextColor(t.TextMuted)
		})

		ui.Row(c).Grow(1)

		ui.TextInput(c, &a.faceRenameInput).Placeholder("Name this person...").Width(160)
		if ui.Button(c, "Save Name").Clicked() {
			a.saveSelectedFaceName()
		}
	})

	// Matching Images Grid
	ui.Row(c).Wrap().Gap(14).Children(func() {
		for _, matchItem := range cl.Images {
			im := matchItem
			a.thumbMu.RLock()
			thumb := a.faceImageThumbs[im.Path]
			a.thumbMu.RUnlock()

			ui.Column(c).Width(240).Radius(8).Background(t.Surface).Border(1, t.Border).Gap(0).Children(func() {
				ui.Row(c).Width(240).Height(150).Radius(8, 8, 0, 0).Background(t.Background).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					if thumb != nil {
						ui.Image(c, thumb).Width(240).Height(150).Fit(ui.Cover)
					} else {
						ui.Text(c, "Loading preview...").FontSize(11).TextColor(t.TextMuted)
					}
				})

				ui.Column(c).Padding(10).Gap(5).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						bStyle := a.getScoreBadgeStyle(im.Score, t.Dark)
						ui.Row(c).PaddingX(6).PaddingY(2).Radius(4).Background(bStyle.Bg).Border(1, bStyle.Border).Children(func() {
							ui.Text(c, fmt.Sprintf("%.1f%%", im.Score)).Bold().FontSize(11).TextColor(bStyle.Text)
						})
						ui.Row(c).Grow(1)
						if im.ImageWidth > 0 && im.ImageHeight > 0 {
							ui.Text(c, fmt.Sprintf("%dx%d", im.ImageWidth, im.ImageHeight)).FontSize(11).TextColor(t.TextMuted)
						}
					})
					ui.Text(c, filepath.Base(im.Path)).Bold().FontSize(12).TextColor(t.Text)
					ui.Text(c, search.FormatBytes(im.FileSize)).FontSize(11).TextColor(t.TextMuted)
					ui.Text(c, im.Path).FontSize(10).TextColor(t.TextMuted)

					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						if ui.Button(c, "⛶").Grow(1).Tooltip("Full View").Clicked() {
							a.openFullView(im.Path)
						}
						pivotBtn := ui.Button(c, "🔍").Grow(1).Tooltip("Search Similar")
						if a.searchRunning {
							pivotBtn.Disabled(true)
						} else if pivotBtn.Clicked() {
							a.pivotToCandidate(im.Path)
						}
						if ui.Button(c, "📂").Grow(1).Tooltip("Show in Finder").Clicked() {
							a.showInFileFinder(im.Path)
						}
					})
				})
			})
		}
	})
}
