package client

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

// RunOptions are the arguments and deferred input of a command invocation.
type RunOptions struct {
	Spec, Person, Cwd string
	Resume, Cancel    *string
	Args              []string
	Message           func() (string, error)
}

type commandConnection struct {
	owner          *OwnerClient
	data, language string
	env            Environment
	local          bool
}

// RunCommand submits, retrieves, or cancels a run on the selected Hub.
func RunCommand(ctx context.Context, args RunOptions, env Environment, stderr io.Writer) (string, error) {
	language := Language(ctx, env.Lookup)
	if args.Cancel != nil && !validRunID(*args.Cancel) {
		return "", errors.New(base.T(language, "cli.run.invalid_id"))
	}
	data, err := base.DataDir(env.Lookup)
	if err != nil {
		return "", err
	}
	owner, local, err := cliServer(ctx, data, language, env)
	if err != nil {
		return "", err
	}
	connection := commandConnection{owner: owner, data: data, language: language, env: env, local: local}
	switch {
	case args.Cancel != nil:
		return connection.cancel(ctx, *args.Cancel)
	case args.Resume != nil:
		return connection.collect(ctx, *args.Resume, stderr)
	default:
		return connection.run(ctx, args, stderr)
	}
}

// runPayload emits the optional members that the Rust client included with
// its preflight and submission. The server also accepts them being absent.
type runPayload struct {
	Preflight                   bool              `json:"preflight"`
	Remotes                     map[string]string `json:"remotes"`
	ClientCwd                   *string           `json:"client_cwd"`
	Upload                      *jsontext.Value   `json:"upload"`
	Command                     string            `json:"command"`
	Args                        []string          `json:"args"`
	Person                      *string           `json:"person"`
	Message                     string            `json:"message"`
	Cwd                         *string           `json:"cwd"`
	InputIDs                    []string          `json:"input_ids"`
	ExpectedWorkspace           *string           `json:"expected_workspace"`
	RequestID                   *string           `json:"request_id"`
	ExpectedCommandFileID       *string           `json:"expected_command_file_id,omitzero"`
	ExpectedCommandFileRevision *string           `json:"expected_command_file_revision,omitzero"`
}

type runHealth struct {
	Workspace string  `json:"workspace_id"`
	Instance  *string `json:"service_instance_id"`
	Time      *uint64 `json:"command_time"`
}

type runDeclaration struct {
	ReadOnly bool     `json:"read_only"`
	Person   string   `json:"person"`
	Remotes  []string `json:"remotes"`
}

