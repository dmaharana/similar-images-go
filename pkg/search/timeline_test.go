package search

import (
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanTimeline(t *testing.T) {
	tempDir := t.TempDir()

	t1 := time.Date(2023, time.March, 15, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2023, time.March, 20, 14, 0, 0, 0, time.UTC)
	t3 := time.Date(2024, time.June, 5, 8, 30, 0, 0, time.UTC)

	img1 := filepath.Join(tempDir, "img1.png")
	img2 := filepath.Join(tempDir, "img2.png")
	img3 := filepath.Join(tempDir, "img3.png")

	clr := color.RGBA{R: 100, G: 150, B: 200, A: 255}
	if err := createTestPNG(img1, 10, 10, clr); err != nil {
		t.Fatalf("createTestPNG failed: %v", err)
	}
	if err := createTestPNG(img2, 10, 10, clr); err != nil {
		t.Fatalf("createTestPNG failed: %v", err)
	}
	if err := createTestPNG(img3, 10, 10, clr); err != nil {
		t.Fatalf("createTestPNG failed: %v", err)
	}

	_ = os.Chtimes(img1, t1, t1)
	_ = os.Chtimes(img2, t2, t2)
	_ = os.Chtimes(img3, t3, t3)

	// Scan newest first
	groups, total, err := ScanTimeline(tempDir, false, true)
	if err != nil {
		t.Fatalf("ScanTimeline failed: %v", err)
	}
	if total != 3 {
		t.Errorf("Expected 3 items, got %d", total)
	}
	if len(groups) != 2 {
		t.Fatalf("Expected 2 groups, got %d", len(groups))
	}

	// First group should be June 2024
	if groups[0].Key != "2024-06" || len(groups[0].Items) != 1 {
		t.Errorf("Expected first group 2024-06 with 1 item, got %s with %d items", groups[0].Key, len(groups[0].Items))
	}
	// Second group should be March 2023 with 2 items
	if groups[1].Key != "2023-03" || len(groups[1].Items) != 2 {
		t.Errorf("Expected second group 2023-03 with 2 items, got %s with %d items", groups[1].Key, len(groups[1].Items))
	}
	// Within March 2023, newest item (img2) should come first
	if groups[1].Items[0].Path != img2 {
		t.Errorf("Expected img2 to be first in March 2023 group, got %s", groups[1].Items[0].Path)
	}

	// Scan oldest first
	groupsAsc, _, err := ScanTimeline(tempDir, false, false)
	if err != nil {
		t.Fatalf("ScanTimeline asc failed: %v", err)
	}
	if len(groupsAsc) != 2 {
		t.Fatalf("Expected 2 groups asc, got %d", len(groupsAsc))
	}
	if groupsAsc[0].Key != "2023-03" {
		t.Errorf("Expected first group in asc to be 2023-03, got %s", groupsAsc[0].Key)
	}
	if groupsAsc[0].Items[0].Path != img1 {
		t.Errorf("Expected img1 to be first in asc group, got %s", groupsAsc[0].Items[0].Path)
	}
}

func TestParseDateString(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"2023:05:14 12:30:45", "2023-05-14 12:30:45"},
		{"2024-11-28 09:15:00", "2024-11-28 09:15:00"},
		{"2022:01:01", "2022-01-01 00:00:00"},
		{"invalid date", ""},
	}

	for _, tt := range tests {
		got, ok := parseDateString(tt.input)
		if tt.want == "" {
			if ok {
				t.Errorf("Expected failure for %q, got %v", tt.input, got)
			}
		} else {
			if !ok {
				t.Errorf("Expected success for %q", tt.input)
			} else {
				formatted := got.Format("2006-01-02 15:04:05")
				if formatted != tt.want {
					t.Errorf("parseDateString(%q) = %s, want %s", tt.input, formatted, tt.want)
				}
			}
		}
	}
}
