package version

import (
	"runtime/debug"
	"testing"
)

// setStamp replaces ldflagsVersion for the test's duration.
func setStamp(t *testing.T, v string) {
	t.Helper()
	old := ldflagsVersion
	ldflagsVersion = v
	t.Cleanup(func() { ldflagsVersion = old })
}

// The stamp is tier one: set and trimmed it wins outright — surrounding
// whitespace is stripped — and a whitespace-only stamp is treated as no
// stamp at all, falling through rather than reporting blank.
func TestStringStampWins(t *testing.T) {
	setStamp(t, "  v9.9.9-rc1  ")
	if got := String(); got != "v9.9.9-rc1" {
		t.Errorf("String() = %q, want the trimmed stamp v9.9.9-rc1", got)
	}

	setStamp(t, " \t ")
	want := "(devel)"
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		// Tier two: a tagged module build. The test binary itself
		// carries (devel), so this leg only fires if the harness
		// reports a real module version; either way it is the
		// fall-through the stamp was supposed to lose to.
		want = bi.Main.Version
	}
	if got := String(); got != want {
		t.Errorf("whitespace-only stamp: String() = %q, want the fall-through %q", got, want)
	}
	if got := String(); got == "" {
		t.Error("String() returned an empty string; it must never report blank")
	}
}

// Unstamped, the report still resolves: in the go test binary the module
// version is the (devel) placeholder, so tier three carries it — the
// never-empty contract for untagged local builds.
func TestStringUntaggedIsDevel(t *testing.T) {
	if got := String(); got != "(devel)" {
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			t.Skipf("module version %q reported; tier two legitimately carries it", bi.Main.Version)
		}
		t.Fatalf("String() = %q, want (devel) for an unstamped go-test binary", got)
	}
}
