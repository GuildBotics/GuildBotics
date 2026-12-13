package environment

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
)

// Mode is what a workspace lets its commands reach beyond the host's DNS:
// nothing, the allowed domains, or everything.
type Mode int

const (
	ModeDeny Mode = iota
	ModeAllowlist
	ModeUnrestricted
)

var modeNames = []string{"deny", "allowlist", "unrestricted"}

// MarshalText is the mode's name.
func (m Mode) MarshalText() ([]byte, error) { return []byte(modeNames[m]), nil }

// UnmarshalText refuses another mode.
func (m *Mode) UnmarshalText(text []byte) error {
	i := slices.Index(modeNames, string(text))
	if i < 0 {
		return errors.New("unknown variant `" + string(text) + "`, expected one of `deny`, `allowlist`, `unrestricted`")
	}
	*m = Mode(i)
	return nil
}

// NetworkPolicy is the network the workspace declares for its commands.
type NetworkPolicy struct {
	Mode              Mode     `json:"mode,omitzero"`
	AllowedDomains    []string `json:"allowed_domains,omitzero"`
	AllowLocalNetwork bool     `json:"allow_local_network,omitzero"`
}

// Validate refuses an allowlist without domains, domains without one, and a
// domain that names no domain.
func (p NetworkPolicy) Validate() error {
	switch {
	case p.Mode == ModeAllowlist && len(p.AllowedDomains) == 0:
		return refusal("intelligences.agent_environment.network.allowlist_needs_domain")
	case p.Mode != ModeAllowlist && len(p.AllowedDomains) > 0:
		return refusal("intelligences.agent_environment.network.domains_need_allowlist")
	}
	for _, domain := range p.AllowedDomains {
		if domain == "" || strings.ContainsRune(domain, '/') || strings.ContainsFunc(domain, unicode.IsSpace) {
			return refusal("intelligences.agent_environment.network.not_a_domain", "domain", domain)
		}
	}
	return nil
}

// NetworkView is the declared network the screen shows.
type NetworkView struct {
	Network struct {
		Mode              Mode     `json:"mode"`
		AllowedDomains    []string `json:"allowed_domains"`
		AllowLocalNetwork bool     `json:"allow_local_network"`
	} `json:"network"`
	DNS struct {
		// Declared is "host", or the nameservers named.
		Declared    string   `json:"declared"`
		Nameservers []string `json:"nameservers"`
		Problem     string   `json:"problem"`
	} `json:"dns"`
}

const (
	// hostResolvers is the nameservers' value that takes the device's.
	hostResolvers = "host"
)

