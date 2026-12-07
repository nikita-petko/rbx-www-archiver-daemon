package daemon

import (
	"context"
	"errors"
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

	if err := Run(ctx); err != nil {
		t.Fatalf("Run() error = %v; want nil", err)
	}
}

func TestRunReturnsForAlreadyCanceledContext(t *testing.T) {
	setInterval(t, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := Run(ctx); err != nil {
		t.Fatalf("Run() error = %v; want nil", err)
	}
}

func TestRunRejectsNonPositiveInterval(t *testing.T) {
	setInterval(t, 0)

	err := Run(context.Background())
	if err == nil {
		t.Fatal("Run() error = nil; want validation error")
	}
}

func TestDoWorkReturnsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := DoWork(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("DoWork() error = %v; want context.Canceled", err)
	}
}
