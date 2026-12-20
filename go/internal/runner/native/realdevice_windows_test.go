//go:build windows && amd64

package native

import (
	"archive/tar"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	hcs "github.com/Microsoft/hcsshim"
	"golang.org/x/sys/windows"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
)

// The owner provides an already imported test image. Use a fresh local
// scratch root and never attach a network or enter the installed runner.
type offlineTestHost struct {
	*windowsHost
	layers  []hcs.Layer
	utility string
}

func (h offlineTestHost) Start(ctx context.Context, s ContainerSpec) (Guest, error) {
	if s.Network {
		return nil, windows.ERROR_ACCESS_DENIED
	}
	return h.start(ctx, s, h.layers, h.utility)
}

func deviceHost(t *testing.T) offlineTestHost {
	t.Helper()
	if os.Getenv("GUILDBOTICS_REAL_DEVICE") != "1" {
		t.Skip("real_device: owner approval required")
	}
	if _, ci := os.LookupEnv("CI"); ci || !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("real_device requires an attending administrator")
	}
	root := os.Getenv("GUILDBOTICS_REAL_EXECUTOR_DATA")
	if !filepath.IsAbs(root) {
		t.Fatal("expected a disposable test directory")
	}
	dir, err := os.MkdirTemp(root, "container-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(filepath.Join(dir, "jobs")); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
		for _, sub := range []string{"AppData/Roaming", "AppData"} {
			if err := os.Remove(filepath.Join(dir, sub)); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
		}
		if err := os.Remove(dir); err != nil {
			t.Error(err)
		}
	})
	ids := strings.Split(os.Getenv("GUILDBOTICS_TEST_LAYER_IDS"), ",")
	layers, utility, err := importedLayers(filepath.Join(root, "layers"), ids, windows.ERROR_INVALID_DATA, hcs.NameToGuid)
	if err != nil {
		t.Fatal(err)
	}
	return offlineTestHost{&windowsHost{windowsSystem: systemAPI{}, home: dir, language: "en", log: slog.Default()}, layers, utility}
}
func TestRealDeviceWindowsContainerOffline(t *testing.T) {
	impl := deviceHost(t)
	h := HyperV{Home: impl.home, Language: "en", Runtime: impl}
	ioDir := t.TempDir()
	f, err := os.Create(filepath.Join(ioDir, executor.Checkout))
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	if err := tw.WriteHeader(&tar.Header{Name: "message.txt", Mode: 0644, Size: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err = tw.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	log := make(chan []byte, 16)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for line := range log {
			t.Log(string(line))
		}
	}()
	job := executor.JobRun{
		IO: ioDir, Work: filepath.Join(ioDir, "work"), CPUs: 2, MemoryMiB: 2048, TimeoutSecs: 90, WorkQuotaMiB: 1,
		Env: map[string]string{"GB_CI_SHA": "fixture"},
		Job: &ci.JobDef{OS: ci.Windows, Commands: []string{
			`if ($env:USERNAME -ne 'ContainerUser') {throw 'unexpected account'}`,
			`$text=[IO.File]::ReadAllText((Resolve-Path .\message.txt))`,
			`[IO.File]::WriteAllText((Join-Path $pwd 'reply.txt'),$text+' '+$env:GB_CI_SHA)`},
			Artifacts: []ci.ArtifactDef{{Name: "reply", Paths: []string{"reply.txt"}}}},
	}
	got := h.Run(t.Context(), &job, log)
	close(log)
	<-drained
	if got != executor.ExitedWith(0) {
		t.Errorf("outcome %+v", got)
	}
	if b, err := os.ReadFile(filepath.Join(job.Work, "reply.txt")); err != nil || string(b) != "hello fixture" {
		t.Errorf("artifact %q: %v", b, err)
	}
}
