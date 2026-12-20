package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/member"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

// Environment is the member CLI's process environment supplied at entry.
// Git is the caller's Git, which current-workspace commands run.
type Environment struct {
	Lookup     base.LookupEnv
	Entries    []string
	Cwd, Git   string
	codesign   string
	releaseKey []byte
}

func (env Environment) get(name string) string {
	v, _ := env.Lookup(name)
	return v
}

// RunMember executes the CLI side of the member transport.
func RunMember(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, env Environment) int {
	language := language(ctx, env.Lookup)
	result, err := runMember(ctx, args, stdin, stderr, language, env)
	if err != nil {
		message := err.Error()
		if refusal, ok := errors.AsType[*member.Error](err); ok {
			message = refusal.Render(language)
		}
		fmt.Fprintln(stderr, "Error: "+message)
		return 1
	}
	if _, err := io.WriteString(stdout, result.Stdout); err != nil {
		return 1
	}
	if _, err := io.WriteString(stderr, result.Stderr); err != nil {
		return 1
	}
	if result.ExitCode < 0 || result.ExitCode > 255 {
		return 1
	}
	return result.ExitCode
}

func language(ctx context.Context, lookup base.LookupEnv) string {
	if tag, ok := base.PosixTag(lookup); ok {
		return base.Language(tag)
	}
	return base.Language(base.UILanguage(ctx, lookup))
}

func runMember(ctx context.Context, args []string, stdin io.Reader, stderr io.Writer, language string, env Environment) (protocol.MemberResult, error) {
	var none protocol.MemberResult
	data, err := base.DataDir(env.Lookup)
	if err != nil {
		return none, err
	}
	owner, local, err := cliServer(ctx, data, language, env)
	if err != nil {
		return none, err
	}
	args, explicit, err := workspaceArgument(args, language)
	if err != nil {
		return none, err
	}
	id, err := owner.memberWorkspace(ctx, data, explicit, local, env)
	if err != nil {
		return none, err
	}
	var names []string
	if err := owner.get(ctx, "/member/redaction-keys", &names); err != nil {
		return none, err
	}
	mask := memberRedactor(names, env)
	host, thread := interactiveContext(env)
	request := protocol.MemberRequest{
		Version: base.BuildVersion(), WorkspaceID: id, Arguments: redacted(mask, args),
		InteractiveHost: host, InteractiveThreadKey: thread,
	}
	reply, plan, err := owner.plan(ctx, request)
	if err != nil || plan == nil {
		return reply, err
	}
	if !plan.Memory && !slices.Equal(request.Arguments, args) {
		request.Arguments = args
		reply, plan, err = owner.plan(ctx, request)
		if err != nil || plan == nil {
			return reply, err
		}
	}
	request.Arguments = plan.Arguments
	request.Stdin, err = readMemberContent(*plan, args, stdin, language)
	if err != nil {
		return none, err
	}
	if plan.Memory {
		request.Arguments = redacted(mask, request.Arguments)
		request.Stdin = mask.Local(request.Stdin).(string)
	}
	if plan.Git != nil {
		return owner.runGit(ctx, request, *plan.Git, data, env, stderr)
	}
	if plan.Download {
		request.Arguments = append(request.Arguments, "--format", "json")
	}
	kind := "application/json"
	if len(plan.AttachmentFiles) > 0 && plan.Arguments[0] == "ticket" {
		request.Data = map[string]any{"attachment_name": filepath.Base(plan.AttachmentFiles[0])}
	}
	envelope, err := json.Marshal(request)
	if len(plan.AttachmentFiles) > 0 {
		envelope = append(envelope, '\n')
		for _, p := range plan.AttachmentFiles {
			info, statErr := os.Stat(p)
			if statErr != nil || !info.Mode().IsRegular() {
				return none, member.Refusal("cli.member.attachment_upload_read")
			}
			content, readErr := readLimitedFile(p, protocol.MaxMemberAttachment)
			if errors.Is(readErr, protocol.ErrMemberLimit) {
				return none, member.Refusal("cli.member.attachment_upload_size")
			}
			if readErr != nil {
				return none, member.Refusal("cli.member.attachment_upload_read")
			}
			envelope = plan.AppendAttachment(envelope, content)
		}
		kind = "application/octet-stream"
	}
	if err != nil {
		return none, err
	}
	limit := 0
	if plan.Download {
		limit = member.MaxArtifactBytes
	}
	reply, content, err := owner.exchange(ctx, "/member/run", kind, envelope, limit)
	if err == nil && reply.ExitCode == 0 && plan.Download {
		err = owner.saveDownload(&reply, content, plan.OutputFormat, env)
	}
	return reply, err
}

