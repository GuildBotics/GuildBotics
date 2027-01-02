package member

import (
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"guildbotics"
	"guildbotics/go/internal/base"
)

type option struct {
	Path                              string
	Spelling                          string
	Help                              string
	Required, Multiple, Flag, Integer bool
	FlagValue                         any `json:"flag_value"`
	Default                           any
	Choices                           []string
	Min, Max                          *int64
}

func (o option) primary() string {
	name, _, _ := strings.Cut(o.Spelling, "/")
	return name
}

func (o option) key() string { return strings.TrimLeft(o.primary(), "-") }

func (o option) description() string {
	switch o.Spelling {
	case "--person":
		return "Person ID or name of the member."
	case "--format":
		if o.Help == "" {
			return "Output format."
		}
	case "--content-stdin":
		return "Read the command's entire free-form content from standard input."
	case "--content-file":
		return "Read the command's entire free-form content from a UTF-8 file."
	}
	return o.Help
}

type grammar struct {
	Help            string
	Options         []option
	ReadOnly        bool `json:"read_only"`
	ContentRequired bool `json:"content_required"`
}

var commands = loadGrammar()

func loadGrammar() map[string]grammar {
	data, err := guildbotics.Assets.ReadFile("guildbotics/templates/member/grammar.json")
	if err != nil {
		panic(err)
	}
	var commands map[string]grammar
	if err := json.Unmarshal(data, &commands, json.MatchCaseInsensitiveNames(true), json.WithUnmarshalers(
		json.UnmarshalFromFunc(func(dec *jsontext.Decoder, value *any) error {
			raw, err := dec.ReadValue()
			if err != nil {
				return err
			}
			*value, err = base.ParseJSON(raw)
			return err
		}),
	)); err != nil {
		panic(err)
	}
	return commands
}

var groups = map[string]string{
	"":                  "Operate as a configured GuildBotics member.",
	"chat":              "Chat identity, posting, replies, reactions, and run completion.",
	"chat inspect":      "Inspect chat channel or thread messages for interactive decisions.",
	"chat reaction":     "Chat reaction operations.",
	"checks":            "Await CI checks or retry a job.",
	"git":               "Read repositories and prepare, commit, push, and publish member workspaces.",
	"memory":            "Record, recall, and maintain member memory documents.",
	"pr":                "Read, open, update, comment on, and review pull requests, react to their comments and reviews, and download their attachments and CI artifacts.",
	"pr artifact":       "CI artifact operations.",
	"pr attachment":     "Attachment operations.",
	"pr reaction":       "Reactions to pull request comments and reviews.",
	"repo-info":         "Read information about the repository as a whole.",
	"task":              "Send instructions, pause or resume work from chat, and manage run completion records.",
	"ticket":            "Read, create, update, and comment on tickets, react to their comments, and transfer their attachments.",
	"ticket attachment": "Attachment operations.",
	"ticket reaction":   "Reactions to ticket comments.",
}

func description(command string) string {
	if help := groups[command]; help != "" {
		return help
	}
	return commands[command].Help
}

// Usage renders help from the same grammar used to parse requests.
func Usage(command string) string {
	var out strings.Builder
	path := strings.TrimSuffix("guildbotics member "+command, " ")
	fmt.Fprintf(&out, "%s\n\nUsage: %s [OPTIONS]\n", description(command), path)
	if spec, ok := commands[command]; ok {
		for _, opt := range spec.Options {
			fmt.Fprintf(&out, "  %s", opt.Spelling)
			switch {
			case opt.Flag:
			case opt.Choices != nil:
				fmt.Fprintf(&out, " <%s>", strings.Join(opt.Choices, "|"))
			default:
				out.WriteString(" <VALUE>")
			}
			var bounds string
			switch {
			case opt.Min != nil && opt.Max != nil:
				bounds = fmt.Sprintf("%d<=x<=%d", *opt.Min, *opt.Max)
			case opt.Min != nil:
				bounds = fmt.Sprintf("x>=%d", *opt.Min)
			}
			details := []string{}
			if opt.Default != nil {
				details = append(details, fmt.Sprintf("default: %v", opt.Default))
			}
			if bounds != "" {
				details = append(details, bounds)
			}
			if len(details) > 0 {
				fmt.Fprintf(&out, " [%s]", strings.Join(details, "; "))
			}
			fmt.Fprintf(&out, "  %s", opt.description())
			if opt.Required {
				out.WriteString(" [required]")
			}
			if opt.Multiple {
				out.WriteString(" (repeatable)")
			}
			out.WriteByte('\n')
		}
	} else {
		prefix := command
		if prefix != "" {
			prefix += " "
		}
		children := map[string]bool{}
		for name := range commands {
			if relative, ok := strings.CutPrefix(name, prefix); ok {
				child, _, _ := strings.Cut(relative, " ")
				children[child] = true
			}
		}
		for _, child := range slices.Sorted(maps.Keys(children)) {
			fmt.Fprintf(&out, "  %s  %s\n", child, description(prefix+child))
		}
		if command == "" {
			out.WriteString("  --workspace <PATH>  Require the server to have this workspace selected\n")
		}
	}
	out.WriteString("  --help  Print help\n")
	return out.String()
}