// ReadNetwork is the network the workspace whose configuration is config
// declares, or the templates' declaration without one of its own: the same
// declaration resources and the image are read from. A read-only command
// reaches no declared domain nor the local network. Resolvers are the
// device's, for a declaration of "host"; it is called for none other.
func ReadNetwork(configDir, templates string, readOnly bool, resolvers func() []string) (vm.Network, NetworkView, error) {
	var view NetworkView
	path := filepath.Join(configDir, config.AgentEnvironmentPath)
	if !exists(path) {
		path = filepath.Join(templates, config.AgentEnvironmentPath)
	}
	invalid := func(err error) (vm.Network, NetworkView, error) {
		return vm.Network{}, view, &vm.Failure{Key: declarationKeys + "invalid", Cause: err}
	}
	refused := func(name string, params ...string) (vm.Network, NetworkView, error) {
		return vm.Network{}, view, refusal(declarationKeys+name, params...)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return invalid(err)
	}
	if !utf8.Valid(data) {
		return invalid(errors.New("stream did not contain valid UTF-8"))
	}
	value, err := config.ParseYAML(string(data))
	if err != nil {
		return invalid(err)
	}
	declared, ok := value.(map[string]any)
	if !ok {
		return refused("not_a_mapping", "where", path)
	}
	for key := range declared {
		if !slices.Contains([]string{"image", "resources", "network", "dns"}, key) {
			return refused("invalid_field")
		}
	}
	if _, err := config.ReadResources(configDir, templates); err != nil {
		return vm.Network{}, view, err
	}
	if _, err := config.ReadBaseImage(configDir, templates); err != nil {
		return vm.Network{}, view, err
	}
	dns, ok := declared["dns"].(map[string]any)
	if !ok {
		return refused("invalid_dns")
	}
	for key := range dns {
		if key != "nameservers" {
			return refused("invalid_field")
		}
	}
	var policy NetworkPolicy
	if network, found := declared["network"]; found {
		if _, ok := network.(map[string]any); !ok {
			return vm.Network{}, view, refusal("intelligences.agent_environment.network.not_a_mapping", "where", "network")
		}
		text, err := base.EncodeJSON(network)
		if err == nil {
			err = base.DecodeJSON(text, &policy, json.RejectUnknownMembers(true))
		}
		if err != nil {
			return invalid(err)
		}
	}
	if err := policy.Validate(); err != nil {
		return vm.Network{}, view, err
	}
	var nameservers []string
	switch named := dns["nameservers"].(type) {
	case string:
		if named != hostResolvers {
			return refused("invalid_dns")
		}
		if nameservers = resolvers(); len(nameservers) == 0 {
			return refused("no_device_resolver", "where", config.AgentEnvironmentPath, "host", hostResolvers)
		}
	case []any:
		for _, entry := range named {
			text, ok := entry.(string)
			if !ok {
				return refused("invalid_dns")
			}
			ip, err := netip.ParseAddr(text)
			if err != nil || !ip.Is4() {
				return refused("not_ipv4", "nameserver", text)
			}
			nameservers = append(nameservers, ip.String())
		}
	default:
		return refused("invalid_dns")
	}
	if len(nameservers) == 0 {
		return vm.Network{}, view, &vm.Failure{
			Key: "intelligences.agent_environment.at_path", Params: []string{"path", path},
			Cause: refusal(declarationKeys+"no_nameservers", "host", hostResolvers),
		}
	}
	view.Network.Mode = policy.Mode
	view.Network.AllowedDomains = policy.AllowedDomains
	view.Network.AllowLocalNetwork = policy.AllowLocalNetwork
	view.DNS.Declared = strings.Join(nameservers, ", ")
	if dns["nameservers"] == hostResolvers {
		view.DNS.Declared = hostResolvers
	}
	view.DNS.Nameservers = nameservers
	network := vm.Network{
		Unrestricted: !readOnly && policy.Mode == ModeUnrestricted,
		LocalNetwork: !readOnly && policy.AllowLocalNetwork,
		Nameservers:  nameservers,
	}
	if !readOnly {
		network.Domains = policy.AllowedDomains
	}
	return network, view, nil
}

// windowsDNSArguments make PowerShell list the device's IPv4 resolvers.
var windowsDNSArguments = []string{
	"-NoProfile", "-NonInteractive", "-Command",
	"Get-DnsClientServerAddress -AddressFamily IPv4 | ForEach-Object { $_.ServerAddresses }",
}

// DeviceResolvers are the device's IPv4 resolvers in their order, without
// duplicates: /etc/resolv.conf's, or on Windows what powershell (the path of
// powershell.exe, which the entry resolves) lists. None when they cannot be
// read.
func DeviceResolvers(ctx context.Context, powershell string) []string {
	if runtime.GOOS == "windows" {
		output, err := base.Command(ctx, powershell, windowsDNSArguments, []string{}, filepath.Dir(powershell)).Output()
		if err != nil {
			return nil
		}
		return resolverAddresses(base.UTF8Lossy(output), false)
	}
	data, err := os.ReadFile("/etc/resolv.conf")
	if err != nil {
		return nil
	}
	return resolverAddresses(base.UTF8Lossy(data), true)
}

// resolverAddresses are the IPv4 addresses text lists in order, without
// duplicates: resolv.conf's nameserver lines, or one address a line.
func resolverAddresses(text string, resolvConf bool) []string {
	var addresses []string
	for line := range strings.Lines(text) {
		fields := strings.Fields(line)
		if resolvConf {
			if len(fields) == 0 || fields[0] != "nameserver" {
				continue
			}
			fields = fields[1:]
		}
		if len(fields) == 0 {
			continue
		}
		ip, err := netip.ParseAddr(fields[0])
		if err == nil && ip.Is4() && !slices.Contains(addresses, ip.String()) {
			addresses = append(addresses, ip.String())
		}
	}
	return addresses
}
