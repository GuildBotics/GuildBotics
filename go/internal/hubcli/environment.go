package hubcli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/protocol"
	ops "guildbotics/go/internal/server/ops/environment"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/vm"
)

func (e cliEntry) environment(ctx context.Context, action string, args environmentArguments) error {
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	switch action {
	case "terms":
		return e.terms(e.stdout, data, args.Terms.Tool, e.language)
	case "select":
		return e.selectTool(data, *args.Select)
	}
	missing := "cli.member.client.workspace_required"
	if action == "image load" {
		if !args.Image.Load.CI {
			return e.loadImage(ctx, data, string(args.Image.Load.Archive), args.Image.Load.Tag)
		}
		missing = "intelligences.agent_environment.image.workspace_required"
	}
	root, err := e.workspaceFor(data, args.Workspace, missing, true)
	if err != nil {
		return err
	}
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return err
	}
	runtime := &microVMs{home: filepath.Join(data, "msb")}
	service := &ops.Service{Data: data, IdentityRoot: identity, Home: base.UserHome(os.LookupEnv),
		Package: base.PythonPackage(), Runtime: runtime.open, Resolvers: deviceResolvers, Log: slog.Default()}
	tools := service.ToolLogin(e.keys(filepath.Dir(data), e.language))
	switch action {
	case "image load", "image list", "image declare":
		return e.images(ctx, action, service, root, *args.Image)
	case "prune":
		return service.Prune(ctx, root)
	case "remove":
		r, err := runtime.open(ctx)
		if err != nil {
			return err
		}
		names, err := environment.RemoveSnapshots(root, func(path string) error { return r.RemoveSnapshot(ctx, path) })
		if err != nil {
			return err
		}
		if len(names) == 0 {
			fmt.Fprintln(e.stdout, "This device holds no snapshot of the workspace.")
		}
		for _, name := range names {
			fmt.Fprintln(e.stdout, "removed "+name)
		}
	case "build":
		if err := e.buildTerms(data); err != nil {
			return err
		}
		name, built, err := service.BuildSnapshot(ctx, root, args.Build.Force, e.language, func(line string) { fmt.Fprintln(e.stdout, line) })
		if err != nil {
			return err
		}
		state := "already up to date"
		if built {
			state = "ready"
		}
		fmt.Fprintf(e.stdout, "The environment %s is %s.\n", name, state)
	case "status":
		view, err := service.Status(ctx, root, e.language)
		if err != nil {
			return err
		}
		rows, err := e.toolStatus(tools)
		if err != nil {
			return err
		}
		return e.environmentStatus(view.DeviceView, rows, args.Status.Format)
	case "login":
		return e.tool(ctx, tools, root, args.Login.Tool, false)
	case "usage":
		return e.tool(ctx, tools, root, args.Usage.Tool, true)
	}
	return nil
}

func (e cliEntry) loadImage(ctx context.Context, data, archive, tag string) error {
	if err := host.CheckArchive(archive, environment.DeviceArchitecture()); err != nil {
		return err
	}
	runtime := &microVMs{home: filepath.Join(data, "msb")}
	r, err := runtime.open(ctx)
	if err != nil {
		return err
	}
	var tags []string
	if tag != "" {
		tags = []string{tag}
	}
	input := archive
	unpacked, err := host.UncompressedArchive(archive, os.TempDir())
	if err != nil {
		return err
	}
	if unpacked != "" {
		defer os.Remove(unpacked)
		input = unpacked
	}
	loaded, err := r.LoadImage(ctx, input, tags)
	if err != nil {
		return err
	}
	for _, image := range loaded {
		fmt.Fprintf(e.stdout, "loaded %s %s\n", image.Reference, image.ConfigDigest)
	}
	return nil
}

