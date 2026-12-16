package server

import (
	"context"
	"net/http"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/memberruns"
)

// Branvil embeds the code host with the same owner and session credentials
// as the Hub. hub, when set, is the Hub's own CI runner, which the code host
// runs and restarts; ready configures the prepared app before it serves
// traffic.
func Branvil(data, git string, vault branvil.Vault, hub *branvil.HubRunner, ready func(*branvil.App) error) *CodeHost {
	return &CodeHost{
		HookPaths: []string{"/-/hooks/pre-receive", "/-/hooks/post-receive"},
		Prepare: func(ctx context.Context, credentials *auth.Auth, hubData string, runs *MemberRuns, roster Roster) (Embedded, error) {
			cfg, err := branvil.LoadConfig("", data)
			if err != nil {
				return nil, err
			}
			cfg.ActiveAgents = roster
			service, err := branvil.Open(cfg, vault, credentials.BaseURL(), git)
			if err != nil {
				return nil, err
			}
			owner := branvilOwner{credentials, hubData}
			if runs != nil {
				service.SetHost(memberruns.BranvilHost{Host: owner, Hub: runs.Hub, Machine: runs.Machine})
			} else {
				service.SetHost(owner)
			}
			if ready != nil {
				err = ready(service.App)
			}
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				_ = service.Close()
				return nil, err
			}
			if hub != nil {
				service.SetHubRunner(*hub)
				service.SuperviseHubRunner(credentials.BaseURL())
			}
			return branvilEmbedded{Handler: service.Handler(), CIImages: service.App, service: service}, nil
		},
	}
}

type branvilEmbedded struct {
	http.Handler
	api.CIImages
	service *branvil.Service
}

func (b branvilEmbedded) MemberApp() *branvil.App         { return b.service.App }
func (b branvilEmbedded) Drain(ctx context.Context) error { _, err := b.service.Drain(ctx); return err }
func (b branvilEmbedded) CloseEvents()                    { b.service.Events.Close() }
func (b branvilEmbedded) Close()                          { _ = b.service.Close() }

// branvilOwner is the Hub as Branvil's host: its owner, and the client
// release under its records data.
type branvilOwner struct {
	auth *auth.Auth
	data string
}

func (b branvilOwner) RunnerClient(w http.ResponseWriter, r *http.Request, target string, binary bool) {
	api.ClientRelease(w, r, b.data, target, binary)
}

func (b branvilOwner) OwnerToken(token string) bool {
	header := http.Header{"Authorization": []string{"Bearer " + token}}
	return b.auth.Authenticate(http.MethodGet, header, false) == 0
}

func (b branvilOwner) CheckSession(cookie string, csrf *string) (string, error) {
	known, ok := b.auth.SessionCSRF(http.Header{"Cookie": []string{cookie}})
	if !ok {
		return "", branvil.ErrUnauthorized
	}
	if csrf != nil && !loopbackauth.CSRFMatches(*csrf, known) {
		return "", branvil.ErrCSRFMismatch
	}
	return known, nil
}

// MemberRuns is the Hub's member-run queue, and its machine as a runner's
// requests read it.
type MemberRuns struct {
	Hub     *memberruns.Hub
	Machine memberruns.Machine
}

func (b branvilOwner) MachineAllowed(generation string, runner bool) bool {
	if runner {
		return b.auth.Allows(generation, auth.Runner)
	}
	return b.auth.Allows(generation, auth.Member, auth.Owner)
}

func (b branvilOwner) MachineRunners() map[string]string {
	machines, _ := b.auth.Machines()
	runners := map[string]string{}
	for _, m := range machines {
		for _, role := range m.Roles {
			if role == auth.Runner && m.PausedAt == "" {
				runners["runner-"+m.ID[:32]] = m.Name
			}
		}
	}
	return runners
}
