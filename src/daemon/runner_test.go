package daemon

import (
	"context"
	"testing"
	"time"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/flags"
)

func setInterval(t *testing.T, interval time.Duration) {
	t.Helper()
	previous := *flags.Interval
	*flags.Interval = interval
	t.Cleanup(func() {
		*flags.Interval = previous
	})
}

func TestRunStopsDuringIntervalWhenContextIsCanceled(t *testing.T) {
	setInterval(t, time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	workCalls := 0

	if err := Run(ctx, func(context.Context) error {
		workCalls++
		return nil
	}); err != nil {
		t.Fatalf("Run() error = %v; want nil", err)
	}
	if workCalls != 1 {
		t.Fatalf("work called %d times; want once", workCalls)
	}
}

func TestRunReturnsForAlreadyCanceledContext(t *testing.T) {
	setInterval(t, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	workCalled := false

	if err := Run(ctx, func(context.Context) error {
		workCalled = true
		return nil
	}); err != nil {
		t.Fatalf("Run() error = %v; want nil", err)
	}
	if workCalled {
		t.Fatal("work called with an already-canceled context")
	}
}

func TestRunRejectsNonPositiveInterval(t *testing.T) {
	setInterval(t, 0)

	err := Run(context.Background(), func(context.Context) error { return nil })
	if err == nil {
		t.Fatal("Run() error = nil; want validation error")
	}
}

func TestRunRequiresWorkFunction(t *testing.T) {
	setInterval(t, time.Minute)
	if err := Run(context.Background(), nil); err == nil {
		t.Fatal("Run() error = nil; want missing work function error")
	}
}
