---
name: update-dependencies
description: Update AI CLI tools, Node.js, the default image, uv and development image pins, check Debian security updates, resolve dependency alerts, check licenses and the terms of services, and open a PR without real-device validation.
---

# Updating the dependencies: AI CLI tools, snapshot pins, and dependency alerts

Invoke with `$update-dependencies` or "依存を更新して" for both parts, or name
one part ("AI CLIツールを更新して", "依存アラートを解消して") to do only that. Every run also
checks the licenses and the terms, as [section 7](#7-check-the-licenses-and-the-terms) says. Check the official releases and the open
dependency alerts, update the pins and the locks, run the non-device quality
checks, and create a PR without asking for confirmation. Invoking this
update workflow includes committing and pushing its branch and creating or
updating its PR. Do not merge it; real-device checks, if any, happen after the
merge.

GuildBotics pins its provisioned tools in `CliAgentProvision` in
`guildbotics/intelligences/cli_agents.py`, and the Node.js that Codex and Claude
Code run on in `node_version` and `node_sha256` in
`guildbotics/templates/environment/recipe.json`. The Go snapshot recipe in
`go/internal/environment/recipe.go` reads that file and
`guildbotics/templates/environment/cli_provision.json`. The snapshot installs
the pinned Node.js over the base image's version. Its own libraries are locked in `uv.lock` (exported to
`guildbotics/templates/environment/requirements.txt` for the snapshot), `go.sum`, and
`package-lock.json`, and the code
host reports the vulnerable ones as dependency alerts. This workflow updates
the pins and the locks; it does not establish that the new releases work on a
real device.

## Scope

- **By default, do both parts: update every AI CLI tool, Node.js, the default
  image, uv and development image pins, check the running environment and the
  distribution client build image for security updates, and resolve every open dependency alert.** Do only what the user
  names when they name a part (some tools, Node.js, the default image, uv, development image, or
  the dependency alerts). "Latest" is what the tool's own default install gives: the npm
  `latest` dist-tag, Grok Build's `stable` channel.
  Never a prerelease, alpha, or `next` tag. For Node.js it is the newest
  release of the pinned major; moving to another major is a human decision.
- Fetch current versions and alerts on every run. Decide what is needed
  against the remote default branch, which is what ships: a pin or a fix that
  only the update branch has still needs this run's PR. Finish without file
  changes or a PR only when the default branch already has the latest
  releases and every fix that can be made.
- One PR for the whole update, separate from any other change. Use the
  fixed head branch `codex/update-dependencies` and the remote default branch
  as base. Reuse an open PR with that head and base, preserving human
  verification commits and others' changes. Do not infer ownership from titles
  or dates, or create a duplicate PR.
