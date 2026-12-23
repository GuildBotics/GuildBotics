//go:build windows && amd64

package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	hcs "github.com/Microsoft/hcsshim"
	"github.com/Microsoft/hcsshim/hcn"
	"github.com/google/uuid"

	"guildbotics/go/internal/base"
)

type testNetwork struct {
	probeErr                              error
	attached, started, probed, terminated int
	attemptSystem
	existing                                            []hcn.HostComputeNetwork
	state                                               networkSurvey
	denied, queryErr, inspectErr, guardErr, createErr   error
	verifyErr, removeErr, closeErr                      error
	disabled                                            bool
	created, removed, checked, enabled, rollbackAllowed int
}

func (s *testNetwork) authorized(home, language string) error { return s.denied }
func (s *testNetwork) networks(id string) ([]hcn.HostComputeNetwork, error) {
	if id != "" && s.verifyErr != nil {
		return nil, s.verifyErr
	}
	if id != "" && len(s.existing) == 1 && s.existing[0].Id != id {
		return nil, nil
	}
	return slices.Clone(s.existing), s.queryErr
}
func (s *testNetwork) survey(context.Context, string) (networkSurvey, error) {
	return s.state, s.inspectErr
}
func (s *testNetwork) create(id string, n hcn.HostComputeNetwork) (bool, error) {
	s.created++
	if s.createErr != nil {
		return false, s.createErr
	}
	s.disabled = true
	n.Id = id
	n.Health.Extra.SwitchGuid = id
	s.existing = append(s.existing, n)
	return true, s.closeErr
}
func (s *testNetwork) remove(id string) error {
	s.removed++
	if s.removeErr != nil {
		return s.removeErr
	}
	if len(s.existing) != 1 || s.existing[0].Id != id {
		return errors.New("foreign network")
	}
	s.existing = nil
	return nil
}
func (s *testNetwork) guard(ctx context.Context, home, id string, policy switchPolicy) error {
	s.checked++
	if policy.rollbackFilters {
		s.rollbackAllowed++
	}
	if s.disabled {
		if !policy.enableExtension {
			return errors.New("WFP disabled")
		}
		s.enabled++
		if s.guardErr == nil {
			s.disabled = false
		}
	}
	if len(s.existing) != 1 || s.existing[0].Id != id {
		return errors.New("wrong switch")
	}
	return s.guardErr
}

type networkTestHost struct{ *windowsHost }

func (networkTestHost) Check(string) error { return nil }

func TestWindowsSetupKeepsRegistrationUntilRollbackSucceeds(t *testing.T) {
	t.Parallel()
	api := &testNetwork{closeErr: errors.New("close failed"), removeErr: errors.New("remove failed")}
	w := &windowsHost{home: t.TempDir(), language: "en", windowsSystem: api}
	if err := w.prepareNetwork(t.Context(), "10.82.43.0/24", "1.1.1.1", hcn.None); !errors.Is(err, api.closeErr) || !errors.Is(err, api.removeErr) {
		t.Fatalf("setup: %v", err)
	}
	w.Sweep(t.Context())
	if err := w.CheckNetwork(); err != nil || api.created != 1 || api.removed != 1 || api.disabled || api.checked != 1 || api.rollbackAllowed != 0 {
		t.Fatalf("resume setup: %v %+v", err, api)
	}
}

func registeredTestNAT() (privateNAT, hcn.HostComputeNetwork) {
	reg := privateNAT{uuid.NewSHA1(uuid.NameSpaceDNS, []byte("dedicated.example")).String(), "1.1.1.1", "10.82.43.0/24"}
	nat := hcn.HostComputeNetwork{Name: networkName, Type: hcn.NAT, Id: reg.ID, Flags: isolateVSwitch, Ipams: []hcn.Ipam{{Subnets: []hcn.Subnet{{IpAddressPrefix: reg.Subnet}}}}}
	nat.Health.Extra.SwitchGuid = reg.ID
	return reg, nat
}

func TestWindowsNetworkAtRunnerStartup(t *testing.T) {
	t.Parallel()
	reg, nat := registeredTestNAT()
	foreign := nat
	foreign.Id = uuid.NewSHA1(uuid.NameSpaceDNS, []byte("foreign.example")).String()
	foreign.Health.Extra.SwitchGuid = foreign.Id
	other := foreign
	other.Name = "other"
	changed := nat
	changed.Health.Extra.SwitchGuid = foreign.Id
	failure := errors.New("access denied")
	for _, tc := range []struct {
		name                      string
		api                       testNetwork
		issue                     string
		created, removed, checked int
	}{
		{"offline", testNetwork{}, "offline", 0, 0, 0},
		{"unprotected", testNetwork{denied: failure}, "", 0, 0, 0},
		{"invalid", testNetwork{}, "registration", 0, 0, 0},
		{"lost", testNetwork{state: networkSurvey{Names: []string{"WSL"}, Switches: []string{foreign.Id}, Prefixes: []string{"192.168.0.0/16"}}}, "", 1, 0, 1},
		{"interrupted", testNetwork{existing: []hcn.HostComputeNetwork{nat}, disabled: true}, "", 0, 0, 1},
		{"healthy", testNetwork{existing: []hcn.HostComputeNetwork{nat}}, "", 0, 0, 1},
		{"changed", testNetwork{existing: []hcn.HostComputeNetwork{changed}}, "conflict", 0, 0, 0},
		{"same name", testNetwork{existing: []hcn.HostComputeNetwork{foreign}}, "conflict", 0, 0, 0},
		{"subnet", testNetwork{existing: []hcn.HostComputeNetwork{other}}, "conflict", 0, 0, 0},
		{"switch ID", testNetwork{state: networkSurvey{Switches: []string{reg.ID}}}, "conflict", 0, 0, 0},
		{"WinNAT name", testNetwork{state: networkSurvey{Names: []string{strings.ToLower(networkName)}}}, "conflict", 0, 0, 0},
		{"VPN route", testNetwork{state: networkSurvey{Prefixes: []string{"10.0.0.0/8"}}}, "conflict", 0, 0, 0},
		{"HCN unavailable", testNetwork{queryErr: failure}, "query", 0, 0, 0},
		{"route query", testNetwork{inspectErr: failure}, "query", 0, 0, 0},
		{"creation failed", testNetwork{createErr: failure}, "create", 1, 0, 0},
		{"post-create query", testNetwork{verifyErr: failure}, "query", 1, 1, 0},
		{"failed cleanup", testNetwork{guardErr: failure, removeErr: failure}, "isolation", 1, 1, 1},
		{"rollback", testNetwork{guardErr: failure}, "isolation", 1, 1, 1},
		{"existing unguarded", testNetwork{existing: []hcn.HostComputeNetwork{nat}, guardErr: failure}, "isolation", 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			api := &tc.api
			h := &HyperV{Home: home, Language: "en", Runtime: networkTestHost{&windowsHost{home: home, language: "en", windowsSystem: api}}}
			write := func(name string, v any) {
				data, err := base.EncodeJSON(v)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("images.json", map[string]string{"test/windows:dev": "sha256:" + strings.Repeat("a", 64)})
			saved := reg
			if tc.name == "invalid" {
				saved.DNS = "127.0.0.1"
			}
			if tc.name != "offline" {
				write("network.json", saved)
			}
			if tc.name == "lost" {
				inv := h.Inventory()
				if len(inv.Images) != 1 || inv.Images[0].PublicNetwork || api.created != 0 || !strings.Contains(inv.Detail, "missing") {
					t.Fatalf("inventory before startup: %+v", inv)
				}
			}
			wantEnables := min(tc.created, tc.checked)
			if api.disabled {
				wantEnables++
			}
			h.Sweep(t.Context())
			if api.created != tc.created || api.removed != tc.removed || api.checked != tc.checked || api.enabled != wantEnables || api.rollbackAllowed != min(tc.created, tc.checked) {
				t.Fatalf("unexpected host operations: %+v", api)
			}
			if tc.name == "unprotected" {
				return
			}
			inv := h.Inventory()
			if len(inv.Images) != 1 || inv.Images[0].PublicNetwork != (tc.issue == "") || !strings.Contains(strings.ToLower(inv.Detail), tc.issue) {
				t.Fatalf("%+v", inv)
			}
			if tc.name == "lost" || tc.name == "rollback" || tc.name == "failed cleanup" || tc.name == "interrupted" {
				wantCreates := api.created
				if len(api.existing) == 0 {
					wantCreates++
				}
				api.guardErr = nil
				h.Sweep(t.Context())
				inv = h.Inventory()
				if len(inv.Images) != 1 || !inv.Images[0].PublicNetwork || api.created != wantCreates || api.rollbackAllowed != api.created || api.disabled || len(api.existing) != 1 || api.existing[0].Id != reg.ID ||
					api.existing[0].Ipams[0].Subnets[0].IpAddressPrefix != reg.Subnet ||
					(api.created > 0 && !slices.Equal(api.existing[0].Dns.ServerList, []string{reg.DNS})) {
					t.Fatalf("restart: %+v %+v", inv, api)
				}
			}
		})
	}
}

func (*testNetwork) scratch(hcs.DriverInfo, string, []string) error { return nil }
func (a *testNetwork) attach(n *hcn.HostComputeNetwork, ep *hcn.HostComputeEndpoint) (*hcn.HostComputeEndpoint, error) {
	a.attached++
	ep.Id, ep.HostComputeNetwork = "endpoint", n.Id
	ep.IpConfigurations = []hcn.IpConfig{{IpAddress: "10.82.43.2"}}
	return ep, nil
}

type testContainer struct {
	hcs.Container
	api *testNetwork
}

func (a *testNetwork) container(string, *hcs.ContainerConfig) (hcs.Container, error) {
	return testContainer{api: a}, nil
}
func (c testContainer) Start() error                  { c.api.started++; return nil }
func (c testContainer) Terminate() error              { c.api.terminated++; return nil }
func (testContainer) WaitTimeout(time.Duration) error { return nil }
func (testContainer) Close() error                    { return nil }
func (a *testNetwork) verifyGateway(ctx context.Context, g *containerGuest) error {
	a.probed++
	return a.probeErr
}

func TestWindowsNetworkCheckDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := runNetworkCheck(t.Context(), func(ctx context.Context) error {
			<-ctx.Done()
			return errors.New("exit status 1")
		})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 15*time.Second {
			t.Fatalf("check after %v: %v", time.Since(start), err)
		}
	})
}

func TestWindowsIsolationBeforeJob(t *testing.T) {
	for _, stage := range []string{"startup", "recreate", "switch", "gateway", "disabled", "reply"} {
		t.Run(stage, func(t *testing.T) {
			reg, nat := registeredTestNAT()
			attempts := &testAttempts{}
			api := &testNetwork{attemptSystem: attempts, existing: []hcn.HostComputeNetwork{nat}}
			w := &windowsHost{home: t.TempDir(), language: "en", windowsSystem: api}
			data, err := base.EncodeJSON(reg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(w.home, "network.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if stage == "recreate" {
				api.existing = nil
			}
			if stage == "startup" || stage == "recreate" {
				api.guardErr = context.DeadlineExceeded
			}
			w.Sweep(ctx)
			start := func() (Guest, error) { return w.start(ctx, ContainerSpec{Network: true}, nil, "") }
			switch stage {
			case "startup", "recreate":
				api.guardErr = nil
			case "switch":
				api.guardErr = context.DeadlineExceeded
			case "gateway":
				api.probeErr = context.DeadlineExceeded
			case "disabled":
				api.disabled = true
			case "reply":
				api.probeErr = os.ErrPermission
			}
			if stage != "startup" && stage != "recreate" {
				g, err := start()
				if g != nil || err == nil {
					t.Fatalf("unsafe guest returned: %v, %v", g, err)
				}
				want := 0
				if stage == "gateway" || stage == "reply" {
					want = 1
				}
				if api.attached != want || api.started != want || api.terminated != want || len(attempts.deleted) != want {
					t.Fatalf("failed job: %+v, deleted %v", api, attempts.deleted)
				}
				api.guardErr, api.probeErr, api.disabled = nil, nil, false
				if stage == "disabled" || stage == "reply" {
					if w.CheckNetwork() == nil {
						t.Fatal("isolation failure forgotten")
					}
					return
				}
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out") {
					t.Fatal(err)
				}
			}
			if err := w.CheckNetwork(); err != nil {
				t.Fatal(err)
			}
			checks, probes := api.checked, api.probed
			g, err := start()
			if err != nil {
				t.Fatal(err)
			}
			if api.checked <= checks || api.probed != probes+1 {
				t.Fatal("job skipped isolation checks")
			}
			if err := g.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
