//go:build !windows

package cli

import "os"

func interpretEscapes(*os.File) (restore func(), err error) { return func() {}, nil }
