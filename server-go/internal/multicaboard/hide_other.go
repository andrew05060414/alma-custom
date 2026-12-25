//go:build !windows

package multicaboard

import "os/exec"

func hideWindow(*exec.Cmd) {}
