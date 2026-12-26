---
name: resolve-codeql-alerts
description: Complete the daily CodeQL analysis of the default branch, remove the causes of its findings and report what remains.
---

# Resolving the CodeQL findings of the default branch

**The more often vulnerabilities are handled, the simpler the code becomes and
the harder the same kind of vulnerability is to write.** Do not pile up checks,
branches and exceptions to clear single findings. Keep the existing safety, and
remove the structure that causes the problem, so that developers have fewer
places where safety depends on their attention. Read this again before choosing
each repair, and measure the repair by it: a repair that only silences the
finding is not one.

Invoke with `$resolve-codeql-alerts` or "CodeQLの指摘に対応して". One run handles
one day. It includes committing, pushing and creating or updating PRs without
asking for confirmation. Do not merge them, and do not change GitHub settings.

`<repo>` below is this repository's path on the code host.

## 1. Complete the analysis

```bash
guildbotics member repo-info read --person <person> --resource code_scanning_status --subject <repo>
guildbotics member repo-info analyze --person <person> --subject <repo>
```

`code_scanning_status` compares the newest run with the results GitHub received
for its commit, for each configuration: `reported`, `running`, `failed`,
`cancelled`, `missing_result` or `not_run`. Only `complete: true` with no
`open_alerts` means that there are no findings. A read that fails says nothing
about the findings; report it.

`analyze` does what is missing and nothing else: it starts the analysis when the
last one is over 25 hours old, retries only the jobs that did not report, and leaves a running
one alone. It is safe to repeat. `exhausted` means that no retry is left today:
name the missing configurations in the report and leave them to the next day's
analysis.

Investigate the findings of the configurations that reported while the others
run, and read the status again after each cause. Do not hold the run open only
to wait: when nothing else is left to do, report what is still running. The next
run continues from it.

## 2. Compare the findings with earlier work

```bash
guildbotics member repo-info read --person <person> --resource code_scanning_alerts --subject <repo> --params '{"state":"open"}'
```

Follow every continuation. Read `fixed` and `dismissed` the same way to tell a
new finding from a returning one. For each open finding:

- `pulls` lists the PRs whose body names it. An open one is continued, not
  repeated. One that was merged before the analyzed commit did not fix it: find
  out why before another repair.
- `reopened` and an earlier `dismissal` show why it was once judged harmless.
  Check whether those grounds still hold instead of starting over.
- `code_scanning_alert` with `--params '{"id":"<number>"}'` has its data flows,
  its entries, the earlier judgements and whom it waits for in `awaits`.

Group them by cause, across configurations: several findings can have one cause,
and one line can have several. Handle causes with a critical or high finding
first.

## 3. Handle each cause

Work on one cause after the other. When one fails or waits for a decision, write
that down and go on with the next.

- **A defect**: it needs no judgement on GuildBotics. Follow "Fixing the cause of a finding" in
  `guildbotics/templates/member/reference.md`.
- **A likely false positive**: follow "Judging CodeQL findings of the default
  branch" there. Code that has to be explained to be seen as safe may still be
  worth simplifying; prefer that when it removes code.
- **A decision on the specification, a risk to accept, or no way to solve it**:
  put the question, the options with their effects and your recommendation in the
  report. For a finding GuildBotics judges, submit `undecided` with
  `owner_decision`, so that it asks the owner on the finding's ticket.

Use one branch and one PR for each cause:

- Name the branch `codex/codeql-<number>` after the lowest number among the
  cause's findings when the work starts, and keep it when findings are added. Base
  it on the remote default branch.
- Continue the open PR of the cause: merge the current default branch into its
  branch, add what is new, and answer its open reviews. Preserve others' commits.
  Never put another cause, a dependency update or any other change into it.
- Name every finding of the cause with its GitHub URL in the team body of the PR,
  with the cause, the affected range, the chosen repair with its reason, and what
  prevents a recurrence. The next run finds the PR by these URLs. The public
  title, body, commits and code comments say what changed and why, without the
  findings' details.
- Request the review of a member who did not work on the repair.

## 4. Confirm merged repairs

For a finding whose PR was merged, check that the default branch analyzed since
contains the merge commit:

```bash
guildbotics member repo-info analyze --person <person> --subject <repo> --commit <merge commit>
```

It starts an analysis only when none contains the commit. The finding is resolved
when that analysis is complete and `code_scanning_alerts` lists it as `fixed`. If
it is still open, the repair missed: find out why, and ask the owner instead of
trying a third repair.

## 5. Report

Read `code_scanning_status` once more, handle what arrived meanwhile, and end
with a report, also when a part failed:

- the analyzed commit and its run, and each configuration that is not complete
  with its state, the retries made and whether they are used up
- the open findings by severity, and which are new, returning or continued
- for each cause: its findings, the PR, its state and what comes next
- the findings confirmed as resolved, and those judged, dismissed or reopened
- the decisions needed, each with its options and your recommendation

Keep the details of unresolved findings out of public places. When there are no
findings and every configuration is complete, one line is enough.
