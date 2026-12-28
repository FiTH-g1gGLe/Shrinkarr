//go:build !windows

package media

import (
	"os"
	"os/exec"
	"syscall"
)

func quiet(*exec.Cmd)             {}
func suspend(p *os.Process) error { return p.Signal(syscall.SIGSTOP) }
func resume(p *os.Process) error  { return p.Signal(syscall.SIGCONT) }