func (e cliEntry) images(ctx context.Context, action string, s *ops.Service, workspace string, args environmentImageArguments) error {
	text := func(key string, values ...string) string {
		return base.T(e.language, "intelligences.agent_environment.image."+key, values...)
	}
	switch action {
	case "image load":
		archive := string(args.Load.Archive)
		loaded, err := e.publishImage(ctx, s.Data, workspace, archive)
		if err != nil {
			return err
		}
		if loaded != nil {
			for _, reference := range loaded {
				fmt.Fprintln(e.stdout, "loaded "+reference)
			}
			return nil
		}
		if arch, err := host.ArchiveArchitecture(archive); err == nil && arch != "" && arch != environment.DeviceArchitecture() {
			fmt.Fprintln(e.stdout, text("no_ci_runner"))
			return nil
		}
		if err := e.loadImage(ctx, s.Data, archive, ""); err != nil {
			return err
		}
		fmt.Fprintln(e.stdout, text("ci_local_only"))
	case "image list":
		result := s.Images(ctx, workspace, e.language)
		if args.List.Format == "json" {
			return printJSON(e.stdout, map[string]any{"architecture": result.Architecture, "images": result.Images}, true)
		}
		fmt.Fprintln(e.stdout, "architecture: "+result.Architecture)
		if len(result.Images) == 0 {
			fmt.Fprintln(e.stdout, text("empty"))
		}
		for _, image := range result.Images {
			marker := ""
			if image.Declared {
				marker = " " + text("declared")
			}
			fmt.Fprintf(e.stdout, "%s %s%s\n", image.Reference, image.Digest, marker)
		}
	case "image declare":
		declaration := args.Declare
		templates := filepath.Join(s.Package, "templates")
		digests := make(map[string]string)
		for _, entry := range declaration.Digest {
			arch, digest, _ := strings.Cut(string(entry), "=")
			digests[arch] = digest
		}
		if declaration.Reference != nil && len(digests) == 0 {
			recipe, err := environment.LoadRecipe(templates, nil)
			if err != nil {
				return err
			}
			runtime, err := s.Runtime(ctx)
			if err != nil {
				return err
			}
			arch := environment.DeviceArchitecture()
			digest, err := runtime.HeldImageDigest(ctx, *declaration.Reference, recipe.Image, arch)
			if err != nil {
				return err
			}
			if digest == "" {
				return errors.New(text("missing", "reference", *declaration.Reference, "architecture", arch,
					"command", environment.ImageLoadCommand(filepath.Dir(s.Data))))
			}
			digests[arch] = digest
		}
		image, err := ops.Declare(s.IdentityRoot, workspace, templates, declaration.Reference, digests)
		if err != nil {
			return err
		}
		if image == nil {
			recipe, err := environment.LoadRecipe(templates, nil)
			if err != nil {
				return err
			}
			fmt.Fprintf(e.stdout, "image: %s (GuildBotics default)\n", recipe.Image)
		} else {
			for _, arch := range slices.Sorted(maps.Keys(image.Digests)) {
				fmt.Fprintf(e.stdout, "%s %s %s\n", image.Reference, arch, image.Digests[arch])
			}
		}
	}
	return nil
}

func (e cliEntry) publishImage(ctx context.Context, data, workspace, archive string) ([]string, error) {
	offered, err := ops.CIImagesOffered(workspace)
	if err != nil || !offered {
		return nil, err
	}
	path, err := base.Canonicalize(archive)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		//lint:ignore ST1005 Preserve the existing CLI sentence.
		return nil, errors.New("The archive is not a regular file")
	}
	fmt.Fprintln(e.stdout, base.T(e.language, "intelligences.agent_environment.image.loading_ci", "archive", path))
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return nil, err
	}
	owner, err := client.ConnectLocal(ctx, data, port, e.language)
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return nil, errors.New(base.T(e.language, "cli.server.unreachable"))
	}
	const route = "/intelligences/agent-environment/ci-images"
	var state struct {
		Operation map[string]any `json:"operation"`
	}
	if err := owner.Post(ctx, route, map[string]string{"path": path}, &state); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	for {
		if loaded, err := ops.CIImageResult(state.Operation, path); err != nil || loaded != nil {
			return loaded, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("CI image load exceeded 30 minutes")
		case <-poll.C:
		}
		state.Operation = nil
		if err := owner.Post(ctx, route+"/state", struct{}{}, &state); err != nil {
			return nil, err
		}
	}
}

// terms prints what a person reads before the device gets or uses the tool,
// and how to choose it.
func (e cliEntry) terms(w io.Writer, data, name, language string) error {
	tool, ok := toollogin.Find(name)
	if !ok {
		//lint:ignore ST1005 Preserve the existing CLI sentence.
		return errors.New("Unknown provisioned tool.")
	}
	terms, err := tool.Terms("", language)
	if err != nil {
		return err
	}
	fmt.Fprint(w, terms)
	choices, err := environment.ReadChoices(data, "")
	if err != nil {
		return err
	}
	run := func(key string, command ...string) {
		fmt.Fprintln(w, "\n"+base.T(language, "intelligences.agent_environment.tool."+key,
			"command", base.ManagedCLICommand(base.ManagedCLI(filepath.Dir(data)), command...)))
	}
	if view := choices.View(name); len(view.Machines) > 0 {
		if terms.NeedsHub && !view.Login {
			fmt.Fprintln(w, base.T(language, "intelligences.agent_environment.tool.login_required", "tool", tool.Label))
		}
		run("stop_hint", "environment", "select", name)
	}
	// A login outlasts the choice.
	if !terms.NeedsHub {
		fmt.Fprintln(w, "\n"+base.T(language, "intelligences.agent_environment.claude.logout_hint"))
	}
	offered := choices.Offered(name)
	if len(offered.Machines) == 0 {
		return nil
	}
	command := []string{"environment", "select", name, "--judgment", offered.Judgment, "--method", offered.Method}
	for _, machine := range offered.Machines {
		command = append(command, "--machine", machine)
	}
	run("choose_hint", command...)
	if terms.NeedsHub {
		fmt.Fprintln(w, base.T(language, "intelligences.agent_environment.tool.choose_hub"))
	} else {
		fmt.Fprintln(w, base.T(language, "intelligences.agent_environment.claude.choose_own"))
	}
	return nil
}

