//go:build !unix

package client

import "os/exec"

func killGroup(*exec.Cmd) func() { return func() {} }
