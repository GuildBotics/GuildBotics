//go:build !unix

package hubcli

import (
	"os"
	"strconv"
)

func fileEpisode(info os.FileInfo) string {
	return strconv.FormatInt(info.ModTime().UnixMilli(), 10)
}
