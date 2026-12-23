//go:build amd64

package client

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner"
)

type offlineWindows struct{ requests int }

func (o *offlineWindows) RoundTrip(*http.Request) (*http.Response, error) {
	o.requests++
	return nil, errors.New("offline")
}

func TestWindowsRunnerStorage(t *testing.T) {
	for _, mode := range []string{"default", "other disk", "modify parent", "delete child at root", "writable", "replaceable", "junction", "runtime", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "WindowsCI")
			config := filepath.Join(root, "runner")
			data := filepath.Join(t.TempDir(), "storage", "jobs")
			if mode == "default" {
				data = config
			}
			for _, dir := range []string{config, filepath.Join(root, "bin"), filepath.Join(root, "temp"), data} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if data != config {
				if err := os.WriteFile(filepath.Join(config, "config.toml"), []byte("[runner]\ndata_dir = '"+data+"'\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			oldAttributes := directoryAttributes
			oldIdentity, oldSecurity, oldImport := windowsIdentity, directorySecurity, importImage
			t.Cleanup(func() {
				directoryAttributes = oldAttributes
				windowsIdentity, directorySecurity, importImage = oldIdentity, oldSecurity, oldImport
			})
			windowsIdentity = func() (string, bool, bool, error) { return root, mode != "ordinary", true, nil }
			volumeRoot := filepath.VolumeName(data) + `\`
			bad := map[string]string{
				"modify parent":        filepath.Dir(data),
				"delete child at root": volumeRoot,
				"writable":             data,
				"replaceable":          filepath.Dir(data),
				"junction":             filepath.Dir(data),
				"runtime":              filepath.Join(data, "runtime"),
			}[mode]
			var modifyPath string
			if mode == "other disk" || mode == "delete child at root" {
				modifyPath = volumeRoot
			}
			if mode == "modify parent" {
				modifyPath = bad
			}
			directoryAttributes = func(name *uint16) (uint32, error) {
				if mode == "junction" && windows.UTF16PtrToString(name) == bad {
					return windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_REPARSE_POINT, nil
				}
				return oldAttributes(name)
			}
			directorySecurity = func(path string) (*windows.SECURITY_DESCRIPTOR, error) {
				if mode == "ordinary" {
					t.Fatal("ordinary runner checked administrator ACLs")
				}
				acl := "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
				if path == modifyPath {
					// Modify for Authenticated Users, plus inherit-only grants for descendants.
					acl = "O:BAD:(A;;FA;;;BA)(A;OICIIO;GA;;;BA)(A;;FA;;;SY)(A;OICIIO;GA;;;SY)(A;;0x1301bf;;;AU)(A;OICIIO;SDGXGWGR;;;AU)(A;;0x1200a9;;;BU)(A;OICIIO;GXGR;;;BU)"
					if mode == "delete child at root" {
						acl += "(A;;0x40;;;AU)"
					}
				} else if path == bad {
					if mode == "junction" {
						t.Fatal("followed junction to read ACL")
					}
					if mode == "replaceable" {
						acl += "(A;;0x40;;;BU)"
					} else {
						acl += "(A;;FW;;;BU)"
					}
				}
				return windows.SecurityDescriptorFromString(acl)
			}
			var output bytes.Buffer
			peer := new(offlineWindows)
			m := Machine{Env: Environment{Lookup: func(key string) (string, bool) {
				v, ok := map[string]string{base.HomeEnv: root, "USERPROFILE": root, "LANGUAGE": "en"}[key]
				return v, ok
			}}, Transport: peer, Stdout: &output, Stderr: &output}
			if bad != "" {
				code, err := ServeRunner(t.Context(), runner.Options{Token: "fixture"}, m)
				if code == 0 || err == nil || !strings.Contains(err.Error(), "data_dir") || peer.requests != 0 {
					t.Fatalf("%d %v requests=%d", code, err, peer.requests)
				}
				return
			}
			if mode != "ordinary" {
				imported := ""
				importImage = func(_ context.Context, home, ref, digest, source string) error {
					imported = home
					return os.WriteFile(filepath.Join(home, "images.json"), []byte("{}"), 0600)
				}
				if err := RegisterWindowsImage(t.Context(), m, "ci/windows:dev", "sha256:"+strings.Repeat("a", 64), "", func(dir string) (string, error) { return dir, nil }); err != nil || imported != filepath.Join(data, "native") {
					t.Fatal(imported, err)
				}
			}
			options := runner.Options{Command: runner.Command{Kind: runner.Doctor}}
			if mode == "other disk" {
				options.Config = filepath.Join(data, "untrusted.toml")
				options.WorkDir = filepath.Join(config, "work")
			}
			_, err := ServeRunner(t.Context(), options, m)
			if err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{"work", "msb-home", "native"} {
				if !strings.Contains(output.String(), filepath.Join(data, dir)) {
					t.Fatal(output.String())
				}
			}
			if mode != "ordinary" {
				for _, dir := range []string{"work", "msb-home", "native", "runtime", "member-runs"} {
					if info, err := os.Stat(filepath.Join(data, dir)); err != nil || !info.IsDir() {
						t.Fatal(dir, err)
					}
				}
			}
		})
	}
}