func (c commandConnection) run(ctx context.Context, args RunOptions, stderr io.Writer) (string, error) {
	home := base.UserHome(c.env.Lookup)
	if home == "" {
		return "", errors.New(base.T(c.language, "cli.workspace.home_required"))
	}
	var health runHealth
	if err := c.owner.health(ctx, &health); err != nil {
		return "", err
	}
	root, err := c.workspace(health.Workspace)
	if err != nil {
		return "", err
	}
	if health.Workspace == "" || health.Instance == nil || health.Time == nil {
		return "", c.invalidOutput()
	}
	source := args.Cwd
	if source == "" {
		source = c.env.Cwd
	}
	if !filepath.IsAbs(source) {
		source = c.env.Cwd + string(filepath.Separator) + source
	}
	source, err = base.NormalizePath(source, "")
	if err != nil {
		return "", err
	}
	registered, err := workspace.Registered(c.data)
	if err != nil {
		return "", c.worktreeRefused(RegistryError(err, c.language))
	}
	target := source
	if !c.local {
		if err := environment.ClientDirectory(source, home, registered); err != nil {
			return "", c.worktreeRefused(err)
		}
		target, err = environment.GuestPath(source)
		if err != nil {
			return "", localizedFailure(err, c.language)
		}
	}
	name, inline, _ := strings.Cut(args.Spec, "@")
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New(base.T(c.language, "cli.run.empty_command"))
	}
	person := args.Person
	if person == "" {
		person = strings.TrimSpace(inline)
	}
	message, err := args.Message()
	if err != nil {
		return "", err
	}
	if !utf8.ValidString(message) {
		return "", errors.New("stream did not contain valid UTF-8")
	}
	git := base.IsolatedGit{Program: c.env.Git, Env: c.env.Entries}
	remotes, err := environment.WorktreeRemotes(git, source)
	if err != nil {
		return "", err
	}
	request := protocol.RunRequest{
		Preflight: true, Remotes: remotes, ClientCwd: &target,
		Command: name, Args: args.Args, Message: message, ExpectedWorkspace: &health.Workspace,
	}
	if person != "" {
		request.Person = &person
	}
	declaration, err := c.preflight(ctx, request)
	if err != nil {
		return "", err
	}
	copy, err := c.copyPlan(source, target, root, home, registered, declaration.ReadOnly)
	if err != nil {
		return "", err
	}
	id := fmt.Sprintf("%s.%d.%s", *health.Instance, *health.Time, uuid.New())
	if !validRunID(id) {
		return "", c.invalidOutput()
	}
	request.Preflight, request.RequestID, request.Person = false, &id, &declaration.Person
	capture := func(accepted []string) (bool, error) {
		if copy == nil {
			return false, nil
		}
		temp := filepath.Join(c.data, "run")
		if err := os.MkdirAll(temp, 0o700); err != nil {
			return false, err
		}
		upload, err := environment.CaptureWorktreeUploadIncremental(git, temp, copy, accepted)
		if failure, ok := errors.AsType[*environment.WorktreeCaptureError](err); ok {
			return false, errors.New(failure.Failure().Text(c.language))
		}
		if err != nil {
			return false, err
		}
		payload, err := json.Marshal(upload)
		if err != nil {
			return false, err
		}
		value := jsontext.Value(payload)
		request.Upload = &value
		return upload.Git != nil && len(upload.Git.Bases) > 0, saveWriteback(c.data, id, copy, upload.Copied())
	}
	shallow, err := capture(declaration.Remotes)
	if err != nil {
		return "", err
	}
	fmt.Fprintln(stderr, base.T(c.language, "cli.run.receipt", "id", id))
	retry, err := c.submit(ctx, request, id, shallow)
	if err != nil {
		return "", err
	}
	if retry {
		if _, err := capture(nil); err != nil {
			return "", err
		}
		if _, err := c.submit(ctx, request, id, false); err != nil {
			return "", err
		}
	}
	return c.collect(ctx, id, stderr)
}

func (c commandConnection) workspace(expected string) (string, error) {
	if !c.local {
		return "", nil
	}
	root, err := WorkspaceSelection(c.data, "", c.language, "cli.member.client.workspace_required", c.env.Lookup)
	if err != nil {
		return "", err
	}
	if err := workspace.Register(c.data, root); err != nil {
		return "", RegistryError(err, c.language)
	}
	identity, found, err := workspace.ReadWorkspaceIdentity(root)
	if err != nil {
		return "", err
	}
	if !found || expected != identity.WorkspaceID {
		return "", errors.New(base.T(c.language, "cli.run.workspace_mismatch"))
	}
	return root, nil
}

func (c commandConnection) preflight(ctx context.Context, request protocol.RunRequest) (runDeclaration, error) {
	var response struct {
		Output string `json:"output"`
	}
	if err := c.owner.Post(ctx, "/commands/run", runPayload(request), &response); err != nil {
		return runDeclaration{}, err
	}
	var declaration runDeclaration
	if err := base.DecodeJSON([]byte(response.Output), &declaration); err != nil {
		return runDeclaration{}, base.ResponseDecodeError(c.language, "Hub command declaration", err)
	}
	return declaration, nil
}

func (c commandConnection) copyPlan(source, target, root, home string, registered []string, readOnly bool) (*environment.WorktreeCopy, error) {
	lock := filepath.Join(c.data, "run", "worktree-write-back.lock")
	if !c.local {
		if readOnly {
			return nil, nil
		}
		return environment.NewWorktreeCopy(source, target, []string{".git", ".guildbotics"}, lock)
	}
	access, err := environment.Resolve(environment.Exposure{Workspace: root, Home: home, Registered: registered, ReadOnly: readOnly})
	if err != nil {
		return nil, c.worktreeRefused(err)
	}
	if _, err := environment.WorkingDirectory(source, access.Denied); err != nil {
		return nil, c.worktreeRefused(err)
	}
	if readOnly {
		return nil, nil
	}
	copy, err := environment.CopyPlan(source, access, nil, lock)
	if err != nil {
		return nil, c.worktreeRefused(err)
	}
	return copy, nil
}

