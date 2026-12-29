package api

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	memberops "guildbotics/go/internal/server/ops/member"
	"guildbotics/go/internal/workspace"
)

func (a *API) memberRedactionKeys(w http.ResponseWriter, r *http.Request) {
	roots := []string{a.identityRoot}
	if selected := a.Selected().Workspace; selected != "" {
		roots = append(roots, selected)
	}
	keys := []string{}
	for _, root := range roots {
		names, err := config.ReadSecretIndex(filepath.Join(root, ".guildbotics", "config"))
		if err != nil {
			fail(w, r, http.StatusInternalServerError, "internal_error", nil)
			return
		}
		keys = append(keys, names...)
	}
	slices.Sort(keys)
	reply(w, http.StatusOK, slices.Compact(keys))
}

func (a *API) memberPlan(w http.ResponseWriter, r *http.Request) { a.memberRequest(w, r, true, false) }
func (a *API) memberRun(w http.ResponseWriter, r *http.Request)  { a.memberRequest(w, r, false, false) }

func (a *API) memberGit(w http.ResponseWriter, r *http.Request) {
	a.memberRequest(w, r, false, true)
}

type memberInput struct {
	request protocol.MemberRequest
	file    *os.File
	binary  bool
}

func (i memberInput) close() {
	if i.file != nil {
		defer os.Remove(i.file.Name())
		i.file.Close()
	}
}

func readMemberInput(w http.ResponseWriter, r *http.Request, plan, git bool, directory string) (memberInput, bool) {
	var input memberInput
	var data []byte
	var err error
	var stream *bufio.Reader
	input.binary = git || !plan && r.Header.Get("Content-Type") == "application/octet-stream"
	if input.binary {
		stream = bufio.NewReader(r.Body)
		data, err = protocol.ReadMemberLine(stream, protocol.MaxMemberRequest)
	} else {
		data, err = io.ReadAll(io.LimitReader(r.Body, protocol.MaxMemberRequest+1))
	}
	if errors.Is(err, protocol.ErrMemberLimit) || len(data) > protocol.MaxMemberRequest {
		fail(w, r, http.StatusRequestEntityTooLarge, "member_request_too_large", nil)
		return input, false
	}
	if err == nil {
		input.request, err = protocol.ReadMemberRequest(data)
	}
	if err != nil {
		fail(w, r, http.StatusUnprocessableEntity, "member_invalid_request", nil)
		return input, false
	}
	if !input.binary {
		return input, true
	}
	command, parseErr := member.Parse(input.request.Arguments)
	attachment := parseErr == nil && !command.Help && command.Has("file")
	if attachment == git || attachment && input.request.Phase != nil {
		fail(w, r, http.StatusUnprocessableEntity, "member_invalid_request", nil)
		return input, false
	}
	limit, code := int64(protocol.MaxMemberBundle), "member_request_too_large"
	if attachment {
		limit, code = protocol.MaxMemberAttachment, "member_attachment_too_large"
		if files := command.List("file"); len(files) > 0 {
			limit = int64(len(files)) * (protocol.MaxMemberAttachment + 4)
		}
	}
	input.file, err = os.CreateTemp(directory, "guildbotics-member-*")
	if err != nil {
		fail(w, r, http.StatusInternalServerError, "member_invalid_request", nil)
		return input, false
	}
	n, err := io.Copy(input.file, io.LimitReader(stream, limit+1))
	if n > limit {
		input.close()
		fail(w, r, http.StatusRequestEntityTooLarge, code, nil)
		return input, false
	}
	if err == nil {
		_, err = input.file.Seek(0, io.SeekStart)
	}
	if err != nil {
		input.close()
		fail(w, r, http.StatusUnprocessableEntity, "member_invalid_request", nil)
		return input, false
	}
	return input, true
}

