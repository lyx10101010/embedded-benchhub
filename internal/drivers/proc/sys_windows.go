//go:build windows

package proc

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// createNoWindow keeps console programs from opening windows.
const createNoWindow = 0x08000000

// HideWindow keeps a console program from opening a window.
func HideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// Interrupt stops a program; Windows has no SIGINT for other processes.
func Interrupt(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// children is the job object of the tools benchhub starts. Its handle is
// never closed: Windows closes it when benchhub ends, however it ends, and
// then kills every process in the job.
var children struct {
	once sync.Once
	job  windows.Handle
	err  error
}

func childrenJob() (windows.Handle, error) {
	children.once.Do(func() {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			children.err = err
			return
		}
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
			BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
				LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
			},
		}
		if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
			_ = windows.CloseHandle(job)
			children.err = err
			return
		}
		children.job = job
	})
	return children.job, children.err
}

// endWithUs puts a started tool into the job. A tool that cannot join
// still runs; it is only not killed with benchhub.
func endWithUs(cmd *exec.Cmd) {
	job, err := childrenJob()
	if err != nil || cmd.Process == nil {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_ = windows.AssignProcessToJobObject(job, h)
}