func workspaceArgument(args []string, language string) ([]string, *string, error) {
	var path *string
	for len(args) > 0 {
		if value, ok := strings.CutPrefix(args[0], "--workspace="); ok {
			path = &value
			args = args[1:]
		} else if args[0] == "--workspace" {
			if len(args) < 2 {
				return nil, nil, errors.New(base.T(language, "cli.member.option_value", "option", "--workspace"))
			}
			path = &args[1]
			args = args[2:]
		} else {
			break
		}
	}
	return args, path, nil
}

func (c *OwnerClient) memberWorkspace(ctx context.Context, data string, explicit *string, local bool, env Environment) (string, error) {
	if !local {
		if explicit != nil {
			return "", member.Refusal("cli.member.client.remote_workspace")
		}
		var response struct {
			WorkspaceID string `json:"workspace_id"`
		}
		if err := c.health(ctx, &response); err != nil {
			return "", err
		}
		if response.WorkspaceID == "" {
			return "", member.Refusal("cli.member.client.remote_workspace_required")
		}
		return response.WorkspaceID, nil
	}
	var chosen string
	var err error
	if explicit != nil {
		chosen, err = callerPath(*explicit, base.UserHome(env.Lookup), env.Cwd)
		if err == nil {
			chosen, err = base.HostDirectory(chosen, false)
		}
	} else {
		config := env.get(workspace.ConfigDirEnv)
		root := env.get(workspace.RootEnv)
		if config == "" && root == "" {
			if cwd := env.Cwd; cwd != "" {
				if info, e := os.Stat(filepath.Join(cwd, ".guildbotics", "config")); e == nil && info.IsDir() {
					root = cwd
				}
			}
		}
		if config != "" {
			root = ""
		}
		chosen, err = workspace.Resolve(data, root, config)
	}
	if err != nil {
		return "", err
	}
	if chosen != "" {
		identity, found, err := workspace.ReadWorkspaceIdentity(chosen)
		if err != nil {
			return "", err
		}
		if found {
			return identity.WorkspaceID, nil
		}
	}
	return "", member.Refusal("cli.member.client.workspace_required")
}

func memberRedactor(names []string, env Environment) observability.Redactor {
	var values []string
	for _, key := range names {
		values = append(values, env.get(key))
	}
	for _, entry := range env.Entries {
		name, value, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(name)
		for _, needle := range []string{"TOKEN", "SECRET", "PASSWORD", "PRIVATE_KEY", "API_KEY"} {
			if strings.Contains(upper, needle) {
				values = append(values, value)
				break
			}
		}
	}
	return observability.RedactorWithMinLength(values, 4)
}

func redacted(mask observability.Redactor, args []string) []string {
	values := make([]string, len(args))
	for i, arg := range args {
		values[i] = mask.Local(arg).(string)
	}
	return values
}

