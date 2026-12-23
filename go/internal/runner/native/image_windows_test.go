//go:build windows && amd64

package native

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	hcs "github.com/Microsoft/hcsshim"
)

func TestWindowsImageRegistersOnlyVerifiedLayers(t *testing.T) {
	source, data, protected := t.TempDir(), t.TempDir(), t.TempDir()
	home := filepath.Join(data, "native")
	configDir := filepath.Join(protected, "runner")
	for _, dir := range []string{home, configDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	configFile := filepath.Join(configDir, "config.toml")
	if err := os.WriteFile(configFile, []byte("[runner]\ndata_dir = "+strconv.Quote(data)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	blobs := filepath.Join(source, "blobs", "sha256")
	if err := os.MkdirAll(blobs, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) (string, string) {
		t.Helper()
		id := fmt.Sprintf("%x", sha256.Sum256(data))
		path := filepath.Join(blobs, id)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return "sha256:" + id, path
	}
	layer := func(contents string) ([]byte, string, string) {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		if _, err := io.WriteString(gz, contents); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		hash, path := write(b.Bytes())
		return b.Bytes(), hash, path
	}
	base, first, _ := layer("base")
	upper, second, path := layer("upper")
	cfg := []byte(fmt.Sprintf(`{"os":"windows","architecture":"amd64","rootfs":{"type":"layers","diff_ids":["sha256:%x","sha256:%x"]}}`, sha256.Sum256([]byte("base")), sha256.Sum256([]byte("upper"))))
	config, _ := write(cfg)
	manifest := []byte(fmt.Sprintf(`{"schemaVersion":2,"config":{"digest":%q,"size":%d},"layers":[{"digest":%q,"size":%d},{"digest":%q,"size":%d}]}`, config, len(cfg), first, len(base), second, len(upper)))
	digest, _ := write(manifest)
	var imported []string
	load := func(dir string, parents []string, r io.Reader) error {
		b, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		if !slices.Equal(parents, imported) || string(b) != []string{"base", "upper"}[len(imported)] {
			t.Fatal(parents, string(b))
		}
		imported = append(imported, dir)
		return os.MkdirAll(filepath.Join(dir, "UtilityVM"), 0700)
	}
	discard := func(dir string) error {
		if dir != imported[len(imported)-1] {
			t.Fatal(dir)
		}
		imported = imported[:len(imported)-1]
		if err := os.Remove(filepath.Join(dir, "UtilityVM")); err != nil {
			return err
		}
		return os.Remove(dir)
	}
	resolve := func(name string) (hcs.GUID, error) {
		for i, path := range imported {
			if filepath.Base(path) == name {
				return hcs.GUID{byte(i + 1)}, nil
			}
		}
		return hcs.GUID{}, os.ErrNotExist
	}
	register := func() error {
		return registerImage(t.Context(), home, "ci/windows:dev", digest, source, load, discard, resolve)
	}
	damaged := slices.Clone(upper)
	damaged[len(damaged)-1] ^= 1
	if err := os.WriteFile(path, damaged, 0600); err != nil {
		t.Fatal(err)
	}
	if err := register(); err == nil {
		t.Fatal("accepted changed blob")
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 || len(imported) > 0 {
		t.Fatal(entries, err, imported)
	}
	if err := os.WriteFile(path, upper, 0600); err != nil {
		t.Fatal(err)
	}
	// Simulate interruption after importing the first layer.
	dir := filepath.Join(home, imageVM(digest))
	stale := filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(digest+"/0"))))
	if err := os.MkdirAll(filepath.Join(stale, "UtilityVM"), 0700); err != nil {
		t.Fatal(err)
	}
	imported = append(imported, stale)
	if err := os.WriteFile(filepath.Join(dir, "incoming.gz"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := register(); err != nil {
		t.Fatal(err)
	}
	if err := register(); err != nil {
		t.Fatal(err)
	}
	images, err := readImages(home)
	if err != nil || images["ci/windows:dev"] != digest || len(imported) != 2 {
		t.Fatal(images, err)
	}
	layers, _, err := registeredLayers(dir, os.ErrInvalid, resolve)
	firstID, secondID := hcs.GUID{1}, hcs.GUID{2}
	if err != nil || !slices.Equal(layers, []hcs.Layer{
		{ID: secondID.ToString(), Path: imported[1]},
		{ID: firstID.ToString(), Path: imported[0]},
	}) {
		t.Fatal(layers, err)
	}

	// Exercise inventory through the installed worker with HCS calls stubbed.
	previousIdentity, previousGUID, previousList := windowsIdentity, layerIDToGUID, listContainers
	t.Cleanup(func() { windowsIdentity, layerIDToGUID, listContainers = previousIdentity, previousGUID, previousList })
	windowsIdentity = func() (string, bool, bool, error) { return protected, true, true, nil }
	layerIDToGUID = resolve
	listContainers = func(hcs.ComputeSystemQuery) ([]hcs.ContainerProperties, error) { return nil, nil }
	host := Host(data, "", "en", nil)
	if inv := host.Inventory(); len(inv.Images) != 1 || inv.Images[0].Digest != digest {
		t.Fatal(inv)
	}
	if err := os.Remove(configFile); err != nil {
		t.Fatal(err)
	}
	if inv := host.Inventory(); len(inv.Images) != 0 {
		t.Fatal("accepted old registration", inv)
	}
}
