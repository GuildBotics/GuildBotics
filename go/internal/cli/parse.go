package cli

import (
	"cmp"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/kong"

	"guildbotics/go/internal/base"
)

// clapHelp contains the non-terminal help from the Rust Hub and client
// binaries. The client table contains only entries that differ.
var (
	//go:embed clap_help.json
	clapHelp []byte
	helps    = loadHelp()
)

func loadHelp() map[string]map[string]string {
	var help map[string]map[string]string
	if err := json.Unmarshal(clapHelp, &help); err != nil {
		panic(err)
	}
	return help
}

// Parse applies the common CLI grammar and prints help or usage to the
// appropriate stream. An empty command means the caller should return code.
func Parse(model any, args []string, out, errOut io.Writer, hub bool) (command string, code int) {
	if len(args) != 0 && args[0] == "member" {
		return "member", 0
	}
	parser, err := kong.New(model, kong.Name("guildbotics"), kong.NoDefaultHelp())
	if err != nil {
		panic(err)
	}
	if len(args) == 0 {
		printHelp(errOut, "", hub)
		return "", 2
	}
	if args[0] == "--version" || args[0] == "-V" {
		fmt.Fprintln(out, "guildbotics "+base.BuildVersion())
		return "", 0
	}
	if args[0] == "help" {
		path := strings.Join(args[1:], " ")
		parent, missing := helpPath(parser.Model.Node, args[1:])
		if missing == "" && printHelp(out, path, hub) {
			return "", 0
		}
		return "", printUsage(errOut, parent, "unrecognized subcommand '"+missing+"'", hub, "")
	}
	parsedArgs := subjectArgument(args)
	for i, arg := range parsedArgs {
		if arg == "--" {
			break
		}
		if arg == "-h" || arg == "--help" {
			prefix, err := parser.Parse(parsedArgs[:i])
			prefix = parseContext(prefix, err)
			path := selectedPath(prefix)
			if prefix != nil && prefix.Error != nil && !strings.HasPrefix(prefix.Error.Error(), "expected one of ") {
				return "", parseFailure(errOut, path, args[:i], err, hub, prefix)
			}
			if len(args[:i]) > 0 && path == "" {
				break
			}
			if printHelp(out, path, hub) {
				return "", 0
			}
		}
	}
	ctx, err := parser.Parse(parsedArgs)
	path := selectedPath(parseContext(ctx, err))
	if err != nil {
		return "", parseFailure(errOut, path, args, err, hub, parseContext(ctx, err))
	}
	if path == "runner serve" {
		return "", printUsage(errOut, "runner", "unrecognized subcommand 'serve'", hub, "")
	}
	if problem := validate(path, ctx, parsedArgs); problem != nil {
		return "", printUsage(errOut, path, problem.message, hub, problem.usage)
	}
	return path, 0
}

// Clap allows a Hub phase's Git subject to start with a hyphen.
func subjectArgument(args []string) []string {
	if len(args) < 4 || args[0] != "server" || args[1] != "hub-phase" {
		return args
	}
	for i := 2; i+1 < len(args); i++ {
		if args[i] == "--subject" && strings.HasPrefix(args[i+1], "-") {
			return slices.Replace(slices.Clone(args), i, i+2, "--subject="+args[i+1])
		}
	}
	return args
}

func helpPath(node *kong.Node, path []string) (parent, missing string) {
	for i, name := range path {
		if name == "help" && i == len(path)-1 && len(node.Children) > 0 {
			return parent, ""
		}
		child := slices.IndexFunc(node.Children, func(next *kong.Node) bool {
			return next.Name == name && next != node.DefaultCmd
		})
		if child == -1 {
			return strings.Join(path[:i], " "), name
		}
		node = node.Children[child]
	}
	return strings.Join(path, " "), ""
}

func parseContext(ctx *kong.Context, err error) *kong.Context {
	if parse, ok := errors.AsType[*kong.ParseError](err); ok {
		return parse.Context
	}
	return ctx
}

