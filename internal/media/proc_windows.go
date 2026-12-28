package media

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

var (
	ntdll     = windows.NewLazySystemDLL("ntdll.dll")
	ntSuspend = ntdll.NewProc("NtSuspendProcess")
	ntResume  = ntdll.NewProc("NtResumeProcess")
)

// quiet hides the console window and keeps the computer responsive.
func quiet(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW | windows.BELOW_NORMAL_PRIORITY_CLASS}
}

func ntCall(p *os.Process, proc *windows.LazyProc) error {
	const suspendResume = 0x0800
	h, err := windows.OpenProcess(suspendResume, false, uint32(p.Pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if r, _, _ := proc.Call(uintptr(h)); r != 0 {
		return windows.NTStatus(r)
	}
	return nil
}
func suspend(p *os.Process) error { return ntCall(p, ntSuspend) }
func resume(p *os.Process) error  { return ntCall(p, ntResume) }
