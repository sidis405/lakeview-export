package export

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyFindsChangedAndMissingFiles(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "original a")
	f.addObject("vid_b", "vid_b/source.mp4", "original b")
	f.addObject("vid_c", "vid_c/source.mp4", "original c")
	dir := t.TempDir()
	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "files", "vid_a", "source.mp4"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "files", "vid_b", "source.mp4")); err != nil {
		t.Fatal(err)
	}

	report, err := Verify(dir)
	if err != nil {
		t.Fatal(err)
	}

	if report.Checked != 3 || len(report.Problems) != 2 {
		t.Fatalf("report = %+v", report)
	}
	joined := strings.Join(report.Problems, "\n")
	if !strings.Contains(joined, "files/vid_a/source.mp4: checksum differs") || !strings.Contains(joined, "files/vid_b/source.mp4: missing") {
		t.Fatalf("problems:\n%s", joined)
	}
}

func TestVerifyNeedsAnExportFolder(t *testing.T) {
	if _, err := Verify(t.TempDir()); err == nil {
		t.Fatal("expected an error for a folder without SHA256SUMS")
	}
}

func TestEmptyLibraryStillVerifies(t *testing.T) {
	f := newFakeLakeview(t)
	dir := t.TempDir()
	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	report, err := Verify(dir)
	if err != nil {
		t.Fatalf("verify of an empty export: %v", err)
	}
	if report.Checked != 0 || len(report.Problems) != 0 {
		t.Fatalf("report = %+v", report)
	}
}
