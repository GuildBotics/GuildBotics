package branvil

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
)

// The owner's CI settings (`/api/v1/admin/ci`, Settings → CI): the runner,
// the job resources, the runner's image cache, and which repositories let
// jobs use the network.

// CISettingsView is the owner's CI settings and the operation in progress.
type CISettingsView struct {
	Runner       *RunnerDiagnostics `json:"runner"`
	Executor     ciExecutorView     `json:"executor"`
	Limits       ci.JobLimits       `json:"limits"`
	Images       ciImagesView       `json:"images"`
	Operation    *cifile.Operation  `json:"operation"`
	Repositories []ciRepoNetwork    `json:"repositories"`
}

type ciExecutorView struct {
	MSB     *string `json:"msb"`
	Problem *string `json:"problem"`
	Home    string  `json:"home"`
}

type ciImagesView struct {
	Error   *string         `json:"error"`
	Cached  []ciCachedImage `json:"cached"`
	Missing []ciMissing     `json:"missing"`
}

type ciCachedImage struct {
	// Reference is what a pipeline writes as a job's `image`.
	Reference string `json:"reference"`
	// Digest is the configuration digest: which version of the tag it is.
	Digest    string `json:"digest"`
	SizeBytes uint64 `json:"size_bytes"`
	CreatedAt string `json:"created_at"`
	// UsedBy are the repositories whose default-branch pipelines run it.
	UsedBy []ciUsedBy `json:"used_by"`
}

// ciMissing is an image pipelines name that the cache does not hold.
type ciMissing struct {
	Image        string     `json:"image"`
	Repositories []ciUsedBy `json:"repositories"`
}

type ciUsedBy struct {
	Repository string   `json:"repository"`
	Jobs       []string `json:"jobs"`
}

type ciRepoNetwork struct {
	Path      string `json:"path"`
	CINetwork bool   `json:"ci_network"`
}

func (a *App) ciSettingsView(ctx context.Context) (*CISettingsView, error) {
	settings := a.ci.settings
	ms := a.hubExecutor(HubRunnerName)
	view := &CISettingsView{Executor: ciExecutorView{Home: ms.Home()}, Limits: settings.Limits(),
		Operation: settings.Operation(), Images: ciImagesView{Cached: []ciCachedImage{}, Missing: []ciMissing{}},
		Repositories: []ciRepoNetwork{}}
	if msb, err := ms.RuntimeBinary(); err == nil {
		view.Executor.MSB = &msb
	} else {
		view.Executor.Problem = ptr(err.Error())
	}
	repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	if err != nil {
		return nil, err
	}
	// Which repositories' default-branch pipelines name each image.
	uses := map[string][]ciUsedBy{}
	for i := range repos {
		byImage := map[string][]string{}
		for _, job := range a.DefaultJobs(ctx, &repos[i]) {
			byImage[job.Image] = append(byImage[job.Image], job.Name)
		}
		for _, image := range slices.Sorted(maps.Keys(byImage)) {
			uses[image] = append(uses[image], ciUsedBy{Repository: repos[i].Path, Jobs: byImage[image]})
		}
		view.Repositories = append(view.Repositories, ciRepoNetwork{repos[i].Path, repos[i].CINetwork})
	}
	// Non-nil even when no pipeline names an image: every runner row then
	// misses none ([]), as against diagnostics, which ask for none (null).
	required := append([]string{}, slices.Sorted(maps.Keys(uses))...)
	images := &view.Images
	if view.Executor.MSB != nil {
		list, err := ms.Images(ctx)
		if err != nil {
			images.Error = ptr(err.Error())
		}
		for _, i := range list {
			images.Cached = append(images.Cached, ciCachedImage{Reference: i.Reference, Digest: i.ConfigDigest,
				SizeBytes: i.SizeBytes, CreatedAt: i.CreatedAt, UsedBy: []ciUsedBy{}})
		}
	}
	for _, image := range required {
		if view.Executor.MSB != nil && images.Error == nil {
			// Without the lock: a load in progress holds it for minutes.
			held, err := ms.Inspect(ctx, image)
			if err != nil {
				images.Error = ptr(err.Error())
			} else if held != nil {
				if i := slices.IndexFunc(images.Cached, func(c ciCachedImage) bool { return c.Reference == held.Reference }); i >= 0 {
					images.Cached[i].UsedBy = append(images.Cached[i].UsedBy, uses[image]...)
					continue
				}
			}
		}
		images.Missing = append(images.Missing, ciMissing{Image: image, Repositories: uses[image]})
	}
	if view.Runner, err = a.RunnerDiagnostics(required); err != nil {
		return nil, err
	}
	return view, nil
}

// CIImageState is the CI settings and the image operation in progress, as
// the owner reads them (`environment image load --ci` polls it).
func (a *App) CIImageState(ctx context.Context) (any, error) { return a.ciSettingsView(ctx) }

// LoadCIImage starts loading the archive at path on this machine into the
// automatic runner, as the owner.
func (a *App) LoadCIImage(ctx context.Context, path string) (any, error) {
	return a.loadCIImage(ctx, path)
}

