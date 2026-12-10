//go:build !embed_runtime

package host

import "io/fs"

// RuntimeFiles are the microVM runtime this build places: none, as it
// embeds none.
func RuntimeFiles() fs.FS { return nil }
