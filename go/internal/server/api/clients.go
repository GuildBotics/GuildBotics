package api

import (
	"context"
	"net/http"
	"slices"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/clientrelease"
)

// clientState is how far this build's client for a system is.
type clientState struct {
	System string `json:"system"`
	State  string `json:"state"`
	Reason string `json:"reason,omitzero"`
}

// clients are the systems another machine can run, and how far this build's
// client for each is: none, building, failed or ready.
func (a *API) clients() []clientState {
	a.hubMu.Lock()
	defer a.hubMu.Unlock()
	states := make([]clientState, len(protocol.ClientTargets))
	for i, target := range protocol.ClientTargets {
		states[i] = clientState{System: target.System, State: "none"}
		if build, ok := a.clientBuilds[target.System]; ok {
			states[i] = build
		} else if clientrelease.Published(a.data, base.BuildVersion(), target) {
			states[i].State = "ready"
		}
	}
	return states
}

// setClient starts building this build's client for a system, or withdraws
// it: an update builds the clients the running build has published
// (POST /hub-status/clients).
func (a *API) setClient(w http.ResponseWriter, r *http.Request) {
	var request struct {
		System string `json:"system"`
		Wanted bool   `json:"wanted"`
	}
	if !decode(w, r, &request) {
		return
	}
	i := slices.IndexFunc(protocol.ClientTargets[:], func(t protocol.ClientTarget) bool { return t.System == request.System })
	if i < 0 {
		fail(w, r, 422, "validation_error", nil)
		return
	}
	target, version := protocol.ClientTargets[i], base.BuildVersion()
	set := func(state clientState) {
		a.hubMu.Lock()
		defer a.hubMu.Unlock()
		if state.State == "" {
			delete(a.clientBuilds, target.System)
		} else {
			a.clientBuilds[target.System] = state
		}
	}
	a.hubMu.Lock()
	building := a.clientBuilds[target.System].State == "building"
	if !building && request.Wanted {
		a.clientBuilds[target.System] = clientState{System: target.System, State: "building"}
	}
	a.hubMu.Unlock()
	switch {
	case building:
	case !request.Wanted:
		if err := clientrelease.Withdraw(a.data, version, target); err != nil {
			a.log.Warn("withdrawing a client", "system", target.System, "error", err)
			fail(w, r, 500, "client_withdraw_failed", nil)
			return
		}
		set(clientState{})
	default:
		if !a.Work.Go(func(ctx context.Context) {
			state := clientState{}
			if err := a.buildClient(ctx, target.System); err != nil {
				a.log.Warn("building a client", "system", target.System, "error", err)
				state = clientState{System: target.System, State: "failed", Reason: err.Error()}
			}
			set(state)
			a.announceHubStatus()
		}) {
			set(clientState{})
			fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
			return
		}
	}
	a.announceHubStatus()
	reply(w, 200, map[string]any{})
}

func (a *API) clientManifest(w http.ResponseWriter, r *http.Request) {
	ClientRelease(w, r, a.data, r.PathValue("target"), false, nil)
}

func (a *API) clientBinary(w http.ResponseWriter, r *http.Request) {
	ClientRelease(w, r, a.data, r.PathValue("target"), true, nil)
}

// ClientRelease answers this build's client for target from the release
// under data, in the language r asks for: the manifest, or with binary the
// executable. A runner reaches it through the code host's runner API.
func ClientRelease(w http.ResponseWriter, r *http.Request, data, target string, binary bool, vault clientrelease.Vault) {
	clientrelease.Serve(w, data, target, binary, language(r), r.URL.Query().Get("nonce"), vault)
}
