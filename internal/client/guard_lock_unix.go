//go:build unix

package client

import (
	"os"
	"syscall"
)

// flockFile takes an exclusive flock on f, blocking until the other kmvpn
// (restart overlap, cleanup) is done with the guard.
func flockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

func unflockFile(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