// selectTool confirms all required uses together for the selected machines.
func (e cliEntry) selectTool(data string, args environmentSelection) error {
	tool, ok := toollogin.Find(args.Tool)
	if !ok {
		//lint:ignore ST1005 Preserve the existing CLI sentence.
		return errors.New("Unknown provisioned tool.")
	}
	err := environment.Choose(data, "", tool.Name, tool.Label,
		environment.ChoiceRequest{Judgment: args.Judgment, Method: args.Method, Login: tool.Kept(), Machines: args.Machine})
	if errors.Is(err, environment.ErrTermsChanged) {
		return errors.New(base.T(e.language, "app_api.errors.cli_tool_terms_changed"))
	}
	if err != nil {
		return errors.New(environment.Spoken(err, e.language))
	}
	choices, err := environment.ReadChoices(data, "")
	if err != nil {
		return err
	}
	return printJSON(e.stdout, map[string]any{"tool": tool.Name, "selection": choices.View(tool.Name)}, true)
}

// buildTerms tells in short what the build downloads, before it does.
func (e cliEntry) buildTerms(data string) error {
	choices, err := environment.ReadChoices(data, "")
	if err != nil {
		return err
	}
	names := choices.Tools(environment.HubMachine)
	if len(names) == 0 {
		fmt.Fprintln(e.stderr, base.T(e.language, "intelligences.agent_environment.tool.none_chosen", "command", "guildbotics environment terms <TOOL>"))
	}
	for _, name := range names {
		tool, _ := toollogin.Find(name)
		terms, err := tool.Terms("", e.language)
		if err != nil {
			return err
		}
		fmt.Fprintf(e.stderr, "%s: %s\n  guildbotics environment terms %s\n", tool.Label, terms.Title, tool.Name)
	}
	return nil
}

