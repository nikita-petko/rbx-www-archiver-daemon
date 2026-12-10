//go:build !linux && !darwin

package crawler

import (
	"errors"
	"os"
)

func terminalSize(_ *os.File) (int, int, error) {
	return 0, 0, errors.New("terminal progress display is unsupported on this platform")
}
