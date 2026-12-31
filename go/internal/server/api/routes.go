package api

import (
	"net/http"
	"slices"
	"strings"

	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/setup"
)

// Prefix is where the API's routes are.
const Prefix = "/-/guildbotics/api"

// route is a registered route of the API: its classification, whether a
// stopping server refuses it, and its body limit.
type route struct {
	loopbackauth.Route
	// stopping: the route starts work the server waits for when it stops
	// (a run, the service, an environment build, a usage probe, another
	// selection), so a stopping server refuses it while every other route
	// still answers.
	stopping bool
	// limit is the most its body may hold; 0 is defaultBodyLimit.
	limit int64
}

// routes is the API's one table, which registers and lists its routes.
func (a *API) routes() []route {
	return []route{
		{Route: loopbackauth.Route{Method: "GET", Path: "/machines", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.machines)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/machines", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.machines)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/backup", Auth: loopbackauth.BackupMachine, Handler: http.HandlerFunc(a.backup)}, limit: 8192},
		{Route: loopbackauth.Route{Method: "POST", Path: "/machines/exchange", Auth: loopbackauth.Public, Handler: http.HandlerFunc(a.machineExchange)}, limit: 1024},
		{Route: loopbackauth.Route{Method: "GET", Path: "/runtime/debug", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.runtimeDebug)}},
		{Route: loopbackauth.Route{Method: "PUT", Path: "/runtime/debug", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.runtimeDebug)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/ticket-timeline", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.ticketTimeline)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/diagnostics/troubleshoot", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.troubleshoot)}, stopping: true},
		{Route: loopbackauth.Route{Method: "POST", Path: "/diagnostics/scenario", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticScenario)}, stopping: true},
		{Route: loopbackauth.Route{Method: "POST", Path: "/verify", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.verify)}, stopping: true},
		{Route: loopbackauth.Route{Method: "GET", Path: "/diagnostics/traces/{id}/files", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticFiles)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/diagnostics/traces/{id}/file", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticFile)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/notes", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.notes)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/notes", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.notes)}, stopping: true},
		{Route: loopbackauth.Route{Method: "GET", Path: "/diagnostics/memory-events", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticMemory)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/diagnostics/decisions", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticDecisions)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/diagnostics/decisions/export", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticCases)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/diagnostics/traces", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticTraces)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/diagnostics/traces/{id}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticTrace)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/diagnostics/global", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.diagnosticGlobal)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/intelligences/cli-agents/last-turns", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.lastTurns)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/intelligences/inference-failures", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.inferenceFailures)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/system-alerts", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.systemAlerts)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/system-alerts/dismiss", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.systemAlerts)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/members/status", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.memberStatus)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/members/runs/{id}/{action}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.controlMemberRun)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/hub-status", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.hubStatus)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/hub-status", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.setHubStatus)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/hub-status/preferences", Auth: loopbackauth.Session, Handler: http.HandlerFunc(a.setHubPreferences)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/hub-status/clients", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.setClient)}, stopping: true},
		{Route: loopbackauth.Route{Method: "POST", Path: "/hub-status/confirm", Auth: loopbackauth.Session, Handler: http.HandlerFunc(a.confirmHubUpdate)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/config/providers", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.setupProviders)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/config/providers/branvil/workspaces", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.branvilSetup)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/config/providers/branvil/workspaces/create", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.branvilSetup)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/config/providers/slack/app-registrations", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.slackRegistration)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/config/providers/slack/verify-tokens", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.slackVerify)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/config/members/{name}/avatar/{provider}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.slackAvatar)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/config/status", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.configStatus)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/config/init", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.initProject)}, stopping: true},
		{Route: loopbackauth.Route{Method: "POST", Path: "/workspace/storage", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.storage)}, stopping: true},
		{Route: loopbackauth.Route{Method: "GET", Path: "/device/workspaces/details", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.registrationDetails)}, stopping: true},
		{Route: loopbackauth.Route{Method: "POST", Path: "/workspace", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.switchWorkspace)}, stopping: true},
		{Route: loopbackauth.Route{Method: "GET", Path: "/device/workspaces", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.workspaces)}},
		{Route: loopbackauth.Route{Method: "DELETE", Path: "/device/workspaces", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.forgetWorkspace)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/config/project", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.readProject)}},
		{Route: loopbackauth.Route{Method: "PUT", Path: "/config/project", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.saveProject)}},
		{Route: loopbackauth.Route{Method: "PUT", Path: "/config/project/default-person", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.defaultPerson)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/config/members", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.writeMember)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/config/members/{name}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.readMember)}},
		{Route: loopbackauth.Route{Method: "PUT", Path: "/config/members/{name}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.writeMember)}},
		{Route: loopbackauth.Route{Method: "DELETE", Path: "/config/members/{name}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.removeMember)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/config/members/{name}/avatar", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.avatar)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/config/members/{name}/avatar", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.uploadAvatar)}, limit: setup.AvatarLimit + (64 << 10)},
		{Route: loopbackauth.Route{Method: "GET", Path: "/identities", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.identities)}},
		{Route: loopbackauth.Route{Method: "DELETE", Path: "/identities/{name}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.deleteIdentity)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/team", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.team)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/transcripts/settings", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.transcriptSettings)}},
		{Route: loopbackauth.Route{Method: "PUT", Path: "/transcripts/settings", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.transcriptSettings)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/service/settings", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.serviceSettings)}},
		{Route: loopbackauth.Route{Method: "PATCH", Path: "/service/settings", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.serviceSettings)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/chat/receive-state/reset", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.resetChatReceive)}, stopping: true},
		{Route: loopbackauth.Route{Method: "GET", Path: "/scheduler/status", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.schedulerStatus)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/scheduler/start", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.schedulerStart)}, stopping: true},
		{Route: loopbackauth.Route{Method: "POST", Path: "/scheduler/stop", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.schedulerStop)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/service/ticket-load", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.ticketLoad)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/member/run", Auth: loopbackauth.MachineMember, Handler: http.HandlerFunc(a.memberRun)}, limit: protocol.MaxMemberRequest + protocol.MaxMemberBundle + 1},
		{Route: loopbackauth.Route{Method: "POST", Path: "/member/git", Auth: loopbackauth.MachineMember, Handler: http.HandlerFunc(a.memberGit)}, limit: protocol.MaxMemberRequest + protocol.MaxMemberBundle + 1},
		{Route: loopbackauth.Route{Method: "POST", Path: "/member/plan", Auth: loopbackauth.MachineMember, Handler: http.HandlerFunc(a.memberPlan)}, limit: protocol.MaxMemberRequest + 1},
		{Route: loopbackauth.Route{Method: "POST", Path: "/git-credentials", Auth: loopbackauth.OwnerOrMember, Handler: http.HandlerFunc(a.gitCredentials)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/member/redaction-keys", Auth: loopbackauth.MachineMember, Handler: http.HandlerFunc(a.memberRedactionKeys)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/health", Auth: loopbackauth.AnyMachine, Handler: http.HandlerFunc(a.health)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/clients/{target}", Auth: loopbackauth.AnyMachine, Handler: http.HandlerFunc(a.clientManifest)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/clients/{target}/binary", Auth: loopbackauth.AnyMachine, Handler: http.HandlerFunc(a.clientBinary)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/shutdown", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.shutdown)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/session", Auth: loopbackauth.Session, Handler: http.HandlerFunc(a.session)}},
		// A client asks before trusting the port enough to send its token.
		{Route: loopbackauth.Route{Method: "POST", Path: "/local-api/proof", Auth: loopbackauth.Public, Handler: http.HandlerFunc(a.proof)}},
		// The entry code is the credential; a browser holds nothing else yet.
		{Route: loopbackauth.Route{Method: "POST", Path: "/session", Auth: loopbackauth.Public, Handler: http.HandlerFunc(a.startSession)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/session/links", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.entryLink)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/commands/run", Auth: loopbackauth.OwnerOrMember, Handler: http.HandlerFunc(a.runCommand)},
			stopping: true, limit: 32 << 20},
		{Route: loopbackauth.Route{Method: "GET", Path: "/commands/options", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.commandOptions)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/commands/routine-options", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.routineOptions)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/commands/author", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.authorCommand)}, stopping: true},
		{Route: loopbackauth.Route{Method: "GET", Path: "/commands/files", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.commandFiles)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/commands/files/{id}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.commandFile)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/commands/files/{id}/execution-status", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.executionStatus)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/commands/files", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.createCommandFile)}, limit: fileRequestLimit},
		{Route: loopbackauth.Route{Method: "PUT", Path: "/commands/files/{id}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.updateCommandFile)}, limit: fileRequestLimit},
		{Route: loopbackauth.Route{Method: "DELETE", Path: "/commands/files/{id}", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.deleteCommandFile)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/commands/author/apply", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.applyCommandChanges)}, limit: 10 * fileRequestLimit},
		{Route: loopbackauth.Route{Method: "GET", Path: "/commands/runs/{id}", Auth: loopbackauth.OwnerOrMember, Handler: http.HandlerFunc(a.runResult)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/commands/runs/{id}/cancel", Auth: loopbackauth.OwnerOrMember, Handler: http.HandlerFunc(a.cancelRun)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/commands/input-files", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.uploadInput)},
			limit: commands.InputFileRequestLimit},
		{Route: loopbackauth.Route{Method: "GET", Path: "/config/intelligences", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.readIntelligence)}},
		{Route: loopbackauth.Route{Method: "PUT", Path: "/config/intelligences", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.saveIntelligence)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/intelligences/model-providers", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.providers)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/intelligences/decisions/options", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.decisionOptions)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/intelligences/decisions/credential", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.decisionCredential)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/intelligences/cli-agents/{agent}/login", Auth: loopbackauth.Public, Handler: http.HandlerFunc(a.browserLogin)}, stopping: true},
		{Route: loopbackauth.Route{Method: "DELETE", Path: "/intelligences/cli-agents/{agent}/login", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.deleteLogin)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/intelligences/cli-agents/{agent}/usage", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.toolUsage)}, stopping: true},
		{Route: loopbackauth.Route{Method: "PUT", Path: "/intelligences/cli-agents/{agent}/selection", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.selectTool)}},
		{Route: loopbackauth.Route{Method: "GET", Path: "/intelligences/agent-environment", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.environmentStatus)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/intelligences/agent-environment/build", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.buildEnvironment)},
			stopping: true},
		{Route: loopbackauth.Route{Method: "GET", Path: "/intelligences/agent-environment/images", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.environmentImages)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/intelligences/agent-environment/ci-images", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.loadCIImage)}},
		{Route: loopbackauth.Route{Method: "POST", Path: "/intelligences/agent-environment/ci-images/state", Auth: loopbackauth.OwnerSession, Handler: http.HandlerFunc(a.ciImagesState)}},
	}
}

