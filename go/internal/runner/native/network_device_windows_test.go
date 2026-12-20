//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/Microsoft/hcsshim/hcn"
	"github.com/google/uuid"
	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
)

// Snapshot existing host resources only. The new switch may contribute
// one gateway adapter with its own routes and DNS information.
func networkSnapshot(t *testing.T, omit string) string {
	t.Helper()
	n, err := hcn.ListNetworks()
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, v := range n {
		if strings.EqualFold(v.Id, omit) {
			continue
		}
		ids = append(ids, v.Id)
	}
	slices.Sort(ids)
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	psdir := filepath.Join(system, "WindowsPowerShell", "v1.0")
	args := ps(fmt.Sprintf(`[Console]::OutputEncoding=[Text.Encoding]::UTF8
$ErrorActionPreference='Stop'
$skip='%s'
$idx=-1
if ($skip) {
  $gw=@(Get-NetIPAddress -AddressFamily IPv4 | Where-Object IPAddress -eq '10.246.187.1')
  if ($gw.Count -ne 1) {throw 'gateway'}
  $idx=$gw[0].InterfaceIndex
}
$state=@{
 switches=@(Get-VMSwitch | Where-Object { $_.Id.ToString() -ne $skip } | Sort-Object Id | Select-Object Name,Id,SwitchType)
 nat=@(Get-NetNat | Where-Object { !$skip -or $_.InternalIPInterfaceAddressPrefix -ne '10.246.187.0/24' } | Sort-Object Name | Select-Object Name,InternalIPInterfaceAddressPrefix)
 ips=@(Get-NetIPAddress | Where-Object InterfaceIndex -ne $idx | Sort-Object InterfaceIndex,IPAddress | Select-Object InterfaceIndex,IPAddress,PrefixLength)
 routes=@(Get-NetRoute | Where-Object InterfaceIndex -ne $idx | Sort-Object InterfaceIndex,DestinationPrefix,NextHop | Select-Object InterfaceIndex,DestinationPrefix,NextHop,RouteMetric)
 dns=@(Get-DnsClientServerAddress | Where-Object InterfaceIndex -ne $idx | Sort-Object InterfaceIndex,AddressFamily | Select-Object InterfaceIndex,AddressFamily,ServerAddresses)
 adapters=@(Get-NetAdapter | Where-Object ifIndex -ne $idx | Sort-Object InterfaceGuid | Select-Object ifIndex,InterfaceGuid,Status)
 runner=@(Get-Process -Name 'guildbotics-runner','guildbotics' -ErrorAction SilentlyContinue | Sort-Object Id | Select-Object Id,StartTime)
}
[ordered]@{ switches=$state.switches;nat=$state.nat;ips=$state.ips;routes=$state.routes;dns=$state.dns;adapters=$state.adapters;runner=$state.runner } | ConvertTo-Json -Depth 6 -Compress`, omit))
	env, err := switchEnvironment(system, psdir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := base.Command(context.Background(), filepath.Join(psdir, "powershell.exe"), args[1:], env, system)
	data, err := cmd.CombinedOutput()
	if err != nil || len(data) == 0 {
		t.Fatalf("snapshot: %v %.600s", err, data)
	}
	return strings.Join(ids, ",") + string(data)
}

// The network test has its own opt-in. All traffic except the public
// request stays on the temporary test switch.
func TestRealDeviceWindowsContainerNetwork(t *testing.T) {
	if os.Getenv("GUILDBOTICS_REAL_NETWORK") != "1" {
		t.Skip("real_device: network approval required")
	}
	h := deviceHost(t)
	before := networkSnapshot(t, "")
	defer func() {
		if networkSnapshot(t, "") != before {
			t.Error("host state changed after cleanup")
		} else {
			t.Log("existing HCN networks, switches, NAT, adapters, routes, IPs, DNS and runner processes unchanged")
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	const subnet = "10.246.187.0/24"
	if err := prepareNetwork(ctx, h.home, h.language, subnet, "1.1.1.1", hcn.EnableNonPersistent); err != nil {
		t.Fatal(err)
	}
	idPath := filepath.Join(h.home, "network.json")
	data, err := os.ReadFile(idPath)
	if err != nil {
		t.Fatal(err)
	}
	var reg privateNAT
	if err := base.DecodeJSON(data, &reg); err != nil {
		t.Fatal(err)
	}
	id, err := uuid.Parse(reg.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		n, err := h.network()
		if err != nil || !strings.EqualFold(id.String(), n.Id) {
			t.Errorf("cannot verify test network: %v", err)
			return
		}
		prefixes, err := blockedDestinations()
		if err != nil {
			t.Error(err)
		}
		if err := n.Delete(); err != nil {
			t.Error(err)
			return
		}
		if err := os.Remove(idPath); err != nil {
			t.Error(err)
		}
		var engine uintptr
		code, _, _ := engineOpen.Call(0, 10, 0, 0, uintptr(unsafe.Pointer(&engine)))
		if code != 0 {
			t.Error(windows.Errno(code))
			return
		}
		defer engineClose.Call(engine)
		if err := removeRules(engine, id, prefixes); err != nil {
			t.Error(err)
		}
		t.Log("temporary NAT and switch rules removed")
	}()
	t.Log("verified dedicated network and WFP rules", id)
	if networkSnapshot(t, id.String()) != before {
		t.Fatal("existing host state changed after preparation")
	}
	guest, err := h.start(ctx, ContainerSpec{Network: true, CPUs: 2, MemoryMiB: 2048}, h.layers, h.utility)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := guest.Close(); err != nil {
			t.Error(err)
		}
	}()
	t.Log("verified guest received gateway UDP and five replies were blocked")
	var stdout, stderr bytes.Buffer
	args := ps(`$ErrorActionPreference='Stop'
$hostName='proxy.golang.org'
$ips=[Net.Dns]::GetHostAddresses($hostName)
if (!$ips.Count) {throw 'DNS'}
'DNS OK'
$r=Invoke-WebRequest -UseBasicParsing -TimeoutSec 30 -Uri 'https://proxy.golang.org/github.com/google/uuid/@v/v1.6.0.info'
if ($r.StatusCode -ne 200 -or ([Text.Encoding]::UTF8.GetString($r.RawContentStream.ToArray()) | ConvertFrom-Json).Version -ne 'v1.6.0') {throw 'unexpected module metadata'}
'HTTPS 200, module metadata verified'`)
	err = runTool(ctx, guest, args, nil, &stdout, &stderr)
	t.Log(stdout.String())
	if err != nil {
		t.Errorf("public HTTPS: %v %s", err, stderr.String())
	}
}
