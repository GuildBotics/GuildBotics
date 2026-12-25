package branvil

import (
	"fmt"
	"testing"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

func reuseHead(sha, branch, digest string) Registration {
	r := reg(sha, branch, "test")
	r.Pipeline.Jobs[0].Paths = []string{"src/**"}
	if digest != "" {
		r.Inputs["test"] = digest
	}
	return r
}

func offerReuse(t *testing.T, w *store.Writer, r Registration, at string) *Claimed {
	t.Helper()
	must[bool](t)(Register(w, r, 10, at))
	c := must[*Claimed](t)(claim(w, "r", 60, at))
	if c == nil || c.Attempt.SHA != r.SHA {
		t.Fatalf("did not claim %s: %+v", r.SHA, c)
	}
	return c
}

func endReuse(t *testing.T, w *store.Writer, c *Claimed, conclusion string, source *string, at string) *Attempt {
	t.Helper()
	return must[*Attempt](t)(finish(w, c, conclusion, ci.ResultInfo{ImageDigest: ptr(ciDigest), ReusedFrom: source}, at))
}

func wantReuse(t *testing.T, c *Claimed, source string, basis ci.Basis) {
	t.Helper()
	if c.Reuse == nil || c.Reuse.AttemptID != source || c.Reuse.Basis != basis {
		t.Fatalf("reuse %+v, want %s by %s", c.Reuse, source, basis)
	}
}

func TestReuseOffersOnlyKeptExecutionsOfTheSameJobAndInputs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"other_pull", "protected", "definition", "tmpfs", "ram_workspace", "network",
		"pruned", "reused", "failure", "other_repo", "wrong_inputs", "artifact_identity", "test_report", "retry"} {
		t.Run(name, func(t *testing.T) {
			ciStore(t, func(w *store.Writer) error {
				first, next := reuseHead("h1", "feature", "d1"), reuseHead("h3", "feature", "d1")
				conclusion := "success"
				switch name {
				case "protected":
					first.Branch, first.Protected = "main", true
				case "other_pull":
					first.Branch = "other"
				case "definition":
					next.Pipeline.Jobs[0].Commands = append(next.Pipeline.Jobs[0].Commands, "false")
				case "tmpfs":
					next.Pipeline.Jobs[0].TmpfsMiB = ptr(uint32(2048))
				case "ram_workspace":
					next.Pipeline.Jobs[0].RAMWorkspace = &ci.RAMWorkspace{Paths: []string{"out"}, MaxMiB: 64}
				case "network":
					first.Network = true
				case "failure":
					conclusion = "failure"
				case "wrong_inputs":
					first.Inputs["test"] = "d0"
				case "other_repo":
					first.Repo = "other"
				case "artifact_identity":
					next.Tree = first.Tree
					artifacts := []ci.ArtifactDef{{Name: "client", Paths: []string{"client.exe"}}}
					first.Pipeline.Jobs[0].Artifacts, next.Pipeline.Jobs[0].Artifacts = artifacts, artifacts
				}
				if name == "test_report" {
					report := []ci.ArtifactDef{{Name: "tests", Paths: []string{"junit.xml"}, JUnit: ptr("junit.xml")}}
					first.Pipeline.Jobs[0].Artifacts, next.Pipeline.Jobs[0].Artifacts = report, report
				}
				source := endReuse(t, w, offerReuse(t, w, first, ciT0), conclusion, nil, ciT0)
				if name == "reused" {
					c := offerReuse(t, w, reuseHead("h2", "other", "d1"), ciT1)
					wantReuse(t, c, source.ID, ci.BasisPaths)
					endReuse(t, w, c, "success", &source.ID, ciT1)
				}
				if name == "pruned" || name == "reused" {
					gone := *source
					gone.ArtifactsPruned = true
					if err := putAttempt(w, source, &gone); err != nil {
						return err
					}
				}
				c := offerReuse(t, w, next, ciT2)
				if name == "retry" {
					end := endReuse(t, w, c, "failure", nil, ciT2)
					must[*Attempt](t)(retry(w, end.ID, 10, ciT2))
					c = must[*Claimed](t)(claim(w, "r", 60, ciT2))
				}
				if name == "protected" || name == "other_pull" || name == "test_report" {
					wantReuse(t, c, source.ID, ci.BasisPaths)
					return nil
				}
				if c.Reuse != nil {
					t.Fatalf("unexpected reuse: %+v", c.Reuse)
				}
				if name != "pruned" && name != "reused" {
					_, err := finish(w, c, "success", ci.ResultInfo{ImageDigest: ptr(ciDigest), ReusedFrom: &source.ID}, ciT2)
					if err == nil {
						t.Fatal("accepted incompatible reuse result")
					}
				}
				return nil
			})
		})
	}
}

