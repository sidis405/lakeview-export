package export

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunStartsANewExportWhenTheSavedOneFailed(t *testing.T) {
	f := newFakeLakeview(t)
	f.known["exp_old"] = true
	f.failedIDs["exp_old"] = true
	f.failReason = "too_many_objects"
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()
	saveState(t, dir, `{"export_id":"exp_old","tiers":["assets"]}`)

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if f.creates != 1 {
		t.Fatalf("creates = %d", f.creates)
	}
}

func TestRunStartsANewExportWhenTheTiersChanged(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()
	saveState(t, dir, `{"export_id":"exp_1","tiers":["assets"]}`)
	o := options(f, dir)
	o.Tiers = []string{"assets", "renditions"}

	if _, err := Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}

	if f.creates != 1 || f.createBodies[0] != `{"tiers":["assets","renditions"]}` {
		t.Fatalf("creates=%d bodies=%q", f.creates, f.createBodies)
	}
}

func TestRunStopsOnAStatusItDoesNotKnow(t *testing.T) {
	f := newFakeLakeview(t)
	f.statuses = []string{"expired"}
	dir := t.TempDir()
	saveState(t, dir, `{"export_id":"exp_1","tiers":["assets"]}`)

	_, err := Run(context.Background(), options(f, dir))

	if err == nil || !strings.Contains(err.Error(), "expired") || f.polls != 1 {
		t.Fatalf("err=%v polls=%d", err, f.polls)
	}
}

func TestRunDownloadsAgainWhenThePartFileIsLongerThanTheObject(t *testing.T) {
	f := newFakeLakeview(t)
	f.badETag = "0123456789abcdef0123456789abcdef-2" // multipart: no MD5 to compare with
	f.addObject("vid_a", "vid_a/source.mp4", "0123456789")
	dir := t.TempDir()
	saveState(t, dir, `{"export_id":"exp_1","tiers":["assets"]}`)
	if err := os.MkdirAll(filepath.Join(dir, "files", "vid_a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "files", "vid_a", "source.mp4.part"), []byte("0123456789STALE"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, filepath.Join(dir, "files", "vid_a", "source.mp4")); got != "0123456789" {
		t.Fatalf("file = %q", got)
	}
}

func TestRunWithNewRefreshesTheMetadata(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()
	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}
	f.titleTail = " (renamed)"
	o := options(f, dir)
	o.New = true

	if _, err := Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, filepath.Join(dir, "metadata", "vid_a.json")); !strings.Contains(got, "Title vid_a (renamed)") {
		t.Fatalf("metadata = %s", got)
	}
}

func TestRunRetriesADownloadThatGoesQuiet(t *testing.T) {
	old := idleTimeout
	idleTimeout = 200 * time.Millisecond
	t.Cleanup(func() { idleTimeout = old })
	f := newFakeLakeview(t)
	f.stallOnce = true
	f.addObject("vid_a", "vid_a/source.mp4", "0123456789")
	dir := t.TempDir()

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, filepath.Join(dir, "files", "vid_a", "source.mp4")); got != "0123456789" {
		t.Fatalf("file = %q", got)
	}
}

func saveState(t *testing.T, dir, state string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunRefreshesTheMetadataAfterAnInterruptedNewExport(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()
	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}
	f.titleTail = " (renamed)"
	f.badETag = "00000000000000000000000000000000"
	f.addObject("vid_b", "vid_b/source.mp4", "new video")
	o := options(f, dir)
	o.New = true
	if _, err := Run(context.Background(), o); err == nil {
		t.Fatal("expected the --new run to stop on the bad checksum")
	}
	f.badETag = ""

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, filepath.Join(dir, "metadata", "vid_a.json")); !strings.Contains(got, "Title vid_a (renamed)") {
		t.Fatalf("metadata = %s", got)
	}
}

func TestRunSkipsTheDetailsOfAVideoDeletedMeanwhile(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "a")
	f.addObject("vid_gone", "vid_gone/source.mp4", "b")
	f.goneVideos = map[string]bool{"vid_gone": true}
	dir := t.TempDir()

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "metadata", "vid_a.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRunListsAFileFetchedAgainOnlyOnce(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()
	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "files", "vid_a", "source.mp4")); err != nil {
		t.Fatal(err)
	}

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, filepath.Join(dir, "SHA256SUMS")); got != sha("original")+"  files/vid_a/source.mp4\n" {
		t.Fatalf("SHA256SUMS = %q", got)
	}
}

func TestRunKeepsGoingThroughManyDropsThatMakeProgress(t *testing.T) {
	f := newFakeLakeview(t)
	f.dropsLeft = 6
	f.addObject("vid_a", "vid_a/source.mp4", "0123456789abcdefghij")
	dir := t.TempDir()

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, filepath.Join(dir, "files", "vid_a", "source.mp4")); got != "0123456789abcdefghij" {
		t.Fatalf("file = %q", got)
	}
}

func TestRunRestartsAFileWhenStorageSendsTheWrongRange(t *testing.T) {
	f := newFakeLakeview(t)
	f.badETag = "0123456789abcdef0123456789abcdef-2"
	f.ignoreRangeStart = true
	f.addObject("vid_a", "vid_a/source.mp4", "0123456789")
	dir := t.TempDir()
	saveState(t, dir, `{"export_id":"exp_1","tiers":["assets"],"metadata_done":true}`)
	if err := os.MkdirAll(filepath.Join(dir, "files", "vid_a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "files", "vid_a", "source.mp4.part"), []byte("01234"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, filepath.Join(dir, "files", "vid_a", "source.mp4")); got != "0123456789" {
		t.Fatalf("file = %q", got)
	}
}

func TestRunSkipsTheFilesOfAVideoDeletedMeanwhile(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "a")
	f.addObject("vid_gone", "vid_gone/source.mp4", "b")
	f.goneVideos = map[string]bool{"vid_gone": true}
	dir := t.TempDir()

	summary, err := Run(context.Background(), options(f, dir))

	if err != nil || summary.Downloaded != 1 {
		t.Fatalf("summary = %+v, err = %v", summary, err)
	}
	if strings.Contains(readFile(t, filepath.Join(dir, "SHA256SUMS")), "vid_gone") {
		t.Fatal("listed a file that was never downloaded")
	}
}

// quietLog fails if two goroutines are inside Write at once.
type quietLog struct {
	in   atomic.Int32
	t    *testing.T
	once sync.Once
}

func (q *quietLog) Write(p []byte) (int, error) {
	if q.in.Add(1) > 1 {
		q.once.Do(func() { q.t.Error("Log written by two goroutines at once") })
	}
	time.Sleep(time.Millisecond)
	q.in.Add(-1)
	return len(p), nil
}

func TestRunNeverWritesTheLogFromTwoGoroutinesAtOnce(t *testing.T) {
	f := newFakeLakeview(t)
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("vid_%d", i)
		f.addObject(id, id+"/source.mp4", "x")
	}
	f.goneVideos = map[string]bool{"vid_0": true, "vid_2": true, "vid_4": true, "vid_6": true}
	o := options(f, t.TempDir())
	o.Parallel = 4
	o.Log = &quietLog{t: t}

	if _, err := Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
}