func selectedPath(ctx *kong.Context) string {
	if ctx == nil {
		return ""
	}
	var commands []string
	for _, step := range ctx.Path {
		if step.Command != nil && step.Parent != step.Command {
			commands = append(commands, step.Command.Name)
		}
	}
	return strings.Join(commands, " ")
}

func helpText(path string, hub bool) string {
	if hub && (path == "machine" || strings.HasPrefix(path, "machine ")) {
		tag, _ := base.PosixTag(os.LookupEnv)
		return base.T(base.Language(tag), "cli.server.machine_help")
	}
	if hub && (path == "server hub-data transfer-key" || path == "server hub-data import" || path == "server hub-data export") {
		tag, _ := base.PosixTag(os.LookupEnv)
		return base.T(base.Language(tag), "runtime.service_lock.transfer_help")
	}
	if hub && path == "server hub-data relocate" {
		tag, _ := base.PosixTag(os.LookupEnv)
		return base.T(base.Language(tag), "runtime.service_lock.relocation_help")
	}
	if !hub {
		if text := helps["client"][path]; text != "" {
			return text
		}
	}
	return helps["hub"][path]
}

func programName() string {
	name := filepath.Base(os.Args[0])
	if strings.EqualFold(filepath.Ext(name), ".exe") {
		return name[:len(name)-4]
	}
	return name
}

func printHelp(w io.Writer, path string, hub bool) bool {
	text := helpText(path, hub)
	if text == "" {
		return false
	}
	if path == "runner" {
		for _, name := range []string{"GUILDBOTICS_RUNNER_URL", "GUILDBOTICS_CODE_HOST_DATA_DIR"} {
			text = strings.ReplaceAll(text, "[env: "+name+"=]", "[env: "+name+"="+os.Getenv(name)+"]")
		}
	}
	text = strings.ReplaceAll(text, "Usage: guildbotics", "Usage: "+programName())
	io.WriteString(w, strings.ReplaceAll(text, "\n       guildbotics", "\n       "+programName()))
	return true
}

func usage(path string, hub bool) string {
	text := helpText(path, hub)
	_, text, _ = strings.Cut(text, "Usage: ")
	text, _, _ = strings.Cut(text, "\n\n")
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.Replace(lines[i], "guildbotics", programName(), 1)
	}
	return strings.Join(lines, "\n")
}

// printUsage returns clap's usage status. An empty usage argument selects
// the command's default usage. A dash omits the usage line.
func printUsage(w io.Writer, path, message string, hub bool, line string) int {
	fmt.Fprintln(w, "error: "+message)
	if line != "-" {
		if line == "" {
			line = usage(path, hub)
		} else {
			line = programName() + " " + line
		}
		fmt.Fprintf(w, "\nUsage: %s\n", line)
	}
	fmt.Fprintln(w, "\nFor more information, try '--help'.")
	return 2
}

var (
	unexpected = regexp.MustCompile(`^(?:unexpected argument|unknown flag) (.+?)(?:, did you mean .*)?$`)
	missing    = regexp.MustCompile(`missing (?:flags|arguments): (.+)$`)
	expected   = regexp.MustCompile(`^expected "([^"]+)"$`)
	enumError  = regexp.MustCompile(`^(--[a-z-]+) must be one of (.+) but got "(.*)"$`)
)

// InvalidValue describes a command-line value rejected before dispatch.
type InvalidValue struct {
	Value, Reason, Label string
}

func (v *InvalidValue) Error() string { return v.Reason }

