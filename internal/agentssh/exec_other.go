//go:build !windows

package agentssh

import "os/exec"

func hideWindow(cmd *exec.Cmd) {}
