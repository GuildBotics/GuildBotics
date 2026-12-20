package host

import (
	"time"

	"golang.org/x/sys/windows"

	"guildbotics/go/internal/runner/ci"
)

func sampleDisk(home string) *ci.Disk {
	path, err := windows.UTF16PtrFromString(home)
	var available, total uint64
	if err != nil || windows.GetDiskFreeSpaceEx(path, &available, &total, nil) != nil || available > total {
		return nil
	}
	return &ci.Disk{Total: total, Used: total - available, Available: available, MeasuredAt: time.Now().UTC()}
}
