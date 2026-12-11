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
	"guildbotics/go/internal/workspace"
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
	repo, err := config.NewRepository(base.NewSharedWrites(a.identityRoot, root))
	if err != nil {
		a.intelligenceError(w, r, err)
		return setup.IntelligenceConfig{}, "", false
	}
	return setup.IntelligenceConfig{Repository: repo, Templates: a.intelligenceTemplates()}, root, true
}

func (a *API) intelligenceError(w http.ResponseWriter, r *http.Request, err error) {
	if stale, ok := errors.AsType[*config.StaleConfigWriteError](err); ok {
		fail(w, r, http.StatusConflict, "config_changed", map[string]any{"revisions": stale.Revisions, "path": stale.RelativePath})
		return
	}
	if input, ok := errors.AsType[*setup.InvalidIntelligence](err); ok {
		if input.Code == "validation_error" {
			invalid(w, r, input.Detail)
			return
		}
		refuse(w, r, &commands.Refusal{Status: http.StatusBadRequest, Code: input.Code, Reason: input.Detail})
		return
	}
	a.log.Error("intelligence settings", "error", err)
	fail(w, r, http.StatusInternalServerError, "internal_error", nil)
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
		var shared environment.SharedGrants
		var local environment.LocalGrants
		shared, local, err = a.intelligenceGrants(root, nil, nil, language(r))
		if err == nil {
			value["filesystem_grants"] = map[string]any{"documents": emptySlice(shared.Documents)}
			value["local_grants"] = map[string]any{"paths": emptySlice(local.Paths), "deny": emptySlice(local.Deny)}
			value["agent_environment"], err = a.readDeclaration(root, service.Templates, language(r))
		}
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
	dir := filepath.Join(root, ".guildbotics", "config")
	requested, err := base.NormalizePath(req.Directory, "")
	if err != nil || requested != dir {
		fail(w, r, http.StatusConflict, "config_changed", map[string]any{"path": "config", "revisions": map[string]string{}})
		return
	}
	lang := language(r)
	if err := a.validateIntelligenceInput(&req.IntelligenceUpdate, lang); err != nil {
		invalid(w, r, err.Error())
		return
	}
	files, revisions, err := service.Save(req.IntelligenceUpdate, req.Expected, func(update *setup.IntelligenceUpdate) error {
		if update.Person != nil && !update.Inherit {
			if _, _, err := a.intelligenceGrants(root, nil, nil, lang); err != nil {
				return err
			}
			_, err := a.readDeclaration(root, service.Templates, lang)
			return err
		}
		if update.Person != nil || update.SharedGrants == nil && update.LocalGrants == nil {
			return nil
		}
		shared, local, err := a.intelligenceGrants(root, update.SharedGrants, update.LocalGrants, lang)
		if err != nil {
			return err
		}
		resolved, err := a.resolveIntelligenceGrants(root, shared, local)
		if err != nil {
			return grantError(environment.Spoken(err, lang))
		}
		for _, row := range resolved.View.Paths {
			if !row.Present {
				return grantError(base.T(lang, "intelligences.agent_environment.grants.local_path_missing", "path", row.Grant))
			}
		}
		if update.LocalGrants != nil {
			update.LocalGrants = normalizedLocal(resolved.View, a.intelligenceHome())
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
	var shared environment.SharedGrants
	var local environment.LocalGrants
	if err := readGrant(nil, update.SharedGrants, &shared); err != nil {
		return err
	}
	if err := readGrant(nil, update.LocalGrants, &local); err != nil {
		return err
	}
	if err := environment.ValidateNames(shared, local, a.intelligenceHome()); err != nil {
		return grantError(environment.Spoken(err, lang))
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

func grantError(text string) error {
	return &setup.InvalidIntelligence{Code: "invalid_filesystem_grants", Detail: text}
}

func (a *API) intelligenceGrants(root string, proposedShared, proposedLocal map[string]any, lang string) (environment.SharedGrants, environment.LocalGrants, error) {
	var shared environment.SharedGrants
	var local environment.LocalGrants
	for _, item := range []struct {
		name     string
		override map[string]any
		dest     any
	}{
		{"config/" + setup.FilesystemGrants, proposedShared, &shared},
		{"local/" + setup.LocalGrants, proposedLocal, &local},
	} {
		path := filepath.Join(root, ".guildbotics", filepath.FromSlash(item.name))
		err := readGrant(&path, item.override, item.dest)
		if err == nil {
			switch dest := item.dest.(type) {
			case *environment.SharedGrants:
				err = environment.ValidateNames(*dest, environment.LocalGrants{}, a.intelligenceHome())
			case *environment.LocalGrants:
				err = environment.ValidateNames(environment.SharedGrants{}, *dest, a.intelligenceHome())
			}
		}
		if err != nil {
			part := strings.TrimPrefix(item.name, "config/")
			return shared, local, grantError(part + ": " + environment.Spoken(err, lang))
		}
	}
	return shared, local, nil
}

func readGrant(path *string, override map[string]any, dest any) error {
	if override == nil && path != nil {
		var err error
		override, err = yamlMapping(*path)
		if err != nil {
			return err
		}
	}
	if override == nil {
		return nil
	}
	body, err := base.EncodeJSON(override)
	if err != nil {
		return err
	}
	return base.DecodeJSON(body, dest, json.RejectUnknownMembers(true))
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

func (a *API) resolveIntelligenceGrants(root string, shared environment.SharedGrants, local environment.LocalGrants) (*environment.Resolved, error) {
	registered, err := workspace.Registered(a.data)
	if err != nil {
		return nil, err
	}
	return environment.ResolveValues(environment.Exposure{Workspace: root, Home: a.intelligenceHome(), Registered: registered}, shared, local, nil)
}

func normalizedLocal(view environment.GrantsView, home string) map[string]any {
	spell := func(path string) string {
		if relative, err := filepath.Rel(home, path); err == nil && relative != "." && filepath.IsLocal(relative) {
			return relative
		}
		return path
	}
	paths, denied := []environment.Grant{}, []string{}
	for _, row := range view.Paths {
		paths = append(paths, environment.Grant{Path: spell(row.Path), Access: row.Access})
	}
	for _, row := range view.Denied {
		if !row.Builtin {
			denied = append(denied, spell(row.Path))
		}
	}
	return map[string]any{"paths": paths, "deny": denied}
}

func (a *API) evaluateGrant(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	scope, target := query.Get("scope"), query.Get("path")
	if !query.Has("path") || !slices.Contains([]string{"document", "local", "deny"}, scope) {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	access := query.Get("access")
	if !query.Has("access") {
		access = "read"
	}
	var proposedShared environment.SharedGrants
	var proposedLocal environment.LocalGrants
	var grant environment.Grant
	grant.Path = target
	var err error
	if scope == "deny" {
		access = ""
		proposedLocal.Deny = []string{target}
	} else if err = grant.Access.UnmarshalText([]byte(access)); err == nil {
		if scope == "document" {
			proposedShared.Documents = []environment.Grant{grant}
		} else {
			proposedLocal.Paths = []environment.Grant{grant}
		}
	}
	lang := language(r)
	answer := map[string]any{"scope": scope, "path": target, "access": access, "valid": false, "present": false, "reason": ""}
	if err == nil {
		err = environment.ValidateNames(proposedShared, proposedLocal, a.intelligenceHome())
	}
	if err == nil {
		root := a.Selected().Workspace
		if root == "" {
			fail(w, r, http.StatusConflict, "workspace_not_configured", nil)
			return
		}
		err = a.previewGrant(root, lang, proposedShared, proposedLocal, scope, answer)
	}
	if err != nil {
		answer["reason"] = environment.Spoken(err, lang)
	}
	reply(w, http.StatusOK, answer)
}

func (a *API) previewGrant(root, lang string, proposedShared environment.SharedGrants, proposedLocal environment.LocalGrants, scope string, answer map[string]any) error {
	shared, local, err := a.intelligenceGrants(root, nil, nil, lang)
	if err != nil {
		return err
	}
	shared.Documents = append(shared.Documents, proposedShared.Documents...)
	local.Paths, local.Deny = append(local.Paths, proposedLocal.Paths...), append(local.Deny, proposedLocal.Deny...)
	resolved, err := a.resolveIntelligenceGrants(root, shared, local)
	if err != nil {
		return err
	}
	present := true
	switch scope {
	case "local":
		row := resolved.View.Paths[len(resolved.View.Paths)-1]
		if !row.Present {
			return grantError(base.T(lang, "intelligences.agent_environment.grants.local_path_missing", "path", row.Grant))
		}
		answer["path"] = row.Grant
	case "document":
		present = resolved.View.Documents[len(resolved.View.Documents)-1].Present
	}
	answer["valid"], answer["present"] = true, present
	return nil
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
		if err := readGrant(nil, fields, &network); err != nil {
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
