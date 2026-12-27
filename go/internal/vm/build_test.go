package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

func TestNextBuildReclaimsItsCrashedGenerationsAndDisksAcrossAllPages(t *testing.T) {
	t.Parallel()
	first, sibling := t.TempDir(), t.TempDir()
	prefix, err := buildPrefix(first)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := buildPrefix(filepath.Join(first, ".")); err != nil || again != prefix {
		t.Fatalf("the same directory: %s %v", again, err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(first, link); err == nil {
		if linked, err := buildPrefix(link); err != nil || linked != prefix {
			t.Errorf("through a link: %s %v", linked, err)
		}
	}
	otherPrefix, err := buildPrefix(sibling)
	if err != nil || otherPrefix == prefix {
		t.Fatalf("another directory: %s %v", otherPrefix, err)
	}
	old, siblingVM, older := buildName(prefix), buildName(otherPrefix), buildName(prefix)
	pages := []struct {
		cursor, next string
		names        []string
	}{
		{"", "next", []string{siblingVM, prefix + "unrelated", strings.ToUpper(buildName(prefix))}},
		{"next", "last", []string{old}},
		{"last", "", []string{older}},
	}
	var removed []string
	objects := buildObjects{
		page: func(_ context.Context, cursor string) ([]string, string, error) {
			page := pages[0]
			pages = pages[1:]
			if cursor != page.cursor {
				t.Errorf("cursor %q, not %q", cursor, page.cursor)
			}
			return page.names, page.next, nil
		},
		removeVM: func(_ context.Context, name string) error {
			removed = append(removed, name)
			return nil
		},
		volumes: func(context.Context) ([]string, error) {
			return []string{old + "-0", older + "-0", siblingVM + "-0", prefix + "unrelated-0"}, nil
		},
		removeVolume: func(_ context.Context, name string) error {
			removed = append(removed, name)
			return nil
		},
	}
	if err := reclaimBuilds(t.Context(), prefix, objects); err != nil {
		t.Fatal(err)
	}
	if want := []string{old, older, old + "-0", older + "-0"}; !slices.Equal(removed, want) || len(pages) != 0 {
		t.Errorf("removed %v, %d pages left", removed, len(pages))
	}
	if replacement := buildName(prefix); slices.Contains(removed, replacement) {
		t.Error("a replacement is reclaimed")
	}
}

func TestEveryBuildUsesADistinctVMIdentity(t *testing.T) {
	t.Parallel()
	first, replacement := buildName("guildbotics-build-fixture-"), buildName("guildbotics-build-fixture-")
	if first == replacement || !ownBuild("guildbotics-build-fixture-", first) ||
		!strings.HasPrefix(first, "guildbotics-build-") {
		t.Errorf("%s, %s", first, replacement)
	}
}

func TestACancelledLateBuildBootAndItsCleanupCannotRemoveAReplacement(t *testing.T) {
	t.Parallel()
	for _, cancelDuringCleanup := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r := &Runtime{}
			first, second := buildName("guildbotics-build-fixture-"), buildName("guildbotics-build-fixture-")
			var registry sync.Map
			registry.Store(second, true)
			release, cleaning, cleaned := make(chan struct{}), make(chan struct{}), make(chan struct{})
			m := r.machine(first, discard())
			m.stop = func() {
				close(cleaning)
				<-cleaned
				registry.Delete(m.name)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				_, err := r.boot(ctx, m, func(context.Context) error {
					<-release
					registry.Store(first, true)
					// The build fails once booted, so its cleanup starts.
					return errors.New("the recipe failed")
				})
				ended <- err
			}()
			if cancelDuringCleanup {
				close(release)
				<-cleaning
				cancel()
			} else {
				cancel()
				synctest.Wait()
				close(release)
				<-cleaning
			}
			if err := <-ended; err == nil {
				t.Fatal("a cancelled build succeeded")
			}
			close(cleaned)
			synctest.Wait()
			var left []string
			registry.Range(func(name, _ any) bool {
				left = append(left, name.(string))
				return true
			})
			if !slices.Equal(left, []string{second}) || r.live(first) {
				t.Errorf("left %v", left)
			}
		})
	}
}

func TestBuildsBootOnlyHeldImagesWithExactResourcesAndDNS(t *testing.T) {
	t.Parallel()
	var config msb.SandboxConfig
	for _, option := range buildOptions(Build{
		Image: "local/image:1", Pull: true, MemoryMiB: 512, CPUs: 2, Nameservers: []string{"1.1.1.1:53"},
	}) {
		option(&config)
	}
	if !config.Replace || config.RegistryAuth != nil || config.PullPolicy != msb.PullPolicyNever || config.Image != "local/image:1" ||
		config.MemoryMiB != 512 || config.CPUs != 2 || config.Workdir != "/" {
		t.Errorf("%+v", config)
	}
	if config.Network == nil || config.Network.DNS == nil ||
		!slices.Equal(config.Network.DNS.Nameservers, []string{"1.1.1.1:53"}) ||
		config.Network.DefaultEgress != msb.PolicyActionAllow {
		t.Errorf("%+v", config.Network)
	}
}