// reserved is the namespace of GuildBotics' own paths, which nothing else
// answers, the code host included.
var reserved = loopbackauth.Route{Path: "/-/guildbotics/{path...}", Auth: loopbackauth.Public,
	Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })}

// Handler serves the API, the screens and the embedded code host.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, r := range a.routes() {
		loopbackauth.Handle(mux, Prefix, []loopbackauth.Route{r.Route}, a.admit(r))
	}
	loopbackauth.Handle(mux, "", append(uiRoutes(a.ui), reserved), routed)
	if a.codeHost {
		// Everything else is the code host's, which classifies its own.
		mux.Handle("/", routed(loopbackauth.Route{}, http.HandlerFunc(a.serveCodeHost)))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &writer{ResponseWriter: w}
		// Refused before anything runs for it, except the code host's
		// hooks, which carry their own secret.
		if !a.codeHost || !slices.Contains(a.hookPaths, r.URL.EscapedPath()) {
			if err := loopbackauth.CheckRequest(a.auth.BaseURL(), r); err != nil {
				rw.routed = true
				code := "origin_mismatch"
				if err == loopbackauth.Misdirected {
					code = "misdirected"
				}
				fail(rw, r, err.(loopbackauth.Refusal).Status(), code, nil)
				return
			}
		}
		mux.ServeHTTP(rw, r)
		if !rw.wrote {
			rw.WriteHeader(http.StatusOK)
		}
	})
}

