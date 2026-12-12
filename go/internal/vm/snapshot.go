package vm

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"regexp"

	"guildbotics/go/internal/base"
)

type diskLayout struct {
	RootDisk struct {
		Layout string `json:"layout"`
	} `json:"root_disk"`
}

// SnapshotLayoutChanged detects a local cache built for a different boot
// layout. The recipe name is shared between devices and cannot encode this.
func SnapshotLayoutChanged(dir string) (bool, error) {
	data, found, err := base.ReadIfPresent(filepath.Join(dir, "snapshot.json"))
	if err != nil || !found {
		return false, err
	}
	var disk diskLayout
	if err := json.Unmarshal(data, &disk); err != nil {
		return false, err
	}
	return disk.RootDisk.Layout != snapshotLayout, nil
}

// root names the source image and the snapshot's immutable raw disk.
type root struct {
	image, digest string
	disk, fstype  string
}

// layerID is a snapshot layer's name, which names its file.
var layerID = regexp.MustCompile(`^layer_[0-9a-f]{32}$`)

// readRoot reads the snapshot in dir (its snapshot.json, as microsandbox
// 0.7.14 writes it): one raw layer of the layout built on this device.
func readRoot(dir string) (root, error) {
	unreadable := func(err error) error { return failure("snapshot_unreadable", err, "path", dir) }
	layered := failure("snapshot_layers", nil, "path", dir)
	data, err := os.ReadFile(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		return root{}, unreadable(err)
	}
	var manifest struct {
		Image struct {
			Reference      string `json:"reference"`
			ManifestDigest string `json:"manifest_digest"`
		} `json:"image"`
		diskLayout
		State struct {
			Kind       string `json:"kind"`
			Filesystem string `json:"filesystem"`
			Head       string `json:"head"`
			Layers     []struct {
				LayerID string  `json:"layer_id"`
				Format  string  `json:"format"`
				Backing *string `json:"backing"`
			} `json:"layers"`
		} `json:"state"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return root{}, unreadable(err)
	}
	state := manifest.State
	if manifest.RootDisk.Layout != snapshotLayout || state.Kind != "file" || len(state.Layers) != 1 {
		return root{}, layered
	}
	head := state.Layers[0]
	if head.LayerID != state.Head || !layerID.MatchString(head.LayerID) || head.Format != "raw" || head.Backing != nil {
		return root{}, layered
	}
	return root{
		image:  manifest.Image.Reference,
		digest: manifest.Image.ManifestDigest,
		disk:   filepath.Join(dir, "layers", head.LayerID+".raw"),
		fstype: state.Filesystem,
	}, nil
}
