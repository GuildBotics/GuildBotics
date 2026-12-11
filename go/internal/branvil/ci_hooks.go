package branvil

import (
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// The places where the queue and the priority classes consult main's
// verification, repair tickets, landing holds and the reuse of results.
// Until those are ported (#638) each answers as a repository without them
// does: nothing is being verified or repaired, nothing is held, and no
// result is reused. #638 replaces the bodies, so every call site stays as
// Rust has it.

// verifyRunning is Rust's verify::running: main's verification of sha is
// in progress.
func verifyRunning(*store.Reader, string, string) (bool, error) { return false, nil }

// verifiedSHA is the commit of repo's main verification record
// (verify::get(..).sha), nil without one.
func verifiedSHA(*store.Reader, string) (*string, error) { return nil, nil }

// latestVerifiedSHA is verify::latest_verified(..).sha.
func latestVerifiedSHA(*store.Reader, string) (*string, error) { return nil, nil }

// reopenVerification is retry_selected's reopening of main's failed
// verification when old is its commit at the tip; it writes the reopened
// verification and reports whether it did.
func reopenVerification(*store.Writer, *Attempt) (bool, error) { return false, nil }

// repairIsRun is repair::is_run.
func repairIsRun(*store.Reader, *Run) (bool, error) { return false, nil }

// repairIsPull is repair::is_pull.
func repairIsPull(*store.Reader, *Pull) (bool, error) { return false, nil }

// repairFailingJobs is repair::failing_jobs: the failures a repair pull
// request inherits from main.
func repairFailingJobs(*store.Reader, string) ([]string, error) { return nil, nil }

// landingHeld is landing::held(..).is_some(): approved work waits while
// main fails.
func landingHeld(*store.Reader, *Repo, *Pull) (bool, error) { return false, nil }

// reusedBasis is queue::reused_basis: how a reused source, nil when a is
// not reused.
func reusedBasis(*store.Reader, *Attempt, *Attempt) (*ci.Basis, error) { return nil, nil }

// reuseOf is scheduled_order's reuse candidate of a queued check
// (reuse_sources, can_reuse and reuse_candidate), nil for none.
func reuseOf(*store.Reader, *Attempt) (*ci.Reuse, error) { return nil, nil }

// finishReuse is finish's check that a may reuse source as reported, and
// the actual run a protected branch then needs (nil when the reuse stands).
func finishReuse(*store.Writer, *Attempt, *Attempt, string, *ci.ResultInfo, string) (*Attempt, error) {
	return nil, errInvalid("The reuse source must be a successful execution of the same tree (or contents of paths), job, network, and image.")
}
