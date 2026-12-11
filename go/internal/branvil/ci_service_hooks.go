package branvil

import "context"

// The service's places for main's verification, failure narrowing and the
// release protection of retention. Until #638 ports them each does what a
// repository without them needs: nothing to verify, nothing to narrow, and
// no release whose files retention keeps. #638 replaces the bodies, so
// every call site stays as Rust has it.

// startVerification is verify::start: the verification's own loop.
func (a *App) startVerification(context.Context) {}

// advanceVerification is Ci::advance_verification: it registers main's
// verification runs and returns how many it registered; reconcile is the
// minute's pass.
func (a *App) advanceVerification(context.Context, *Repo, bool) (int, error) { return 0, nil }

// advanceNarrowings is Ci::advance_narrowings.
func (a *App) advanceNarrowings(context.Context, *Repo) error { return nil }

// releaseLatestAndNewer is release::latest_and_newer: the commits of repo's
// latest release and newer, whose CI files retention keeps.
func (a *App) releaseLatestAndNewer(*Repo) ([]string, error) { return nil, nil }

// baseFailure is the pull checks' `base_failure` (verify::collection_base_failure):
// main's failure a pull request inherits, nil without one.
func (a *App) baseFailure(context.Context, *Repo, string) (any, error) { return nil, nil }
