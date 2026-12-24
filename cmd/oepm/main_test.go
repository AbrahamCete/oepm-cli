package main

import (
	"strings"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	orig := version
	defer func() { version = orig }()

	version = "0.2.0"
	if got := resolveVersion(); got != "0.2.0" {
		t.Fatalf("resolveVersion() = %q, want 0.2.0", got)
	}
	version = ""
	if got := resolveVersion(); strings.TrimSpace(got) == "" {
		t.Fatal("resolveVersion() returned empty string")
	}
}
