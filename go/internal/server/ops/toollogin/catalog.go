package toollogin

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"guildbotics"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
)

// Tool describes the credential boundary of a provisioned AI CLI.
type Tool struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	Provision struct {
		Package   string   `json:"package"`
		Install   string   `json:"install"`
		Root      string   `json:"state_root"`
		RootEnv   string   `json:"state_root_env"`
		Auth      string   `json:"auth"`
		AuthEnv   string   `json:"auth_env"`
		Persisted []string `json:"persisted"`
		Login     []string `json:"login"`
		Domains   []string `json:"api_domains"`
		Broker    Broker   `json:"credential_broker"`
	} `json:"provision"`
}

// Terms words what a person reads before this device gets or uses the tool,
// as the package pkg ("" for this program's own) says it.
func (t Tool) Terms(pkg, language string) (*environment.Terms, error) {
	return environment.ToolTerms(pkg, t.Name, t.Provision.Package+t.Provision.Install, language)
}

// Broker describes which fields the tool expects and where it can reach.
type Broker struct {
	Format         string      `json:"format"`
	Access         []string    `json:"access_token"`
	RefreshToken   []string    `json:"refresh_token"`
	Expires        []string    `json:"expires_at"`
	ExpiryFormat   string      `json:"expires_format"`
	TurnFields     [][]string  `json:"turn_fields"`
	EmptyRefresh   bool        `json:"empty_refresh_token"`
	ClaimsFrom     []string    `json:"stand_in_claims_from"`
	Claims         [][]string  `json:"stand_in_claims"`
	Upstream       string      `json:"upstream"`
	Routes         []string    `json:"routes"`
	BaseURLEnv     []string    `json:"base_url_env"`
	BaseURLPath    string      `json:"base_url_path"`
	StandInCommand string      `json:"stand_in_command_env"`
	StandInEnv     []string    `json:"stand_in_also_env"`
	StandInPrefix  string      `json:"stand_in_prefix"`
	TurnEnv        [][2]string `json:"turn_environment"`
	TLS            bool        `json:"tls"`
	Refresh        []string    `json:"refresh"`
}

// Catalog reads the provision catalog bundled with the runtime.
func Catalog() ([]Tool, error) {
	data, err := guildbotics.Assets.ReadFile("guildbotics/templates/environment/cli_provision.json")
	if err != nil {
		return nil, err
	}
	var tools []Tool
	if err := json.Unmarshal(data, &tools); err != nil {
		return nil, err
	}
	return tools, nil
}

// Find selects a provisioned tool by its exact name.
func Find(name string) (Tool, bool) {
	tools, err := Catalog()
	if err != nil {
		return Tool{}, false
	}
	index := slices.IndexFunc(tools, func(t Tool) bool { return t.Name == name })
	if index == -1 {
		return Tool{}, false
	}
	return tools[index], true
}

var errLogin = errors.New("invalid login document")

func credentialDocument(raw []byte) (map[string]any, error) {
	var masked bytes.Buffer
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("//")) {
			masked.Write(line)
			masked.WriteByte('\n')
		}
	}
	var document map[string]any
	if err := json.Unmarshal(masked.Bytes(), &document); err != nil || document == nil {
		return nil, errLogin
	}
	return document, nil
}

func resolveField(document map[string]any, declaration []string) ([]string, any, bool) {
	var value any = document
	resolved := make([]string, 0, len(declaration))
	for _, part := range declaration {
		current, _ := value.(map[string]any)
		if part == "*" {
			if len(current) != 1 {
				return nil, nil, false
			}
			for key := range maps.Keys(current) {
				part = key
			}
		}
		resolved = append(resolved, part)
		value = current[part]
	}
	return resolved, value, len(resolved) != 0
}

func field(document map[string]any, names []string) any {
	_, value, _ := resolveField(document, names)
	return value
}

func putField(document map[string]any, names []string, value any) {
	for _, key := range names[:len(names)-1] {
		child, ok := document[key].(map[string]any)
		if !ok {
			child = map[string]any{}
			document[key] = child
		}
		document = child
	}
	document[names[len(names)-1]] = value
}

func tokenClaims(token string) (map[string]any, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, false
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil || claims == nil {
		return nil, false
	}
	return claims, true
}

