//go:build windows && amd64

package native

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	hcs "github.com/Microsoft/hcsshim"
	"github.com/Microsoft/hcsshim/hcn"
	"github.com/google/uuid"
	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
)

// Startup may enable a missing extension on a verified dedicated switch.
// Only a newly created switch may roll back filters on verification failure.
type switchPolicy struct {
	enableExtension, rollbackFilters bool
}

// The runner holds its lock throughout startup. Inventory and diagnostics
// must never create networks, edit registrations or enable extensions.
type windowsSystem interface {
	attemptSystem
	scratch(hcs.DriverInfo, string, []string) error
	attach(*hcn.HostComputeNetwork, *hcn.HostComputeEndpoint) (*hcn.HostComputeEndpoint, error)
	container(string, *hcs.ContainerConfig) (hcs.Container, error)
	verifyGateway(context.Context, *containerGuest) error
	authorized(home, language string) error
	networks(id string) ([]hcn.HostComputeNetwork, error)
	survey(ctx context.Context, home string) (networkSurvey, error)
	create(id string, settings hcn.HostComputeNetwork) (created bool, err error)
	remove(id string) error
	guard(ctx context.Context, home, id string, policy switchPolicy) error
}

type systemAPI struct{}

func (w *windowsHost) problem(kind string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		kind = "timeout"
	}
	return fmt.Errorf("%s: %w", base.T(w.language, "cli.server.runner_windows_"+kind), err)
}

func (s privateNAT) valid() bool {
	id, err := uuid.Parse(s.ID)
	prefix, e := netip.ParsePrefix(s.Subnet)
	dns, d := netip.ParseAddr(s.DNS)
	return err == nil && id != uuid.Nil && strings.EqualFold(id.String(), s.ID) &&
		e == nil && prefix.Addr().Is4() && prefix.Addr().IsPrivate() && prefix == prefix.Masked() && prefix.Bits() == 24 &&
		d == nil && dns.Is4() && dns.IsGlobalUnicast() && !dns.IsPrivate()
}

func (w *windowsHost) registration() (privateNAT, error) {
	var s privateNAT
	data, err := os.ReadFile(filepath.Join(w.home, "network.json"))
	if os.IsNotExist(err) {
		return s, os.ErrNotExist
	}
	if err == nil {
		err = base.DecodeJSON(data, &s)
	}
	if err == nil && !s.valid() {
		err = windows.ERROR_INVALID_DATA
	}
	if err != nil {
		return s, w.problem("registration", err)
	}
	return s, nil
}

// Stop offering networked work after a failed live isolation check.
func (w *windowsHost) blockNetwork(ctx context.Context, err error) error {
	if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
		w.networkErr.Store(&err)
	}
	return err
}

