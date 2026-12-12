package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/ops/memberruns"
)

// memberRunHost serves Branvil with the Hub's member-run queue as its
// host, as the Hub embeds it.
func memberRunHost(t *testing.T) (*branviltest.Server, *memberruns.Hub) {
	t.Helper()
	root := t.TempDir()
	hub, err := memberruns.Open(filepath.Join(root, memberruns.PlacementsFile), nil)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := filepath.Abs("../../../guildbotics")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := branvil.LoadConfig("", filepath.Join(root, "branvil"))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + listener.Addr().String()
	service, err := branvil.Open(cfg, &branvil.MemoryVault{}, url, branviltest.GitPath(t))
	if err != nil {
		t.Fatal(err)
	}
	service.SetHost(memberruns.BranvilHost{Host: branviltest.Host{}, Hub: hub, Machine: memberruns.Machine{
		Data: root, Package: pkg, IdentityRoot: filepath.Join(root, "identity")}})
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: service.Handler()}}
	server.Start()
	t.Cleanup(func() {
		server.CloseClientConnections()
		service.Events.Close()
		server.Close()
		_ = service.Close()
	})
	return &branviltest.Server{URL: url, Service: service}, hub
}

// standInRunner is a runner the code host enrolled, standing in for one on
// another machine: it calls the runner API with its token.
type standInRunner struct {
	t          *testing.T
	base, name string
	token      string
}

func enroll(t *testing.T, s *branviltest.Server, name string) standInRunner {
	t.Helper()
	call := func(path string, body any) []byte {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r, err := http.NewRequest("POST", s.URL+branvil.APIPrefix+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+branviltest.OwnerToken)
		r.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusCreated {
			t.Fatalf("POST %s: %d %s", path, response.StatusCode, answer)
		}
		return answer
	}
	call("/members", map[string]any{"name": name, "kind": "runner"})
	if err := s.Service.App.SetRunnerMemberRuns(name, true); err != nil {
		t.Fatal(err)
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(call("/members/"+name+"/tokens", map[string]any{"label": "runner"}), &issued); err != nil {
		t.Fatal(err)
	}
	return standInRunner{t: t, base: s.URL + branvil.APIPrefix + "/runner", name: name, token: issued.Token}
}

func (r standInRunner) do(method, path, lease string, body any) *http.Response {
	r.t.Helper()
	data, _ := json.Marshal(body)
	request, err := http.NewRequest(method, r.base+path, bytes.NewReader(data))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+r.token)
	if lease != "" {
		request.Header.Set(ci.LeaseHeader, lease)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { response.Body.Close() })
	return response
}

// claimMemberRun claims as a ready runner holding the default member
// snapshot, until a member run is given.
func (r standInRunner) claimMemberRun(snapshot string) ci.MemberClaim {
	r.t.Helper()
	report := ci.RunnerReport{Version: base.BuildVersion(), MaxJobs: 1, Architecture: environment.DeviceArchitecture(),
		Executor: "fixture", ExecutorState: ci.ExecutorReady, Images: []ci.Image{}, Accept: true,
		Machine:    &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 16384, AvailableMemoryMiB: 16384},
		MemberRuns: &ci.MemberInventory{Snapshots: []string{snapshot}, Checkouts: []string{}, Preparation: &ci.PreparationState{State: ci.PreparationReady}}}
	for range 100 {
		response := r.do("POST", "/claim", "", report)
		if response.StatusCode == http.StatusOK {
			var work ci.ClaimedWork
			if err := json.UnmarshalRead(response.Body, &work); err != nil {
				r.t.Fatal(err)
			}
			if work.Work == ci.WorkMember {
				return *work.Claim
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatal("no member run was given to the runner")
	return ci.MemberClaim{}
}

// The member run a runner claimed answers only that runner holding that
// lease (another runner, or another lease, is refused), and its stream
// opens only the ports of the Hub's machine the run was given.
func TestARunnerReachesOnlyTheRunItClaimedAndThePortsItWasGiven(t *testing.T) {
	t.Parallel()
	s, hub := memberRunHost(t)
	runner := enroll(t, s, "fixture-runner")
	other := enroll(t, s, "other-runner")
	wait := hub.Enqueue(memberruns.WithCheckout("run", memberruns.Checkout{Key: "work", Repository: "acme/demo",
		Subject: "ticket", Snapshot: memberruns.DefaultSnapshot("fixture-snapshot")}, ci.Usage{Slots: 1, CPUs: 2, MemoryMiB: 4096}))
	defer wait.Registration.Release()
	claim := runner.claimMemberRun("fixture-snapshot")
	admission := <-wait.Placement
	lease := admission.Placement.Lease()
	if admission.Err != nil || lease == nil || claim.ID != "run" {
		t.Fatalf("%+v %+v", admission, claim)
	}
	status := func(response *http.Response) int { return response.StatusCode }
	heartbeat := "/member-runs/" + claim.ID + "/heartbeat"
	stream := "/member-runs/" + claim.ID + "/stream"
	if status(runner.do("POST", heartbeat, "another-lease", nil)) != http.StatusConflict ||
		status(other.do("POST", heartbeat, claim.Lease, nil)) != http.StatusConflict ||
		status(runner.do("POST", heartbeat, claim.Lease, nil)) != http.StatusNoContent ||
		status(other.do("GET", stream, claim.Lease, nil)) != http.StatusConflict {
		t.Fatal("only the claimant holding its lease reaches the run")
	}
	// The claimant is admitted, and only lacks the upgrade.
	if got := status(runner.do("GET", stream, claim.Lease, nil)); got != http.StatusBadRequest {
		t.Fatalf("a plain request is answered %d", got)
	}

	// Over the stream, the runner cannot open a connection to a port of the
	// Hub's machine the run was not given, even one that listens.
	given, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer given.Close()
	hubs, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hubs.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	relayed := make(chan struct{})
	go func() {
		defer close(relayed)
		socket := lease.Socket()
		if socket == nil {
			return
		}
		relay := memberrun.NewRelay(ctx, []uint16{uint16(given.Addr().(*net.TCPAddr).Port)})
		relay.Connect(socket, make(chan []byte, 2))
	}()
	header := http.Header{"Authorization": {"Bearer " + runner.token}, ci.LeaseHeader: {claim.Lease}}
	conn, _, err := websocket.Dial(ctx, "ws"+runner.base[len("http"):]+stream, &websocket.DialOptions{
		HTTPHeader: header, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	open := binary.BigEndian.AppendUint32(nil, 7)
	open = append(open, 1)
	open = binary.BigEndian.AppendUint16(open, uint16(hubs.Addr().(*net.TCPAddr).Port))
	if err := conn.Write(ctx, websocket.MessageBinary, open); err != nil {
		t.Fatal(err)
	}
	for {
		_, frame, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(frame) >= 5 && binary.BigEndian.Uint32(frame) == 7 {
			if frame[4] != 4 {
				t.Fatalf("the stream was answered with op %d, not reset", frame[4])
			}
			break
		}
	}
	reached := make(chan struct{})
	go func() {
		if accepted, err := hubs.Accept(); err == nil {
			accepted.Close()
			close(reached)
		}
	}()
	select {
	case <-reached:
		t.Fatal("something reached the port")
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	<-relayed
}
