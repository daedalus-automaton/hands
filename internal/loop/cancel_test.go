package loop

import (
	"context"
	"errors"
	"testing"
)

// The kill's trigger label (D5): a cause set on the round's context
// becomes the terminal reason verbatim — the serve transport labels a
// cancel request and a server shutdown apart — while a plain
// cancellation (the CLI face's NotifyContext) and a context without any
// cause default to "terminated by signal", the factual truth in-process:
// which signal source sent SIGTERM is unknowable here.
func TestCancelReasonNamesTheTrigger(t *testing.T) {
	cause := errors.New("caller pulled the plug")
	causeCtx, causeCancel := context.WithCancelCause(context.Background())
	causeCancel(cause)
	if got := cancelReason(causeCtx); got != cause.Error() {
		t.Errorf("cancelReason(set cause) = %q, want the cause verbatim %q", got, cause.Error())
	}

	plainCtx, plainCancel := context.WithCancel(context.Background())
	plainCancel()
	if got := cancelReason(plainCtx); got != "terminated by signal" {
		t.Errorf("cancelReason(plain cancel) = %q, want %q", got, "terminated by signal")
	}

	// A cancellation whose cause is the plain sentinel stays the default:
	// it names no trigger beyond the cancellation itself.
	sentinelCtx, sentinelCancel := context.WithCancelCause(context.Background())
	sentinelCancel(context.Canceled)
	if got := cancelReason(sentinelCtx); got != "terminated by signal" {
		t.Errorf("cancelReason(Canceled cause) = %q, want %q", got, "terminated by signal")
	}

	if got := cancelReason(context.Background()); got != "terminated by signal" {
		t.Errorf("cancelReason(live context) = %q, want %q — a live round is never claimed killed", got, "terminated by signal")
	}
}
