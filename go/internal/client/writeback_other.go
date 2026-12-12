//go:build !unix

package client

import "os"

func writebackIdentity(os.FileInfo) *[2]uint64 { return nil }