- A tool whose release cannot be retrieved, or whose update cannot pass the
  non-device checks, stays on its current pin; an alert that cannot be
  resolved ([section 3](#3-resolve-the-dependency-alerts)) stays open. Explain
  each and update the others. Unperformed real-device checks do not prevent an
  update or PR.
- A version whose license or terms could not be confirmed is held the same way.
  It does not hold the other updates or the alerts.
- Do not build snapshots, start microVMs, run provider CLIs or real-device
  contract/smoke tests, or use saved provider logins. Do not request approval
  or wait for someone to perform these checks.
- If a human later requests real-device checks on the update PR, use the
  [verify-ai-cli-tools skill](../verify-ai-cli-tools/SKILL.md); do not invoke
  it as part of this unattended workflow.
- Not touched: the Python and TypeScript sources (`guildbotics/`,
  `desktop/src`) beyond what
  [section 2](#2-update-what-depends-on-the-version) allows for a tool
  (`guildbotics/templates/environment/requirements.txt` is not a source but the lock's
  export), and workspace image declarations.
  The tools and their Node.js are installed inside the
  snapshot by npm or an install script. They are independent of the repository's
  dependency management and the base image. Libraries change through
  their manifests and locks.

## 1. Isolate the update and find the latest versions

Work in a dedicated worktree or checkout on `codex/update-dependencies`.
For an open update PR, continue its branch, first merging the current remote
default branch into it, so that what it compares and changes starts from
today's default branch (a fix merged there since makes an alert nothing to do
instead of a conflict); if no open PR exists, base the new update on the
current remote default branch. A branch without an open PR, such as one left by
a PR closed without a merge or one with only records of section 7, is
continued the same way when it holds only earlier runs of this workflow; a new
PR then carries its changes (section 5). When it holds anything else, stop and
report it (the member cannot force-push to replace it). Keep a checkout a running GuildBotics server runs from
unchanged: those processes can rebuild snapshots from its pins after restart.

| Tool | Latest | Pin (`cli_agents.py` unless noted) |
| --- | --- | --- |
| Codex | `npm view @openai/codex dist-tags.latest` | `package="@openai/codex@<v>"` |
| Claude Code | `npm view @anthropic-ai/claude-code dist-tags.latest` | `package="@anthropic-ai/claude-code@<v>"` |
| Grok Build | `curl -fsSL https://x.ai/cli/stable` | `bash -s <v>` in `install` |
| Node.js | the release index below | `node_version` and both `node_sha256` in `guildbotics/templates/environment/recipe.json` |
| Default image | Official Node tags below | `image` in the same recipe |
| uv | `info.version` from `https://pypi.org/pypi/uv/json` | `uv_version` in the same recipe |

Node.js lists its releases newest first. Take the first one of the pinned
major `<m>`, then the digests of its two Linux archives: `linux-x64`'s goes
to `x86_64`, `linux-arm64`'s to `aarch64`.

```bash
curl -fsSL https://nodejs.org/dist/index.json \
  | python3 -c 'import json, sys; print(next(r["version"][1:] for r in json.load(sys.stdin) if r["version"].startswith(f"v{sys.argv[1]}.")))' <m>
curl -fsSL "https://nodejs.org/dist/v<v>/SHASUMS256.txt" | grep -E 'node-v<v>-linux-(x64|arm64)\.tar\.gz$'
```

Check the default image even if Node.js did not change. Use the adopted
`node_version` to form `node:<node_version>-bookworm`. Look for the exact tag
after `node:` in the comma-separated `Tags:` fields of
`https://raw.githubusercontent.com/docker-library/official-images/master/library/node`.
If absent or unverifiable, keep the image and report the missing tag or lookup
failure. Only a human may change the Debian series.

For uv, check the release notes from the current pin through the latest stable
release at `https://github.com/astral-sh/uv/releases`. Compare breaking changes
with the actual `uv venv` and `uv pip install` calls in
`go/internal/environment/recipe.go`. If a change affects either call or the
notes cannot be checked, keep `uv_version` and report why.

For the development image, include these changes to
`docker/agent-environment/Dockerfile` in the same PR, even if only the
Dockerfile is behind:

- Use `node:<node_version>-bookworm-slim` for `FROM`. Verify this exact tag
  separately in the official list above. If unavailable, hold the development
  image pin and report why. Keep the default image on the full variant.
- Match `UV_VERSION` to the adopted recipe's `uv_version`. Check uv's
  release notes against the Dockerfile's Python
  installation commands too.
- Take `LYCHEE_VERSION` from the latest stable release at
  `https://github.com/lycheeverse/lychee/releases/latest`, stripping
  `lychee-v`. Check that the release provides both
  `lychee-{x86_64,aarch64}-unknown-linux-musl.tar.gz` archives.
  Keep the pin and report why if the release or assets cannot be verified.

Report any newer stable Go patch in the `go.mod` series, even when there is no
PR. Compare numeric patch versions in `https://go.dev/dl/?mode=json` (or the
`goX.Y.Z.linux-amd64` suffixes in `https://proxy.golang.org/golang.org/toolchain/@v/list`).
Leave Go toolchain updates to a human who can coordinate `go.mod`,
`go/internal/hubcli/clients.go` and the development image. If a module update
would raise the Go version, leave that alert open and report it.

Grok Build's installer (`https://x.ai/cli/install.sh`) reads the same
`stable` pointer when no version is given.

### Check the running development image

Even when no pins changed, run this inside the member's isolated environment.
Use fresh indexes for the simulation. Do not install packages in the running VM.
By default, `apt` follows DNS SRV records to a CDN host outside the workspace's
allowlist, so turn them off. The check then needs only `deb.debian.org` allowed.

```bash
export LC_ALL=C
dpkg --print-architecture
apt-get -o Acquire::EnableSrvRecords=false update --error-on=any && apt-get -s upgrade
```

Confirm the refresh included `bookworm-security`. Read the complete simulation
and count distinct package names (second field of `Inst` lines) whose **new**
version lists `Debian-Security` or `bookworm-security` as a source. If either
command fails, the security index is missing or the output is incomplete or
unreadable, report the failed check and reason, never zero. Continue the other
updates.

Report the architecture, count and package names even without a PR. For a
failed check, include the failure in the report even if nothing else changed.
If security updates are pending or the Dockerfile changed, include the manual
steps: after merging any changes, schedule a break in member work, run
`scripts/build-agent-environment-image.sh` on the Hub to build, load and
declare the images, load the matching archives on other devices, then repeat
the check in a fresh environment to confirm zero pending security updates.
Never rebuild or declare images during the unattended run.

### Check the distribution client build image

Run `scripts/check-client-image.sh` on the default branch even when no pin
changed. It checks the inventories in `records/client-image/` with APT and
dpkg against today's signed, unexpired Debian security index on deb.debian.org.
It needs no Docker or snapshot access and does not update the Hub.

When changing the pinned image or embedded recipe, run
`scripts/check-client-image.sh --generate` in an isolated Docker environment
with Python 3.11+, Linux amd64 and arm64 (native or emulated), Docker Hub
and snapshot.debian.org access. Never mount a host socket in a member VM.
This runs the Hub recipe before recording every installed Debian binary,
including MinGW, the arm64 cross toolchain and pinned fixes. Review both TSV
diffs in the same PR. Run `scripts/check-client-image.sh --verify` offline
as CI does, then repeat the daily check.

Report each platform separately, including zero, the image digest, count,
package names, installed and candidate versions and proposed fix. On failure
report the platform, failed stage and diagnostic, including missing Docker,
emulation, index, signature or digest. Keep any successful platform. Missing
or incomplete output is never zero. These are build dependencies, not
evidence that the clients contain them.

Propose a same-Go, same-Debian digest refresh or a newer signed compiler
snapshot with its InRelease SHA256. For remaining fixes, pin a dated
debian-security snapshot, exact binary versions and SHA256 for each architecture
from its authenticated Packages index. Keep signature checks and limit any
expiry exception to that historical source. Do not install a source-package
name from an SBOM. Retire redundant pins when the base catches up.

Include a change in the update PR only after rechecking both architectures
and showing the before/after difference. Build Linux and Windows with
`scripts/build-client.sh` in the proposed environment, run
`go run ./go/cmd/client-licenses check BINARY` on each, compare Linux
`readelf --version-info` requirements, and review sections 6 and 7. Hold
unverified changes and report what remains. Leave toolchain or Debian series
changes to a human. After merge the Hub uses the new recipe for the next
client build. No running Hub changes are part of this check.

## 2. Update what depends on the version

Mirror recipe changes in `records/golden/snapshot_recipe.json`, including the
image reference and uv download URL. Check the scripts, then update each
`names[].expected` for its `held` value using the names reported by
`TestRecipeMatchesTheFrozenPythonScriptsAndDigest` and rerun the test.

After changing a pin in `CliAgentProvision`, regenerate the catalog that the
Go recipe consumes and check it against the Python declarations:

```sh
uv run --no-sync python scripts/generate-environment-catalog.py
uv run --no-sync python scripts/generate-environment-catalog.py --check
```

The terms shown before a tool is chosen are judged for one release, in
`guildbotics/templates/locales/intelligences/cli_terms.json`. After raising a
tool's pin, read the license in the new release and the pages in the tool's
`sources`. If nothing a judgment rests on changed, set the tool's `version` and
`checked`. If something changed or a page cannot be read, leave both as they are,
keep the old pin, since `licenses.py check` fails for a pin the terms were not
checked for, and report which judgment needs a human decision.

People select a tool under these terms, so they are asked to select it again when
a judgment (`status`, `offer`) or the tool's `revision` changes. Raise
`revision` by one only when the contract, charges, data sent or restrictions a
person agreed to changed without changing a judgment, and never for a new
release alone.

Find every mention with these two searches. Together they cover the full
version, the minor-only form (`Codex 0.153`), descriptions measured on a past
version, and the documented baselines:

```bash
# A tool name next to a version, anywhere in the repository
git grep -nIiE '(codex|claude[- ]code|grok( build)?)[^0-9(=_]{0,24}[ @/]v?[0-9]+\.[0-9]+(\.[0-9]+)?([^0-9a-z]|$)' \
  -- . ':!.agents/skills/update-dependencies'
# Every full version, and every version-named fixture, in the files that describe the tools
git grep -nIE '(^|[^0-9.])[0-9]+\.[0-9]+\.[0-9]+([^0-9.]|$)|_[0-9]+_[0-9]+_[0-9]+\.json' \
  -- guildbotics/intelligences/cli_agents.py guildbotics/guest \
     guildbotics/templates/environment go/internal/environment \
     guildbotics/templates/intelligences/cli_agents tests/guildbotics/guest
```

The catalog contains generated copies of the pins. The `node:` lines name a
base image. Treat test fixtures and historical observations according to what
each hit claims.

Treat each hit by what it claims:

- **The pin, or a claim about the pinned version** ("pins", "固定しており"):
  set it to the new pin. If the same sentence claims it was verified, split
  the pin from the historical verification and keep that verification on
  the version actually tested.
- **An observation of one version** ("measured / observed on", "実測", a
  version-named fixture, "Verified against", "verified baselines",
  "動作確認済みの基準バージョン", a comment quoting a tool's output): leave
  it on the observed version. Do not rename fixtures or advance a measured
  range to an untested release.
- **A version requirement of the tool** ("before 2.1.246", "1.1.11 以降", "the
  1.0.83 server had no `account.getQuota`"): leave it.
- **Never leave a description measured on a version newer than the pin.** The
  product runs the pin, so such a description says nothing about it. Raising
  every tool to its latest normally removes the case. If a tool must stay on
  an older pin, qualify the observation as outside that pin's verified behavior.

Also check by hand:

- The limitations the adapters and their comments attribute to a tool's
  version (no `usage_update`, no context size, failures reported as prose, an
  unverified capability): read the official release notes for relevant
  changes. Attribute new behavior to those notes; keep the previous measured
  limitation and make clear that its behavior on the new pin is unverified.
- `guildbotics/templates/intelligences/cli_agents/*/default.yml`: choices read
  from a tool's own answer (Grok's effort levels, from ACP) stay
  unchanged unless official release information establishes a necessary change.
- Codex: `docker/agent-environment/Dockerfile` removes the image's bubblewrap
  because Debian's 0.8.0 could not exec Codex's helper, and
  `guest/codex.py` says so. Preserve this configuration; this workflow
  does not test the new Codex release's bundled helper.

Make adapter or template changes only when supported by official release
information or a reproducible non-device test. Do not invent protocol changes
or weaken the credential boundary to make a bump pass.

## 3. Resolve the dependency alerts

Read every open alert of the repository, following `continuation` with the
same parameters until it is `null`:

```bash
guildbotics member repo-info read --person <person> --resource dependency_alerts \
  --subject GuildBotics/GuildBotics --params '{"state":"open","page_size":100}' \
  [--continuation <value>]
```

A failed read is a failure, never zero alerts: report it, leave the locks
alone, and go on with the tools. Dismissed alerts are a human decision and are
not touched.

Each alert names in `manifest_path` a lock, or a manifest that declares the
package directly (`pyproject.toml`, `go.mod`), and the
`package`, the `affected_versions` range, and the `patched_version`. An alert on
a manifest is one fix with the alert of the same advisory on its lock: judge
and report the two together. When the lock's alert of that advisory is not
among the open alerts (the lock already holds the fix), judge the manifest's
alert alone.

A lock can hold several versions of one package, and manifests can declare it
in several requirements, each stating one version, its lower bound (`"1.2.0"`,
`^1.2.0` and `>=1.2.0,<2` state 1.2.0). Work per locked version and per
requirement, each with its own target:

- Match each alert of the package, on the lock or on a manifest it locks, to
  the locked versions and the stated versions within its `affected_versions`.
  Each matched one takes the highest `patched_version` among the alerts that
  match it.
- A requirement also takes the target of the locked version it resolves to,
  when it has no target of its own or that one is higher.
- A locked version or requirement without a target is left alone.

An alert concerns the locked versions and requirements it matches, and the
requirements that resolve to a locked version it matches. A lock that already
holds the fix gives no locked version a target, while a requirement that still
states an affected version keeps one.

First look at the remote default branch: an alert none of whose concerned
locked versions and requirements there has a target is fixed where it ships;
the code host has not re-evaluated it yet. Otherwise look at the update
branch: when none of them has a target there and each locked version is in
the same major as the one it replaced (an earlier run raised them), this
run's PR carries the
fix, and the report says it awaits that PR's merge (and, for a repository that
follows an upstream host, its publishing there). Otherwise raise each locked
version and requirement that has a target to exactly its target, and leave
the others as they are:

| `manifest_path` | Raise it with |
| --- | --- |
| `uv.lock`, `guildbotics/templates/environment/requirements.txt`, `pyproject.toml` | First raise the lower bound of each requirement in `pyproject.toml` that has a target to its target, keeping its other clauses, so that the manifest states the fix. Then, when a locked version has a target, `uv lock --upgrade-package '<package>==<target>'` (without the version, uv may raise it past the fix, across a major); otherwise `uv lock`, which records the requirement and keeps the locked version (`--upgrade-package` would move it down to the target). See who requires it with `uv tree --frozen --universal --invert --package <package>` (without `--universal` it shows only this machine's platform, and misses a package such as `brotlicffi` that only another Python implementation installs). Then export the snapshot's list again (both manifests are one fix) |
| `go.sum`, `go.mod` | Run `go get <module>@<target>` and `go mod tidy`. Check the selected module versions and any indirect changes. |
| `package-lock.json` | At the repository root: a transitive dependency with `npm update <package>` (`npm install <package>` would add it to `package.json` as a direct dependency); a direct one with `npm install <package>@^<target> --workspace <workspace>` for each requirement that has a target (update every workspace that declares it), which also raises its range in `package.json`. npm cannot pick the target of a transitive dependency: `npm update` takes the newest version the requirers' ranges admit, which can be a later major (a `*` or `>=1 <3` range), so the check below decides |

```bash
uv export --frozen --no-dev --no-emit-project --no-header --no-annotate \
  --no-hashes \
  -o guildbotics/templates/environment/requirements.txt
```

This is the export `tests/test_environment_requirements.py` checks.

Then read every version of the package the lock now holds (`go list -m all`, `uv tree --frozen --universal --package <package>`,
`npm ls <package> --all`, or the lock entries) and compare each with the one it replaced, and read each requirement of it in the
manifests. An alert is resolved only
when each locked version it concerns is now at or above its target and in the
same major as before (for a `0.x` version, the same minor), each requirement it
concerns states its target or above, and no other locked version of the
package moved to another major: moving to another major is a human
decision, whichever version the tool picked. A command that ran is not a fix:
uv and npm succeed without changing anything when what requires the package
does not admit the target, and `npm update` succeeds when it moves
past the major. Decide on the final lock, after every alert of that lock has
been raised.

Leave an alert open and report why when:

- it has no `patched_version`;
- its final locked versions or requirements are not resolved as above: a target is in
  another major, the packages that require it do not admit it, a direct
  dependency's range in `go.mod`, `pyproject.toml` or `package.json` has an upper bound
  that excludes it, or the tool picked a version in another major;
- reaching it needs changes beyond the manifests and locks, or the non-device
  checks fail with it;
- its `manifest_path` is not one of the above.

To leave a raised package open again, restore the lock, every manifest this
run changed for that package, and for
`uv.lock` the exported `requirements.txt` from the update branch, then raise
the other alerts of that lock and of the manifests it locks again.

After the npm changes, read `npm audit` in `desktop` to confirm that the raised
packages are no longer reported. It exits non-zero while any finding remains,
including the alerts left open; its exit status is not a check result.

## 4. Non-device quality checks

- Use Python 3.15. After changing `uv.lock`, run
  `uv sync --extra test --extra dev` so that the checks use the new lock;
  otherwise use the repository's existing dependencies. Run these checks:

```bash
uv run --no-sync ruff format --check guildbotics tests
uv run --no-sync ruff check guildbotics
uv run --no-sync mypy guildbotics
uv run --no-sync pylint guildbotics
uv run --no-sync python -m pytest tests/guildbotics/intelligences -m 'not real_device'
```

When a tool pin, `recipe.json`, or `uv.lock` changes, check the Go snapshot
recipe without building a real snapshot:

```bash
go test -count=1 ./go/internal/environment/...
uv run --no-sync python -m pytest tests/test_environment_requirements.py tests/scripts/test_script_catalogs.py
```

When `go.sum` or a `go.mod` changes, run the workspace checks:

```sh
go mod tidy -diff
go vet ./go/... .
go test -race -count=1 ./go/... .
```

The client shows the notices of what it contains, from
`go/internal/licenses`. When a Go module or Go itself changes, update them as
[section 6](#6-update-the-clients-third-party-notices) says; `go test` and the
client builds in CI fail otherwise.

When `uv.lock` changed, also run `uv run --no-sync lint-imports` and the whole
suite, `uv run --no-sync python -m pytest tests/ -n auto -m 'not real_device'`:
a library is used throughout the code. When `package-lock.json`
changed, run `npm ci` and `npm run quality --workspace desktop` at the root.
Keep the locked `@playwright/test` version aligned with
`PLAYWRIGHT_VERSION` in `docker/agent-environment/Dockerfile`; this saves a
download. After `npm ci`, the desktop E2E workflow runs
`npm run e2e:install -- --only-shell` in `desktop/` to reuse a matching
Chromium or fetch the version the lock requires.

After any change of a pin or a lock, also run the license check of
[section 7](#7-check-the-licenses-and-the-terms) on the final patch.

Do not enable real-device opt-ins. The marker expression excludes every
real-device test. Add non-device regression tests for any adapter behavior
changed in this update.

Fix failures caused by this update, or restore the affected tool's pin or
leave the affected alert open (section 3) with the associated changes, then
rerun the affected checks
on the final patch. Follow
AGENTS.md when diagnosing pre-existing failures: before writing an Issue draft,
search the same tracker using
`member ticket read --resource tracker_tickets --subject <tracker>
--params '{"text":"<terms>","state":"all"}'`. Search with a few short term
sets (component or command plus symptom), including synonyms and
English/Japanese variants, rather than one long phrase: `text` requires all
terms to match. Follow every continuation with identical conditions for each
term set.
A failed or incomplete search is not no matches. If an open ticket covers the
issue, comment there with the new findings and report its URL instead of a
draft. If only a closed ticket matches, do not reopen or comment on it;
reference it in Related in a complete new draft. If no open match was found
and the search fails or is incomplete, still present the complete draft,
stating the conditions tried and that duplicates could not be ruled out;
reference any closed match in Related. If a completed search finds no match,
prepare the draft as before. Put any needed complete draft in the PR or final report,
without publishing an Issue or waiting for a reply. Only for the terms does the
owner let a daily run [file tickets](#file-and-follow-the-tickets) itself.
If checks cannot run in the available environment, preserve the patch and
record the exact unperformed checks and reason in the PR.

## 5. Create the PR and report

Commit and push only this update's changes and create or update its PR.
Do not stop at a local diff or ask permission to push or create the PR. An
update branch that holds pins or fixes the default branch lacks always ends
with an open PR, also when this run committed nothing: `member pr create`
returns the open PR of that head and base, or opens one (after a PR closed
without a merge, say so in the body). If the default branch already has
everything, finish with the reasons and no PR. If the code host is
unavailable, keep the local changes and report the specific blocker.

The body lists old, latest and adopted versions for tools, snapshot and Dockerfile pins with official
sources; each alert resolved (number, package, `manifest_path`, and the old and new version of each locked version and requirement raised),
awaiting this PR's merge or the code host's re-evaluation, or left open with
its reason; the non-device checks
and their results; held pins and their reasons; historical observations left
unchanged; and release-note changes needing attention. When a tool's pin
changed, explicitly state: **Real-device validation and snapshot build were
not performed, as intended for this unattended workflow.** They are not a
pending task or a condition for creating this PR. Do not call the new pins
"verified" on the strength of unit tests.
Immediately after the unverified statement, add: **For optional real-device
verification during review, request `$verify-ai-cli-tools` on this PR.**

After the merge, each device's snapshot turns `stale` when a tool pin, `recipe.json`, or
`requirements.txt` changed: a running service rebuilds it once it runs the new
code, and `guildbotics environment build` rebuilds it by hand. The code host
re-evaluates the alerts on the merged locks; the next run reads what is still
open.

Include both image checks and any rebuild steps in the report.
Report the version comparison, the alerts resolved, awaiting, and left open,
check results, held tools, and PR link, and what section 7 asks for. When
nothing needs updating or attention, do not send a notification if the runner
supports silent completion. A page that changed, a page or a package that could
not be read and a check that is due need attention, also without an update. What
is only known and waiting, as in the last report, does not, unless section 7
asks to tell the owner.

## 6. Update the client's third-party notices

`guildbotics licenses` prints the notices embedded from
`go/internal/licenses`: `components.json` lists the parts of each system's
client with their version, source, license and texts, and `texts/` holds the
texts. After a change of a Go module or of Go, run:

```sh
go run ./go/cmd/client-licenses update
git diff --stat -- go/internal/licenses
```

It keeps the reviewed license of a component whose declared license and texts
are unchanged, and leaves `license` blank where a review is needed. Go modules
declare no license, so any changed text needs one. For each blank entry, and
each whose terms `check` does not find, read
its texts and set `license` to the SPDX expression the client is distributed
under. The expression must be a key of `licenses`, whose value says why its
conditions are met, and `check` looks for the terms of each part in the texts of
the component: `go/cmd/client-licenses/terms.go` has a phrase of each. If the
package offers a choice but has the text of one license only, set `license` to
that one; `declared` keeps the choice. Add a key only after confirming that redistribution in the
client is permitted, that the notice text is enough to meet the conditions, and
whether source must be offered. If this cannot be established, do not
distribute the component: leave the alert or the update open and report it.
A text is kept under the hash of its content, so do not edit one in place.
`omitted` names the files left out of the notices, such as the text of an
alternative license that was not chosen, each with its reason.

The microsandbox SDK embeds a native library with Rust crates in it, which the
Go modules do not show. A changed SDK version also needs its source:

```sh
git clone --depth 1 --branch v<v> https://github.com/superradcompany/microsandbox <source>
cd <source>
cargo vendor --locked --versioned-dirs vendor-crates >> .cargo/config.toml
cd -
go run ./go/cmd/client-licenses update <source>
```

The texts must be those of the package of the listed version, not of another
version or of the default branch: `ring` changed its license files between
releases. A package can also lack a notice that only the root of its repository
has, such as `THIRD-PARTY` of `msb_krun`: compare the two, and keep such a text
in the entry.

`cargo vendor` downloads from `index.crates.io` and `static.crates.io`. Where
they cannot be reached, compare with a copy of the package whose recorded
checksum is that of `Cargo.lock`, such as the bundles in the releases of
`gentoo-crate-dist` on GitHub. Set `license` to `""`, which fails the
check, until the texts of the listed version were seen. If there is no such copy
either, leave the SDK on its version and report it.

Then review the `other` components by hand, as nothing generates them: the Rust
standard library of the compiler that built the library, the C runtimes, and
the data embedded in GuildBotics. `marks` are the compiler versions found in
the client.

Build a client and compare it with the notices. CI does this for every system
and keeps the report as the job's `licenses-<system>` artifact:

```sh
scripts/build-client.sh linux target/client/linux
go run ./go/cmd/client-licenses check target/client/linux
```

## 7. Check the licenses and the terms

`records/licenses` holds what was reviewed: `packages.json` every third-party
package and file, with the license it is used under, and every file that names a
download or a service, with the topic it belongs to. `conditions.json` holds the
topics, which are the terms that GuildBotics is used under, with the code each
judgment rests on, and the pages of the services. CI runs `check` on every PR
and keeps its report as the `licenses` artifact. When it fails on another PR,
use the part on [reviewing](#review-what-the-check-found) alone.

What people read before they choose is in `cli_terms.json`, for the screens and
the CLI, and in `service_terms.json`, for the screens, both under
`guildbotics/templates/locales/intelligences`. A topic says in `told` why its
text tells something, and in `omitted` why it does not and until when. The topic
`guidance` holds the premise of all of them.

### Every run

Check the default branch itself first, also on a day without an update and in a
run that named one part, and then what the update would adopt:

1. In a detached worktree of the current remote default branch, install and build
   it as [below](#review-what-the-check-found) and run `check` and `terms`. They
   say what is in use now. `terms` reads the pages and compares the dates; it
   needs no installed packages.
2. In the update checkout, once its changes are final, run both again. `terms`
   there knows what earlier runs recorded: what it calls known and waiting is not
   new, whatever step 1 says. If this checkout differs from the default branch
   only in `records/licenses`, `terms` is enough.

```sh
uv run --no-project --python 3.15 scripts/licenses.py terms
```

`terms` does not follow the links of `README.md` and `README.ja.md`. Open those
that lead outside in every run, and treat one that fails like a page, recorded
in the topic `guidance`.

A problem of step 1 concerns a version in use: say what it affects and what to
do until it is solved, and do not hide it behind an update that is not merged.
Go through each line `terms` prints:

- **Dead**, or a **section is gone**: a link that people open leads nowhere, or
  only to the top of its page. Find where the provider moved the text, and check
  that the new place says the same before you link it in both languages. If it is
  nowhere, the ground of a text or a judgment is lost: judge it
  [again](#judge-a-change-of-the-terms). Do not drop the link or name another
  document only to make the check pass.
- **Leads elsewhere**: open the link and see that it still shows the document it
  names. Then accept where it leads with `update <url>`, which accepts its text
  too: while that changed or waits for a decision, write only `leads` by hand.
- **Changed**: read the page and [judge](#judge-a-change-of-the-terms) what
  changed. If no judgment rests on it, accept it with `update <url>`, which
  prints what it read: it has to be the `reads` of this line, or the page changed
  again. Otherwise it needs a human decision.
- **Could not be read**: try once more. Then report it as not checked, never as
  unchanged, with the error and the command to try again. The first time, record
  the failure as `pending` with `until` tomorrow and without a ticket: it waits
  for the next run, not for a person. A page that already waits for a decision
  keeps its `pending`: add the failure and its date to the `note`, and leave the
  `hash`, so that the failure comes back until the page can be read. A line that
  is `Known` for a failure of an earlier day, and fails again when you try once
  more, needs a [ticket](#file-and-follow-the-tickets).
- **Due**: a person has to check it. Do not open the page: its owner restricts
  automated access. Tell the person the question after the date, which for a
  page is its `ask`, and note who answered what in the report. For a topic,
  answer its `recheck` question as far as the repository and the pages allow, and
  name what only a person can see, such as a contract or a machine. Only that
  person's answer moves `due`; then accept the topic with `update <topic>`. Only
  a page with `"fetch": true` is read automatically. Set it only when the site's
  terms permit that, and give any other page a `due`.
- **Undecided**: a topic, or a page that a person reads, whose decision ran out of
  time or past its deadline.
- **As reviewed again**: a page that could not be read, or had changed, is as it
  was. Say so on its ticket, if it has one, and take `pending` out, or move it
  to the topic while its question stays open.
- **Known, and waiting**, and **tickets to follow**: already reported, so they
  need no message of their own. Read each ticket all the same, as
  [below](#follow-them-to-the-end).

For what is not settled in this run, [file or continue a
ticket](#file-and-follow-the-tickets). Say in the report which topic, version and
route it concerns, what changed, and what to do until the decision: hold the
update, or for a version in use, which route to stop using. Once the ticket
stands, record it, so that the next runs follow it instead of reporting it as new:

```json
"pending": {"hash": "<of the page now>", "since": "<today>", "until": "<two weeks later at most>", "deadline": "<last day for the decision>", "note": "<ticket, and what is asked>"}
```

It goes into the entry of the page or the topic. `hash` is what `terms` calls
`Its hash`, or else what it says the page reads; a topic and a page that a
person reads have none. `deadline`, which leaves time for the
[work](#file-and-follow-the-tickets) after it, is needed only when there is one,
and `until` is not later than it. Another change of the page, the `until` date
and the `deadline` bring it back, and so does an `until` more than two weeks
ahead. Do not move a `deadline` to keep it quiet. Remove `pending` when the
decision is applied. Name the ticket also in `open` of its topic, or of
`guidance` when no topic has the page, as `#<number>` with `, ` between two.
`open` stays until the work is done.

Commit these records to the update branch and push it. They alone need no PR:
the next one carries them, also with a ground added to a `judgment` that decides
the same as before. A human decision that changes a `judgment`, `cli_terms.json`
or the code needs one now.

### Judge a change of the terms

A changed page is neither a violation nor a permission, and a page that could
not be read is neither the same nor changed. For each change:

1. Read what is there first, every time: the topic with its `judgment`, `told`
   and `omitted`, the topic `guidance`, the routes in `cli_terms.json`, and the
   texts of the version you update. An older text or ticket is no reference. If
   you cannot read them, nothing is decided: the page stays unchecked.
2. Compare what the page says with that record, and with an earlier text where the
   provider shows one. The record keeps no text of a page, only its hash, so do not
   claim words it had before. Look at the date they take effect, who the
   parties are, and for whom, which plan, region, condition, exception and
   purpose they hold. Keep apart the contract, the provider's documents and
   examples, our own judgment, and what is only assumed. A condition of another
   product or of another way to sign in does not carry over.
3. Hold them against the version in use: who installs, runs, contracts and signs
   in, who starts a run, which data goes to whom and stays where, and who pays.
   Do not assume a service for others, a resale or runs by third parties. If the
   premise in `guidance` does not hold any more, judge every topic again.
4. Sort what follows: what the code has to keep, what a person has to know before
   choosing, what belongs to the moment of an action, and what only the record
   keeps. Ask what the person can decide, what harm they would suffer without the
   text, and whom the provider wants told of what. Nobody's consent lifts a
   prohibition, and leaving a condition out of a text exempts nobody from it.
5. Decide between no change, a change of the record alone, of the text, of the
   code or of what is offered, and a decision that stays open. Record the ground,
   what differs from the earlier judgment, whom it affects, what to do until
   then, and what would open it again.
6. Change the text where it needs it: add, correct or remove, also what `omitted`
   left out until now. Then bring both languages, the screens, the CLI, `told`,
   `omitted` and the judgment in line. A change of the terms alone rewrites
   nothing. Whether a use is offered stays a human decision.
   Keep route offers, judgments, reservations and sources in the record. This
   supersedes the editorial instruction in #974 to show all route grounds.
   If only the evidence changes, update the record alone. If it changes a
   person's decision, or the provider requires notice, explain that specific
   effect for the contract and implementation in use. Revisit omissions and
   notices each time, without freezing the initial wording.
7. For a guidance revision, compare the entire rendered settings in both
   languages and the actual output of each affected `environment terms`
   command, including text added by surrounding controls. Check the opening
   terms links, scope, reviewed version and date, then relevant precautions,
   with action instructions at the action. Check the order, labels, targets
   and counts of inline links too. Exercise individual and combined providers,
   added slots, switching and inheritance. Check the CLI tool's own `checked`
   and `version`, and each service topic's `checked` used by the desktop
   build. `update <topic>` accepts code and editorial changes without changing
   the review date. Only after rereading the applicable terms, run
   `update <topic> --terms-reviewed` for those topics separately. This records
   today as their review date. Updating a page still records its own check.
   Use isolated fixtures. Daily monitoring alone needs no device or live setup.
8. Check the links apart from the texts, also those of the record and this
   procedure. Of the links people open, `check` finds one that was dropped or
   replaced, one that is not among the `pages` and one that only one language
   has. `terms` finds whether a page of the record still opens, with its
   section, and a person looks at those with a `due`.

A new link needs its page in `pages`: `"fetch": true` where the terms of the site
permit it, otherwise a `due` and what to look for there in `ask`. `text` names
the page to compare instead of one that shows its text only in a browser. After
reading it, record it with `update <url>`, which also keeps where it `leads`.

### File and follow the tickets

The owner's approval is the definition of the daily command,
`tools/update-dependencies` of the workspace: when it says that its runs file the
tickets of this section, it is the approval that `--human-approved` states, and
nobody is asked again. It covers new tickets for the terms in the tracker it
names. It covers no failed check, no other command, and no change of a ticket's
assignee, progress, mode or state. Without it, put the complete draft in the
report instead.

| What was found | What to do |
| --- | --- |
| Nothing follows, or the record alone changes | Record the ground. No ticket |
| It cannot be told whether something has to change: the meaning, whom it holds for, a ground that is gone | An investigation |
| A person has to look: a contract, a setting, a machine, a page with a `due` | An investigation with `--interactive` |
| A page could not be read for the first time | No ticket, unless a date it may set would pass before the next run |
| It could not be read in the next daily run either | An investigation, one for all pages with the same cause |
| What people read, when they read it, what the code does or what is offered has to change | A correction, also when it is not yet clear how |

An investigation and a correction are two tickets, each looked for on its own.
One change of the terms that needs both a text and the code gets one correction.

1. **Look for it** before every ticket, and again after a call whose answer is
   missing or unclear: search the tracker as section 4 says, for the page's
   address without its section and for the topic, with `"state":"all"`. Compare
   the topic, the route, the changed section, its date and the open question.
   What the default branch and the update both show is one matter. An open
   ticket for the same work gets a comment only if there is something new. A
   closed one is named as related when the terms changed again or the problem is
   back. Its correction may also be in use already. Try a search that fails once
   more; without it, file nothing.
2. **File it** with one `ticket create --lane new --human-approved`, unassigned,
   without `--parent`. The mode of a correction follows from its own work: one that
   can be done and tested in isolation is not interactive because its
   investigation was. The first line of the body is what the search finds:

   ```
   Terms: <investigation or correction>, <topic>, <address of the page>, <date it takes effect, or unknown>
   ```

   Both kinds then say: the provider and the section, what the record says of it,
   what it says now and from when, the version, contract and route, what
   GuildBotics does and tells now, what follows, what has to be decided, what to
   do until then, the deadline, when it is done and how to check it again, and
   the related tickets. Keep what is not certain apart from the facts. An
   investigation adds what is not known and why, what is needed to know it and
   how to get it, and for a page that could not be read each attempt with its
   time and error, without claiming that it changed. A correction of a text adds
   where it is and what it says, whom it misleads, the proposed words and when
   they show, in both languages, on the screens and in the CLI, with the links
   and the record, and whether people have to choose again. A correction of the
   code adds the operation and how to reproduce it, why a text is not enough,
   the limit or the change, whom and which settings it affects, the test, and
   how to stop and recover. Put in no text of a contract and no secret.
3. **Read it back**, and give its address in the report with what the owner has to
   decide. When the search was incomplete, or the ticket is not there, say so with
   the reason and the complete draft. Record neither `pending` nor `open` then:
   the next run has to find the matter again.
4. **Set the deadline** of the decision so that the correction, its release and
   the update of the machines, or what is done until then, still fit in before
   the terms take effect. Write both dates in the ticket, with the time you
   assume for the work. Without a known date, name the next check; for terms in
   force, the decision is due on the next working day. If changed terms are in
   force, take effect within two weeks or have no known date, or if the work
   cannot be done in time, and a version in use is concerned, tell the owner
   now, marked as urgent, where the report goes, whether or not the ticket could
   be filed: the route, what to stop using, and what has to be true to use it
   again. A page that only could not be read is no such change, unless its topic
   names a date for it within that time. Only an update that cannot be confirmed
   is held. The owner decides; no run stops, resumes or sets anything on the
   Hub, or starts the correction.

#### Follow them to the end

In every run, read the tickets in `open` and `pending`, with their comments and
PRs, also when nobody is told anything. Name those that could not be read; what
the record says of their deadlines still counts:

- An investigation has its answer, closed or not: if something has to change,
  look for the correction and file it, with a link both ways and the grounds,
  the work left and the deadline. If nothing has to, record why. Then judge the
  topic again, and take the investigation out of `open` once the correction is
  in it or the reason is recorded. If the correction could not be filed, leave
  it there, and note that in `pending` with `until` tomorrow. `pending` of the
  page then names the correction and what was answered, until the judgment is
  changed with it. Tell the owner that the investigation can be closed.
- A correction is merged: check the text, the code and the record of the default
  branch against its ticket, run `check` and `terms`, and only then take it out
  of `open`. What it left undone gets a correction of its own. One that was
  closed without a merge needs its reason in the record, or goes back to the
  owner, with `open` and `pending` kept until there is one on the ticket. A bare
  refusal gives none.
- The `deadline` is a week away or less, or over, or the page changed again:
  tell the owner again. For the page, add what is new to the ticket, and then
  record the new `hash` and `note`.

### Review what the check found

`check` compares the installed packages and the built screens:

```sh
npm ci
uv sync --all-extras --all-groups
npm run build --workspace desktop
uv run --no-sync python scripts/licenses.py check
uv run --no-sync python scripts/licenses.py update
```

`check` names what changed; read it before `update`, which writes down the
packages and files that are used now. It keeps the license of a new version that
comes from the same place, is used for the same and has the same terms, and
leaves `license` empty for the rest. It stops when an installed package is
missing: install it, and do not edit the record by hand. For each empty one,
read its texts, where it came from and how it is used, and set `license` in
`packages.json`:

- For a package, the SPDX expression it is used under. `accepted` lists those
  that fit each use, and why its conditions are met there. Add one only after
  confirming that. The packages of the clients also need section 6, and those of
  the screens a text or a source in `desktop/licenses` or `desktop/licenses.ts`
  when the build asks for it.
- For a file that names a download or a service (`outside:`), the topic it
  belongs to, or `no terms` when nobody's terms apply, as for an example.
- A package outside `accepted`, or without a license text, is an exception. List
  it in `packages` of a topic that says why it is fine, who checked it and
  when it is due again. It ends with the version it names.

When the code of a topic changed, `check` prints the topic's `recheck` question.
Answer it from the change. If the judgment still holds, accept it with `update
<topic>`, and say why in the PR. When a watched place is gone, first name in
`code` where it went. If it does not hold, change the code, or ask for a human
decision. Any other edit of a topic than `pending` and `open`, and its removal,
is accepted with `update <topic>` too. `update` takes `pending` out: put back
one that is still open. A new `judgment` and a place that is watched no more
need a human decision first; a new place of the same code, or the next version
of an exception, does not.

For an AI CLI, `check` and `terms` also name its routes in `cli_terms.json`. When
the answer is new, change what that file tells of them. A change of the words
alone asks nobody to choose again. People choose the tool as a whole.
When they have to choose again and no judgment changed,
raise `revision` as section 2 says, and name them in the PR and on the ticket;
a `withheld` one stays off until its own conditions are met, which nobody's
choice replaces. Never accept a topic only to make the check pass. A new
CLI, service or way to sign in needs its own topic, with the code that decides
who starts it, what is sent and who pays, and every caller that acts on the
decision: `go/internal/#LoadRecipe(` watches each Go function with that call
outside the tests, also a new one.

Run `check` again until it passes. If a new version cannot be judged, restore
the old one with its lock and `packages.json` from the default branch, run
`update` again for the others, and report it as held, with the reason.

### Report

Name the commit of the default branch and that of the update, each with its own
results of `check` and `terms`, and how many pages were read. List what changed,
what could not be checked, what is held and what is due, each with its topic,
reason, ticket and how to try again.
For each judgment name the commit whose section 7 and record you read, the topic,
the decision of step 5 with its ground, and whether anything changed. Name the
tickets filed or continued, and those that could not be. Keep apart what
was checked today, what rests on the last review, and what waits for a decision.
For the links, say how many were opened, and name those that were not, with the
reason, who checks them by hand and until when.
