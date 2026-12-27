package environment

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// ChoicesFile is where, under the machine's data, the Hub keeps what the
// person chose of each AI CLI tool. A tool not in it was never chosen, whatever
// an older environment or a saved login holds.
const ChoicesFile = "cli-tool-choices.json"

// HubMachine is the Hub's own machine among those a tool is chosen for.
const HubMachine = "hub-runner"

const toolKeys = "intelligences.agent_environment.tool."

// choice is what the person chose of a tool: the way to sign in, whose
// contract pays, and the judgment each use and machine was confirmed under. It
// holds no credential and no text of a contract.
type choice struct {
	Method   string            `json:"method"`
	Uses     map[string]string `json:"uses"`
	Machines map[string]string `json:"machines"`
}

// Choices are the person's choices beside the terms they were made under.
type Choices struct {
	ledger termsLedger
	tools  map[string]choice
}

// ChoiceView is a tool's choices as the screens show them. Outdated are the
// uses, and "install", whose terms changed since: they wait for the person.
type ChoiceView struct {
	Uses     []string `json:"uses"`
	Machines []string `json:"machines"`
	Outdated []string `json:"outdated"`
}

// ChoiceRequest is what the person chose after reading the terms Judgment
// names. No use and no machine declines the tool, whatever its terms are now.
type ChoiceRequest struct {
	Judgment string   `json:"judgment"`
	Method   string   `json:"method"`
	Uses     []string `json:"uses"`
	Machines []string `json:"machines"`
}

// NotAllowed is why a tool is not used: the use is withheld, was not chosen,
// or was chosen under terms that changed since.
type NotAllowed struct {
	key, label  string
	use, reason text
}

func (n *NotAllowed) Error() string { return n.Text("en") }

// Text says the reason, and how to go on, in language.
func (n *NotAllowed) Text(language string) string {
	language = base.Language(language)
	return base.T(language, toolKeys+n.key, "tool", n.label, "use", n.use[language], "reason", n.reason[language])
}

// ErrTermsChanged is a choice made under terms that are no longer the ones
// shown, or that names a use, or a way to sign in, that does not exist.
var ErrTermsChanged = errors.New("the terms changed since they were shown")

// mark is the judgment of one use as a choice remembers it. A new release of
// the tool alone does not change it.
func (t toolTerms) mark(use string) string {
	route := t.Routes[use]
	return fmt.Sprintf("%d %s %s", t.Revision, route.Status, route.Offer)
}

// judgment names everything a choice of the tool is confirmed under.
func (t toolTerms) judgment() string {
	marks := make([]string, len(uses))
	for i, use := range uses {
		marks[i] = t.mark(use)
	}
	sum := sha256.Sum256([]byte(strings.Join(marks, "\n")))
	return hex.EncodeToString(sum[:4])
}

// signsInHere is whether the provider lets nobody keep a login of the tool, so
// that it signs in by itself on every machine, in an environment of its own.
func (t toolTerms) signsInHere() bool { return t.Routes["login"].Status == "prohibited" }

// method is the one way to sign in that GuildBotics uses for the tool.
func (t toolTerms) method() string {
	for _, method := range t.Methods {
		if method.Login != "" {
			return method.ID
		}
	}
	return ""
}

// ReadChoices reads the choices kept in the machine's data, under the terms
// of the package pkg ("" for this program's own). A file that cannot be read is
// an error, never an empty choice.
func ReadChoices(data, pkg string) (*Choices, error) {
	ledger, err := readTerms(pkg)
	if err != nil {
		return nil, err
	}
	c := &Choices{ledger: ledger, tools: map[string]choice{}}
	file := filepath.Join(data, ChoicesFile)
	raw, found, err := base.ReadHostFileIfPresent(file)
	if err != nil || !found {
		return c, err
	}
	if err := base.DecodeJSON(raw, &c.tools, json.RejectUnknownMembers(true)); err != nil {
		return nil, base.RecordDecodeError("", file, err)
	}
	return c, nil
}

