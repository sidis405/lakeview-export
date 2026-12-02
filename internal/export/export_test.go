package export

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sidis405/lakeview-export/internal/lakeview"
)

func options(f *fakeLakeview, dir string) Options {
	return Options{
		Client:   lakeview.New(f.apiURL(), "tok_secret"),
		Dir:      dir,
		Tiers:    []string{"assets"},
		Parallel: 2,
		Log:      &bytes.Buffer{},
		Sleep:    func(context.Context, time.Duration) error { return nil },
	}
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func saveState(t *testing.T, dir, state string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
}

// savePart leaves files/<key>.part as a stopped download would.
func savePart(t *testing.T, dir, key, content string) {
	t.Helper()
	path := filepath.Join(dir, "files", filepath.FromSlash(key)+".part")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunDownloadsTheLibraryWithChecksumsAndMetadata(t *testing.T) {
	f := newFakeLakeview(t)
	f.statuses = []string{"queued", "running", "succeeded"}
	f.addObject("vid_a", "vid_a/source.mp4", "original video a")
	f.addObject("vid_a", "vid_a/captions/en.vtt", "WEBVTT\n\nhello")
	f.addObject("vid_b", "vid_b/source.mov", "original video b")
	dir := t.TempDir()

	summary, err := Run(context.Background(), options(f, dir))
	if err != nil {
		t.Fatal(err)
	}

	if summary.Downloaded != 3 || summary.Skipped != 0 {
		t.Fatalf("summary = %+v", summary)
	}
	if f.creates != 1 || f.createBodies[0] != `{"tiers":["assets"]}` || f.idemKeys[0] == "" {
		t.Fatalf("creates=%d bodies=%q idempotency keys=%q", f.creates, f.createBodies, f.idemKeys)
	}
	for _, h := range f.authHeaders {
		if h != "Bearer tok_secret" {
			t.Fatalf("Authorization = %q", h)
		}
	}
	if got := readFile(t, filepath.Join(dir, "files", "vid_a", "captions", "en.vtt")); got != "WEBVTT\n\nhello" {
		t.Fatalf("caption = %q", got)
	}
	sums := readFile(t, filepath.Join(dir, "SHA256SUMS"))
	for key, content := range map[string]string{
		"vid_a/source.mp4":      "original video a",
		"vid_a/captions/en.vtt": "WEBVTT\n\nhello",
		"vid_b/source.mov":      "original video b",
	} {
		if !strings.Contains(sums, sha(content)+"  files/"+key+"\n") {
			t.Fatalf("SHA256SUMS lacks %s:\n%s", key, sums)
		}
	}
	if got := readFile(t, filepath.Join(dir, "metadata", "vid_b.json")); !strings.Contains(got, `"title": "Title vid_b"`) {
		t.Fatalf("metadata = %s", got)
	}
	manifest := readFile(t, filepath.Join(dir, "export.json"))
	if strings.Contains(manifest, "X-Amz-Signature") || !strings.Contains(manifest, `"key": "vid_b/source.mov"`) {
		t.Fatalf("export.json must list the objects without their signed URLs:\n%s", manifest)
	}
	if entries, _ := filepath.Glob(filepath.Join(dir, "files", "*", "*.part")); len(entries) != 0 {
		t.Fatalf("left part files: %v", entries)
	}
}

func TestRunResumesAPartialFileOfTheSameExport(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "0123456789abcdef")
	dir := t.TempDir()
	saveState(t, dir, `{"export_id":"exp_1","tiers":["assets"]}`)
	savePart(t, dir, "vid_a/source.mp4", "0123456789")

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if f.creates != 0 {
		t.Fatalf("started a new export instead of resuming exp_1")
	}
	if len(f.ranges) != 1 || f.ranges[0] != "bytes=10-" {
		t.Fatalf("ranges = %q", f.ranges)
	}
	if got := readFile(t, filepath.Join(dir, "files", "vid_a", "source.mp4")); got != "0123456789abcdef" {
		t.Fatalf("file = %q", got)
	}
	if !strings.Contains(readFile(t, filepath.Join(dir, "SHA256SUMS")), sha("0123456789abcdef")) {
		t.Fatal("the checksum must cover the whole file, not only the resumed part")
	}
}

func TestRunSkipsFilesAlreadyDownloaded(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()
	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}
	gets := f.storageGets

	summary, err := Run(context.Background(), options(f, dir))
	if err != nil {
		t.Fatal(err)
	}

	if f.storageGets != gets || summary.Skipped != 1 || summary.Downloaded != 0 {
		t.Fatalf("second run fetched %d more objects; summary %+v", f.storageGets-gets, summary)
	}
	if strings.Count(readFile(t, filepath.Join(dir, "SHA256SUMS")), "\n") != 1 {
		t.Fatal("SHA256SUMS lists the file twice")
	}
}

func TestRunFetchesFreshURLsWhenTheyExpire(t *testing.T) {
	f := newFakeLakeview(t)
	f.expireOnce = true
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if f.generation < 2 {
		t.Fatalf("manifest read %d times; expected a re-read after the 403", f.generation)
	}
	if got := readFile(t, filepath.Join(dir, "files", "vid_a", "source.mp4")); got != "original" {
		t.Fatalf("file = %q", got)
	}
}

func TestRunRejectsAFileWhoseETagDoesNotMatch(t *testing.T) {
	f := newFakeLakeview(t)
	f.badETag = "00000000000000000000000000000000"
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()

	_, err := Run(context.Background(), options(f, dir))

	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "files", "vid_a", "source.mp4")); !os.IsNotExist(statErr) {
		t.Fatal("a corrupt file must not be kept under its final name")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "SHA256SUMS")); len(b) != 0 {
		t.Fatalf("SHA256SUMS = %q", b)
	}
}

func TestRunRefusesAKeyThatEscapesTheFolder(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/../../evil", "x")
	dir := t.TempDir()

	_, err := Run(context.Background(), options(f, dir))

	if err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("err = %v", err)
	}
	if f.storageGets != 0 {
		t.Fatal("downloaded before checking the key")
	}
}

func TestRunReportsWhyTheExportFailed(t *testing.T) {
	f := newFakeLakeview(t)
	f.statuses = []string{"running", "failed"}
	f.failReason = "too_many_objects"

	_, err := Run(context.Background(), options(f, t.TempDir()))

	if err == nil || !strings.Contains(err.Error(), "too_many_objects") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunStartsANewExportWhenTheSavedOneIsGone(t *testing.T) {
	f := newFakeLakeview(t)
	f.addObject("vid_a", "vid_a/source.mp4", "original")
	dir := t.TempDir()
	saveState(t, dir, `{"export_id":"exp_gone","tiers":["assets"]}`)

	if _, err := Run(context.Background(), options(f, dir)); err != nil {
		t.Fatal(err)
	}

	if f.creates != 1 {
		t.Fatalf("creates = %d", f.creates)
	}
	var state savedState
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, stateFile))), &state); err != nil || state.ExportID != "exp_1" {
		t.Fatalf("state = %v (%v)", state, err)
	}
}
