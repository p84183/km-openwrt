//go:build !unix

package client

import "os"

// No flock off unix (kmvpn runs on OpenWrt; this only keeps the package
// building elsewhere): the owner rechecks still apply.
func flockFile(f *os.File) error { return nil }
func unflockFile(f *os.File)     {}
