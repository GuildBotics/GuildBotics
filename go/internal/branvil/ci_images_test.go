package branvil_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor/executortest"
)

// syncImagesFixture synchronizes an image cache under os.Args[1] with the
// Hub at os.Args[3], whose data directory is os.Args[2], as the runner of
// the token os.Args[4]; the archive of this CPU holds os.Args[5] at the
// configuration digest os.Args[6]. Then it removes the Hub's archives and
// synchronizes again. A process is bound to one runtime home, hence the
// role.
func syncImagesFixture() int {
	home, data, url, token, reference, digest := os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5], os.Args[6]
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		return 1
	}
	ctx := context.Background()
	ms, err := executortest.Runtime(ctx, home, "test")
	if err != nil {
		return fail("opening the runtime: %v", err)
	}
	api := runner.NewAPI(url, token, nil)
	if err := api.SyncImages(ctx, ms); err != nil {
		return fail("synchronizing: %v", err)
	}
	if held, err := ms.Inspect(ctx, reference); err != nil || held == nil || held.ConfigDigest != digest {
		return fail("%s is not held at %s: %+v %v", reference, digest, held, err)
	}
	// Neither an equal version nor the other architecture fetches a blob.
	catalog, err := cifile.ListImages(data)
	if err != nil {
		return fail("the catalog: %v", err)
	}
	for _, archive := range catalog {
		path, err := cifile.ImagePath(data, archive.ID)
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil {
			return fail("removing %s: %v", archive.ID, err)
		}
	}
	if err := api.SyncImages(ctx, ms); err != nil {
		return fail("synchronizing again: %v", err)
	}
	return 0
}

// A runner loads the Hub's archive of its CPU, at the catalog's digest,
// and loads nothing again while it holds that version.
func TestHubArchivesFollowCPUAndDigestWithoutReloadingEqualVersions(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	save := func(path string) ci.Archive {
		source, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer source.Close()
		saved, err := cifile.SaveImage(t.Context(), w.Data, source)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	saved := save(branviltest.DockerArchive(t, ci.Architecture(), "1"))
	foreign, _ := branviltest.ForeignArchive(t)
	save(foreign)
	r := branviltest.NewRunner(w, "runner1")
	image := saved.Images[0]
	cmd := basetest.Command(t, "image-sync", basetest.NewEnv(t),
		filepath.Join(t.TempDir(), "cache"), w.Data, w.URL, r.Token, image.Reference, image.Digest)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