func TestSnapshotNameUsesOnlyTheConfigDigestOfTheManifestActuallyBuilt(t *testing.T) {
	t.Parallel()
	name := func(held string) string { return "named after " + held }
	unknown := func(err error) bool {
		failure, ok := errors.AsType[*Failure](err)
		return ok && failure.Key == runtimeKeys+"build_image_unknown"
	}
	for _, c := range []struct {
		inspected, digest string
		pull              bool
		want              string
	}{
		{"built", "sha256:actual", false, "named after sha256:actual"},
		{"retagged", "sha256:wrong", false, ""},
		{"built", "", false, ""},
		{"built", "", true, "named after "},
	} {
		got, err := builtName(Build{Name: name, Pull: c.pull, Image: "local/image:1"}, "built",
			[]listedImage{{"local/image:1", "built"}}, func(string) (string, string, error) {
				return c.inspected, c.digest, nil
			})
		if c.want != "" && (err != nil || got != c.want) || c.want == "" && !unknown(err) {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
	_, err := builtName(Build{Name: name}, "built", []listedImage{{"wrong", "other-manifest"}},
		func(string) (string, string, error) {
			t.Error("an unrelated manifest is inspected")
			return "", "", nil
		})
	if !unknown(err) {
		t.Error(err)
	}
	broken := errors.New("store unavailable")
	if _, err := builtName(Build{Name: name}, "built", []listedImage{{"right", "built"}},
		func(string) (string, string, error) { return "", "", broken }); !errors.Is(err, broken) {
		t.Error(err)
	}
}

func TestRecipeRunsInOrderAndOnlySnapshotsAfterSuccessfulStop(t *testing.T) {
	t.Parallel()
	steps := []BuildStep{{Label: "first", Script: "first script"}, {Label: "second", Script: "second script"}}
	for _, failure := range []string{"", "first script", "stop"} {
		var events, lines []string
		path, err := runRecipe(t.Context(), steps, func(line string) { lines = append(lines, line) },
			func(_ context.Context, script string) (int, error) {
				events = append(events, script)
				if script == failure {
					return 13, nil
				}
				return 0, nil
			}, func() error {
				events = append(events, "stop")
				if failure == "stop" {
					return errors.New("stop failed")
				}
				return nil
			}, func() (string, error) {
				events = append(events, "snapshot")
				return "/snapshot", nil
			})
		wantLines := []string{"[first]", "[second]"}
		if failure == "first script" {
			wantLines = wantLines[:1]
		}
		if !slices.Equal(lines, wantLines) || len(events) < 2 ||
			events[0] != "echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6" || events[1] != "first script" {
			t.Fatalf("%q: %v %v", failure, lines, events)
		}
		switch failure {
		case "":
			if err != nil || path != "/snapshot" || !slices.Equal(events[2:], []string{"second script", "stop", "snapshot"}) {
				t.Errorf("%s %v %v", path, err, events)
			}
		case "first script":
			step, ok := errors.AsType[*Failure](err)
			if !ok || step.Key != runtimeKeys+"build_step_failed" ||
				step.Step != "first" || !slices.Equal(step.Params, []string{"step", "first", "code", "13"}) || len(events) != 2 {
				t.Errorf("%v %v", err, events)
			}
		default:
			if err == nil || err.Error() != "stop failed" || slices.Contains(events, "snapshot") {
				t.Errorf("%v %v", err, events)
			}
		}
	}
}

// A step that outlasts its limit fails as itself, so that what is left can be
// built without it; the build's own cancellation is not the step's failure.
func TestAStepPastItsLimitFailsAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hangs := func(ctx context.Context, script string) (int, error) {
			if script != "hangs" {
				return 0, nil
			}
			<-ctx.Done()
			return 0, ctx.Err()
		}
		build := func(ctx context.Context) error {
			_, err := runRecipe(ctx, []BuildStep{{Label: "tool", Script: "hangs", Limit: time.Minute}}, func(string) {}, hangs,
				func() error { return nil }, func() (string, error) { return "/snapshot", nil })
			return err
		}
		if failure, ok := errors.AsType[*Failure](build(t.Context())); !ok || failure.Step != "tool" || failure.Key != runtimeKeys+"build_step_timeout" {
			t.Errorf("%v", failure)
		}
		ctx, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		if err := build(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%v", err)
		}
	})
}