func (w *windowsHost) CheckNetwork() error {
	_, err := w.network()
	// A job can resume timed-out startup recovery. Inventory must stay read-only.
	if errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

func (w *windowsHost) network() (*hcn.HostComputeNetwork, error) {
	if blocked := w.networkErr.Load(); blocked != nil {
		return nil, *blocked
	}
	s, err := w.registration()
	if err != nil {
		return nil, err
	}
	return w.resolve(s)
}

func (w *windowsHost) resolve(s privateNAT) (*hcn.HostComputeNetwork, error) {
	nets, err := w.networks(s.ID)
	if err != nil {
		return nil, w.problem("query", err)
	}
	if len(nets) == 0 {
		return nil, w.problem("missing", windows.ERROR_NOT_FOUND)
	}
	if len(nets) != 1 || !s.matches(&nets[0]) {
		return nil, w.problem("conflict", fmt.Errorf("HCN %s", s.ID))
	}
	nets[0].Dns = hcn.Dns{ServerList: []string{s.DNS}}
	return &nets[0], nil
}

func (s privateNAT) matches(n *hcn.HostComputeNetwork) bool {
	return n.Flags&isolateVSwitch != 0 && n.Type == hcn.NAT && n.Name == networkName && strings.EqualFold(s.ID, n.Id) && strings.EqualFold(n.Health.Extra.SwitchGuid, n.Id) &&
		len(n.Ipams) == 1 && len(n.Ipams[0].Subnets) == 1 && n.Ipams[0].Subnets[0].IpAddressPrefix == s.Subnet
}

// Only one job may finish interrupted startup recovery, including NAT recreation.
func (w *windowsHost) resumeNetwork(ctx context.Context) error {
	w.recoveryMu.Lock()
	defer w.recoveryMu.Unlock()
	if blocked := w.networkErr.Load(); blocked != nil && errors.Is(*blocked, context.DeadlineExceeded) {
		return w.recoverNetwork(ctx)
	}
	return nil
}

func (w *windowsHost) recoverNetwork(ctx context.Context) error {
	s, err := w.registration()
	if err == nil {
		err = w.ensureNetwork(ctx, s, hcn.None, false)
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	if err != nil {
		w.networkErr.Store(&err)
	} else {
		w.networkErr.Store(nil)
	}
	return err
}

func (w *windowsHost) ensureNetwork(ctx context.Context, s privateNAT, flags hcn.NetworkFlags, install bool) error {
	nets, err := w.networks("")
	if err != nil {
		return w.problem("query", err)
	}
	prefix := netip.MustParsePrefix(s.Subnet)
	found := false
	for _, n := range nets {
		if !install && !found && s.matches(&n) {
			found = true
			continue
		}
		if strings.EqualFold(n.Name, networkName) || strings.EqualFold(n.Id, s.ID) || strings.EqualFold(n.Health.Extra.SwitchGuid, s.ID) {
			return w.problem("conflict", fmt.Errorf("HCN %s (%s)", n.Name, n.Id))
		}
		for _, ipam := range n.Ipams {
			for _, sub := range ipam.Subnets {
				if p, err := netip.ParsePrefix(sub.IpAddressPrefix); err != nil || prefix.Overlaps(p) {
					return w.problem("conflict", fmt.Errorf("HCN %s / %s", prefix, sub.IpAddressPrefix))
				}
			}
		}
	}
	if found {
		return w.isolate(ctx, s.ID, switchPolicy{enableExtension: true})
	}
	state, err := w.survey(ctx, w.home)
	if err != nil {
		return w.problem("query", err)
	}
	for _, name := range state.Names {
		if strings.EqualFold(name, networkName) {
			return w.problem("conflict", errors.New(networkName))
		}
	}
	for _, id := range state.Switches {
		if strings.EqualFold(id, s.ID) {
			return w.problem("conflict", fmt.Errorf("VMSwitch %s", id))
		}
	}
	for _, raw := range state.Prefixes {
		p, err := netip.ParsePrefix(raw)
		if err != nil || prefix.Overlaps(p) {
			return w.problem("conflict", fmt.Errorf("%s / %s", prefix, raw))
		}
	}
	settings := hcn.HostComputeNetwork{
		Name: networkName, Type: hcn.NAT, Flags: flags | isolateVSwitch, SchemaVersion: hcn.SchemaVersion{Major: 2},
		Dns:   hcn.Dns{ServerList: []string{s.DNS}},
		Ipams: []hcn.Ipam{{Type: "Static", Subnets: []hcn.Subnet{{IpAddressPrefix: s.Subnet, Routes: []hcn.Route{{NextHop: prefix.Addr().Next().String(), DestinationPrefix: "0.0.0.0/0"}}}}}},
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Persist the ID only after the conflict checks, before the first
	// mutation, so a subsequent startup can recognize an interrupted install.
	path := filepath.Join(w.home, "network.json")
	if install {
		data, err := base.EncodeJSON(s)
		if err != nil {
			return err
		}
		if err := base.AtomicWrite(path, data); err != nil {
			return err
		}
	}
	created, err := w.create(s.ID, settings)
	if err != nil {
		err = w.problem("create", err)
	} else if _, err = w.resolve(s); err == nil {
		err = w.isolate(ctx, s.ID, switchPolicy{enableExtension: true, rollbackFilters: true})
	}
	// Handle close can fail after successful creation. Keep the registration
	// until cleanup succeeds so the next startup can finish isolation.
	if created && err != nil {
		if cleanup := w.remove(s.ID); cleanup != nil {
			return errors.Join(err, cleanup)
		}
	}
	if install && err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return err
}

func (w *windowsHost) isolate(ctx context.Context, id string, policy switchPolicy) error {
	if err := w.guard(ctx, w.home, id, policy); err != nil {
		return w.problem("isolation", err)
	}
	return nil
}

// PrepareNetwork records an explicit opt-in. Only protected runner startup
// may subsequently restore the registered network.
func PrepareNetwork(ctx context.Context, home, language, subnet, dns string) error {
	w := &windowsHost{home: home, language: language, windowsSystem: systemAPI{}}
	return w.prepareNetwork(ctx, subnet, dns, hcn.None)
}

func (w *windowsHost) prepareNetwork(ctx context.Context, subnet, dns string, flags hcn.NetworkFlags) error {
	if subnet == "" && dns == "" {
		return nil
	}
	s := privateNAT{uuid.NewString(), dns, subnet}
	if !s.valid() {
		return w.problem("registration", windows.ERROR_INVALID_DATA)
	}
	path := filepath.Join(w.home, "network.json")
	if _, err := os.Lstat(path); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	return w.ensureNetwork(ctx, s, flags, true)
}
