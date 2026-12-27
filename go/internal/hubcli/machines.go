package hubcli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/auth"
)

type machineArguments struct {
	List    *struct{} `cmd:""`
	Approve *struct {
		Code   string `arg:""`
		Owner  bool
		Member bool
		Runner bool
		Backup bool
	} `cmd:""`
	Reject *struct {
		Code string `arg:""`
	} `cmd:""`
	Resume *struct {
		ID string `arg:""`
	} `cmd:""`
	Disconnect *struct {
		ID string `arg:""`
	} `cmd:""`
}

func (e cliEntry) machine(ctx context.Context, action string, args machineArguments) error {
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return err
	}
	c, err := client.ConnectLocal(ctx, data, port, e.language)
	if err != nil {
		return err
	}
	if c == nil {
		return errors.New(base.T(e.language, "cli.server.unreachable"))
	}
	var view struct {
		Machines    []auth.Machine     `json:"machines"`
		Pending     []auth.Application `json:"pending"`
		Fingerprint string             `json:"fingerprint"`
	}
	id := ""
	var roles []auth.Role
	switch action {
	case "approve":
		a := args.Approve
		id = a.Code
		if a.Owner {
			roles = append(roles, auth.Owner)
		}
		if a.Member {
			roles = append(roles, auth.Member)
		}
		if a.Backup {
			roles = append(roles, auth.Backup)
		}
		if a.Runner {
			roles = append(roles, auth.Runner)
		}
		if len(roles) == 0 {
			return errors.New(base.T(e.language, "cli.server.machine_help"))
		}
		if a.Member || a.Owner {
			fmt.Fprintln(e.stderr, base.T(e.language, "cli.server.machine_own_only"))
		}
		if a.Member && a.Owner {
			fmt.Fprintln(e.stderr, base.T(e.language, "cli.server.machine_warning"))
		}
	case "reject":
		id = args.Reject.Code
	case "resume":
		id = args.Resume.ID
	case "disconnect":
		id = args.Disconnect.ID
	}
	if action == "list" {
		err = c.Get(ctx, "/machines", &view)
	} else {
		err = c.Post(ctx, "/machines", map[string]any{"id": id, "roles": roles, "action": action}, &view)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(e.stdout, view.Fingerprint)
	for _, r := range view.Pending {
		fmt.Fprintln(e.stdout, r.Code, r.Name, r.Roles)
	}
	for _, m := range view.Machines {
		if m.PausedAt != "" {
			fmt.Fprintln(e.stdout, base.T(e.language, "cli.server.machine_paused", "time", m.PausedAt))
		}
		fmt.Fprintln(e.stdout, m.ID, m.Name, m.Roles, m.LastSeen)
	}
	return nil
}