func (c commandConnection) submit(ctx context.Context, request protocol.RunRequest, id string, shallow bool) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, protocol.HistoryTimeout+requestTimeout)
	defer cancel()
	res, err := c.owner.postJSON(ctx, "/commands/run", runPayload(request))
	if err != nil {
		// The request may have reached the Hub. Read its receipt without replaying it.
		return false, nil
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusConflict && shallow {
		var answer struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := json.UnmarshalRead(res.Body, &answer); err != nil {
			return false, err
		}
		if answer.Code == "command_history_required" {
			return true, nil
		}
		if err := removeWriteback(c.data, id); err != nil {
			return false, err
		}
		return false, runRefusal(res.StatusCode, answer.Message)
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != http.StatusRequestTimeout {
		if err := removeWriteback(c.data, id); err != nil {
			return false, err
		}
	}
	return false, checked(res)
}

func (c commandConnection) cancel(ctx context.Context, id string) (string, error) {
	var answer struct {
		RequestID *string `json:"request_id"`
	}
	if err := c.owner.Post(ctx, "/commands/runs/"+id+"/cancel", nil, &answer); err != nil {
		return "", err
	}
	if answer.RequestID != nil {
		if !validRunID(*answer.RequestID) {
			return "", errors.New(base.T(c.language, "cli.run.invalid_id"))
		}
		if err := removeWriteback(c.data, *answer.RequestID); err != nil {
			return "", err
		}
	}
	return base.T(c.language, "cli.run.cancelled", "id", id), nil
}

func (c commandConnection) collect(ctx context.Context, id string, stderr io.Writer) (string, error) {
	if !validRunID(id) {
		return "", errors.New(base.T(c.language, "cli.run.invalid_id"))
	}
	saved, err := loadWriteback(c.data, id)
	if err != nil {
		return "", err
	}
	for {
		var answer struct {
			State  string         `json:"state"`
			Status int            `json:"status"`
			Result jsontext.Value `json:"result"`
		}
		if err := c.receipt(ctx, id, &answer); err != nil {
			return "", err
		}
		switch answer.State {
		case "running":
			if err := stopAfter(ctx, 500*time.Millisecond); err != nil {
				return "", err
			}
		case "finished":
			return c.finish(ctx, id, answer.Status, answer.Result, saved, stderr)
		default:
			return "", c.invalidOutput()
		}
	}
}

// A result can include a complete worktree change manifest.
func (c commandConnection) receipt(ctx context.Context, id string, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	res, err := c.owner.request(ctx, http.MethodGet, "/commands/runs/"+id, "", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return err
	}
	return json.UnmarshalRead(res.Body, answer)
}

func (c commandConnection) finish(ctx context.Context, id string, status int, body jsontext.Value, saved *savedWriteback, stderr io.Writer) (string, error) {
	if status < 100 || status > 999 {
		return "", c.invalidOutput()
	}
	if status < 200 || status >= 300 {
		if err := removeWriteback(c.data, id); err != nil {
			return "", err
		}
		var reply struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &reply)
		return "", runRefusal(status, reply.Message)
	}
	var result struct {
		Output  *string `json:"output"`
		Changes *string `json:"worktree_changes"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", base.ResponseDecodeError(c.language, "Hub command result", err)
	}
	if result.Output == nil {
		return "", c.invalidOutput()
	}
	if result.Changes != nil {
		if saved == nil {
			fmt.Fprintln(stderr, base.T(c.language, "cli.run.resume_no_writeback"))
		} else {
			copy, err := saved.copy(c.data)
			if err != nil {
				return "", c.worktreeRefused(err)
			}
			if err := environment.WriteBack(ctx, copy, []byte(saved.Copied), []byte(*result.Changes)); err != nil {
				return "", localizedFailure(err, c.language)
			}
		}
	}
	return *result.Output, removeWriteback(c.data, id)
}

func runRefusal(status int, message string) error {
	if strings.TrimSpace(message) != "" {
		return errors.New(message)
	}
	return fmt.Errorf("HTTP %d %s", status, http.StatusText(status))
}

func (c commandConnection) invalidOutput() error {
	return errors.New(base.T(c.language, "cli.run.invalid_output"))
}

func (c commandConnection) worktreeRefused(err error) error {
	return errors.New(base.T(c.language, "cli.run.worktree_refused", "reason", err.Error()))
}

func localizedFailure(err error, language string) error {
	var failure interface{ Text(string) string }
	if errors.As(err, &failure) {
		return errors.New(failure.Text(language))
	}
	return err
}
