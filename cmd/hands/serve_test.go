package main

import (
	"strings"
	"testing"
)

// The serve verb's wiring: unknown flags fail through the flag set, and
// the usage face advertises the verb.
func TestServeVerbWiring(t *testing.T) {
	_, _, err := capture(t, func() error { return run([]string{"serve", "-nope"}) })
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
		t.Fatalf("run(serve -nope): err %v, want an unknown-flag failure", err)
	}

	out, _, err := capture(t, func() error { return run([]string{"help"}) })
	if err != nil {
		t.Fatalf("run(help): %v", err)
	}
	if !strings.Contains(out, "hands serve") {
		t.Fatalf("usage lacks the serve verb: %q", out)
	}
}
