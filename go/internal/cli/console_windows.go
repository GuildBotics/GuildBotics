package cli

import (
	"os"

	"golang.org/x/sys/windows"
)

// interpretEscapes has the console act on escape sequences until restore, as
// every other terminal does.
func interpretEscapes(out *os.File) (restore func(), err error) {
	handle := windows.Handle(out.Fd())
	var before uint32
	if err := windows.GetConsoleMode(handle, &before); err != nil {
		return nil, err
	}
	if err := windows.SetConsoleMode(handle, before|windows.ENABLE_PROCESSED_OUTPUT|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING); err != nil {
		return nil, err
	}
	return func() { _ = windows.SetConsoleMode(handle, before) }, nil
}