func TestTreeReuseWhenProtectedOrWithoutPathsOrInputs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"no_inputs", "no_paths", "protected", "verified"} {
		t.Run(name, func(t *testing.T) {
			ciStore(t, func(w *store.Writer) error {
				first, next, same := reuseHead("h1", "feature", "d1"), reuseHead("h2", "feature", "d1"), reuseHead("h3", "feature", "d1")
				same.Tree = next.Tree
				switch name {
				case "no_inputs":
					clear(next.Inputs)
					clear(same.Inputs)
				case "no_paths":
					for _, r := range []*Registration{&first, &next, &same} {
						r.Pipeline.Jobs[0].Paths = []string{}
					}
				case "protected":
					next.Branch, next.Protected = "main", true
					same.Branch, same.Protected = "main", true
				case "verified":
					for _, r := range []*Registration{&first, &next, &same} {
						r.Pipeline.Jobs[0].VerifiedSHA = true
					}
					if err := w.Put(store.CIVerifications, verificationKey("repo_1", ""), &verification{LastVerified: &verifiedCommit{"v1", ciT0}}); err != nil {
						return err
					}
				}
				source := endReuse(t, w, offerReuse(t, w, first, ciT0), "success", nil, ciT0)
				c := offerReuse(t, w, next, ciT1)
				if c.Reuse != nil {
					t.Fatalf("another tree was offered: %+v", c.Reuse)
				}
				if _, err := finish(w, c, "success", ci.ResultInfo{ImageDigest: ptr(ciDigest), ReusedFrom: &source.ID}, ciT1); err == nil {
					t.Fatal("another tree was accepted")
				}
				source = endReuse(t, w, c, "success", nil, ciT1)
				if name == "verified" {
					if c.Attempt.VerifiedSHA == nil || *c.Attempt.VerifiedSHA != "v1" {
						t.Fatalf("verified input: %+v", c.Attempt)
					}
					different := same
					different.SHA, different.Inputs = "h4", map[string]string{"test": "d1"}
					if err := w.Put(store.CIVerifications, verificationKey("repo_1", ""), &verification{LastVerified: &verifiedCommit{"v2", ciT1}}); err != nil {
						return err
					}
					other := offerReuse(t, w, different, ciT2)
					if other.Reuse != nil {
						t.Fatalf("other verified input was reused: %+v", other.Reuse)
					}
					if err := w.Put(store.CIVerifications, verificationKey("repo_1", ""), &verification{LastVerified: &verifiedCommit{"v1", ciT2}}); err != nil {
						return err
					}
				}
				wantReuse(t, offerReuse(t, w, same, ciT2), source.ID, ci.BasisTree)
				return nil
			})
		})
	}
}

