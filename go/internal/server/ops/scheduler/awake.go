package scheduler

import (
	"context"
	"os"
	"time"

	"guildbotics/go/internal/base"
)

func followAwake(ctx context.Context, workspace string, enabled bool, hold func() func()) {
	area, path := base.WorkspaceArea(workspace), SettingsPath(workspace)
	prior, _ := area.Stat(path)
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if enabled && release == nil {
			release = hold()
		}
		if !enabled && release != nil {
			release()
			release = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			info, _ := area.Stat(path)
			if info == nil && prior == nil || info != nil && prior != nil && os.SameFile(info, prior) && info.ModTime().Equal(prior.ModTime()) && info.Size() == prior.Size() {
				continue
			}
			if settings, err := ReadSettings(workspace); err == nil {
				prior = info
				enabled = settings.KeepAwake
			}
		}
	}
}
