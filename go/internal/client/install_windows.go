package client

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var sendMessageTimeout = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

// broadcastEnvironment tells the running programs, within a second, that
// the user's environment changed (WM_SETTINGCHANGE "Environment" to
// HWND_BROADCAST, SMTO_ABORTIFHUNG): they reread it for new processes.
func broadcastEnvironment() {
	environment, err := windows.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	_, _, _ = sendMessageTimeout.Call(0xffff, 0x1a, 0, uintptr(unsafe.Pointer(environment)), 2, 1000, 0)
}
