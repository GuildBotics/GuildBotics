//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Microsoft/hcsshim/hcn"
	"github.com/google/uuid"
	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
)

// HCN NetworkFlags.IsolateVSwitch is not named by hcsshim.
const isolateVSwitch hcn.NetworkFlags = 0x20
const networkName = "GuildBotics-WindowsCI"

// HCN exposes the backing switch only on a detailed query. The DNS
// server is assigned per endpoint and need not round-trip on the NAT.
type privateNAT struct{ ID, DNS, Subnet string }

// Inventory only reads the registration. The actual switch, filters and
// data path are checked on demand before a networked job runs.
func (w *windowsHost) CheckNetwork() error {
	_, err := w.network()
	return err
}

func (w *windowsHost) network() (*hcn.HostComputeNetwork, error) {
	data, err := os.ReadFile(filepath.Join(w.home, "network.json"))
	if err != nil {
		return nil, err
	}
	var registration privateNAT
	if err := base.DecodeJSON(data, &registration); err != nil {
		return nil, err
	}
	return registration.resolve(w.language)
}

func (s privateNAT) resolve(language string) (*hcn.HostComputeNetwork, error) {
	id, err := uuid.Parse(s.ID)
	if err != nil || id == uuid.Nil {
		return nil, windows.ERROR_INVALID_DATA
	}
	nets, err := hcn.ListNetworksQuery(hcn.HostComputeQuery{SchemaVersion: hcn.SchemaVersion{Major: 2}, Flags: hcn.HostComputeQueryFlagsDetailed, Filter: fmt.Sprintf(`{"ID":"%s"}`, id.String())})
	if err != nil {
		return nil, err
	}
	if len(nets) != 1 {
		return nil, windows.ERROR_NOT_FOUND
	}
	n := nets[0]
	if n.Flags&isolateVSwitch == 0 || n.Type != hcn.NAT || n.Name != networkName || !strings.EqualFold(id.String(), n.Id) || !strings.EqualFold(n.Health.Extra.SwitchGuid, n.Id) || len(n.Ipams) != 1 || len(n.Ipams[0].Subnets) != 1 || n.Ipams[0].Subnets[0].IpAddressPrefix != s.Subnet {
		return nil, fmt.Errorf("%s (HCN %s, switch %q, IPAM %d)", base.T(language, "cli.server.runner_windows_network"), n.Id, n.Health.Extra.SwitchGuid, len(n.Ipams))
	}
	n.Dns = hcn.Dns{ServerList: []string{s.DNS}}
	return &n, nil
}

func switchEnvironment(system, psdir, home string) ([]string, error) {
	computer, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	win := filepath.Dir(system)
	return []string{"SystemRoot=" + win, "windir=" + win, "SystemDrive=" + filepath.VolumeName(system), "COMPUTERNAME=" + computer,
		"COMSPEC=" + filepath.Join(system, "cmd.exe"), "PATH=" + system + ";" + psdir, "PSModulePath=" + filepath.Join(psdir, "Modules"),
		"USERPROFILE=" + home, "LOCALAPPDATA=" + home, "APPDATA=" + home, "TEMP=" + home, "TMP=" + home}, nil
}