func parseFailure(w io.Writer, path string, args []string, err error, hub bool, ctx *kong.Context) int {
	if invalid, ok := errors.AsType[*InvalidValue](err); ok {
		return printUsage(w, path, fmt.Sprintf("invalid value '%s' for '%s': %s", invalid.Value, invalid.Label, invalid.Reason), hub, "-")
	}
	reason := err.Error()
	if reason == "expected a subcommand" || strings.HasPrefix(reason, "expected one of ") && len(args) == len(strings.Fields(path)) {
		printHelp(w, path, hub)
		return 2
	}
	if match := unexpected.FindStringSubmatch(reason); match != nil {
		token := strings.Trim(match[1], "'\"")
		token, _, _ = strings.Cut(token, "=")
		message := "unexpected argument '" + token + "' found"
		group := strings.Contains(helpText(path, hub), "\nCommands:\n")
		if !strings.HasPrefix(token, "-") && group {
			message = "unrecognized subcommand '" + token + "'"
			names := suggestions(ctx, token)
			switch len(names) {
			case 0:
			case 1:
				message += "\n\n  tip: a similar subcommand exists: '" + names[0] + "'"
			default:
				message += "\n\n  tip: some similar subcommands exist: '" + strings.Join(names, "', '") + "'"
			}
		}
		if strings.HasPrefix(token, "--") && ctx != nil {
			if candidate := suggestedFlag(ctx, strings.TrimPrefix(token, "--")); candidate != "" {
				flag := "--" + candidate
				message += "\n\n  tip: a similar argument exists: '" + flag + "'"
				return printUsage(w, path, message, hub, strings.TrimSpace(path+" "+label(path, flag, hub)))
			}
		}
		return printUsage(w, path, message, hub, "")
	}
	if match := enumError.FindStringSubmatch(reason); match != nil {
		values := strings.Split(strings.ReplaceAll(match[2], `"`, ""), ",")
		return printUsage(w, path, fmt.Sprintf("invalid value '%s' for '%s'\n  [possible values: %s]",
			match[3], label(path, match[1], hub), strings.Join(values, ", ")), hub, "-")
	}
	if match := expected.FindStringSubmatch(reason); match != nil && strings.HasPrefix(match[1], "<") {
		arg := label(path, strings.Trim(match[1], "<>"), hub)
		return printUsage(w, path, "the following required arguments were not provided:\n  "+arg, hub, path+" "+arg)
	}

	if match := missing.FindStringSubmatch(reason); match != nil {
		arguments := strings.Split(match[1], ", ")
		for i, name := range arguments {
			name, _, _ = strings.Cut(name, "=")
			arguments[i] = label(path, strings.Trim(name, "<>"), hub)
		}
		return printUsage(w, path, "the following required arguments were not provided:\n  "+strings.Join(arguments, "\n  "), hub, "")
	}
	name, detail, named := strings.Cut(reason, ": ")
	if named && strings.HasPrefix(name, "--") {
		option := label(path, name, hub)
		if name == "--limit" && strings.Contains(detail, "bit uint but got ") {
			_, quoted, _ := strings.Cut(detail, "but got ")
			value, _ := strconv.Unquote(quoted)
			reason := "invalid digit found in string"
			if _, err := strconv.ParseUint(value, 10, 32); errors.Is(err, strconv.ErrRange) {
				reason = "number too large to fit in target type"
			}
			return printUsage(w, path, fmt.Sprintf("invalid value '%s' for '%s': %s", value, option, reason), hub, "-")
		}
		if strings.Contains(detail, "missing value") || strings.Contains(detail, "no value") || strings.HasPrefix(detail, "expected ") {
			return printUsage(w, path, "a value is required for '"+option+"' but none was supplied", hub, "-")
		}
		if strings.Contains(detail, "not one of") || strings.Contains(detail, "unexpected enum") {
			value := strings.Trim(strings.Fields(detail)[0], "\"'")
			return printUsage(w, path, "invalid value '"+value+"' for '"+option+"'", hub, "-")
		}
	}
	return printUsage(w, path, reason, hub, "")
}

