package client

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

// RunOptions are the arguments and deferred input of a command invocation.
type RunOptions struct {
	Spec, Person   string
	Resume, Cancel *string
	Args           []string
	Message        func() (string, error)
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

type runHealth struct {
	Workspace string  `json:"workspace_id"`
	Instance  *string `json:"service_instance_id"`
	Time      *uint64 `json:"command_time"`
}

func (c commandConnection) run(ctx context.Context, args RunOptions, stderr io.Writer) (string, error) {
	var health runHealth
	if err := c.owner.health(ctx, &health); err != nil {
		return "", err
	}
	if err := c.checkWorkspace(health.Workspace); err != nil {
		return "", err
	}
	if health.Workspace == "" || health.Instance == nil || health.Time == nil {
		return "", c.invalidOutput()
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
	request := protocol.RunRequest{
		Command: name, Args: args.Args, Message: message, ExpectedWorkspace: &health.Workspace,
	}
	if person != "" {
		request.Person = &person
	}
	id := fmt.Sprintf("%s.%d.%s", *health.Instance, *health.Time, uuid.New())
	if !validRunID(id) {
		return "", c.invalidOutput()
	}
	request.RequestID = &id
	fmt.Fprintln(stderr, base.T(c.language, "cli.run.receipt", "id", id))
	if err := c.submit(ctx, request); err != nil {
		return "", err
	}
	return c.collect(ctx, id, stderr)
}

func (c commandConnection) checkWorkspace(expected string) error {
	if !c.local {
		return nil
	}
	root, err := WorkspaceSelection(c.data, "", c.language, "cli.member.client.workspace_required", c.env.Lookup)
	if err != nil {
		return err
	}
	if err := workspace.Register(c.data, root); err != nil {
		return RegistryError(err, c.language)
	}
	identity, found, err := workspace.ReadWorkspaceIdentity(root)
	if err != nil {
		return err
	}
	if !found || expected != identity.WorkspaceID {
		return errors.New(base.T(c.language, "cli.run.workspace_mismatch"))
	}
	return nil
}

func (c commandConnection) submit(ctx context.Context, request protocol.RunRequest) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	res, err := c.owner.postJSON(ctx, "/commands/run", request)
	if err != nil {
		return nil
	} // Check the receipt without replaying a possibly accepted request.
	defer res.Body.Close()
	return checked(res)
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
	}
	return base.T(c.language, "cli.run.cancelled", "id", id), nil
}

func (c commandConnection) collect(ctx context.Context, id string, stderr io.Writer) (string, error) {
	if !validRunID(id) {
		return "", errors.New(base.T(c.language, "cli.run.invalid_id"))
	}
	lastWait := ""
	for {
		var answer struct {
			WaitReason string         `json:"wait_reason"`
			State      string         `json:"state"`
			Status     int            `json:"status"`
			Result     jsontext.Value `json:"result"`
		}
		if err := c.receipt(ctx, id, &answer); err != nil {
			return "", err
		}
		switch answer.State {
		case "running":
			if answer.WaitReason != lastWait {
				lastWait = answer.WaitReason
				switch lastWait {
				case "no_runner", "no_tool", "runner_offline", "runner_unavailable":
					fmt.Fprintln(stderr, base.T(c.language, "cli.run."+lastWait))
				}
			}
			if err := stopAfter(ctx, 500*time.Millisecond); err != nil {
				return "", err
			}
		case "finished":
			return c.finish(answer.Status, answer.Result)
		default:
			return "", c.invalidOutput()
		}
	}
}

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

func (c commandConnection) finish(status int, body jsontext.Value) (string, error) {
	if status < 100 || status > 999 {
		return "", c.invalidOutput()
	}
	if status < 200 || status >= 300 {
		var reply struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &reply)
		return "", runRefusal(status, reply.Message)
	}
	var result struct {
		Output *string `json:"output"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", base.ResponseDecodeError(c.language, "Hub command result", err)
	}
	if result.Output == nil {
		return "", c.invalidOutput()
	}
	return *result.Output, nil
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

func localizedFailure(err error, language string) error {
	var failure interface{ Text(string) string }
	if errors.As(err, &failure) {
		return errors.New(failure.Text(language))
	}
	return err
}

func validRunID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '.' || r == '-')
	})
}
