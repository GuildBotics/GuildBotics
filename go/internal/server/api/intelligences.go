package api

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/setup"
)

const decisionKey = "TYPESAFE_API_KEY"

func (a *API) intelligenceTemplates() string {
	pkg := base.PythonPackage()
	if a.environment != nil && a.environment.Package != "" {
		pkg = a.environment.Package
	}
	return filepath.Join(pkg, "templates")
}

func (a *API) intelligenceHome() string {
	if a.environment != nil && a.environment.Home != "" {
		return a.environment.Home
	}
	if a.commands != nil {
		return a.commands.Home
	}
	return ""
}

func (a *API) projectIntelligence(w http.ResponseWriter, r *http.Request) (setup.IntelligenceConfig, string, bool) {
	root := a.Selected().Workspace
	if root == "" {
		fail(w, r, http.StatusBadRequest, "project_not_found", nil)
		return setup.IntelligenceConfig{}, "", false
	}
	service, err := a.setupAt(root)
	if err != nil {
		a.intelligenceError(w, r, err)
		return setup.IntelligenceConfig{}, "", false
	}
	return setup.IntelligenceConfig{Repository: service.Repository, Templates: service.Templates}, root, true
}

func (a *API) intelligenceError(w http.ResponseWriter, r *http.Request, err error) {
	if input, ok := errors.AsType[*setup.InvalidIntelligence](err); ok {
		if input.Code == "validation_error" {
			invalid(w, r, input.Detail)
			return
		}
		refuse(w, r, &commands.Refusal{Status: http.StatusBadRequest, Code: input.Code, Reason: input.Detail})
		return
	}
	a.setupError(w, r, err)
}

func (a *API) readIntelligence(w http.ResponseWriter, r *http.Request) {
	var person *string
	if r.URL.Query().Has("person_id") {
		id := r.URL.Query().Get("person_id")
		if !config.ValidPersonID(id) {
			invalid(w, r, "Invalid person_id.")
			return
		}
		person = &id
	}
	service, root, ok := a.projectIntelligence(w, r)
	if !ok {
		return
	}
	value, err := service.Read(person)
	if err == nil {
		value["agent_environment"], err = a.readDeclaration(root, service.Templates, language(r))
	}
	if err != nil {
		a.intelligenceError(w, r, err)
		return
	}
	platform := runtime.GOOS
	if platform == "windows" {
		platform = "win32"
	}
	value["platform"] = platform
	reply(w, http.StatusOK, value)
}

func emptySlice[T any](value []T) []T {
	if value == nil {
		return []T{}
	}
	return value
}

func (a *API) saveIntelligence(w http.ResponseWriter, r *http.Request) {
	var req struct {
		setup.IntelligenceUpdate
		Directory string           `json:"config_dir"`
		Expected  config.Revisions `json:"expected_revisions,omitzero"`
	}
	if !decode(w, r, &req) {
		return
	}
	service, root, ok := a.projectIntelligence(w, r)
	if !ok {
		return
	}
	if !composedIn(w, r, root, req.Directory) {
		return
	}
	lang := language(r)
	if err := a.validateIntelligenceInput(&req.IntelligenceUpdate, lang); err != nil {
		invalid(w, r, err.Error())
		return
	}
	files, revisions, err := service.Save(req.IntelligenceUpdate, req.Expected, func(update *setup.IntelligenceUpdate) error {
		if update.Person != nil && !update.Inherit {
			_, err := a.readDeclaration(root, service.Templates, lang)
			return err
		}
		return nil
	})
	if err != nil {
		a.intelligenceError(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"intelligence": map[string]any{"files": files}, "revisions": revisions})
}

func (a *API) validateIntelligenceInput(update *setup.IntelligenceUpdate, lang string) error {
	if update.Person != nil && !config.ValidPersonID(*update.Person) {
		return errors.New("invalid person_id")
	}
	if update.Environment != nil {
		var err error
		update.Environment, err = declaration(update.Environment, lang)
		if err != nil {
			return err
		}
		if update.Environment["image"] == nil {
			delete(update.Environment, "image")
		}
	}
	return nil
}

func (a *API) providers(w http.ResponseWriter, r *http.Request) {
	roots := []string{filepath.Join(a.intelligenceTemplates(), "intelligences", "models")}
	if root := a.Selected().Workspace; root != "" {
		roots = append([]string{filepath.Join(root, ".guildbotics", "config", "intelligences", "models")}, roots...)
	}
	providers, err := setup.Providers(roots...)
	if err != nil {
		a.intelligenceError(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"providers": providers})
}

func (a *API) decisionOptions(w http.ResponseWriter, r *http.Request) {
	service, _, ok := a.projectIntelligence(w, r)
	if !ok {
		return
	}
	secret := service.Repository.Secrets(config.WorkspaceScope, config.DeviceKey{MachineRoot: filepath.Dir(a.data), Keychain: a.keychain})
	value, found, err := secret.Get(decisionKey)
	if err != nil {
		a.intelligenceError(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]bool{"credential_present": found && value != ""})
}

