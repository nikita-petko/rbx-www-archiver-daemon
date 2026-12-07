package daemon

import "context"

// DoWork is the function that is intended to perform the main work of the daemon.
// It is exported to allow single run work.
func DoWork(ctx context.Context) error {
	return ctx.Err()
}