// Source locates a caller-owned file option in the original arguments.
type Source struct {
	Index  int `json:"index"`
	Offset int `json:"offset"`
}

// Plan describes the transfer required to run a parsed command.
type Plan struct {
	Arguments       []string        `json:"arguments"`
	OutputFormat    string          `json:"output_format"`
	Download        bool            `json:"download"`
	AttachmentFiles []string        `json:"attachment_files"`
	ContentFile     *string         `json:"content_file"`
	FileSource      *Source         `json:"file_source"`
	Stdin           bool            `json:"stdin"`
	Memory          bool            `json:"memory"`
	Git             *map[string]any `json:"git"`
}

// AppendAttachment frames each chat image while ticket uploads use a single raw payload.
func (p Plan) AppendAttachment(dst, data []byte) []byte {
	if p.Arguments[0] == "chat" {
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(data)))
	}
	return append(dst, data...)
}

// Command is a member request parsed against the embedded grammar.
type Command struct {
	Name           string
	ReadOnly, Help bool
	values         map[string]any
	provided       map[string]bool
	rewritten      []string
	fileSource     *Source
	personSource   *Source
}

func (c Command) Text(key string) string   { value, _ := c.values[key].(string); return value }
func (c Command) Flag(key string) bool     { return c.values[key] == true }
func (c Command) Has(key string) bool      { return c.provided[key] }
func (c Command) List(key string) []string { value, _ := c.values[key].([]string); return value }
func (c Command) Integer(key string) int64 {
	switch n := c.values[key].(type) {
	case int64:
		return n
	case uint64:
		return int64(n)
	}
	return 0
}
func (c Command) Optional(key string) *string {
	if value, ok := c.values[key].(string); ok {
		return &value
	}
	return nil
}

// Only is whether no other option than these was given.
func (c Command) Only(keys ...string) bool {
	for key := range c.provided {
		if !slices.Contains(keys, key) {
			return false
		}
	}
	return true
}

// BoundArguments replaces only the person option token understood by the parser.
func (c Command) BoundArguments(args []string, person string) []string {
	args = slices.Clone(args)
	if source := c.personSource; source != nil {
		args[source.Index] = args[source.Index][:source.Offset] + person
	}
	return args
}

// Content validates and returns the content supplied by the caller.
func (c Command) Content(stdin string) (*string, error) {
	switch {
	case c.Has("content-file"):
		return nil, Refusal("cli.member.content.file_in_environment")
	case !c.Flag("content-stdin"):
		if commands[c.Name].ContentRequired {
			return nil, Refusal("cli.member.content.required")
		}
		return nil, nil
	case strings.TrimSpace(stdin) == "":
		if c.Name != "ticket update" && c.Name != "pr update" {
			return nil, Refusal("cli.member.content.empty")
		}
		stdin = ""
	}
	return &stdin, nil
}

