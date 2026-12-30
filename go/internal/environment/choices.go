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
// contract pays, whether the Hub keeps the login, and the machines, with the
// judgment each machine and use was confirmed under. The uses the tool runs for
// are confirmed together. It holds no credential and no text of a contract.
type choice struct {
	UsageMachines []string          `json:"usage_machines,omitzero"`
	Method        string            `json:"method"`
	Uses          map[string]string `json:"uses"`
	Machines      map[string]string `json:"machines"`
}

// Choices are the person's choices beside the terms they were made under.
type Choices struct {
	ledger termsLedger
	tools  map[string]choice
}

// ChoiceView is a tool's choice as the screens show it. Downloads is whether
// the machines get the tool. An outdated one runs nothing until the person
// confirms it again.
type ChoiceView struct {
	UsageMachines []string `json:"usage_machines,omitzero"`
	Login         bool     `json:"login"`
	Machines      []string `json:"machines"`
	Downloads     bool     `json:"downloads"`
	Outdated      bool     `json:"outdated"`
}

// ChoiceRequest is what the person chose after reading the terms Judgment
// names. Login has the Hub keep the login. No machine declines the tool,
// whatever its terms are now.
type ChoiceRequest struct {
	UsageMachines []string `json:"usage_machines,omitzero"`
	Judgment      string   `json:"judgment"`
	Method        string   `json:"method"`
	Login         bool     `json:"login"`
	Machines      []string `json:"machines"`
}

// NotAllowed is why a tool is not used: a use of it is withheld, or the person
// did not choose what it needs, or has to confirm the choice again.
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
// shown, or that holds something nobody can choose.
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

// Allowed is why the tool, called label, is not used on machine, "" for any it
// may start on; nil when it is. A tool also needs the Hub, where its login is
// kept and refreshed, and that login; one that signs in on every machine by
// itself needs neither. The provider's terms are judged for every way the tool
// runs, so that no run depends on what it is for.
func (c *Choices) Allowed(machine, tool, label string) error {
	for _, use := range append([]string{"install"}, c.confirmed(tool)...) {
		if err := c.route(tool, label, use); err != nil {
			return err
		}
	}
	own, chosen := c.ledger.Tools[tool].signsInHere(), c.tools[tool]
	switch _, here := chosen.Machines[machine]; {
	case len(chosen.Machines) == 0, machine != "" && !here, !own && chosen.Machines[HubMachine] == "":
		return c.refuse("not_chosen", label, "install", nil)
	case !own && chosen.Uses["login"] == "":
		return c.refuse("login_required", label, "login", nil)
	case c.outdated(tool):
		return c.refuse("terms_changed", label, "", nil)
	}
	return nil
}

// confirmed are the uses a person confirms together to have the tool run.
func (c *Choices) confirmed(tool string) []string {
	if c.ledger.Tools[tool].signsInHere() {
		return runs
	}
	return append([]string{"login"}, runs...)
}

// downloads is whether the machines chosen for the tool get it: the terms of
// the download are still those the person chose it under.
func (c *Choices) downloads(tool string) bool {
	marks := slices.Collect(maps.Values(c.tools[tool].Machines))
	return len(marks) > 0 && !slices.ContainsFunc(marks, func(mark string) bool { return mark != c.ledger.Tools[tool].mark("install") })
}

// outdated is whether the person has to confirm the choice of the tool again:
// its terms changed since, or were not confirmed for everything it runs for. A
// tool that is only downloaded has nothing to run for.
func (c *Choices) outdated(tool string) bool {
	terms, chosen := c.ledger.Tools[tool], c.tools[tool]
	switch {
	case len(chosen.Machines) == 0:
		return false
	case !c.downloads(tool):
		return true
	case !terms.signsInHere() && chosen.Uses["login"] == "":
		return false
	}
	return chosen.Method != terms.Method.ID ||
		slices.ContainsFunc(c.confirmed(tool), func(use string) bool { return chosen.Uses[use] != terms.mark(use) })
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
	contract = terms.Method.ID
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

// ReadsClaudeUsage distinguishes an unset preference from an explicit empty list.
func (c *Choices) ReadsClaudeUsage(machine string) bool {
	chosen := c.tools[ClaudeTool]
	if chosen.UsageMachines == nil {
		return machine == HubMachine && chosen.Machines[machine] != ""
	}
	return slices.Contains(chosen.UsageMachines, machine) && chosen.Machines[machine] != ""
}

// View is the person's choice of the tool.
func (c *Choices) View(tool string) ChoiceView {
	chosen := c.tools[tool]
	view := ChoiceView{UsageMachines: chosen.UsageMachines, Login: chosen.Uses["login"] != "", Machines: slices.AppendSeq([]string{}, maps.Keys(chosen.Machines)),
		Downloads: c.downloads(tool), Outdated: c.outdated(tool)}
	slices.Sort(view.Machines)
	return view
}

// Offered is the whole of what a person can choose of the tool on the Hub.
func (c *Choices) Offered(tool string) ChoiceRequest {
	terms := c.ledger.Tools[tool]
	request := ChoiceRequest{Judgment: terms.judgment(), Method: terms.Method.ID, Login: c.route(tool, tool, "login") == nil}
	if c.route(tool, tool, "install") == nil {
		request.Machines = []string{HubMachine}
	}
	return request
}

// Choose replaces what the person chose of the tool, called label.
func Choose(data, pkg, tool, label string, request ChoiceRequest) error {
	return changeChoices(data, pkg, func(c *Choices) error {
		for _, machine := range request.UsageMachines {
			if tool != ClaudeTool || !slices.Contains(request.Machines, machine) {
				return ErrTermsChanged
			}
		}
		if len(request.Machines) == 0 {
			delete(c.tools, tool)
			return nil
		}
		terms, found := c.ledger.Tools[tool]
		if !found || request.Judgment != terms.judgment() || request.Method != terms.Method.ID {
			return ErrTermsChanged
		}
		// No other machine gets a tool whose login the Hub would keep but does
		// not have.
		if !terms.signsInHere() && (!request.Login || !slices.Contains(request.Machines, HubMachine)) {
			return ErrTermsChanged
		}
		if err := c.route(tool, label, "install"); err != nil {
			return err
		}
		confirmed := runs
		if request.Login {
			confirmed = append([]string{"login"}, runs...)
		}
		chosen := choice{UsageMachines: request.UsageMachines, Method: request.Method, Uses: map[string]string{}, Machines: map[string]string{}}
		for _, use := range confirmed {
			if err := c.route(tool, label, use); err != nil {
				return err
			}
			chosen.Uses[use] = terms.mark(use)
		}
		for _, machine := range request.Machines {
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
		for tool, chosen := range c.tools {
			delete(chosen.Machines, machine)
			chosen.UsageMachines = slices.DeleteFunc(chosen.UsageMachines, func(m string) bool { return m == machine })
			c.tools[tool] = chosen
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
