package server

import (
	"runtime"

	"golang.org/x/sys/windows"
)

var setExecutionState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState").Call

// The request belongs to a thread, not to the process or the power plan.
// Keep the system available for connections without keeping the display on.
func preventSleep() (func(), error) {
	const continuous = 0x80000000
	const systemRequired = 1
	runtime.LockOSThread()
	previous, _, err := setExecutionState(continuous | systemRequired)
	if previous == 0 {
		runtime.UnlockOSThread()
		return nil, err
	}
	return func() {
		setExecutionState(previous)
		runtime.UnlockOSThread()
	}, nil
}
