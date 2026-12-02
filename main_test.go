package main

import (
	"bytes"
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