// Allowed is why the tool, called label, is not used on machine in the ways
// named; nil when it is, and "" is any machine it may start on. Each of them
// also needs the tool on the Hub, where its login is kept and refreshed, and
// that login; a tool that signs in on every machine by itself needs neither.
func (c *Choices) Allowed(machine, tool, label string, named ...string) error {
	terms, chosen := c.ledger.Tools[tool], c.tools[tool]
	signsIn, needed := "login", append([]string{"install", "login"}, named...)
	if terms.signsInHere() {
		signsIn, needed = "install", append([]string{"install"}, named...)
	}
	for _, use := range needed {
		if err := c.route(tool, label, use); err != nil {
			return err
		}
	}
	for _, use := range needed {
		mark := chosen.Uses[use]
		if use == "install" {
			mark = c.installed(tool, machine)
		}
		switch {
		case mark == "":
			return c.refuse("not_chosen", label, use, nil)
		case mark != terms.mark(use), use == signsIn && chosen.Method != terms.method():
			return c.refuse("terms_changed", label, use, nil)
		}
	}
	return nil
}

// installed is the mark under which the person chose the tool for machine.
func (c *Choices) installed(tool, machine string) string {
	terms, machines := c.ledger.Tools[tool], c.tools[tool].Machines
	switch {
	case !terms.signsInHere() && machines[HubMachine] == "":
		return ""
	case !terms.signsInHere() && machine == "":
		return machines[HubMachine]
	case machine != "":
		return machines[machine]
	}
	mark := ""
	for _, name := range slices.Sorted(maps.Keys(machines)) {
		if mark = machines[name]; mark == terms.mark("install") {
			break
		}
	}
	return mark
}

func (c *Choices) refuse(key, label, use string, reason text) error {
	return &NotAllowed{key: key, label: label, use: c.ledger.Uses[use].Name, reason: reason}
}

// route is why nobody can choose the use of the tool; nil when a person can.
func (c *Choices) route(tool, label, use string) error {
	route, found := c.ledger.Tools[tool].Routes[use]
	if found && route.Offer != "withheld" {
		return nil
	}
	ours := route.GuildBotics
	if ours == nil {
		ours = c.ledger.Uses[use].GuildBotics
	}
	reason := text{}
	for language, said := range route.Reason {
		separator := " "
		if language == "ja" {
			separator = ""
		}
		reason[language] = said + separator + ours[language]
	}
	return c.refuse("withheld", label, use, reason)
}

// Tools are the tools chosen for the environment machine's commands share, by
// name. One the Hub does not have cannot sign in anywhere, so no other machine
// gets it.
func (c *Choices) Tools(machine string) []string {
	tools := []string{}
	for _, tool := range slices.Sorted(maps.Keys(c.tools)) {
		terms, chosen := c.ledger.Tools[tool], c.tools[tool]
		current := terms.mark("install")
		if !terms.signsInHere() && c.route(tool, tool, "install") == nil && chosen.Machines[HubMachine] == current && chosen.Machines[machine] == current {
			tools = append(tools, tool)
		}
	}
	return tools
}

// Claude is the contract Claude Code signs in with, and whether the person
// chose the tool for any machine, and for machine. The contract is named all
// the same without a choice: what the CLI keeps for it can still be ended and
// deleted.
func (c *Choices) Claude(machine string) (contract string, chosen, here bool) {
	terms, choice := c.ledger.Tools[ClaudeTool], c.tools[ClaudeTool]
	contract = terms.method()
	if c.route(ClaudeTool, ClaudeTool, "install") != nil || choice.Method != contract {
		return contract, false, false
	}
	current := terms.mark("install")
	return contract, slices.Contains(slices.Collect(maps.Values(choice.Machines)), current), choice.Machines[machine] == current
}