func label(path, name string, hub bool) string {
	if strings.HasPrefix(name, "<") && strings.HasSuffix(name, ">") {
		optional := "[" + strings.Trim(name, "<>") + "]"
		if strings.Contains(helpText(path, hub), optional) {
			return optional
		}
		return name
	}
	for _, line := range strings.Split(helpText(path, hub), "\n") {
		first, _, _ := strings.Cut(strings.TrimSpace(line), "  ")
		if first == name || strings.HasPrefix(first, name+" <") {
			return first
		}
	}
	if strings.HasPrefix(name, "--") {
		return name
	}
	return "<" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + ">"
}

func suggestedFlag(ctx *kong.Context, token string) string {
	node := ctx.Model.Node
	if selected := ctx.Selected(); selected != nil {
		node = selected
	}
	name, score := "", 0.7
	for _, group := range node.AllFlags(false) {
		for _, flag := range group {
			if similarity := jaro(token, flag.Name); similarity > score {
				name, score = flag.Name, similarity
			}
		}
	}
	return name
}

func suggestions(ctx *kong.Context, token string) []string {
	if ctx == nil {
		return nil
	}
	node := ctx.Selected()
	if node == nil {
		node = ctx.Model.Node
	}
	type candidate struct {
		name  string
		score float64
	}
	var candidates []candidate
	add := func(name string) {
		if score := jaro(token, name); score > 0.7 {
			candidates = append(candidates, candidate{name, score})
		}
	}
	for _, child := range node.Children {
		if child != node.DefaultCmd {
			add(child.Name)
		}
	}
	if len(node.Children) != 0 {
		add("help")
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int { return cmp.Compare(a.score, b.score) })
	names := make([]string, len(candidates))
	for i, item := range candidates {
		names[i] = item.name
	}
	return names
}

func jaro(a, b string) float64 {
	if a == b {
		return 1
	}
	left, right := []rune(a), []rune(b)
	span := max(0, max(len(left), len(right))/2-1)
	matched := make([]bool, len(right))
	var ordered []rune
	for i, r := range left {
		for j := max(0, i-span); j < min(len(right), i+span+1); j++ {
			if !matched[j] && r == right[j] {
				ordered = append(ordered, r)
				matched[j] = true
				break
			}
		}
	}
	if len(ordered) == 0 {
		return 0
	}
	index, displaced := 0, 0
	for j, r := range right {
		if matched[j] {
			if ordered[index] != r {
				displaced++
			}
			index++
		}
	}
	n := float64(len(ordered))
	return (n/float64(len(left)) + n/float64(len(right)) + (n-float64(displaced/2))/n) / 3
}

type usageProblem struct{ message, usage string }

