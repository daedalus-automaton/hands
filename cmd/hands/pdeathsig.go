//go:build linux

package main

// The --die-with-caller contract (round, resume, serve): the parent-death
// signal is a Linux kernel primitive, PR_SET_PDEATHSIG, delivered by
// prctl(2) — no fallback mechanism exists on any other platform, so the
// helper refuses there rather than approximating "the caller died" from
// write errors. Arm it immediately after flag parse, before any setup,
// so the kernel ends the process the instant its direct parent dies.

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// setParentDeathSignal arms PR_SET_PDEATHSIG with SIGTERM and closes the
// startup race: the ppid is read before the prctl and re-checked after,
// so a caller that died mid-startup — the process reparented before the
// signal could ever fire — is an error instead of a parentless round.
// SIGTERM rides the command's signal.NotifyContext into a normal
// terminal.
func setParentDeathSignal() error {
	before := os.Getppid()
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGTERM), 0, 0, 0); err != nil {
		return fmt.Errorf("--die-with-caller: prctl(PR_SET_PDEATHSIG): %v", err)
	}
	if callerDied(before, os.Getppid()) {
		return fmt.Errorf("--die-with-caller: caller died before startup")
	}
	return nil
}

// callerDied reports whether the parent changed between the two reads —
// the reparented-to-init signature of a caller that died mid-startup.
func callerDied(before, after int) bool {
	return before != after
}
