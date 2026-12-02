package main

import (
	"bytes"
	"testing"
)

func TestVersionCommandPrintsTheBuildVersion(t *testing.T) {
	version = "v1.2.3"
	var out bytes.Buffer

	code := run([]string{"version"}, &out, &out)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got := out.String(); got != "lakeview-export v1.2.3\n" {
		t.Fatalf("output = %q", got)
	}
}
