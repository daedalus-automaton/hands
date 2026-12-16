// Package logging is hands's opt-in operational log (R6): the seams the
// event stream cannot see — wire retries and backoff waits, the serve
// lifecycle, a round dying before its loop terminal — logged when
// HANDS_LOG=debug and silent otherwise, so an embedder's output stays the
// event stream alone. Log lines are operational aid, never contract: no
// consumer should parse them.
package logging

import (
	"log/slog"
	"os"
)

// l is the process-wide logger: a debug-level text handler on stderr when
// HANDS_LOG=debug, discarding otherwise.
var l = func() *slog.Logger {
	if os.Getenv("HANDS_LOG") == "debug" {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return slog.New(slog.DiscardHandler)
}()

// Debug logs at debug level; a no-op unless HANDS_LOG=debug.
func Debug(msg string, args ...any) { l.Debug(msg, args...) }

// Warn logs at warn level; a no-op unless HANDS_LOG=debug.
func Warn(msg string, args ...any) { l.Warn(msg, args...) }