func TestReuseWhenProtectionOrRetentionChangesAfterClaim(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"protected_paths", "protected_tree", "source_pruned"} {
		t.Run(name, func(t *testing.T) {
			ciStore(t, func(w *store.Writer) error {
				source := endReuse(t, w, offerReuse(t, w, reuseHead("h1", "feature", "d1"), ciT0), "success", nil, ciT0)
				next := reuseHead("h2", "feature", "d1")
				if name == "protected_tree" {
					next.Tree = ptr("tree-h1")
				}
				c := offerReuse(t, w, next, ciT1)
				wantReuse(t, c, source.ID, ci.BasisPaths)
				if name == "source_pruned" {
					gone := *source
					gone.LogsPruned, gone.ArtifactsPruned = true, true
					if err := putAttempt(w, source, &gone); err != nil {
						return err
					}
				} else {
					next.Branch, next.Protected = "main", true
					must[bool](t)(Register(w, next, 10, ciT1))
				}
				done := endReuse(t, w, c, "success", &source.ID, ciT1)
				switch name {
				case "protected_paths":
					replacement := must[*Claimed](t)(claim(w, "r", 60, ciT2))
					if !done.concluded("cancelled") || done.ReusedFrom != nil || replacement.Attempt.SHA != "h2" ||
						replacement.Attempt.Number != 2 || replacement.Attempt.Seq != done.Seq || !replacement.Attempt.AllowReuse || replacement.Reuse != nil {
						t.Fatalf("promotion left a paths reuse: %+v, next %+v", done, replacement)
					}
				case "protected_tree":
					result := must[Source](t)(sourceOf(&w.Reader, done))
					if !done.concluded("success") || (result.Basis == nil || *result.Basis != ci.BasisTree) {
						t.Fatalf("same-tree reuse failed: %+v %+v", done, result)
					}
				case "source_pruned":
					if !done.concluded("success") {
						t.Fatalf("already claimed reuse failed: %+v", done)
					}
					later := offerReuse(t, w, reuseHead("h3", "feature", "d1"), ciT2)
					if later.Reuse != nil {
						t.Fatalf("pruned source was offered again: %+v", later.Reuse)
					}
				}
				return nil
			})
		})
	}
}

func TestReuseOrdersTheLatestSourceAndEarlierClaimWithinItsClass(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		first := endReuse(t, w, offerReuse(t, w, reuseHead("h1", "feature", "d1"), ciT0), "success", nil, ciT0)
		latest := endReuse(t, w, offerReuse(t, w, reuseHead("h2", "other", "d1"), ciT1), "success", nil, ciT1)
		must[bool](t)(Register(w, reuseHead("older", "older", "d0"), 10, ciT1))
		c := offerReuse(t, w, reuseHead("h3", "feature", "d1"), ciT2)
		wantReuse(t, c, latest.ID, ci.BasisPaths)
		endReuse(t, w, c, "success", &latest.ID, ciT2)
		c = offerReuse(t, w, reuseHead("h4", "feature", "d1"), ciT2)
		wantReuse(t, c, latest.ID, ci.BasisPaths)
		if latest.ID == first.ID {
			t.Fatal("fixture did not execute latest independently")
		}
		return nil
	})
}

func TestMatchingImageClaimsReuseWithoutResourcesAndCanReturnItsPosition(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		source := endReuse(t, w, offerReuse(t, w, sameTree("first"), ciT0), "success", nil, ciT0)
		must[bool](t)(Register(w, sameTree("second"), 10, ciT0))
		runner := claimRunner("r", 16_000)
		claim, wait, err := ClaimImages(w, runner, 60, ciT0, func() ([]ClaimRunner, error) { return nil, nil })
		if err != nil || wait != nil || claim == nil {
			t.Fatalf("claim: %+v %+v %v", claim, wait, err)
		}
		wantReuse(t, claim, source.ID, ci.BasisTree)
		if claim.Attempt.Allocation != nil {
			t.Fatalf("reuse reserved resources: %+v", claim.Attempt.Allocation)
		}
		requeued := must[*Attempt](t)(finish(w, claim, "deferred", ci.ResultInfo{}, ciT1))
		if requeued.Seq != claim.Attempt.Seq || requeued.Status != "queued" || requeued.LeaseHash != nil {
			t.Fatalf("reuse lost position after the image changed: %+v", requeued)
		}
		runner.Images[0].Digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		next, wait, err := ClaimImages(w, runner, 60, ciT1, func() ([]ClaimRunner, error) { return nil, nil })
		if err != nil || wait != nil || next == nil || next.Attempt.ID != requeued.ID || next.Reuse != nil || next.Attempt.Allocation == nil {
			t.Fatalf("new image: %+v %+v %v", next, wait, err)
		}
		return nil
	})
}