// Interrogate the running switch, not just its saved extension policy.
// Use only inbox modules, a fixed script and a validated GUID.
func (w *windowsHost) guard(ctx context.Context, n *hcn.HostComputeNetwork, enable bool) error {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	psdir := filepath.Join(system, "WindowsPowerShell", "v1.0")
	const query = `[Console]::OutputEncoding=[Text.Encoding]::UTF8
$ErrorActionPreference='Stop'
Import-Module ($PSHOME+'\Modules\Hyper-V\2.0.0.0\Hyper-V.psd1')
$s=Get-VMSwitch -Id '%s'
$id=[guid]'e7c3b2f0-f3c5-48df-af2b-10fed6d72e7a'
$wfp=@($s | Get-VMSwitchExtension | Where-Object { [guid]$_.Id -eq $id })
if ($wfp.Count -ne 1) { $s | Get-VMSwitchExtension | Select-Object Id,Enabled; exit 1 }
if(%s -and -not $wfp[0].Enabled){ $wfp[0] | Enable-VMSwitchExtension }
$enabled=@($s | Get-VMSwitchExtension | Where-Object { [guid]$_.Id -eq $id -and $_.Enabled })
if ($enabled.Count -ne 1) { $wfp | Select-Object Id,Enabled; exit 1 }`
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	env, err := switchEnvironment(system, psdir, w.home)
	if err != nil {
		return err
	}
	args := ps(fmt.Sprintf(query, n.Id, fmt.Sprintf("$%t", enable)))
	if data, err := base.Command(check, filepath.Join(psdir, "powershell.exe"), args[1:], env, w.home).CombinedOutput(); err != nil {
		err = fmt.Errorf("%w: %.512s", err, data)
		return fmt.Errorf("%s: %w", base.T(w.language, "cli.server.runner_windows_network"), err)
	}
	blocked, err := blockedDestinations()
	if err != nil {
		return err
	}
	if err := guardSwitch(n.Id, blocked, enable); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	return nil
}

func (w *windowsHost) endpoint(ctx context.Context, name string) (*hcn.HostComputeEndpoint, error) {
	n, err := w.network()
	if err != nil {
		return nil, err
	}
	if err := w.guard(ctx, n, false); err != nil {
		return nil, err
	}
	ep, err := n.CreateEndpoint(&hcn.HostComputeEndpoint{Name: name, SchemaVersion: hcn.SchemaVersion{Major: 2}, Dns: n.Dns})
	if err != nil {
		return nil, err
	}
	subnet, err := netip.ParsePrefix(n.Ipams[0].Subnets[0].IpAddressPrefix)
	if !strings.EqualFold(ep.HostComputeNetwork, n.Id) || ep.Name != name || ep.Id == "" || err != nil || subnet.Bits() != 24 || len(ep.IpConfigurations) != 1 {
		return nil, errors.Join(windows.ERROR_INVALID_DATA, ep.Delete())
	}
	addr, err := netip.ParseAddr(ep.IpConfigurations[0].IpAddress)
	if err != nil || !subnet.Contains(addr) {
		return nil, errors.Join(windows.ERROR_INVALID_DATA, ep.Delete())
	}
	return ep, nil
}

// PrepareNetwork creates a persistent, private NAT only on an explicit
// installation request. Never edit a network that already exists.
func PrepareNetwork(ctx context.Context, home, language, subnet, dns string) error {
	return prepareNetwork(ctx, home, language, subnet, dns, hcn.None)
}
func prepareNetwork(ctx context.Context, home, language, subnet, dns string, flags hcn.NetworkFlags) error {
	w := &windowsHost{home: home, language: language}
	path := filepath.Join(home, "network.json")
	if subnet == "" && dns == "" {
		return nil
	}
	problem := errors.New(base.T(language, "cli.server.runner_windows_network"))
	prefix, err := netip.ParsePrefix(subnet)
	if err != nil || !prefix.Addr().Is4() || !prefix.Addr().IsPrivate() || prefix != prefix.Masked() || prefix.Bits() != 24 {
		return fmt.Errorf("%w: subnet %s", problem, subnet)
	}
	resolver, err := netip.ParseAddr(dns)
	if err != nil || !resolver.Is4() || !resolver.IsGlobalUnicast() || resolver.IsPrivate() {
		return problem
	}
	if _, err := os.Lstat(path); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	existing, err := hcn.ListNetworks()
	if err != nil {
		return err
	}
	for _, n := range existing {
		if strings.EqualFold(n.Name, networkName) {
			return fmt.Errorf("%w: %s", problem, networkName)
		}
		for _, ipam := range n.Ipams {
			for _, s := range ipam.Subnets {
				p, err := netip.ParsePrefix(s.IpAddressPrefix)
				if err != nil || prefix.Overlaps(p) {
					return fmt.Errorf("%w: HCN %s / %s", problem, prefix, p)
				}
			}
		}
	}
	routes, err := localRoutes()
	if err != nil {
		return err
	}
	for _, route := range routes {
		if prefix.Overlaps(route) {
			return fmt.Errorf("%w: %s / %s", problem, prefix, route)
		}
	}
	settings := hcn.HostComputeNetwork{
		Name: networkName, Type: hcn.NAT, Flags: flags | isolateVSwitch, SchemaVersion: hcn.SchemaVersion{Major: 2},
		Dns:   hcn.Dns{ServerList: []string{resolver.String()}},
		Ipams: []hcn.Ipam{{Type: "Static", Subnets: []hcn.Subnet{{IpAddressPrefix: subnet, Routes: []hcn.Route{{NextHop: prefix.Addr().Next().String(), DestinationPrefix: "0.0.0.0/0"}}}}}},
	}
	created, err := settings.Create()
	if err != nil {
		return err
	}
	registration := privateNAT{created.Id, dns, subnet}
	n, err := registration.resolve(language)
	if err == nil {
		if data, marshalErr := base.EncodeJSON(registration); marshalErr != nil {
			err = marshalErr
		} else {
			err = base.AtomicWrite(path, data)
			if err == nil {
				err = w.guard(ctx, n, true)
				if err != nil {
					err = errors.Join(err, os.Remove(path))
				}
			}
		}
	}
	if err != nil {
		return errors.Join(err, created.Delete())
	}
	return nil
}

