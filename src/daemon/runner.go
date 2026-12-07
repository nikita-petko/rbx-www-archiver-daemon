package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/golang/glog"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/flags"
)

type WorkFunc func(context.Context) error

// Run repeatedly performs work until ctx is canceled.
func Run(ctx context.Context, work WorkFunc) error {
	if *flags.Interval <= 0 {
		return fmt.Errorf("daemon interval must be greater than zero")
	}
	if work == nil {
		return fmt.Errorf("daemon work function is required")
	}

	glog.Infof("Start work with %s interval.", *flags.Interval)

	for {
		if ctx.Err() != nil {
			return nil
		}

		err := work(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			glog.Errorf("Error during work: %v", err)
		}

		timer := time.NewTimer(*flags.Interval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return nil
		case <-timer.C:
		}
	}
}
