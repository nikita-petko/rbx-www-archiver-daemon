//go:build linux || darwin

package crawler

import (
	"os"
	"syscall"
	"unsafe"
)

func terminalSize(file *os.File) (int, int, error) {
	var size struct {
		rows, columns, x, y uint16
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&size)))
	if errno != 0 {
		return 0, 0, errno
	}
	return int(size.columns), int(size.rows), nil
}
