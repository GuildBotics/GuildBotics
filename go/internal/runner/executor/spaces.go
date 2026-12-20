package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/vm"
)

// The VM mounts /tmp separately. /work already contains the checkout and
// restored cache, so its budget covers only growth from the first sample.
type spaceMeter struct {
	spaces  ci.Workspaces
	initial *uint64
}

func diskSample(ctx context.Context, machine *vm.Machine) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, out, err := machine.Run(ctx, []string{"/bin/sh", "-c", "LC_ALL=C df -Pk /tmp /work >&2"})
	if err != nil {
		return ""
	}
	return out
}

func (m *spaceMeter) observe(out string, quota uint64, first bool) {
	for line := range strings.SplitSeq(out, "\n") {
		var device, path string
		var blocks, used, free uint64
		var percent string
		if _, err := fmt.Sscan(line, &device, &blocks, &used, &free, &percent, &path); err != nil || blocks == 0 || blocks > 1<<53 || used > blocks || free > blocks-used {
			continue
		}
		used, free = used<<10, free<<10
		switch path {
		case "/tmp":
			recordSpace(&m.spaces.Tmp, used, used+free)
		case "/work":
			if first {
				m.initial = &free
			}
			if m.initial != nil {
				recordSpace(&m.spaces.Work, *m.initial-min(*m.initial, free), min(*m.initial, quota<<20))
			}
		}
	}
}

func recordSpace(dst **ci.SpaceUsage, used, limit uint64) {
	if limit > 0 && (*dst == nil || used > (*dst).Peak) {
		*dst = &ci.SpaceUsage{Peak: used, Limit: limit}
	}
}
