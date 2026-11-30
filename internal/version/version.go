package version

import (
	"runtime/debug"
	"strings"
)

var ldflagsVersion string

func String() string {
	if v := strings.TrimSpace(ldflagsVersion); v != "" {
		return v
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := bi.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "(devel)"
}
