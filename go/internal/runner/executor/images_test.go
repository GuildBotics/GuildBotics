package executor_test

import (
	"strings"
	"testing"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/executor/executortest"
)

// An image cache stand-in answers what the cache holds by tag: digest pins
// are not jobs' images, and a configuration digest that is not one fails
// the check.
func TestImagesResolveThroughTheCacheByTag(t *testing.T) {
	t.Parallel()
	valid := "sha256:" + strings.Repeat("ab", 32)
	images := []executor.ImageInfo{
		{Reference: "registry.test/tool:1", ConfigDigest: valid},
		{Reference: "registry.test/tool@sha256:" + strings.Repeat("cd", 32), ConfigDigest: valid},
		{Reference: "registry.test/odd:1", ConfigDigest: "md5:1"},
	}
	m := executor.NewMicrosandbox(executor.Options{Home: t.TempDir(), Runner: "test", Images: executortest.Double{Images: images}})
	inventory, err := m.Inventory(t.Context())
	if err != nil || len(inventory.Images) != 2 || inventory.Images[0].Reference != "registry.test/tool:1" ||
		inventory.Images[0].Digest != valid || inventory.Detail != "" {
		t.Errorf("%+v, %v", inventory, err)
	}
	log := make(chan []byte, 1)
	for image, want := range map[string]error{"registry.test/tool:1": nil, "registry.test/none:1": executor.ImageMissing("")} {
		digest, lock, err := m.ResolveImage(t.Context(), &ci.JobDef{Image: image}, log)
		if err != want || (digest == valid) != (want == nil) {
			t.Errorf("%s: %q, %v", image, digest, err)
		}
		lock.Release()
	}
	if _, _, err := m.ResolveImage(t.Context(), &ci.JobDef{Image: "registry.test/odd:1"}, log); err == nil ||
		!strings.Contains(err.Error(), "not sha256:<64 hex>") {
		t.Errorf("%v", err)
	}
}
