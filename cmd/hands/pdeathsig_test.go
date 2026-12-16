package main

import (
	"testing"
)

// The startup-race predicate (D2), factored pure for this test: a ppid
// that changed between the two reads is the reparented-to-init signature
// of a caller that died mid-startup; equal reads are a live caller.
func TestCallerDiedPredicate(t *testing.T) {
	if callerDied(4242, 4242) {
		t.Error("callerDied(same, same) = true, want false — a stable ppid is a live caller")
	}
	if !callerDied(4242, 1) {
		t.Error("callerDied(4242, 1) = false, want true — the ppid changed: reparented, the caller died")
	}
}