func validate(path string, ctx *kong.Context, args []string) *usageProblem {
	explicit := make(map[string]string)
	for _, raw := range args {
		if raw == "--" {
			break
		}
		if name, value, hasValue := strings.Cut(raw, "="); hasValue && strings.HasPrefix(name, "--") {
			explicit[name] = value
		}
	}
	seen := map[string]string{}
	var flags []string
	var positionals []string
	for _, step := range ctx.Path {
		switch {
		case step.Flag != nil:
			name := "--" + step.Flag.Name
			if value, set := explicit[name]; set && step.Flag.Target.Kind() == reflect.Bool {
				return &usageProblem{fmt.Sprintf("unexpected value '%s' for '%s' found; no more were expected", value, name), path + " " + name}
			}
			if _, duplicate := seen[name]; duplicate && step.Flag.Target.Kind() != reflect.Slice {
				return &usageProblem{"the argument '" + label(path, name, true) + "' cannot be used multiple times", ""}
			}
			seen[name] = fmt.Sprint(ctx.FlagValue(step.Flag))
			if path != "runner windows-setup" || (name != "--subnet" && name != "--dns") {
				flags = append(flags, name)
			}
		case step.Positional != nil:
			positionals = append(positionals, "<"+strings.ToUpper(strings.ReplaceAll(step.Positional.Name, "-", "_"))+">")
		}
	}
	has := func(name string) bool { _, ok := seen[name]; return ok || slices.Contains(positionals, name) }
	conflict := func(left, right, pattern string) *usageProblem {
		if !has(left) || !has(right) {
			return nil
		}
		if slices.Index(flags, left) > slices.Index(flags, right) && strings.HasPrefix(right, "--") {
			left, right = right, left
		}
		return &usageProblem{"the argument '" + label(path, left, true) + "' cannot be used with '" + label(path, right, true) + "'", path + " " + left + pattern}
	}
	switch {
	case path == "run":
		for _, action := range []string{"--resume", "--cancel"} {
			for _, other := range []string{"<COMMAND>", "--person", "--cancel"} {
				if action == other {
					continue
				}
				if has(action) && has(other) {
					return &usageProblem{"the argument '" + label(path, action, true) + "' cannot be used with '" + label(path, other, true) + "'", "run " + label(path, action, true) + " [COMMAND] [ARGS]..."}
				}
			}
		}
		if !has("<COMMAND>") && !has("--resume") && !has("--cancel") {
			return &usageProblem{"the following required arguments were not provided:\n  <COMMAND>", "run <COMMAND> [ARGS]..."}
		}
	case path == "server stop":
		return conflict("--force", "--interrupt", "")
	case path == "server hub-probe":
		for _, pair := range [][2]string{{"--ready", "--exit-timeout"}, {"--ready", "--source"}, {"--source", "--exit-timeout"}} {
			if p := conflict(pair[0], pair[1], ""); p != nil {
				return p
			}
		}
	case path == "server hub-releases":
		if p := conflict("--repo", "--checkout", " --since <SINCE>"); p != nil {
			return p
		}
		if !has("--repo") && !has("--checkout") {
			return &usageProblem{"the following required arguments were not provided:\n  --repo <REPO>", ""}
		}
	case path == "environment login":
		if has("--action") && !has("--local") {
			return &usageProblem{"the following required arguments were not provided:\n  --local", ""}
		}
	case path == "environment image load":
		return conflict("--tag", "--ci", " <ARCHIVE>")
	case path == "environment image declare":
		for _, other := range []string{"<REFERENCE>", "--digest"} {
			if p := conflict("--default", other, " [REFERENCE]"); p != nil {
				return p
			}
		}
		if !has("--default") && !has("<REFERENCE>") {
			return &usageProblem{"the following required arguments were not provided:\n  <REFERENCE>", "environment image declare <REFERENCE>"}
		}
	case strings.HasPrefix(path, "secrets "):
		if p := conflict("--workspace", "--identities", ""); p != nil {
			return p
		}
		if path == "secrets set" {
			return conflict("--from-file", "<VALUE>", " <KEY>")
		}
	case strings.HasPrefix(path, "diagnostics "):
		if p := conflict("--include-assistant", "--no-include-assistant", ""); p != nil {
			return p
		}
		if has("--attr-value") && !has("--attr-key") {
			return &usageProblem{"the following required arguments were not provided:\n  --attr-key <ATTR_KEY>", "diagnostics traces --attr-key <ATTR_KEY> --attr-value <ATTR_VALUE>"}
		}
		limit := 1000
		if path == "diagnostics trace" {
			limit = 5000
		}
		if raw, found := seen["--limit"]; found {
			n, _ := strconv.Atoi(raw)
			if n < 1 || n > limit {
				return &usageProblem{fmt.Sprintf("invalid value '%s' for '--limit <LIMIT>': %s is not in 1..=%d", raw, raw, limit), "-"}
			}
		}
	case strings.HasPrefix(path, "runner ") && len(flags) > 0:
		return &usageProblem{"the subcommand '" + strings.TrimPrefix(path, "runner ") + "' cannot be used with '" + label("runner", flags[0], true) + "'", "runner [OPTIONS]\n       " + programName() + " runner <COMMAND>"}
	}
	return nil
}
