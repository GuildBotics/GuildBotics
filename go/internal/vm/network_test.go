package vm

import (
	"slices"
	"testing"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

func TestClosedLocalAndUnrestrictedPoliciesAllowOnlyTheNamedEgress(t *testing.T) {
	t.Parallel()
	network := Network{Domains: []string{"api.example.test", "*.assets.example.test"}, HostPorts: []uint16{3456}}
	closed := network.config()
	if closed.DefaultEgress != msb.PolicyActionDeny || closed.DefaultIngress != msb.PolicyActionDeny {
		t.Errorf("defaults %s %s", closed.DefaultEgress, closed.DefaultIngress)
	}
	rules := closed.Rules
	if len(rules) != 4 {
		t.Fatalf("%d rules", len(rules))
	}
	for _, rule := range rules {
		if rule.Direction != msb.PolicyDirectionEgress || rule.Action != msb.PolicyActionAllow {
			t.Errorf("%+v", rule)
		}
	}
	if rules[0].Destination != "host" || rules[0].Port != "53" ||
		!slices.Equal(rules[0].Protocols, []msb.PolicyProtocol{msb.PolicyProtocolUDP, msb.PolicyProtocolTCP}) {
		t.Errorf("DNS %+v", rules[0])
	}
	if rules[1].Destination != "host" || rules[1].Port != "3456" {
		t.Errorf("host port %+v", rules[1])
	}
	if rules[2].Destination != "api.example.test" || rules[3].Destination != ".assets.example.test" {
		t.Errorf("domains %+v %+v", rules[2], rules[3])
	}
	network.LocalNetwork = true
	if local := network.config().Rules; len(local) != 6 || local[5].Destination != "private" {
		t.Errorf("local %+v", local)
	}
	network.LocalNetwork, network.Unrestricted = false, true
	if open := network.config(); open.DefaultEgress != msb.PolicyActionAllow || open.DefaultIngress != msb.PolicyActionDeny {
		t.Errorf("unrestricted %s %s", open.DefaultEgress, open.DefaultIngress)
	}
}

func TestCommandVMNeverPublishesGatewayPortsAndDisablesStrictTLS(t *testing.T) {
	t.Parallel()
	config := Network{Domains: []string{"api.example.test"}, HostPorts: []uint16{12345, 23456}}.config()
	if len(config.Ports) != 0 || len(config.PortBindings) != 0 || !config.DisableStrict {
		t.Errorf("ports %v %v, strict %v", config.Ports, config.PortBindings, !config.DisableStrict)
	}
}
