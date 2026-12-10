//go:build embed_runtime

package host

import (
	"embed"
	"io/fs"
)

// scripts/go-build.sh --embed-runtime copies msb and libkrunfw here.
//
//go:embed runtime
var runtime embed.FS

// RuntimeFiles are the microVM runtime this build places: "msb" and
// "libkrunfw".
func RuntimeFiles() fs.FS {
	files, err := fs.Sub(runtime, "runtime")
	if err != nil {
		panic(err)
	}
	return files
}
