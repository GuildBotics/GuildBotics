package hubcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/protocol"
)

const forcedStopTimeout = 90 * time.Second

func (e cliEntry) sentence(key string, params ...string) string {
	return base.T(e.language, "runtime.service_lock."+key, params...)
}

func (e cliEntry) textError(key string) error { return errors.New(e.sentence(key)) }

func (e cliEntry) running() (string, *protocol.RunningServer, error) {
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return "", nil, err
	}
	running, err := protocol.Running(data, e.language)
	return data, running, err
}

func (e cliEntry) owner(ctx context.Context, data string, running *protocol.RunningServer) (*client.OwnerClient, error) {
	if running == nil {
		return nil, e.textError("not_running")
	}
	owner, err := client.ConnectLocal(ctx, data, running.Port, e.language)
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return nil, e.textError("api_unavailable")
	}
	return owner, nil
}

func (e cliEntry) probe(ctx context.Context, ready, serving bool) (int, error) {
	data, holder, err := e.running()
	if err != nil {
		return 1, err
	}
	if holder == nil {
		if ready || serving {
			return 1, nil
		}
		return 0, nil
	}
	if ready || serving {
		owner, err := client.ConnectLocal(ctx, data, holder.Port, e.language)
		if err != nil || owner == nil {
			return 1, err
		}
		// The proof endpoint stays available while the Hub drains work.
		if serving {
			var status struct {
				Operation *struct {
					Phase string `json:"phase"`
				} `json:"operation"`
			}
			if err := owner.Get(ctx, "/hub-status", &status); err != nil || status.Operation != nil && status.Operation.Phase == "draining" {
				return 1, err
			}
		}
		current, err := protocol.Running(data, e.language)
		if err != nil || current == nil || *current != *holder {
			return 1, err
		}
	}
	fmt.Fprintln(e.stdout, holder.PID)
	return 0, nil
}

func (e cliEntry) service(ctx context.Context, action string, options serviceArguments) error {
	data, running, err := e.running()
	if err != nil {
		return err
	}
	if action == "status" && running == nil {
		return printJSON(e.stdout, map[string]any{"server_running": false, "running": false, "state": "stopped"}, false)
	}
	owner, err := e.owner(ctx, data, running)
	if err != nil {
		return err
	}
	switch action {
	case "status":
		var reply struct {
			Scheduler struct {
				Running *bool `json:"running"`
				State   any   `json:"state"`
			} `json:"scheduler"`
		}
		if err := owner.Get(ctx, "/scheduler/status", &reply); err != nil {
			return err
		}
		if reply.Scheduler.Running == nil {
			return e.textError("api_unavailable")
		}
		return printJSON(e.stdout, map[string]any{"server_running": true, "running": *reply.Scheduler.Running, "state": reply.Scheduler.State}, false)
	case "start":
		err = owner.PostAndWait(ctx, "/scheduler/start", nil, nil)
		if err == nil {
			fmt.Fprintln(e.stdout, e.sentence("services_started"))
		}
	default:
		err = owner.PostAndWait(ctx, "/scheduler/stop", map[string]bool{"force": options.Stop.Force}, nil)
		if err == nil {
			fmt.Fprintln(e.stdout, e.sentence("services_stopped"))
		}
	}
	return err
}

func (e cliEntry) serverStop(ctx context.Context, force, interrupt bool) error {
	data, running, err := e.running()
	if err != nil {
		return err
	}
	if running == nil {
		fmt.Fprintln(e.stdout, e.sentence("not_running"))
		return nil
	}
	stillRunning := func() (bool, error) {
		holder, err := protocol.Running(data, e.language)
		return holder != nil && *holder == *running, err
	}
	reason, given := os.LookupEnv("GUILDBOTICS_HUB_STOP_REASON")
	if !given {
		reason = "stop"
	}
	body := struct {
		Force     bool   `json:"force"`
		Reason    string `json:"reason"`
		Interrupt bool   `json:"interrupt,omitzero"`
	}{force, reason, interrupt || (!force && os.Getenv("GUILDBOTICS_HUB_STOP_INTERRUPT") != "")}
	owner, err := e.owner(ctx, data, running)
	var reply struct {
		ServiceRunning *bool `json:"service_running"`
	}
	if err == nil {
		err = owner.Post(ctx, "/shutdown", body, &reply)
	}
	if path := os.Getenv("GUILDBOTICS_HUB_SERVICE_STATE"); path != "" {
		if err != nil {
			return err
		}
		if reply.ServiceRunning == nil {
			return e.textError("api_unavailable")
		}
		text, err := base.CompactJSON(map[string]bool{"service_running": *reply.ServiceRunning})
		if err != nil {
			return err
		}
		if err := base.AtomicWrite(path, []byte(text+"\n")); err != nil {
			return err
		}
	}
	if err != nil {
		active, checkErr := stillRunning()
		if checkErr != nil {
			return checkErr
		}
		if active {
			return err
		}
	}
	if force {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, forcedStopTimeout)
		defer cancel()
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	notice := time.NewTimer(2 * time.Second)
	defer notice.Stop()
	for {
		active, err := stillRunning()
		if err != nil {
			return err
		}
		if !active {
			break
		}
		select {
		case <-ctx.Done():
			if force && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return e.textError("teardown_timeout")
			}
			return ctx.Err()
		case <-tick.C:
		case <-notice.C:
			if !force {
				fmt.Fprintln(e.stdout, e.sentence("waiting_for_work"))
			}
		}
	}
	message := "stopped"
	if force {
		message = "stopped_after_cancel"
	}
	fmt.Fprintln(e.stdout, e.sentence(message))
	return nil
}
