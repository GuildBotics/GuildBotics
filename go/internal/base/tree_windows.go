package base

import (
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// StartTree keeps a child and its descendants in a job until Wait and the
// returned cleanup. Only this process holds the handle, including on a crash.
func StartTree(cmd *exec.Cmd) (func(), error) {
	// Git and the Hub runner receive absolute data paths. CreateProcess
	// still limits the initial working directory, even with long paths
	// enabled in the child. Keep deep data roots out of that argument.
	cwd, err := windows.UTF16FromString(cmd.Dir)
	if err != nil {
		return nil, err
	}
	if len(cwd) > windows.MAX_PATH {
		dir, err := windows.GetSystemDirectory()
		if err != nil {
			return nil, err
		}
		cmd.Dir = dir
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	// No child code may run between creation and assignment.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP}
	// Cancellation can race Start. Do not terminate an empty job and then
	// resume the process after its deadline.
	assigned := make(chan struct{})
	cmd.Cancel = func() error { <-assigned; return windows.TerminateJobObject(job, 1) }
	if err = cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	err = assignAndResume(job, uint32(cmd.Process.Pid))
	close(assigned)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		windows.CloseHandle(job)
		return nil, err
	}
	return func() {
		defer windows.CloseHandle(job)
		_ = windows.TerminateJobObject(job, 1)
		// Wait for file handles in hooks and other descendants to be released.
		var accounting struct {
			Times                                 [4]int64
			PageFaults, Total, Active, Terminated uint32
		}
		for windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil) == nil && accounting.Active != 0 {
			time.Sleep(time.Millisecond)
		}
	}, nil
}

func assignAndResume(job windows.Handle, pid uint32) error {
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(p)
	if err = windows.AssignProcessToJobObject(job, p); err != nil {
		return err
	}
	// os/exec closes the initial thread handle. The suspended process has
	// only its primary thread.
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID == pid {
			thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if err != nil {
				return err
			}
			defer windows.CloseHandle(thread)
			_, err = windows.ResumeThread(thread)
			return err
		}
	}
	return err
}