func interactiveContext(env Environment) (string, string) {
	first := func(keys ...string) string {
		for _, key := range keys {
			if value := strings.TrimSpace(env.get(key)); value != "" {
				return value
			}
		}
		return ""
	}
	host := first("GUILDBOTICS_INTERACTIVE_HOST")
	if host == "" {
		switch {
		case first("CODEX_THREAD_ID", "CODEX_SHELL") != "":
			host = "codex"
		case first("CLAUDE_CODE_SESSION_ID", "CLAUDE_SESSION_ID", "CLAUDECODE") != "":
			host = "claude_code"
		default:
			host = "unknown"
		}
	}
	return host, first("GUILDBOTICS_INTERACTIVE_THREAD_KEY", "CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "CLAUDE_SESSION_ID")
}

func readLimited(r io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err == nil && len(data) > limit {
		err = protocol.ErrMemberLimit
	}
	return data, err
}

func readLimitedFile(path string, limit int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readLimited(file, limit)
}

func readMemberContent(plan member.Plan, args []string, stdin io.Reader, language string) (string, error) {
	var data []byte
	var err error
	if plan.ContentFile != nil {
		loc := plan.FileSource
		if loc == nil || loc.Index < 0 || loc.Index >= len(args) || loc.Offset < 0 || loc.Offset > len(args[loc.Index]) {
			return "", member.Refusal("cli.member.client.invalid_response")
		}
		source := args[loc.Index][loc.Offset:]
		data, err = readLimitedFile(source, protocol.MaxMemberContent)
		if err != nil && !errors.Is(err, protocol.ErrMemberLimit) {
			return "", errors.New(base.T(language, "cli.member.content.file_read_failed", "path", source, "error", err.Error()))
		}
		if err == nil && !utf8.Valid(data) {
			return "", member.Refusal("cli.member.content.file_not_utf8", "path", source)
		}
	} else if plan.Stdin {
		data, err = readLimited(stdin, protocol.MaxMemberContent)
	}
	if errors.Is(err, protocol.ErrMemberLimit) {
		return "", member.Refusal("app_api.errors.member_request_too_large")
	}
	if err == nil && !utf8.Valid(data) {
		err = errors.New(base.T(language, "cli.member.content.file_not_utf8", "path", "stdin"))
	}
	return string(data), err
}

func (c *OwnerClient) plan(ctx context.Context, request protocol.MemberRequest) (protocol.MemberResult, *member.Plan, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return protocol.MemberResult{}, nil, err
	}
	result, _, err := c.exchange(ctx, "/member/plan", "application/json", payload, 0)
	if err != nil || result.ExitCode != 0 {
		return result, nil, err
	}
	data, err := base.EncodeJSON(result.Metadata["plan"])
	if err != nil || result.Metadata["plan"] == nil {
		return result, nil, member.Refusal("cli.member.client.invalid_response")
	}
	var wire struct {
		member.Plan
		Result *protocol.MemberResult `json:"result"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return result, nil, base.ResponseDecodeError(c.language, "Hub POST /member/plan", err)
	}
	if wire.Result != nil {
		return *wire.Result, nil, nil
	}
	return result, &wire.Plan, nil
}

func (c *OwnerClient) exchange(ctx context.Context, path, kind string, data []byte, limit int) (protocol.MemberResult, []byte, error) {
	var result protocol.MemberResult
	res, err := c.request(ctx, http.MethodPost, path, kind, bytes.NewReader(data))
	if err != nil {
		return result, nil, err
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return result, nil, err
	}
	reader := bufio.NewReader(res.Body)
	line, err := protocol.ReadMemberLine(reader, protocol.MaxMemberResult)
	if err != nil {
		return result, nil, member.Refusal("cli.member.client.invalid_response")
	}
	if err := json.Unmarshal(line, &result); err != nil {
		return result, nil, base.ResponseDecodeError(c.language, "Hub POST "+path, err)
	}
	size := 0
	if value, exists := result.Metadata["size"]; exists {
		encoded, err := json.Marshal(value)
		if err != nil {
			return result, nil, err
		}
		if err := json.Unmarshal(encoded, &size); err != nil {
			return result, nil, base.ResponseDecodeError(c.language, "Hub POST "+path+" metadata.size", err)
		}
		if size < 0 || size > limit {
			return result, nil, member.Refusal("cli.member.client.invalid_response")
		}
	}
	payload, err := readLimited(reader, size)
	if err != nil || len(payload) != size {
		return result, nil, member.Refusal("cli.member.client.invalid_response")
	}
	return result, payload, nil
}

func (c *OwnerClient) saveDownload(reply *protocol.MemberResult, content []byte, format string, env Environment) error {
	meta, err := json.Marshal(reply.Metadata["download"])
	if err != nil {
		return err
	}
	var download struct {
		Destination string   `json:"destination"`
		Attachment  []string `json:"attachment"`
	}
	if err := json.Unmarshal(meta, &download); err != nil {
		return base.ResponseDecodeError(c.language, "Hub member download metadata", err)
	}
	if download.Destination == "" {
		return member.Refusal("cli.member.client.invalid_response")
	}
	destination, err := callerPath(download.Destination, base.UserHome(env.Lookup), env.Cwd)
	if err != nil {
		return err
	}
	payload := map[string]any{}
	if err := json.Unmarshal([]byte(reply.Stdout), &payload); err != nil {
		return base.ResponseDecodeError(c.language, "Hub member download result", err)
	}
	r := bytes.NewReader(content)
	var files []string
	switch len(download.Attachment) {
	case 0:
		files, err = member.ExtractArtifact(destination, r, int64(len(content)))
	case 2:
		var name string
		name, err = member.SaveAttachment(destination, download.Attachment[0], download.Attachment[1], r)
		files = []string{name}
	default:
		return member.Refusal("cli.member.client.invalid_response")
	}
	if err != nil {
		return err
	}
	payload["destination"], payload["files"] = destination, files
	output, err := member.Format(payload, format, c.language)
	reply.Stdout = output + "\n"
	return err
}
