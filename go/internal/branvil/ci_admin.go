package branvil

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner/ci"
)

// The owner's CI settings (`/api/v1/admin/ci`, Settings → Machines): the runner,
// the job resources and the runner's image cache.

// CISettingsView is the owner's CI settings and the operation in progress.
type CISettingsView struct {
	Runner    *RunnerDiagnostics `json:"runner"`
	Executor  ciExecutorView     `json:"executor"`
	Limits    ci.JobLimits       `json:"limits"`
	Images    ciImagesView       `json:"images"`
	Operation *cifile.Operation  `json:"operation"`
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

func (a *App) ciSettingsView(ctx context.Context) (*CISettingsView, error) {
	settings := a.ci.settings
	view := &CISettingsView{Limits: settings.Limits(), Operation: settings.Operation()}
	repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	if err != nil {
		return nil, err
	}
	// Which repositories' default-branch pipelines name each image.
	uses := map[string][]ciUsedBy{}
	for i := range repos {
		byImage := map[string][]string{}
		for _, job := range a.DefaultJobs(ctx, &repos[i]) {
			// The Hub hands out Linux images only; a runner tells in its own
			// detail what its machine's image lacks.
			if job.OS == "" {
				byImage[job.Image] = append(byImage[job.Image], job.Name)
			}
		}
		for _, image := range slices.Sorted(maps.Keys(byImage)) {
			uses[image] = append(uses[image], ciUsedBy{Repository: repos[i].Path, Jobs: byImage[image]})
		}
	}
	// Non-nil even when no pipeline names an image: every runner row then
	// misses none ([]), as against diagnostics, which ask for none (null).
	required := append([]string{}, slices.Sorted(maps.Keys(uses))...)
	result, err := a.runExecutor(ctx, RunnerOperation{Action: "view", Uses: uses})
	if err != nil {
		return nil, err
	}
	view.Executor, view.Images = result.Executor, result.Images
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
		{"POST", "/admin/ci/runners/{name}/capacity", owner, ok(a.runnerCapacity)},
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
		// Deletes a stopped runner member (DeleteRunner) in the machine
		// admission, and tells the host, which collects the deleted runner's
		// member-run records.
		{"DELETE", "/admin/ci/runners/{name}", owner, change(func(r *request) error {
			return a.deleteRunnerAndMemberRuns(r.path("name"))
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
		result, err := a.runExecutor(context.Background(), RunnerOperation{Action: "pull", Target: reference})
		a.ci.settings.End(result.Loaded, err)
	}()
	return nil
}

// loadCIImage starts loading an archive on this machine into the automatic
// runner, and answers the settings. The load copies the file opened here,
// whatever path names by then.
func (a *App) loadCIImage(ctx context.Context, path string) (*CISettingsView, error) {
	path = strings.TrimSpace(path)
	source, err := openArchive(path)
	if err != nil {
		lang, langErr := a.Layout.ownerLanguage()
		if langErr != nil {
			return nil, langErr
		}
		return nil, archiveRefusal(base.Language(lang.Language), path, err)
	}
	if err := a.ci.settings.Begin("load", path); err != nil {
		_ = source.Close()
		return nil, settingsError(err)
	}
	go func() {
		a.ci.settings.End(a.storeArchive(string(a.Layout), source))
	}()
	return a.ciSettingsView(ctx)
}

// openArchive opens the regular file at path, an absolute name without a
// link at any component.
func openArchive(path string) (*os.File, error) {
	path, err := base.NormalizePath(path, "")
	if err != nil {
		return nil, err
	}
	dir, err := base.OpenHostDirectory(filepath.Dir(path), false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.OpenRegular(filepath.Base(path))
}

// archiveRefusal says in language why the archive at path is not opened.
func archiveRefusal(language, path string, err error) error {
	key, reason := "integrations.branvil.api.ci_image_unreadable", err
	if problem, ok := errors.AsType[*base.PathProblem](err); ok {
		switch problem.Kind {
		case base.PathInvalid:
			key = "integrations.branvil.api.ci_image_invalid"
		case base.PathLink:
			key = "integrations.branvil.api.ci_image_link"
		default:
			reason = problem.Err
		}
	}
	return errInvalid("%s", base.T(language, key, "path", path, "reason", reason.Error()))
}

// storeArchive keeps the archive source, which it closes, in the Hub's
// catalog for the runners of its CPU, and loads it into the runner cache
// when it is this machine's CPU. A closing service ends the copy and waits
// for its cleanup.
func (a *App) storeArchive(root string, source *os.File) ([]cifile.Loaded, error) {
	defer source.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-a.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	var archive ci.Archive
	if err := a.Finish(ctx, func(context.Context) (err error) {
		archive, err = cifile.SaveImage(ctx, root, source)
		return err
	}); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(archive.Images, func(i ci.Image) bool { return i.Architecture != ci.Architecture() }) {
		stored, err := cifile.ImagePath(root, archive.ID)
		if err != nil {
			return nil, err
		}
		result, err := a.runExecutor(context.Background(), RunnerOperation{Action: "load", Target: stored})
		return result.Loaded, err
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
