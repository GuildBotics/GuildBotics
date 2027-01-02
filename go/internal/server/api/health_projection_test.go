package api

import (
	"testing"

	"guildbotics/go/internal/environment"
	env "guildbotics/go/internal/server/ops/environment"
)

// Only a real image catalog of the runtime makes this warning, so no request
// of a test reaches it.
func TestAnImageThatDiffersFromItsDeclarationIsItsOwnAlert(t *testing.T) {
	view := env.Status{DeviceView: environment.DeviceView{Warning: "image differs"}}
	rows := environmentAlertConditions(view, nil)
	if len(rows) != 1 || rows[0]["code"] != "agent_environment_image_differs" || rows[0]["reason"] != "image differs" {
		t.Fatal(rows)
	}
}