func (a *API) serveCodeHost(w http.ResponseWriter, r *http.Request) {
	handler := a.codeHostHandler.Load()
	if handler == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	(*handler).ServeHTTP(w, r)
}

// admit authenticates a request for r as its classification says, refuses
// new work while the server stops, and limits the body.
func (a *API) admit(r route) func(loopbackauth.Route, http.Handler) http.Handler {
	return func(lr loopbackauth.Route, next http.Handler) http.Handler {
		return routed(lr, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch lr.Auth {
			case loopbackauth.BackupMachine:
				if a.auth.BackupGeneration(req.Header) == "" {
					deny(w, req, auth.Unauthorized)
					return
				}
			case loopbackauth.Session:
				if denied := a.auth.AuthenticateSession(req.Method, req.Header); denied != 0 {
					deny(w, req, denied)
					return
				}
			case loopbackauth.OwnerSession, loopbackauth.OwnerOrMember, loopbackauth.MachineMember, loopbackauth.AnyMachine:
				if strings.HasPrefix(lr.Path, "/clients/") && a.auth.Download(req.Header.Get("X-GuildBotics-Join")) {
					break
				}
				if generation := a.auth.MachineGeneration(req.Header); generation != "" {
					roles := []auth.Role{auth.Owner}
					switch lr.Auth {
					case loopbackauth.MachineMember:
						roles = []auth.Role{auth.Member}
					case loopbackauth.OwnerOrMember:
						roles = append(roles, auth.Member)
					case loopbackauth.AnyMachine:
						roles = append(roles, auth.Member, auth.Runner)
					}
					if !a.auth.Allows(generation, roles...) {
						key := "cli.server.machine_role"
						if !a.auth.Allows(generation, auth.Owner, auth.Member, auth.Runner) {
							key = "cli.server.machine_revoked"
						}
						refuse(w, req, &commands.Refusal{Status: http.StatusUnauthorized, Code: "machine_revoked", Key: key})
						return
					}
					break
				}
				if lr.Auth == loopbackauth.MachineMember && len(req.Header.Values("Authorization")) == 0 && !a.auth.BrowserRole(req.Header, auth.Member) {
					deny(w, req, auth.Unauthorized)
					return
				}
				if denied := a.auth.Authenticate(req.Method, req.Header, false); denied != 0 {
					deny(w, req, denied)
					return
				}
			}
			if r.stopping && a.Shutdown.Stopping() {
				fail(w, req, http.StatusServiceUnavailable, "server_stopping", nil)
				return
			}
			limit := r.limit
			if limit == 0 {
				limit = defaultBodyLimit
			}
			req.Body = http.MaxBytesReader(w, req.Body, limit)
			if lr.Path == "/device/workspaces" && lr.Method == "DELETE" {
				a.storageAccess.Lock()
				defer a.storageAccess.Unlock()
			} else if strings.HasPrefix(lr.Path, "/config/") || strings.HasPrefix(lr.Path, "/intelligences/") || lr.Path == "/device/workspaces" || lr.Path == "/team" || lr.Path == "/service/settings" || lr.Path == "/transcripts/settings" ||
				lr.Path == "/notes" || strings.HasPrefix(lr.Path, "/commands/files") || lr.Path == "/commands/author/apply" ||
				lr.Path == "/commands/options" || lr.Path == "/commands/routine-options" {
				a.storageAccess.RLock()
				defer a.storageAccess.RUnlock()
			}
			next.ServeHTTP(w, req)
		}))
	}
}

// routed marks the request as answered by a registered route. A path of
// GuildBotics' own spelled with escapes the mux decoded names none of its
// routes, as an undecoded router reads it; the code host reads its own.
func routed(route loopbackauth.Route, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rw, ok := w.(*writer); ok {
			rw.routed = true
		}
		if route.Path != "" && r.URL.RawPath != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// writer gives every response the security headers, and answers 404 for
// whatever the mux would answer by itself: a path no route has, a method
// the path's routes do not take, or a path the mux would redirect to its
// clean form.
type writer struct {
	http.ResponseWriter
	routed, wrote, muted bool
}

func (w *writer) WriteHeader(status int) {
	if w.wrote {
		return
	}
	w.wrote = true
	if !w.routed {
		clear(w.Header())
		status, w.muted = http.StatusNotFound, true
	}
	loopbackauth.Secure(w.Header(), loopbackauth.CSP)
	w.ResponseWriter.WriteHeader(status)
}

func (w *writer) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.muted {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }
