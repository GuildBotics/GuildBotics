//go:build windows && amd64

package native

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	hcs "github.com/Microsoft/hcsshim"
	"github.com/Microsoft/hcsshim/hcn"
	"github.com/google/uuid"

	"guildbotics/go/internal/base"
)

func attemptName(label string) string {
	return "gbci-" + uuid.NewSHA1(uuid.NameSpaceDNS, []byte(label)).String()
}

type testAttempts struct {
	endpoints          map[string]*hcn.HostComputeEndpoint
	deleted, destroyed []string
}

func (a *testAttempts) containers(q hcs.ComputeSystemQuery) ([]hcs.ContainerProperties, error) {
	switch q.IDs[0] {
	case attemptName("live"):
		return []hcs.ContainerProperties{{}}, nil
	case attemptName("container error"):
		return nil, os.ErrPermission
	}
	return nil, nil
}

func (a *testAttempts) endpointByName(name string) (*hcn.HostComputeEndpoint, error) {
	if name == attemptName("endpoint error") {
		return nil, os.ErrPermission
	}
	if ep := a.endpoints[name]; ep != nil {
		return ep, nil
	}
	return nil, hcn.EndpointNotFoundError{EndpointName: name}
}

func (a *testAttempts) deleteEndpoint(ep *hcn.HostComputeEndpoint) error {
	a.deleted = append(a.deleted, ep.Name)
	delete(a.endpoints, ep.Name)
	return nil
}

func (a *testAttempts) destroyLayer(driver hcs.DriverInfo, name string) error {
	a.destroyed = append(a.destroyed, name)
	return os.Remove(filepath.Join(driver.HomeDir, name))
}

func TestWindowsSweepAtRunnerStartup(t *testing.T) {
	t.Parallel()
	reg, nat := registeredTestNAT()
	data, err := base.EncodeJSON(reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		queryErr error
	}{{"registered", nil}, {"network query failed", os.ErrPermission}} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "network.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			attempts := &testAttempts{endpoints: make(map[string]*hcn.HostComputeEndpoint)}
			api := &testNetwork{attemptSystem: attempts, existing: []hcn.HostComputeNetwork{nat}, queryErr: tc.queryErr}
			host := &windowsHost{home: home, language: "en", windowsSystem: api, log: slog.Default()}
			runner := &HyperV{Home: home, Language: "en", Runtime: host}
			jobs := host.driver().HomeDir
			orphan, missing := attemptName("orphan"), attemptName("missing")
			names := []string{
				orphan, missing, attemptName("live"), attemptName("attached"), attemptName("foreign"),
				attemptName("container error"), attemptName("endpoint error"),
				"gbci-not-an-attempt", "gbci-z" + reg.ID[1:], "other-" + reg.ID,
			}
			for _, name := range names {
				if err := os.MkdirAll(filepath.Join(jobs, name), 0700); err != nil {
					t.Fatal(err)
				}
				if name != missing {
					attempts.endpoints[name] = &hcn.HostComputeEndpoint{Name: name, HostComputeNetwork: reg.ID}
				}
			}
			attempts.endpoints[attemptName("attached")].HostComputeNamespace = reg.ID
			attempts.endpoints[attemptName("foreign")].HostComputeNetwork = uuid.NameSpaceDNS.String()

			layers := []string{missing}
			var endpoints []string
			if tc.queryErr == nil {
				layers = append(layers, orphan)
				slices.Sort(layers)
				endpoints = append(endpoints, orphan)
			}
			for pass := 1; pass <= 2; pass++ {
				runner.Sweep(t.Context())
				slices.Sort(attempts.destroyed)
				if !slices.Equal(attempts.deleted, endpoints) || !slices.Equal(attempts.destroyed, layers) {
					t.Fatalf("startup %d: deleted endpoints %v, layers %v; want %v, %v", pass, attempts.deleted, attempts.destroyed, endpoints, layers)
				}
				for _, name := range names {
					_, err := os.Stat(filepath.Join(jobs, name))
					removed := slices.Contains(layers, name)
					if removed && !os.IsNotExist(err) || !removed && err != nil {
						t.Errorf("startup %d: layer %s removed=%t, stat: %v", pass, name, removed, err)
					}
					if (attempts.endpoints[name] == nil) != removed {
						t.Errorf("startup %d: unexpected endpoint state for %s", pass, name)
					}
				}
			}
		})
	}
}
