package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/golang/glog"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/flags"
)

// Run repeatedly performs work until ctx is canceled.
func Run(ctx context.Context) error {
	if *flags.Interval <= 0 {
		return fmt.Errorf("daemon interval must be greater than zero")
	}

	glog.Infof("Start work with %s interval.", *flags.Interval)

	for {
		if ctx.Err() != nil {
			return nil
		}

		err := DoWork(ctx)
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