// ClaudeMachines are the machines the person chose for Claude Code.
func (c *Choices) ClaudeMachines() []string {
	var machines []string
	for _, machine := range slices.Sorted(maps.Keys(c.tools[ClaudeTool].Machines)) {
		if _, _, here := c.Claude(machine); here {
			machines = append(machines, machine)
		}
	}
	return machines
}

// View is the person's choice of the tool.
func (c *Choices) View(tool string) ChoiceView {
	terms, chosen := c.ledger.Tools[tool], c.tools[tool]
	view := ChoiceView{Uses: []string{}, Machines: slices.AppendSeq([]string{}, maps.Keys(chosen.Machines)), Outdated: []string{}}
	slices.Sort(view.Machines)
	if slices.ContainsFunc(view.Machines, func(machine string) bool {
		return chosen.Machines[machine] != terms.mark("install") || terms.signsInHere() && chosen.Method != terms.method()
	}) {
		view.Outdated = append(view.Outdated, "install")
	}
	for _, use := range uses {
		if mark, found := chosen.Uses[use]; found {
			view.Uses = append(view.Uses, use)
			if mark != terms.mark(use) || use == "login" && chosen.Method != terms.method() {
				view.Outdated = append(view.Outdated, use)
			}
		}
	}
	return view
}

// Offered is the whole of what a person can choose of the tool on the Hub.
func (c *Choices) Offered(tool string) ChoiceRequest {
	terms := c.ledger.Tools[tool]
	request := ChoiceRequest{Judgment: terms.judgment(), Method: terms.method()}
	for _, use := range uses {
		switch {
		case c.route(tool, tool, use) != nil:
		case use == "install":
			request.Machines = []string{HubMachine}
		default:
			request.Uses = append(request.Uses, use)
		}
	}
	return request
}

// Choose replaces what the person chose of the tool, called label.
func Choose(data, pkg, tool, label string, request ChoiceRequest) error {
	return changeChoices(data, pkg, func(c *Choices) error {
		if len(request.Uses) == 0 && len(request.Machines) == 0 {
			delete(c.tools, tool)
			return nil
		}
		terms, found := c.ledger.Tools[tool]
		if !found || request.Judgment != terms.judgment() || request.Method != terms.method() {
			return ErrTermsChanged
		}
		chosen := choice{Method: request.Method, Uses: map[string]string{}, Machines: map[string]string{}}
		for _, use := range request.Uses {
			if use == "install" || !slices.Contains(uses, use) {
				return ErrTermsChanged
			}
			if err := c.route(tool, label, use); err != nil {
				return err
			}
			chosen.Uses[use] = terms.mark(use)
		}
		// No other machine gets a tool whose login the Hub would keep but does
		// not have.
		machines := request.Machines
		if !terms.signsInHere() && !slices.Contains(machines, HubMachine) {
			machines = nil
		}
		for _, machine := range machines {
			if err := c.route(tool, label, "install"); err != nil {
				return err
			}
			chosen.Machines[machine] = terms.mark("install")
		}
		c.tools[tool] = chosen
		return nil
	})
}

// ForgetMachine drops the choices made for a machine the Hub removed: one
// that takes its name later starts with none.
func ForgetMachine(data, pkg, machine string) error {
	return changeChoices(data, pkg, func(c *Choices) error {
		for _, chosen := range c.tools {
			delete(chosen.Machines, machine)
		}
		return nil
	})
}

func changeChoices(data, pkg string, change func(*Choices) error) error {
	file := filepath.Join(data, ChoicesFile)
	lock, err := base.HoldLock(file+".lock", 30*time.Second)
	if err != nil {
		return err
	}
	defer lock.Release()
	c, err := ReadChoices(data, pkg)
	if err != nil {
		return err
	}
	if err := change(c); err != nil {
		return err
	}
	raw, err := json.Marshal(c.tools, json.Deterministic(true))
	if err != nil {
		return err
	}
	return base.AtomicWrite(file, raw)
}
