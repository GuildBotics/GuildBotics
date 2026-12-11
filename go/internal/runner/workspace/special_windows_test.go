package workspace

import "testing"

// specialFiles: a link needs a privilege on Windows, and a FIFO lives in
// its own namespace.
func specialFiles(*testing.T, string, string) [][2]string { return nil }