func (a *API) decisionCredential(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Value *string `json:"value"`
	}
	// Decoder diagnostics can carry the supplied credential.
	if err := json.UnmarshalRead(r.Body, &req); err != nil || req.Value == nil {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	service, _, ok := a.projectIntelligence(w, r)
	if !ok {
		return
	}
	secret := service.Repository.Secrets(config.WorkspaceScope, config.DeviceKey{MachineRoot: filepath.Dir(a.data), Keychain: a.keychain})
	value := strings.TrimSpace(*req.Value)
	if value == "" || secret.Set(decisionKey, value) != nil {
		refuse(w, r, &commands.Refusal{Status: http.StatusBadRequest, Code: "invalid_decision",
			Key: "intelligences.decisions.credentials_missing"})
		return
	}
	reply(w, http.StatusOK, map[string]string{"state": "unverified"})
}

func yamlMapping(path string) (map[string]any, error) {
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	value, err := config.ParseYAML(string(text))
	object, _ := value.(map[string]any)
	return object, err
}

func (a *API) readDeclaration(root, templates, lang string) (map[string]any, error) {
	name := config.AgentEnvironmentPath
	row, err := yamlMapping(filepath.Join(root, ".guildbotics", "config", name))
	if err == nil && len(row) == 0 {
		row, err = yamlMapping(filepath.Join(templates, name))
	}
	if err != nil {
		return nil, declarationError(lang, "declaration.invalid", "error", err.Error())
	}
	return declaration(row, lang)
}

func declarationError(lang, key string, params ...string) error {
	return &setup.InvalidIntelligence{Code: "invalid_agent_environment", Detail: config.AgentEnvironmentPath + ": " +
		base.T(lang, "intelligences.agent_environment."+key, params...)}
}

func declaration(data map[string]any, lang string) (map[string]any, error) {
	fail := func(key string, params ...string) (map[string]any, error) {
		return nil, declarationError(lang, key, params...)
	}
	for key := range data {
		if !slices.Contains([]string{"network", "dns", "resources", "image"}, key) {
			return fail("declaration.invalid_field")
		}
	}
	var network environment.NetworkPolicy
	if value, found := data["network"]; found {
		fields, ok := value.(map[string]any)
		if !ok {
			return fail("declaration.invalid_field")
		}
		body, err := base.EncodeJSON(fields)
		if err == nil {
			err = base.DecodeJSON(body, &network, json.RejectUnknownMembers(true))
		}
		if err != nil {
			return fail("declaration.invalid", "error", err.Error())
		}
	}
	if err := network.Validate(); err != nil {
		return nil, &setup.InvalidIntelligence{Code: "invalid_agent_environment",
			Detail: config.AgentEnvironmentPath + ": " + environment.Spoken(err, lang)}
	}
	// Unmarshal editor numbers through YAML's integer representation before
	// handing them to the runtime's resource declaration validator.
	text, err := json.Marshal(data)
	if err != nil {
		return fail("declaration.invalid", "error", err.Error())
	}
	parsed, err := config.ParseYAML(string(text))
	if err != nil {
		return fail("declaration.invalid", "error", err.Error())
	}
	declared, _ := parsed.(map[string]any)
	resources, err := config.ParseResources(config.AgentEnvironmentPath, declared)
	if err != nil {
		return fail("declaration.invalid_resources")
	}
	if _, err := config.ParseBaseImage(config.AgentEnvironmentPath, declared); err != nil {
		if problem, ok := errors.AsType[*config.DeclarationProblem](err); ok && problem.Issue != nil {
			issue := problem.Issue
			switch issue.Kind {
			case config.IssueReference:
				return fail("declaration.not_an_image", "reference", issue.Value)
			case config.IssueNoDigests:
				return fail("declaration.no_digests")
			case config.IssueArchitecture:
				return fail("declaration.not_an_architecture", "architecture", issue.Value)
			case config.IssueDigest:
				return fail("declaration.not_a_digest", "digest", issue.Value)
			}
		}
		return fail("declaration.invalid", "error", err.Error())
	}
	dns, ok := data["dns"].(map[string]any)
	if !ok || len(dns) != 1 {
		return fail("declaration.invalid_dns")
	}
	if dns["nameservers"] != "host" {
		list, ok := dns["nameservers"].([]any)
		if !ok {
			return fail("declaration.invalid_dns")
		}
		if len(list) == 0 {
			return fail("declaration.no_nameservers", "host", "host")
		}
		for _, item := range list {
			name, ok := item.(string)
			if !ok {
				return fail("declaration.invalid_dns")
			}
			address, err := netip.ParseAddr(name)
			if err != nil || !address.Is4() {
				return fail("declaration.not_ipv4", "nameserver", name)
			}
		}
	}
	return map[string]any{
		"resources": map[string]any{"memory_mib": resources.MemoryMiB, "cpus": resources.CPUs},
		"dns":       dns, "image": data["image"],
		"network": map[string]any{"mode": network.Mode, "allowed_domains": emptySlice(network.AllowedDomains), "allow_local_network": network.AllowLocalNetwork},
	}, nil
}
