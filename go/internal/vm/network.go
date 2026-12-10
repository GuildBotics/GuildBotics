package vm

import (
	"strconv"
	"strings"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// Network is what a microVM may reach: the host's DNS, the host's ports
// named, the domains named ("*.x" for x's subdomains), the local network
// when allowed, or everything when unrestricted. It reaches nothing else and
// nothing reaches it.
type Network struct {
	Unrestricted bool
	Domains      []string
	HostPorts    []uint16
	LocalNetwork bool
	Nameservers  []string
}

// config is the network a microVM is created with. Strict mode would close
// every TLS connection a domain rule allows unless TLS is intercepted.
func (n Network) config() *msb.NetworkConfig {
	allow := func(destination string, port string, protocols ...msb.PolicyProtocol) msb.PolicyRule {
		return msb.PolicyRule{
			Action: msb.PolicyActionAllow, Direction: msb.PolicyDirectionEgress,
			Destination: destination, Protocols: protocols, Port: port,
		}
	}
	rules := []msb.PolicyRule{allow("host", "53", msb.PolicyProtocolUDP, msb.PolicyProtocolTCP)}
	for _, port := range n.HostPorts {
		rules = append(rules, allow("host", strconv.Itoa(int(port)), msb.PolicyProtocolTCP))
	}
	for _, domain := range n.Domains {
		if suffix, ok := strings.CutPrefix(domain, "*."); ok {
			domain = "." + suffix
		}
		rules = append(rules, allow(domain, ""))
	}
	if n.LocalNetwork {
		rules = append(rules, allow("host", ""), allow("private", ""))
	}
	egress := msb.PolicyActionDeny
	if n.Unrestricted {
		egress = msb.PolicyActionAllow
	}
	return &msb.NetworkConfig{
		Rules: rules, DefaultEgress: egress, DefaultIngress: msb.PolicyActionDeny,
		DNS: &msb.DNSConfig{Nameservers: n.Nameservers}, DisableStrict: true,
	}
}