func (c Command) Plan() Plan {
	p := Plan{
		Arguments: c.rewritten, OutputFormat: c.Text("format"),
		Download:    c.Name == "pr artifact download" || c.Name == "pr attachment download" || c.Name == "ticket attachment download",
		Memory:      strings.HasPrefix(c.Name, "memory "),
		ContentFile: c.Optional("content-file"), FileSource: c.fileSource,
		Stdin: c.Has("content-file") || c.Flag("content-stdin"),
	}
	if c.Name == "ticket attachment upload" {
		p.AttachmentFiles = []string{c.Text("file")}
	} else {
		p.AttachmentFiles = c.List("file")
	}
	if strings.HasPrefix(c.Name, "git ") && c.Text("workspace-mode") == "current" {
		params := map[string]any{"operation": strings.TrimPrefix(c.Name, "git ")}
		for key, value := range c.values {
			if key == "format" {
				key = "output_format"
			}
			params[strings.ReplaceAll(key, "-", "_")] = value
		}
		p.Git = &params
	}
	return p
}

// Parse parses argv as received from either transport.
func Parse(args []string) (Command, error) {
	offset := slices.IndexFunc(args, func(s string) bool { return strings.HasPrefix(s, "-") })
	if offset < 0 {
		offset = len(args)
	}
	name := strings.Join(args[:offset], " ")
	spec, found := commands[name]
	c := Command{Name: name, ReadOnly: spec.ReadOnly, values: map[string]any{}, provided: map[string]bool{}, rewritten: slices.Clone(args[:offset])}
	_, group := groups[name]
	if len(args) == 0 || slices.Equal(args, []string{"--help"}) ||
		group && name != "" && !found && !slices.ContainsFunc(args[offset:], func(s string) bool { return s != "--help" }) {
		c.Help = true
		return c, nil
	}
	if !found {
		return c, optionError("unknown_command", name)
	}
	for _, opt := range spec.Options {
		value := opt.Default
		if opt.Multiple {
			value = []string{}
		} else if opt.Flag && value == nil {
			value = false
		}
		c.values[opt.key()] = value
	}
	for i := offset; i < len(args); {
		if args[i] == "--help" {
			c.Help = true
			i++
			continue
		}
		spelling, raw, inline := strings.Cut(args[i], "=")
		index := slices.IndexFunc(spec.Options, func(o option) bool {
			return slices.Contains(strings.Split(o.Spelling, "/"), spelling)
		})
		if index < 0 {
			return c, optionError("unknown_option", spelling)
		}
		opt := spec.Options[index]
		count := 1
		source := Source{Index: i, Offset: len(spelling) + 1}
		if !opt.Flag && !inline {
			if i+1 == len(args) {
				return c, optionError("option_value", spelling)
			}
			raw = args[i+1]
			count = 2
			source = Source{Index: i + 1}
		}
		value, err := opt.parse(spelling, raw, inline)
		if err != nil {
			return c, err
		}
		key := opt.key()
		if key == "content-file" {
			c.fileSource = &source
			c.rewritten = append(c.rewritten, "--content-stdin")
		} else {
			c.rewritten = append(c.rewritten, args[i:i+count]...)
		}
		if key == "person" {
			c.personSource = &source
		}
		if opt.Multiple {
			c.values[key] = append(c.List(key), raw)
		} else {
			c.values[key] = value
		}
		c.provided[key] = true
		i += count
	}
	if c.Help {
		return c, nil
	}
	for _, opt := range spec.Options {
		if opt.Required && !c.Has(opt.key()) {
			return c, optionError("option_required", opt.primary())
		}
	}
	if len(c.List("file")) > 49 {
		return c, Refusal("cli.member.image_count")
	}
	if c.Flag("content-stdin") && c.Has("content-file") {
		return c, Refusal("cli.member.content.exclusive")
	}
	return c, nil
}

func (o option) parse(spelling, raw string, inline bool) (any, error) {
	if o.Flag {
		if inline {
			return nil, optionError("option_flag", spelling)
		}
		if o.FlagValue != nil {
			return o.FlagValue, nil
		}
		return spelling == o.primary(), nil
	}
	if o.Choices != nil && !slices.Contains(o.Choices, raw) {
		return nil, optionError("option_choice", spelling)
	}
	if o.Integer {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || o.Min != nil && n < *o.Min || o.Max != nil && n > *o.Max {
			return nil, optionError("option_integer", spelling)
		}
		return n, nil
	}
	return raw, nil
}