func TestOnlyFailedVerificationOfTheCurrentTipReopensAboveCapacity(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"failed", "passed"} {
		for _, tip := range []string{"sha", "new"} {
			t.Run(state+"/"+tip, func(t *testing.T) {
				ciStore(t, func(w *store.Writer) error {
					requireTest(t, w)
					must[bool](t)(Register(w, reg("sha", "main", "lint"), 1, ciT0))
					var last *Attempt
					for i := uint64(0); i <= MaxAutoRetries; i++ {
						last = endReuse(t, w, take(t, w), "failure", nil, ciT1)
					}
					v := verification{SHA: "sha", State: state, StartedAt: ciT0, FinishedAt: ptr(ciT1), FailingSince: ptr("first")}
					key := verificationKey("repo_1", "")
					if err := w.Put(store.CIVerifications, key, &v); err != nil {
						return err
					}
					if err := w.Put(store.Refs, store.Key{}.S("repo_1").S("refs/heads/main"), tip); err != nil {
						return err
					}
					c, err := retry(w, last.ID, 0, ciT2)
					if state == "failed" && tip == "sha" {
						if err != nil || c.Status != "queued" {
							t.Fatalf("current failure retry: %+v %v", c, err)
						}
						v = *must[*verification](t)(verificationOf(&w.Reader, "repo_1", ""))
						if v.State != "running" || deref(v.FailingSince) != "first" || v.FinishedAt != nil {
							t.Fatalf("reopened verification: %+v", v)
						}
					} else {
						if err == nil {
							t.Fatal("another retry exceeded the queue limit")
						}
						must[*Attempt](t)(retry(w, last.ID, 1, ciT2))
						if v := must[*verification](t)(verificationOf(&w.Reader, "repo_1", "")); v.State != state {
							t.Fatalf("other retry reopened verification: %+v", v)
						}
					}
					return nil
				})
			})
		}
	}
}

func TestProbesUseLandingCapacityAndCanSupplyKeptResults(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "feature", false)
		p.enqueue("normal", "feature")
		base := reuseHead("base", "main", "d1")
		job := &base.Pipeline.Jobs[0]
		p.register(base, 10)
		r := &p.w.Reader
		repo := must[*Repo](t)(repoByID(r, "repo_1"))
		if got := must[*Attempt](t)(queueProbe(p.w, repo, "middle", job, 2, ciT0)); got != nil {
			t.Fatalf("probe exceeded admission capacity: %+v", got)
		}
		probe := must[*Attempt](t)(queueProbe(p.w, repo, "base", job, 3, ciT0))
		if got := p.priority(probe).Class; got != ClassLanding {
			t.Fatalf("probe class %d", got)
		}
		c := p.take()
		if c.Attempt.SHA != "base" || c.Attempt.CacheScope != "protected" {
			t.Fatalf("protected claim: %+v", c.Attempt)
		}
		check := p.finish(c, "success")
		c = p.take()
		if c.Attempt.ID != probe.ID || c.Attempt.CacheScope != "probe" || deref(c.Attempt.Inputs) != "d1" || c.Reuse != nil {
			t.Fatalf("probe claim: %+v", c)
		}
		source := endReuse(t, p.w, c, "success", nil, ciT0)
		if current := must[[]Attempt](t)(CurrentAttempts(r, base.Repo, base.SHA, base.Pipeline.Jobs)); len(current) != 1 || current[0].ID != check.ID {
			t.Fatalf("probe replaced checks: %+v", current)
		}
		if _, err := retry(p.w, source.ID, 10, ciT0); err == nil {
			t.Fatal("manual retry accepted a probe")
		}
		if c := p.take(); c.Attempt.SHA != "normal" {
			t.Fatalf("claim after diagnostic: %+v", c)
		}
		newHead := reuseHead("other", "other", "d1")
		wantReuse(t, offerReuse(t, p.w, newHead, ciT1), source.ID, ci.BasisPaths)
		p.enqueue("last", "unwanted")
		standalone := must[*Attempt](t)(queueProbe(p.w, repo, "middle", job, 1, ciT1))
		c = must[*Claimed](t)(claim(p.w, "r", 60, ciT1))
		if c.Attempt.ID != standalone.ID || c.Attempt.Inputs != nil {
			t.Fatalf("standalone probe: %+v", c)
		}
		p.ok(interrupt(p.w, &c.Attempt, "fixture", ciT1))
		c = must[*Claimed](t)(claim(p.w, "r", 60, ciT1))
		if c.Attempt.SHA != "middle" || c.Attempt.Purpose != PurposeProbe || c.Attempt.Seq != standalone.Seq || c.Attempt.CacheScope != "probe" {
			t.Fatalf("requeued probe: %+v", c)
		}
		endReuse(t, p.w, c, "success", nil, ciT1)
		indexed := must[[][]byte](t)(r.PrefixKeys(store.IxCIInputs, idKey(repo.ID)))
		if run := must[*Run](t)(GetRun(r, repo.ID, "middle")); run != nil || len(indexed) != 2 {
			t.Fatalf("standalone probe registered a run or reusable input: %+v %d", run, len(indexed))
		}
	})
}

