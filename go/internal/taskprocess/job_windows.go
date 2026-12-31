// Package taskprocess keeps scheduled task workers tied to their supervisor.
package taskprocess

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// JoinJob keeps the handle open for the life of this process.
func JoinJob() bool {
	// Put ourselves in the job before starting any worker. Task termination
	// closes the sole handle even when Windows bypasses deferred cleanup.
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return false
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err != nil || windows.AssignProcessToJobObject(job, windows.CurrentProcess()) != nil {
		return false
	}
	return true
}
