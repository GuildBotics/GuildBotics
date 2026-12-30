package memberruns

import (
	"encoding/json/v2"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/runner/ci"
)

// Machine is the Hub's machine as a runner's requests read it: its data,
// the Python package member runs boot, and the members' identities.
type Machine struct {
	Data, Package, IdentityRoot string
}

// Request answers runner's request on route: what to prepare, the
// package, a claimed run's lease renewal, or its relay.
func (h *Hub) Request(w http.ResponseWriter, r *http.Request, m Machine, runner string, route branvil.MemberRunnerRoute) {
	token := r.Header.Get(ci.LeaseHeader)
	switch route.Kind {
	case branvil.MemberRunnerPreparation:
		templates := filepath.Join(m.Package, "templates")
		preparation := ci.MemberPreparation{Version: base.BuildVersion(), Enabled: route.Enabled, Images: []ci.Image{}}
		if route.Enabled {
			if tools, recipe, err := runnerRecipe(m.Data, m.Package, runner); err != nil {
				h.log.Warn("cannot read the member snapshot recipe", "error", err)
			} else {
				name := recipe.Name("")
				preparation.Snapshot, preparation.Tools = &name, tools
			}
			preparation.Images = h.preparationImages(m.Data, templates)
		}
		if choices, err := environment.ReadChoices(m.Data, m.Package); err != nil {
			h.log.Warn("cannot read the choices of AI CLI tools", "error", err)
		} else {
			contract, chosen, here := choices.Claude(runner)
			preparation.Claude = &ci.ClaudeChoice{Contract: contract, Chosen: chosen, Here: here}
			h.mu.Lock()
			preparation.ReadClaudeUsage = route.Enabled && here && choices.ReadsClaudeUsage(runner) && h.clock().Now().Before(h.usageRequests[runner]) && h.claudeState(m.Data, contract, runner).State == environment.ClaudeReady
			delete(h.usageRequests, runner)
			h.mu.Unlock()
		}
		if caches, err := buildCaches(m.Data, m.IdentityRoot); err != nil {
			h.log.Warn("cannot read member build cache owners", "error", err)
		} else {
			preparation.BuildCaches = &caches
		}
		data, err := json.Marshal(preparation)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	case branvil.MemberRunnerPackage:
		data, err := memberrun.Pack(m.Package)
		if err != nil {
			h.log.Warn("cannot pack the member package", "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("x-guildbotics-version", base.BuildVersion())
		_, _ = w.Write(data)
	case branvil.MemberRunnerHeartbeat:
		if lease := h.Lease(route.ID); lease != nil && lease.Renew(runner, token) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusConflict)
	case branvil.MemberRunnerStream:
		lease := h.Lease(route.ID)
		if lease == nil || !lease.Admitted(runner, token) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if !websocketUpgrade(r) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !lease.Connect(runner, token) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			lease.Revoke()
			return
		}
		conn.SetReadLimit(memberrun.MessageLimit)
		lease.SetSocket(conn)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// websocketUpgrade is whether r asks for a WebSocket.
func websocketUpgrade(r *http.Request) bool {
	has := func(header, token string) bool {
		for _, value := range r.Header.Values(header) {
			for part := range strings.SplitSeq(value, ",") {
				if strings.EqualFold(strings.TrimSpace(part), token) {
					return true
				}
			}
		}
		return false
	}
	return r.Method == http.MethodGet && has("Connection", "upgrade") && has("Upgrade", "websocket") &&
		r.Header.Get("Sec-WebSocket-Key") != "" && r.Header.Get("Sec-WebSocket-Version") == "13"
}
