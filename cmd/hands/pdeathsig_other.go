//go:build !linux

package main

// The --die-with-caller contract is Linux-only: PR_SET_PDEATHSIG is a
// prctl(2) primitive with no equivalent here, and no fallback mechanism
// exists by design — the helper refuses rather than approximating "the
// caller died" from write errors.

import "errors"

func setParentDeathSignal() error {
	return errors.New("--die-with-caller: the parent-death signal requires Linux")
}

func callerDied(before, after int) bool {
	return before != after
}