func TestMainFailureDemotesApprovedWorkAndPromotesItsRepair(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		pull := p.pull(1, "approved", false)
		p.review(1, "reviewer", "approve", "", "approved")
		p.enqueue("approved", "approved")
		r := &p.w.Reader
		repo := must[*Repo](t)(repoByID(r, "repo_1"))
		ticket := &Ticket{Repo: repo.ID, Workspace: repo.Workspace, Number: 42, Title: "Repair", State: "open",
			Author: "branvil", Lane: "ready", Rank: "a", Assignee: &Assignee{"fixer", ciT0},
			Repair: &Repair{Reported: "main", Jobs: []string{"test"}}, CreatedAt: ciT0, UpdatedAt: ciT0, Revision: 1}
		p.ok(writeTicket(p.w, nil, ticket))
		v := &verification{SHA: "main", State: "failed", StartedAt: ciT0, FailingSince: ptr("broken")}
		p.ok(p.w.Put(store.CIVerifications, verificationKey(repo.ID, ""), v))
		p.wantClass("approved", ClassLanding)
		repo.HoldWhileFailing = true
		p.ok(p.w.Put(store.Repos, idKey(repo.ID), repo))
		for _, state := range []string{"failed", "running"} {
			v.State = state
			p.ok(p.w.Put(store.CIVerifications, verificationKey(repo.ID, ""), v))
			p.wantClass("approved", ClassNormal)
		}
		p.changed(pull, func(p *Pull) { p.Tickets = []TicketLink{{URL: "repair", Local: &ItemID{repo.ID, 42}}} })
		p.wantClass("approved", ClassRepair)
		p.changed(pull, func(p *Pull) { p.Tickets = []TicketLink{} })
		v.FailingSince = nil
		p.ok(p.w.Put(store.CIVerifications, verificationKey(repo.ID, ""), v))
		p.wantClass("approved", ClassLanding)
		v.FailingSince = ptr("broken")
		p.ok(p.w.Put(store.CIVerifications, verificationKey(repo.ID, ""), v))
		closed := *ticket
		closed.State = "closed"
		p.ok(writeTicket(p.w, ticket, &closed))
		p.wantClass("approved", ClassLanding)
	})
}

func TestVerificationPromotesOnlyTheFailedJobsRetry(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		p.pull(1, "feature", false)
		p.enqueue("normal", "feature")
		v := verification{SHA: "sha", State: "running", StartedAt: ciT0, LastVerified: &verifiedCommit{"at-registration", ciT0}}
		key := verificationKey("repo_1", "")
		p.ok(p.w.Put(store.CIVerifications, key, &v))
		reg := reg("sha", "main", "test", "slow")
		reg.Pipeline.Jobs[0].VerifiedSHA = true
		p.register(reg, 0)
		v.LastVerified = &verifiedCommit{"at-claim", ciT1}
		p.ok(p.w.Put(store.CIVerifications, key, &v))
		r := &p.w.Reader
		normal := p.take()
		if normal.Attempt.SHA != "normal" {
			t.Fatalf("initial main verification overtook PR: %+v", normal.Attempt)
		}
		c := p.take()
		if c.Attempt.SHA != "sha" || c.Attempt.Job.Name != "test" || deref(c.Attempt.VerifiedSHA) != "at-claim" ||
			p.priority(&c.Attempt).Class != ClassVerify {
			t.Fatalf("main claim: %+v", c.Attempt)
		}
		p.finish(c, "failure")
		attempts := must[[]Attempt](t)(CurrentAttempts(r, reg.Repo, reg.SHA, reg.Pipeline.Jobs))
		for i := range attempts {
			a := &attempts[i]
			if a.Job.Name == "test" {
				if a.Status != "queued" || a.AutoRetry == nil || a.AutoRetry.Number != 1 || p.priority(a).Class != ClassProtected {
					t.Fatalf("main retry: %+v", a)
				}
			} else if p.priority(a).Class != ClassVerify {
				t.Fatalf("another job was promoted: %+v", a)
			}
		}
	})
}

