//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/Microsoft/hcsshim/hcn"
	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
)

// HCN NetworkFlags.IsolateVSwitch is not named by hcsshim.
const isolateVSwitch hcn.NetworkFlags = 0x20
const networkName = "GuildBotics-WindowsCI"

// HCN exposes the backing switch only on a detailed query. The DNS
// server is assigned per endpoint and need not round-trip on the NAT.
type privateNAT struct{ ID, DNS, Subnet string }

func (systemAPI) networks(id string) ([]hcn.HostComputeNetwork, error) {
	query := hcn.HostComputeQuery{SchemaVersion: hcn.SchemaVersion{Major: 2}, Flags: hcn.HostComputeQueryFlagsDetailed}
	if id != "" {
		query.Filter = fmt.Sprintf(`{"ID":"%s"}`, id)
	}
	return hcn.ListNetworksQuery(query)
}

// hcsshim's Create always passes GUID_NULL. Reusing the registered ID
// keeps the switch and WFP keys stable even across an interrupted repair.
func (systemAPI) create(id string, settings hcn.HostComputeNetwork) (bool, error) {
	raw, err := json.Marshal(settings)
	if err != nil {
		return false, err
	}
	data, err := windows.UTF16PtrFromString(string(raw))
	if err != nil {
		return false, err
	}
	dll := windows.NewLazySystemDLL("computenetwork.dll")
	create := dll.NewProc("HcnCreateNetwork")
	closeNetwork := dll.NewProc("HcnCloseNetwork")
	key := guid(id)
	var handle windows.Handle
	var result *uint16
	hr, _, _ := create.Call(uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(data)), uintptr(unsafe.Pointer(&handle)), uintptr(unsafe.Pointer(&result)))
	var detail string
	if result != nil {
		detail = windows.UTF16PtrToString(result)
		windows.CoTaskMemFree(unsafe.Pointer(result))
	}
	if uint32(hr) != 0 || handle == 0 {
		return false, fmt.Errorf("HcnCreateNetwork: %#x %.512s", uint32(hr), detail)
	}
	if hr, _, _ := closeNetwork.Call(uintptr(handle)); uint32(hr) != 0 {
		return true, fmt.Errorf("HcnCloseNetwork: %#x", uint32(hr))
	}
	return true, nil
}

func (systemAPI) remove(id string) error {
	return (&hcn.HostComputeNetwork{Id: id}).Delete()
}

type networkSurvey struct {
	Names    []string
	Switches []string
	Prefixes []string
}

func (systemAPI) survey(ctx context.Context, home string) (networkSurvey, error) {
	const query = `$switches = @(Get-VMSwitch)
$nats = @(Get-NetNat)
$routes = @(Get-NetRoute -AddressFamily IPv4 -IncludeAllCompartments | Where-Object DestinationPrefix -ne '0.0.0.0/0')
[pscustomobject]@{
    Names = @(($switches + $nats) | Select-Object -ExpandProperty Name)
    Switches = @($switches | ForEach-Object { $_.Id.ToString() })
    Prefixes = @($nats | Select-Object -ExpandProperty InternalIPInterfaceAddressPrefix) + @($routes | Select-Object -ExpandProperty DestinationPrefix)
} | ConvertTo-Json -Compress`
	var state networkSurvey
	data, err := switchCommand(ctx, home, query)
	if err == nil {
		err = base.DecodeJSON(data, &state)
	}
	return state, err
}

// Killing PowerShell can surface as an ordinary exit code on both the host
// and the guest. Preserve the deadline that caused the termination.
func runNetworkCheck(ctx context.Context, run func(context.Context) error) error {
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := run(check)
	if check.Err() != nil {
		return check.Err()
	}
	return err
}