func (a *App) ciAdminRoutes() []Route {
	owner := loopbackauth.OwnerSession
	view := func(r *request) (*CISettingsView, error) { return a.ciSettingsView(r.ctx()) }
	// change runs a settings change as the owner, to its end, then answers
	// the settings.
	change := func(op func(r *request) error) func(*request, http.ResponseWriter) {
		return ok(func(r *request) (*CISettingsView, error) {
			if err := r.caller.requireOwner(); err != nil {
				return nil, err
			}
			if err := a.Finish(r.ctx(), func(context.Context) error { return op(r) }); err != nil {
				return nil, err
			}
			return view(r)
		})
	}
	switched := func(set func(name string, enabled bool) error) func(*request, http.ResponseWriter) {
		return change(func(r *request) error {
			input, err := decode[struct {
				Enabled bool `json:"enabled"`
			}](r)
			if err != nil {
				return err
			}
			return set(r.path("name"), input.Enabled)
		})
	}
	return []Route{
		{"GET", "/admin/ci", owner, ok(func(r *request) (*CISettingsView, error) {
			if err := r.caller.requireOwner(); err != nil {
				return nil, err
			}
			return view(r)
		})},
		{"PUT", "/admin/ci/runners/{name}/ci", owner, switched(a.SetRunnerCI)},
		{"PUT", "/admin/ci/runners/{name}/member-runs", owner, switched(a.SetRunnerMemberRuns)},
		{"PUT", "/admin/ci/limits", owner, change(func(r *request) error {
			input, err := decode[ci.JobLimits](r)
			if err == nil {
				err = settingsError(a.ci.settings.SetLimits("", input))
			}
			return err
		})},
		// To its end, as the deletion it takes turns with: stopped between the
		// file and the saved state, the deletion would not see what to remove.
		{"PUT", "/admin/ci/runners/{name}/limits", owner, change(func(r *request) error {
			input, err := decode[ci.JobLimits](r)
			if err == nil {
				err = a.SetRunnerLimits(r.path("name"), input)
			}
			return err
		})},
		// Deletes a stopped runner member (DeleteRunner). #649 takes the
		// machine admission around it and tells the host, which collects the
		// deleted runner's member-run records.
		{"DELETE", "/admin/ci/runners/{name}", owner, change(func(r *request) error {
			return a.DeleteRunner(r.path("name"))
		})},
		{"POST", "/admin/ci/images/pull", owner, reply(http.StatusAccepted, func(r *request) (*CISettingsView, error) {
			if err := r.caller.requireOwner(); err != nil {
				return nil, err
			}
			input, err := decode[struct {
				Reference string `json:"reference"`
			}](r)
			if err != nil {
				return nil, err
			}
			if err := a.pullCIImage(strings.TrimSpace(input.Reference)); err != nil {
				return nil, err
			}
			return view(r)
		})},
		{"POST", "/admin/ci/images/load", owner, reply(http.StatusAccepted, func(r *request) (*CISettingsView, error) {
			if err := r.caller.requireOwner(); err != nil {
				return nil, err
			}
			input, err := decode[struct {
				Path string `json:"path"`
			}](r)
			if err != nil {
				return nil, err
			}
			return a.loadCIImage(r.ctx(), input.Path)
		})},
	}
}

// pullCIImage starts pulling reference into the automatic runner's cache.
func (a *App) pullCIImage(reference string) error {
	if !ci.ValidImage(reference) {
		return errInvalid("'%s' is not an image reference by tag ([registry/]name[:tag]): pipelines name an image by its tag.", reference)
	}
	if err := a.ci.settings.Begin("pull", reference); err != nil {
		return settingsError(err)
	}
	go func() {
		ctx := context.Background()
		ms := a.hubExecutor(HubRunnerName)
		a.ci.settings.End(func() ([]cifile.Loaded, error) {
			lock, err := ms.LockImages(ctx, true, nil)
			if err != nil {
				return nil, err
			}
			defer lock.Release()
			if err := ms.Pull(ctx, reference); err != nil {
				return nil, err
			}
			info, err := ms.Inspect(ctx, reference)
			if err == nil && info == nil {
				err = operationFailure("The SDK did not register the pulled image")
			}
			if err != nil {
				return nil, err
			}
			return []cifile.Loaded{{Reference: info.Reference}}, nil
		}())
	}()
	return nil
}

// loadCIImage starts loading an archive on this machine into the automatic
// runner, and answers the settings.
func (a *App) loadCIImage(ctx context.Context, path string) (*CISettingsView, error) {
	path = strings.TrimSpace(path)
	if !filepath.IsAbs(path) {
		return nil, errInvalid("Give the absolute path of the archive on the Hub.")
	}
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return nil, errInvalid("%s cannot be read: %v", path, err)
	case !info.Mode().IsRegular():
		return nil, errInvalid("%s is not a regular file.", path)
	}
	if err := a.ci.settings.Begin("load", path); err != nil {
		return nil, settingsError(err)
	}
	go func() {
		a.ci.settings.End(storeArchive(context.Background(), a.hubExecutor(HubRunnerName), string(a.Layout), path))
	}()
	return a.ciSettingsView(ctx)
}

// storeArchive keeps the archive at path in the Hub's catalog for the
// runners of its CPU, and loads it into ms when it is this machine's CPU.
func storeArchive(ctx context.Context, ms *executor.Microsandbox, root, path string) ([]cifile.Loaded, error) {
	archive, err := cifile.SaveImage(root, path)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(archive.Images, func(i ci.Image) bool { return i.Architecture != ci.Architecture() }) {
		stored, err := cifile.ImagePath(root, archive.ID)
		if err != nil {
			return nil, err
		}
		lock, err := ms.LockImages(ctx, true, nil)
		if err != nil {
			return nil, err
		}
		defer lock.Release()
		names, err := ms.Load(ctx, stored)
		if err != nil {
			return nil, err
		}
		loaded := make([]cifile.Loaded, len(names))
		for i, name := range names {
			loaded[i] = cifile.Loaded{Reference: name}
		}
		return loaded, nil
	}
	loaded := make([]cifile.Loaded, len(archive.Images))
	for i, image := range archive.Images {
		loaded[i] = cifile.Loaded{Reference: image.Reference}
	}
	return loaded, nil
}

// operationFailure is why an image operation failed, as the owner reads it.
type operationFailure string

func (f operationFailure) Error() string { return string(f) }