func TestArchivingAbandonsAndCancelsQueuedDiagnosticProbes(t *testing.T) {
	t.Parallel()
	prioTest(t, func(p *prio) {
		p.repo(1)
		repo := must[*Repo](t)(repoByID(&p.w.Reader, "repo_1"))
		job := ciJob("test")
		probe := must[*Attempt](t)(queueProbe(p.w, repo, "base", &job, 10, ciT0))
		n := narrowing{Repo: repo.ID, Base: "base", FailedSHA: "failed", Job: job.Name, Commits: []string{"base", "failed"},
			Results: [][]narrowResult{{}, {}}, Pending: &narrowPending{0, probe.ID}, Conclusion: "running"}
		p.ok(putNarrowing(p.w, &n))
		p.ok(StopArchived(p.w, repo, ciT1))
		got := must[*narrowing](t)(getRecord[narrowing](&p.w.Reader, store.CINarrowings, n.key()))
		attempt := must[*Attempt](t)(GetAttempt(&p.w.Reader, probe.ID))
		if got.Conclusion != "abandoned" || !attempt.concluded("cancelled") ||
			deref(attempt.Details) != "The repository was archived." {
			t.Errorf("narrowing %v, probe %+v", got, attempt)
		}
		if c := must[*Claimed](t)(claim(p.w, "r", 60, ciT1)); c != nil {
			t.Fatalf("archived probe remained claimable: %+v", c)
		}
	})
}

func TestQueuedReuseDoesNotChangeClassesOrDisplaceRAMOnAnotherImage(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		hub := claimRunner("hub", 6144)
		hub.Images[0].Architecture = "arm64"
		hub.Images[0].Digest = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
		source := reg("source", "feature", "rust-clippy")
		must[bool](t)(Register(w, source, 10, ciT0))
		claim, _, err := ClaimImages(w, hub, 60, ciT0, nil)
		if err != nil || claim == nil {
			return fmt.Errorf("could not claim source: %w", err)
		}
		actual := must[*Attempt](t)(finish(w, claim, "success", ci.ResultInfo{ImageDigest: &hub.Images[0].Digest}, ciT0))
		main := reg("main-check", "main", "test", "rust-clippy", "rust-test", "rust-test-branvil")
		main.Tree = source.Tree
		for i := 2; i < len(main.Pipeline.Jobs); i++ {
			main.Pipeline.Jobs[i].Cache = &ci.CacheDef{Paths: []string{"target"}, KeyFiles: []string{}}
			main.Pipeline.Jobs[i].RAMWorkspace = &ci.RAMWorkspace{Paths: []string{"target"}, MaxMiB: 3072}
		}
		must[bool](t)(Register(w, main, 10, ciT0))
		for _, c := range [][2]string{{"windows", "rust-test"}, {"linux", "rust-test-branvil"}, {"other", "test"}} {
			claim, wait, err := ClaimImages(w, claimRunner(c[0], 8192), 60, ciT0, func() ([]ClaimRunner, error) { return []ClaimRunner{hub}, nil })
			if err != nil || wait != nil || claim == nil || claim.Attempt.Job.Name != c[1] ||
				claim.Reuse != nil || claim.Attempt.Allocation == nil {
				return fmt.Errorf("runner %s did not claim %s in RAM: %v", c[0], c[1], err)
			}
		}
		hub.Machine.AvailableMemoryMiB = 0
		claim, wait, err := ClaimImages(w, hub, 60, ciT0, nil)
		if err != nil || wait != nil || claim == nil || claim.Attempt.Job.Name != "rust-clippy" || claim.Attempt.Allocation != nil {
			return fmt.Errorf("hub did not claim the compatible result for reuse: %v", err)
		}
		wantReuse(t, claim, actual.ID, ci.BasisTree)
		return nil
	})
}
