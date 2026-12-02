package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionCommandPrintsTheBuildVersion(t *testing.T) {
	old := version
	version = "v1.2.3"
	t.Cleanup(func() { version = old })
	var out bytes.Buffer

	code := run([]string{"version"}, &out, &out)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got := out.String(); got != "lakeview-export v1.2.3\n" {
		t.Fatalf("output = %q", got)
	}
}

func TestHelpGoesToStdoutAndSucceeds(t *testing.T) {
	var out, errOut bytes.Buffer

	code := run([]string{"--help"}, &out, &errOut)

	if code != 0 || out.Len() == 0 || errOut.Len() != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestDownloadNeedsAToken(t *testing.T) {
	t.Setenv("LAKEVIEW_TOKEN", "")
	var out, errOut bytes.Buffer

	code := run([]string{"download", "--to", t.TempDir()}, &out, &errOut)

	if code != 2 || !strings.Contains(errOut.String(), "LAKEVIEW_TOKEN") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
}

func TestVerifyFailsOnAChangedFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "files", "a.mp4"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(strings.Repeat("0", 64)+"  files/a.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer

	code := run([]string{"verify", dir}, &out, &errOut)

	if code != 1 || !strings.Contains(out.String(), "files/a.mp4: checksum differs") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestDownloadRefusesAFolderWithoutTo(t *testing.T) {
	t.Setenv("LAKEVIEW_TOKEN", "tok")
	var out, errOut bytes.Buffer

	code := run([]string{"download", t.TempDir()}, &out, &errOut)

	if code != 2 || !strings.Contains(errOut.String(), "--to") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
}