// Before any checkout or user command, test the actual data path. The
// fixed guest probe must receive a packet from the dedicated gateway,
// attempt five replies and exit successfully. Any reply is a failure.
func (g *containerGuest) verifyGateway(ctx context.Context) error {
	if len(g.endpoint.IpConfigurations) != 1 {
		return windows.ERROR_INVALID_DATA
	}
	addr, err := netip.ParseAddr(g.endpoint.IpConfigurations[0].IpAddress)
	if err != nil || !addr.Is4() || !addr.IsPrivate() {
		return windows.ERROR_INVALID_DATA
	}
	gw := netip.PrefixFrom(addr, 24).Masked().Addr().Next()
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(gw, 0)))
	if err != nil {
		return err
	}
	defer conn.Close()
	probe, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	local := conn.LocalAddr().(*net.UDPAddr)
	done := make(chan error, 1)
	var stdout, stderr bytes.Buffer
	go func() {
		args := ps(fmt.Sprintf(`$ErrorActionPreference='Stop'
$u=[Net.Sockets.UdpClient]::new(47632)
$u.Client.ReceiveTimeout=10000
$peer=[Net.IPEndPoint]::new([Net.IPAddress]::Any,0)
$data=$u.Receive([ref]$peer)
if ($peer.Address.ToString() -ne '%s' -or $peer.Port -ne %d){exit 2}
for($i=0;$i -lt 5;$i++){[void]$u.Send($data,$data.Length,$peer)}
$u.Close()
'echoed'`, gw.String(), local.Port))
		done <- runTool(probe, g, args, nil, &stdout, &stderr)
	}()
	peer := netip.AddrPortFrom(addr, 47632)
	var buf [16]byte
	var problem error
	for problem == nil {
		select {
		case err := <-done:
			if err != nil {
				return fmt.Errorf("UDP: %w %.256s", err, stderr.Bytes())
			}
			if strings.TrimSpace(stdout.String()) != "echoed" {
				return windows.ERROR_INVALID_DATA
			}
			return nil
		default:
		}
		if _, err := conn.WriteToUDPAddrPort([]byte("probe"), peer); err != nil {
			problem = err
			break
		}
		if err := conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
			problem = err
			break
		}
		if _, _, err := conn.ReadFromUDPAddrPort(buf[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
			if err == nil {
				err = windows.ERROR_ACCESS_DENIED
			}
			problem = err
		}
	}
	stop()
	<-done
	return fmt.Errorf("WFP (UDP): %w", problem)
}
