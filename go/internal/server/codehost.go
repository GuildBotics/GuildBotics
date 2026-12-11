package server

import (
	"context"
	"net/http"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/memberruns"
)

// Branvil embeds the code host with the same owner and session credentials
// as the Hub. ready configures the prepared app before it serves traffic.
func Branvil(data, git string, vault branvil.Vault, ready func(*branvil.App) error) *CodeHost {
	return &CodeHost{
		HookPaths: []string{"/-/hooks/pre-receive", "/-/hooks/post-receive"},
		Prepare: func(ctx context.Context, credentials *auth.Auth, hubData string, runs *MemberRuns) (Embedded, error) {
			cfg, err := branvil.LoadConfig("", data)
			if err != nil {
				return nil, err
			}
			service, err := branvil.Open(cfg, vault, credentials.BaseURL(), git)
			if err != nil {
				return nil, err
			}
			owner := branvilOwner{credentials, hubData}
			if runs != nil {
				service.SetHost(memberRunOwner{owner, runs})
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
			return branvilEmbedded{service.Handler(), service}, nil
		},
	}
}

type branvilEmbedded struct {
	http.Handler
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

// memberRunOwner is the Hub as Branvil's host that places member runs on
// its machine and on runners.
type memberRunOwner struct {
	branvil.Host
	runs *MemberRuns
}

func (m memberRunOwner) MemberUsage(runner string) ci.Usage { return m.runs.Hub.Usage(runner) }
func (m memberRunOwner) MemberWorkWaiting() bool            { return m.runs.Hub.Waiting() }
func (m memberRunOwner) MemberSubjects(runner string) []string {
	return m.runs.Hub.Subjects(runner)
}
func (m memberRunOwner) MemberSubjectClosed(subject string) { m.runs.Hub.CloseSubject(subject) }
func (m memberRunOwner) MemberRunnerDeleted(runner string, workspaces []string) {
	m.runs.Hub.ForgetRunner(runner, workspaces)
}
func (m memberRunOwner) PlaceHubMemberRun(capacity *branvil.MemberRunCapacity) bool {
	return m.runs.Hub.FillLocalCapacity(capacity)
}
func (m memberRunOwner) MemberRunsForRunner(runner string, report *ci.RunnerReport, capacity *branvil.MemberRunCapacity) *ci.ClaimedWork {
	return m.runs.Hub.RemoteClaim(runner, report, capacity)
}
func (m memberRunOwner) MemberRunnerRequest(w http.ResponseWriter, r *http.Request, runner string, route branvil.MemberRunnerRoute) {
	m.runs.Hub.Request(w, r, m.runs.Machine, runner, route)
}