func switchCommand(ctx context.Context, home, script string) ([]byte, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	psdir := filepath.Join(system, "WindowsPowerShell", "v1.0")
	const init = `[Console]::OutputEncoding=[Text.UTF8Encoding]::new($false)
$ErrorActionPreference='Stop'
Import-Module ($PSHOME+'\Modules\Hyper-V\2.0.0.0\Hyper-V.psd1')
`
	env, err := switchEnvironment(system, psdir, home)
	if err != nil {
		return nil, err
	}
	args := ps(init + script)
	var data []byte
	err = runNetworkCheck(ctx, func(check context.Context) error {
		var e error
		data, e = base.Command(check, filepath.Join(psdir, "powershell.exe"), args[1:], env, home).CombinedOutput()
		return e
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %.512s", err, data)
	}
	return data, nil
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
func (systemAPI) guard(ctx context.Context, home, id string, policy switchPolicy) error {
	const query = `$s=Get-VMSwitch -Id '%s'
$id=[guid]'e7c3b2f0-f3c5-48df-af2b-10fed6d72e7a'
$wfp=@($s | Get-VMSwitchExtension | Where-Object { [guid]$_.Id -eq $id })
if ($wfp.Count -ne 1) { $s | Get-VMSwitchExtension | Select-Object Id,Enabled; exit 1 }
if(%s -and -not $wfp[0].Enabled){ $wfp[0] | Enable-VMSwitchExtension }
$enabled=@($s | Get-VMSwitchExtension | Where-Object { [guid]$_.Id -eq $id -and $_.Enabled })
if ($enabled.Count -ne 1) { $wfp | Select-Object Id,Enabled; exit 1 }`
	if _, err := switchCommand(ctx, home, fmt.Sprintf(query, id, fmt.Sprintf("$%t", policy.enableExtension))); err != nil {
		return err
	}
	blocked, err := blockedDestinations()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return guardSwitch(id, blocked, policy.rollbackFilters)
}

func (systemAPI) attach(n *hcn.HostComputeNetwork, ep *hcn.HostComputeEndpoint) (*hcn.HostComputeEndpoint, error) {
	return n.CreateEndpoint(ep)
}

func (w *windowsHost) endpoint(ctx context.Context, name string) (*hcn.HostComputeEndpoint, error) {
	if err := w.resumeNetwork(ctx); err != nil {
		return nil, err
	}
	n, err := w.network()
	if err != nil {
		return nil, err
	}
	if err := w.isolate(ctx, n.Id, switchPolicy{}); err != nil {
		return nil, w.blockNetwork(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ep, err := w.attach(n, &hcn.HostComputeEndpoint{Name: name, SchemaVersion: hcn.SchemaVersion{Major: 2}, Dns: n.Dns})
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

// Before any checkout or user command, test the actual data path. The
// fixed guest probe must receive a packet from the dedicated gateway,
// attempt five replies and exit successfully. Any reply is a failure.
func (systemAPI) verifyGateway(ctx context.Context, g *containerGuest) error {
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
	probe, stop := context.WithCancel(ctx)
	defer stop()
	local := conn.LocalAddr().(*net.UDPAddr)
	done := make(chan error, 1)
	var stdout, stderr bytes.Buffer
	go func() {
		args := ps(fmt.Sprintf(`$ErrorActionPreference='Stop'
$u=[Net.Sockets.UdpClient]::new(47632)
$u.Client.ReceiveTimeout=10000
$peer=[Net.IPEndPoint]::new([Net.IPAddress]::Any,0)
try { $data=$u.Receive([ref]$peer) }
catch [Net.Sockets.SocketException] {
    if ($_.Exception.SocketErrorCode -ne [Net.Sockets.SocketError]::TimedOut) { throw }
    'timeout'
    exit 0
}
if ($peer.Address.ToString() -ne '%s' -or $peer.Port -ne %d){exit 2}
for($i=0;$i -lt 5;$i++){[void]$u.Send($data,$data.Length,$peer)}
$u.Close()
'echoed'`, gw.String(), local.Port))
		done <- runNetworkCheck(probe, func(check context.Context) error {
			return runTool(check, g, args, nil, &stdout, &stderr)
		})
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
			switch strings.TrimSpace(stdout.String()) {
			case "timeout":
				return context.DeadlineExceeded
			case "echoed":
				return nil
			default:
				return windows.ERROR_INVALID_DATA
			}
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