func (a *API) memberRequest(w http.ResponseWriter, r *http.Request, plan, git bool) {
	input, ok := readMemberInput(w, r, plan, git, a.data)
	if !ok {
		return
	}
	release, ok := a.Admit()
	if !ok {
		input.close()
		fail(w, r, http.StatusConflict, "command_workspace_changing", nil)
		return
	}
	selected := a.Selected().Workspace
	if selected == "" {
		release()
		input.close()
		refuseMemberWorkspace(w, r, "—")
		return
	}
	identity, found, err := workspace.ReadWorkspaceIdentity(selected)
	if err == nil && !found {
		identity, err = workspace.EnsureWorkspaceIdentity(a.identityRoot, selected, a.now())
	}
	if err != nil {
		release()
		input.close()
		refuseMemberWorkspace(w, r, selected)
		return
	}
	code := protocol.ValidateMemberRequest(input.request, base.BuildVersion(), identity.WorkspaceID, input.binary)
	if code != "" {
		release()
		input.close()
		switch code {
		case "member_workspace_mismatch":
			refuseMemberWorkspace(w, r, selected)
		case "member_version_mismatch":
			fail(w, r, http.StatusConflict, code, nil)
		case "member_request_too_large":
			fail(w, r, http.StatusRequestEntityTooLarge, code, nil)
		default:
			fail(w, r, http.StatusUnprocessableEntity, code, nil)
		}
		return
	}
	service := a.memberService(selected)
	// Leave time to report an unconfirmed handoff before the HTTP timeout.
	service.InstructionDeadline = time.Now().Add(a.memberTimeout / 2)
	answer := make(chan memberops.Response, 1)
	if !a.MemberWork.Go(func(ctx context.Context) {
		defer release()
		defer input.close()
		var incoming io.Reader
		if input.file != nil {
			incoming = input.file
		}
		answer <- service.Execute(ctx, input.request, plan, incoming, nil)
	}) {
		release()
		input.close()
		fail(w, r, http.StatusConflict, "member_backend_closing", nil)
		return
	}
	timer := time.NewTimer(a.memberTimeout)
	defer timer.Stop()
	var response memberops.Response
	select {
	case response = <-answer:
	case <-r.Context().Done():
		return
	case <-timer.C:
		response.Result = protocol.MemberResult{ExitCode: 124, Stderr: base.T(language(r), "app_api.errors.member_timed_out")}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if protocol.WriteMemberLine(w, response.Result) == nil {
		_, _ = w.Write(response.Payload)
	}
}

func refuseMemberWorkspace(w http.ResponseWriter, r *http.Request, selected string) {
	refuse(w, r, &commands.Refusal{Status: http.StatusConflict, Code: "member_workspace_mismatch", Params: []string{"workspace", selected}})
}

// memberApp is the embedded code host the member operations use, if any.
func (a *API) memberApp() *branvil.App {
	if handler := a.codeHostHandler.Load(); handler != nil {
		return codeHostApp(*handler)
	}
	return nil
}

func codeHostApp(handler http.Handler) *branvil.App {
	if provider, ok := handler.(interface{ MemberApp() *branvil.App }); ok {
		return provider.MemberApp()
	}
	return nil
}

func (a *API) memberService(selected string) memberops.Service {
	return memberops.Service{ChatIdentities: &a.chatIdentities, ChatTransport: a.chatTransport, Offer: a.commands.Offer, Instruct: a.scheduler.Instruct, Boundary: a.boundary, Workspace: selected, IdentityRoot: a.identityRoot, Data: a.data, MachineName: a.machineName, Keychain: a.keychain, Recorder: a.recorder, Branvil: a.memberApp(), Now: a.now, LocalTime: a.memberLocalTime}
}

func (a *API) memberHandler(selected string, processes *environment.GuestProcesses) host.Handler {
	return func(ctx context.Context, args []string, stdin string, invocation host.Invocation) host.MemberResult {
		return a.memberService(selected).Guest(ctx, args, stdin, invocation, processes)
	}
}
