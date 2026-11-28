package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"similar-images/pkg/search"
)

const timelineDefaultPageSize = 24

func (a *DesktopApp) setTimelineDir(p string) {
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
		a.timelineDir = p
	}
	if a.win != nil {
		a.win.Update(updateFn)
	} else {
		updateFn()
	}
}

func (a *DesktopApp) pickTimelineDir() {
	defPath := a.timelineDir
	if defPath == "" {
		defPath = a.searchDir
	}
	if defPath == "" {
		defPath = a.getLastBrowsedDir()
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:       "Choose Target Directory for Timeline View",
		Directory:   true,
		DefaultPath: defPath,
	})
	if err == nil && len(paths) > 0 {
		a.setTimelineDir(paths[0])
	}
}

func (a *DesktopApp) isGroupExpanded(key string) bool {
	return a.timelineExpanded[key]
}

func (a *DesktopApp) toggleGroupExpanded(grp search.TimelineGroup) {
	newVal := !a.timelineExpanded[grp.Key]
	a.timelineExpanded[grp.Key] = newVal
	if newVal {
		limit := a.getGroupLimit(grp.Key)
		count := len(grp.Items)
		if count > limit {
			count = limit
		}
		if count > 0 {
			go a.preloadTimelineItems(grp.Items[:count])
		}
	}
}

func (a *DesktopApp) expandAllGroups() {
	var toPreload []search.TimelineItem
	for _, grp := range a.timelineGroups {
		a.timelineExpanded[grp.Key] = true
		limit := a.getGroupLimit(grp.Key)
		count := len(grp.Items)
		if count > limit {
			count = limit
		}
		toPreload = append(toPreload, grp.Items[:count]...)
	}
	if len(toPreload) > 0 {
		go a.preloadTimelineItems(toPreload)
	}
}

func (a *DesktopApp) collapseAllGroups() {
	a.timelineExpanded = make(map[string]bool)
}

func (a *DesktopApp) getGroupLimit(key string) int {
	if lim, ok := a.timelinePageLimit[key]; ok && lim > 0 {
		return lim
	}
	return timelineDefaultPageSize
}

func (a *DesktopApp) showMoreGroupItems(grp search.TimelineGroup) {
	curr := a.getGroupLimit(grp.Key)
	next := curr + timelineDefaultPageSize
	a.timelinePageLimit[grp.Key] = next
	total := len(grp.Items)
	if curr < total {
		end := next
		if end > total {
			end = total
		}
		go a.preloadTimelineItems(grp.Items[curr:end])
	}
}

func (a *DesktopApp) showAllGroupItems(grp search.TimelineGroup) {
	curr := a.getGroupLimit(grp.Key)
	total := len(grp.Items)
	a.timelinePageLimit[grp.Key] = total
	if curr < total {
		go a.preloadTimelineItems(grp.Items[curr:])
	}
}

func (a *DesktopApp) executeTimeline() {
	dir := expandPath(strings.TrimSpace(a.timelineDir))
	if dir == "" {
		updateFn := func() {
			a.timelineStatus = "Please specify a target directory first."
		}
		if a.win != nil {
			a.win.Update(updateFn)
		} else {
			updateFn()
		}
		return
	}

	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		updateFn := func() {
			a.timelineStatus = fmt.Sprintf("Directory not found: %s", dir)
		}
		if a.win != nil {
			a.win.Update(updateFn)
		} else {
			updateFn()
		}
		return
	}

	a.thumbMu.Lock()
	if a.timelineThumbCancel != nil {
		a.timelineThumbCancel()
		a.timelineThumbCancel = nil
	}
	a.thumbMu.Unlock()

	updateStart := func() {
		a.timelineRunning = true
		a.timelineStatus = "Scanning image files and extracting capture timestamps..."
		a.timelineGroups = nil
		a.timelineTotalItems = 0
		a.timelineExpanded = make(map[string]bool)
		a.timelinePageLimit = make(map[string]int)
	}
	if a.win != nil {
		a.win.Update(updateStart)
	} else {
		updateStart()
	}

	start := time.Now()
	recursive := a.timelineRecursive
	newestFirst := a.timelineSortDesc

	groups, total, err := search.ScanTimeline(dir, recursive, newestFirst)
	elapsed := time.Since(start)

	updateEnd := func() {
		a.timelineRunning = false
		if err != nil {
			a.timelineStatus = fmt.Sprintf("Scan error: %v", err)
			return
		}
		a.timelineGroups = groups
		a.timelineTotalItems = total
		a.timelineStatus = fmt.Sprintf("Scanned %d images across %d timeline groups in %s", total, len(groups), elapsed.Round(time.Millisecond))

		// Expand the first (most recent) group by default to avoid disk I/O on older history
		a.timelineExpanded = make(map[string]bool)
		a.timelinePageLimit = make(map[string]int)
		if len(groups) > 0 {
			a.timelineExpanded[groups[0].Key] = true
		}
	}

	if a.win != nil {
		a.win.Update(updateEnd)
	} else {
		updateEnd()
	}

	// Preload thumbnails only for the first expanded group up to its page limit
	if len(groups) > 0 {
		lim := timelineDefaultPageSize
		if len(groups[0].Items) < lim {
			lim = len(groups[0].Items)
		}
		if lim > 0 {
			go a.preloadTimelineItems(groups[0].Items[:lim])
		}
	}
}

func (a *DesktopApp) preloadTimelineItems(items []search.TimelineItem) {
	for _, it := range items {
		p := it.Path
		a.thumbMu.RLock()
		_, exists := a.timelineThumbs[p]
		a.thumbMu.RUnlock()
		if exists {
			continue
		}

		img, _, err := search.OpenImage(p)
		if err != nil {
			continue
		}
		thumbImg := search.CreateThumbnail(img, 240)
		bm := ui.NewBitmap(thumbImg)

		a.thumbMu.Lock()
		a.timelineThumbs[p] = bm
		a.thumbMu.Unlock()

		if a.win != nil {
			a.win.Update(func() {})
		}
	}
}

func (a *DesktopApp) viewTimelineTab(c *ui.Context) {
	t := c.Theme()

	ui.Column(c).Fill().Gap(14).Children(func() {
		// Target Directory Selector Card
		timelineCard := ui.Column(c).Padding(14).Radius(8).Background(t.Surface).Border(1, t.Border).Gap(12)
		if dropped := timelineCard.DroppedFiles(); len(dropped) > 0 {
			a.setTimelineDir(dropped[0])
		}
		timelineDragging := timelineCard.FileDragOver()
		if timelineDragging {
			var dragBg ui.Color
			if t.Dark {
				dragBg = ui.Hex("#052e16")
			} else {
				dragBg = ui.Hex("#f0fdf4")
			}
			timelineCard.Border(2, ui.Hex("#16a34a")).Background(dragBg)
		}
		timelineCard.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Column(c).Gap(2).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Text(c, "Photo Timeline Organizer").FontSize(15).Bold().TextColor(t.Text)
						if timelineDragging {
							ui.Text(c, "• Drop Folder Here!").FontSize(12).Bold().TextColor(ui.Hex("#16a34a"))
						}
					})
					ui.Text(c, "Explore image collections chronologically grouped by month and year with on-demand thumbnail loading.").FontSize(11).TextColor(t.TextMuted)
				})
				if ui.Button(c, "Choose Directory...").Clicked() {
					go a.pickTimelineDir()
				}
			})

			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.TextInput(c, &a.timelineDir).Placeholder("Type or paste target directory path (e.g. ~/Pictures)...").Grow(1)
			})

			dirTrim := strings.TrimSpace(a.timelineDir)
			if dirTrim == "" {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "💡 Key in directory path above, click Choose Directory, or drag & drop folder here").FontSize(11).TextColor(t.TextMuted)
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
						ui.Text(c, "⚠️").FontSize(12)
						ui.Text(c, "Directory not found: "+resolved).FontSize(11).TextColor(ui.Hex("#ef4444"))
					})
				}
			}

			// Timeline Controls
			ui.Row(c).AlignItems(ui.Center).Gap(16).Children(func() {
				ui.Checkbox(c, &a.timelineRecursive, "Recursive Subdirectories")
				ui.Checkbox(c, &a.timelineSortDesc, "Newest First")

				ui.Row(c).Grow(1) // Spacer

				btn := ui.PrimaryButton(c, "Scan Timeline")
				if a.timelineRunning {
					btn.Disabled(true)
				} else if btn.Clicked() {
					go a.executeTimeline()
				}
			})

			if a.timelineStatus != "" {
				ui.Row(c).PaddingX(8).PaddingY(4).Radius(4).Background(t.Background).Children(func() {
					ui.Text(c, a.timelineStatus).FontSize(11).TextColor(t.TextMuted)
				})
			}
		})

		// Timeline Output
		if len(a.timelineGroups) == 0 && a.timelineStatus != "" && !a.timelineRunning {
			ui.Column(c).Padding(32).Radius(8).Background(t.Surface).Border(1, t.Border).AlignItems(ui.Center).Justify(ui.Center).Gap(8).Children(func() {
				ui.Text(c, "📅 No Photos Found").Bold().FontSize(14).TextColor(t.Text)
				ui.Text(c, "No supported image files were found in the selected directory.").FontSize(12).TextColor(t.TextMuted)
			})
		} else if len(a.timelineGroups) > 0 {
			// Timeline Overview Header with Expand/Collapse Controls
			ui.Row(c).Padding(10).Radius(6).Background(t.Surface).Border(1, t.Border).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, fmt.Sprintf("📅 Total %d photos across %d timeline periods", a.timelineTotalItems, len(a.timelineGroups))).Bold().FontSize(13).TextColor(t.Text)
				})
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					if ui.Button(c, "Expand All").Height(22).Clicked() {
						a.expandAllGroups()
					}
					if ui.Button(c, "Collapse All").Height(22).Clicked() {
						a.collapseAllGroups()
					}
					ui.Text(c, fmt.Sprintf("%s → %s", a.timelineGroups[len(a.timelineGroups)-1].Title, a.timelineGroups[0].Title)).FontSize(11).TextColor(t.TextMuted)
				})
			})

			// Render each timeline group
			for _, grp := range a.timelineGroups {
				g := grp
				expanded := a.isGroupExpanded(g.Key)

				ui.Column(c).Radius(8).Background(t.Surface).Border(1, t.Border).Padding(12).Gap(10).Children(func() {
					// Group Title & Expand/Collapse Toggle
					ui.Row(c).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						toggleLabel := "▶"
						if expanded {
							toggleLabel = "▼"
						}
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							if ui.Button(c, toggleLabel).Height(24).Width(24).Clicked() {
								a.toggleGroupExpanded(g)
							}
							ui.Text(c, "🗓").FontSize(14)
							ui.Text(c, g.Title).Bold().FontSize(14).TextColor(t.Text)
						})
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Row(c).PaddingX(8).PaddingY(2).Radius(12).Background(t.Background).Border(1, t.Border).Children(func() {
								ui.Text(c, fmt.Sprintf("%d photos", len(g.Items))).FontSize(11).Bold().TextColor(t.Accent)
							})
						})
					})

					// Only render image cards if this month group is expanded (saves immense disk I/O)
					if expanded {
						limit := a.getGroupLimit(g.Key)
						displayCount := len(g.Items)
						if displayCount > limit {
							displayCount = limit
						}
						visibleItems := g.Items[:displayCount]

						// Image Cards Grid
						ui.Row(c).Wrap().Gap(10).Children(func() {
							for _, itm := range visibleItems {
								it := itm
								ui.Column(c).Width(170).Radius(6).Background(t.Background).Border(1, t.Border).Gap(0).Children(func() {
									// Thumbnail
									a.thumbMu.RLock()
									thumb := a.timelineThumbs[it.Path]
									a.thumbMu.RUnlock()

									ui.Row(c).Width(170).Height(115).Radius(6, 6, 0, 0).Background(t.SurfaceHover).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
										if thumb != nil {
											ui.Image(c, thumb).Width(170).Height(115).Fit(ui.Cover)
										} else {
											ui.Text(c, "🖼").FontSize(20)
										}
									})

									// Card details
									ui.Column(c).Padding(6).Gap(3).Children(func() {
										ui.Text(c, filepath.Base(it.Path)).Bold().FontSize(11).TextColor(t.Text)
										dateStr := it.Date.Format("2006-01-02 15:04")
										ui.Text(c, dateStr).FontSize(10).TextColor(t.TextMuted)
										ui.Text(c, search.FormatBytes(it.FileSize)).FontSize(10).TextColor(t.TextMuted)

										// Action buttons
										ui.Row(c).Gap(4).PaddingY(2).Children(func() {
											if ui.Button(c, "⛶").Grow(1).Height(20).Tooltip("Full View").Clicked() {
												a.openFullView(it.Path)
											}
											pivotBtn := ui.Button(c, "🔍").Grow(1).Height(20).Tooltip("Search Similar Photos")
											if a.searchRunning {
												pivotBtn.Disabled(true)
											} else if pivotBtn.Clicked() {
												a.pivotToCandidate(it.Path)
											}
											if ui.Button(c, "📂").Grow(1).Height(20).Tooltip("Show in File Manager").Clicked() {
												a.showInFileFinder(it.Path)
											}
										})
									})
								})
							}
						})

						// Group Pagination Bar (if items exceed current page limit)
						if len(g.Items) > displayCount {
							ui.Row(c).Padding(8).Radius(6).Background(t.Background).Border(1, t.Border).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
								ui.Text(c, fmt.Sprintf("Showing %d of %d photos in %s", displayCount, len(g.Items), g.Title)).FontSize(11).TextColor(t.TextMuted)
								ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
									moreBtnText := fmt.Sprintf("Show More (+%d)", timelineDefaultPageSize)
									if ui.Button(c, moreBtnText).Height(24).Clicked() {
										a.showMoreGroupItems(g)
									}
									if ui.Button(c, "Show All").Height(24).Clicked() {
										a.showAllGroupItems(g)
									}
								})
							})
						}
					}
				})
			}
		}
	})
}