func (e cliEntry) tool(ctx context.Context, tools *toollogin.Service, root, name string, usage bool) error {
	tool, ok := toollogin.Find(name)
	if !ok {
		//lint:ignore ST1005 Preserve the existing CLI sentence.
		return errors.New("Unknown provisioned tool.")
	}
	language := "en"
	if project, err := config.ReadProject(filepath.Join(root, ".guildbotics", "config")); err == nil {
		if named, ok := project["language"].(string); ok {
			language = base.Language(named)
		}
	}
	speak := func(err error) error {
		said := environment.Spoken(err, language)
		if environment.Unbuilt(err) {
			command := base.ManagedCLICommand("guildbotics", "environment", "build", "--workspace", base.GitPath(root))
			said += "\n" + base.T(language, "intelligences.agent_environment.snapshot.build_first", "command", command)
		}
		return errors.New(said)
	}
	if usage {
		result, err := tools.Usage(ctx, root, tool, language)
		if err != nil {
			return speak(err)
		}
		return printJSON(e.stdout, result, true)
	}
	if err := e.terms(e.stderr, tools.Data, name, language); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	input := make(chan []byte)
	go func() {
		defer close(input)
		for {
			data := make([]byte, 4096)
			n, err := e.stdin.Read(data)
			if n > 0 {
				select {
				case input <- data[:n]:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	if err := tools.Login(ctx, root, tool, language, vm.Dialogue{Input: input, Output: func(data []byte) { _, _ = e.stderr.Write(data) }}); err != nil {
		return speak(err)
	}
	return printJSON(e.stdout, map[string]any{"tool": name, "saved": true}, true)
}

func (e cliEntry) toolStatus(service *toollogin.Service) ([]map[string]any, error) {
	tools, err := toollogin.Catalog()
	if err != nil {
		return nil, err
	}
	choices, err := service.Choices()
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		state := service.Status(tool)
		rows = append(rows, map[string]any{"name": tool.Name, "label": tool.Label, "provisioned": state.Provisioned,
			"credentials": state.Credentials, "login_command": state.LoginCommand,
			"credentials_saved": state.Saved, "authentication_failed": state.AuthenticationFailed, "problem": service.DisplayProblem(tool, state, e.language), "selection": choices.View(tool.Name)})
	}
	return rows, nil
}

func (e cliEntry) environmentStatus(view environment.DeviceView, rows []map[string]any, format string) error {
	if format == "json" {
		project := func(value any, keys ...string) map[string]any {
			payload, _ := json.Marshal(value)
			var fields map[string]any
			_ = json.Unmarshal(payload, &fields)
			out := make(map[string]any, len(keys))
			for _, key := range keys {
				out[key] = fields[key]
			}
			return out
		}
		return printJSON(e.stdout, map[string]any{"refusal": view.Problem, "setting": view.ProblemSetting, "warning": view.Warning,
			"runtime": view.Runtime, "network": view.Network, "dns": view.DNS, "tools": rows,
			"snapshot": project(view.Snapshot, "state", "name", "path", "detail", "next_retry_at", "partial"),
			"image":    project(view.Image, "reference", "architecture", "digest", "digests", "present", "held", "problem", "warning")}, true)
	}
	w := e.stdout
	if view.Problem != "" {
		fmt.Fprintf(w, "%s: %s\n", view.ProblemSetting, view.Problem)
	}
	if view.Warning != "" {
		fmt.Fprintln(w, "warning: "+view.Warning)
	}
	if view.Runtime.Available {
		fmt.Fprintln(w, "runtime: available "+view.Runtime.Version)
	} else {
		fmt.Fprintln(w, "runtime: unavailable: "+view.Runtime.Reason)
	}
	if view.Runtime.Home != "" {
		fmt.Fprintln(w, "runtime home: "+view.Runtime.Home)
	}
	image := view.Image
	if image.Reference == "" {
		fmt.Fprintf(w, "image: %s (GuildBotics default)\n", image.Default)
	} else {
		short := func(digest string) string { return digest[:min(19, len(digest))] }
		description := "not loaded"
		switch {
		case image.Held == "":
		case image.Present:
			description = "loaded, declared"
		case image.Digest == "":
			description = fmt.Sprintf("loaded at %s, not declared for %s", short(image.Held), image.Architecture)
		default:
			description = "loaded at " + short(image.Held) + ", not the declared one"
		}
		var digests []string
		for _, arch := range slices.Sorted(maps.Keys(image.Digests)) {
			digests = append(digests, arch+"="+short(image.Digests[arch]))
		}
		fmt.Fprintf(w, "image: %s [%s] %s: %s\n", image.Reference, strings.Join(digests, " "), image.Architecture, description)
	}
	snapshot := view.Snapshot
	detail := snapshot.Detail
	if detail == "" && (snapshot.State == "missing" || snapshot.State == "stale") {
		detail = "run `guildbotics environment build`"
	}
	fmt.Fprintf(w, "snapshot: %s %s", snapshot.State, snapshot.Name)
	if detail != "" {
		fmt.Fprintf(w, " (%s)", detail)
	}
	fmt.Fprintf(w, "\nlocation: %s\n", snapshot.Path)
	if snapshot.Partial != "" {
		fmt.Fprintln(w, snapshot.Partial)
	}
	if snapshot.NextRetryAt != nil {
		when := base.FormatRFC3339(time.UnixMilli(int64(*snapshot.NextRetryAt)).Local())
		fmt.Fprintln(w, base.T(e.language, "intelligences.agent_environment.snapshot.next_retry", "time", when))
	}
	if view.Network == nil {
		fmt.Fprintln(w, "network: unavailable")
	} else {
		domains := slices.Clone(view.Network.AllowedDomains)
		if view.Network.AllowLocalNetwork {
			domains = append(domains, "localhost and LAN")
		}
		mode, _ := view.Network.Mode.MarshalText()
		fmt.Fprintf(w, "network: %s", mode)
		if len(domains) > 0 {
			fmt.Fprintf(w, " (%s)", strings.Join(domains, ", "))
		}
		fmt.Fprintln(w)
	}
	resolved := strings.Join(view.DNS.Nameservers, ", ")
	if resolved == "" {
		resolved = view.DNS.Problem
	}
	fmt.Fprintf(w, "dns: %s -> %s\n", view.DNS.Declared, resolved)
	for _, row := range rows {
		reason, _ := row["problem"].(string)
		if reason == "" {
			said := "credentials_saved"
			if row["credentials"] == "own" {
				said = "own_login"
			}
			reason = base.T(e.language, "intelligences.agent_environment.tool."+said, "tool", row["label"].(string), "command", row["login_command"].(string))
		}
		fmt.Fprintf(w, "%s: %s\n", row["name"], reason)
	}
	return nil
}