func (b Broker) expiry(document map[string]any) (time.Time, bool) {
	raw := field(document, b.Expires)
	switch b.ExpiryFormat {
	case "rfc3339":
		text, _ := raw.(string)
		date, err := time.Parse(time.RFC3339Nano, text)
		return date, err == nil
	case "jwt":
		text, _ := raw.(string)
		claims, _ := tokenClaims(text)
		seconds, ok := claims["exp"].(float64)
		return time.Unix(int64(seconds), 0), ok
	default:
		ms, ok := raw.(float64)
		return time.UnixMilli(int64(ms)), ok
	}
}

func (t Tool) access(files config.CredentialFiles) (string, time.Time, error) {
	document, err := credentialDocument(files[t.Provision.Auth])
	if err != nil {
		return "", time.Time{}, err
	}
	b := t.Provision.Broker
	token, _ := field(document, b.Access).(string)
	refresh, _ := field(document, b.RefreshToken).(string)
	expiry, dated := b.expiry(document)
	if token == "" || len(b.RefreshToken) > 0 && refresh == "" || len(b.Expires) > 0 && !dated {
		return "", time.Time{}, errLogin
	}
	return token, expiry, nil
}

func (t Tool) expired(files config.CredentialFiles) (config.CredentialFiles, error) {
	b := t.Provision.Broker
	doc, err := credentialDocument(files[t.Provision.Auth])
	if err != nil {
		return nil, err
	}
	if len(b.Expires) == 0 {
		return maps.Clone(files), nil
	}
	names, raw, ok := resolveField(doc, b.Expires)
	if !ok {
		return nil, errLogin
	}
	var value any = 0
	switch b.ExpiryFormat {
	case "jwt":
		text, _ := raw.(string)
		claims, ok := tokenClaims(text)
		if !ok {
			return nil, errLogin
		}
		claims["exp"] = 0
		body, err := json.Marshal(claims)
		if err != nil {
			return nil, errLogin
		}
		parts := strings.Split(text, ".")
		parts[1] = base64.RawURLEncoding.EncodeToString(body)
		value = strings.Join(parts, ".")
	case "rfc3339":
		value = "1970-01-01T00:00:00Z"
	}
	putField(doc, names, value)
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, errLogin
	}
	files = maps.Clone(files)
	files[t.Provision.Auth] = encoded
	return files, nil
}

func (t Tool) standIn(files config.CredentialFiles, token string, now time.Time) ([]byte, string, error) {
	doc, err := credentialDocument(files[t.Provision.Auth])
	if err != nil {
		return nil, "", err
	}
	b := t.Provision.Broker
	out := map[string]any{}
	copySelected(doc, out, b.TurnFields)
	duration := now.Add(365 * 24 * time.Hour)
	if b.ExpiryFormat == "jwt" {
		from, original, _ := resolveField(doc, b.ClaimsFrom)
		text, _ := original.(string)
		old, _ := tokenClaims(text)
		claims := map[string]any{"exp": duration.Unix()}
		copySelected(old, claims, b.Claims)
		body, err := json.Marshal(claims)
		if err != nil {
			return nil, "", errLogin
		}
		token = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." +
			base64.RawURLEncoding.EncodeToString(body) + "." + token
		if len(from) > 0 {
			putField(out, from, token)
		}
	}
	assign := func(declared []string, value any) bool {
		names, _, ok := resolveField(doc, declared)
		if ok {
			putField(out, names, value)
		}
		return ok
	}
	if !assign(b.Access, token) || b.EmptyRefresh && !assign(b.RefreshToken, "") {
		return nil, "", errLogin
	}
	if len(b.Expires) > 0 && b.ExpiryFormat != "jwt" {
		var expiry any = duration.UnixMilli()
		if b.ExpiryFormat == "rfc3339" {
			expiry = duration.UTC().Format(time.RFC3339)
		}
		if !assign(b.Expires, expiry) {
			return nil, "", errLogin
		}
	}
	encoded, err := json.Marshal(out)
	return encoded, token, err
}

func copySelected(from, into map[string]any, declared [][]string) {
	for _, selection := range declared {
		names, value, ok := resolveField(from, selection)
		if ok && value != nil {
			putField(into, names, value)
		}
	}
}

func (t Tool) guestRoot(home string) string { return path.Join(home, t.Provision.Root) }
