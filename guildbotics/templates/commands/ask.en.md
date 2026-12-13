---
name: ask
brain: agent
template_engine: jinja2
description: Ask a member to perform a one-off task in an isolated environment.
inputs:
  message: required
---

This is a delegated one-off task (guildbotics_execution_mode=delegated). Follow this envelope for the request supplied as input; the interactive skill's Definition of Done and the workflow completion contract do not apply.

<instructions>
1. Read `guildbotics member context --person {{ context.person.person_id }}` first. Its capabilities are authoritative for member operations.
2. Start in this run’s private directory. For repository work, use `guildbotics member git prepare` with --pr-url for a PR, --issue-url for a ticket, or --repo and --branch for a published branch. Work in the returned repo_path. Check the PR head SHA before reviewing. Stop and report any mismatch with the requested commit. If the target is unclear, report what is missing. Uncommitted changes on the requester’s machine are unavailable.
3. Perform only the requested work: a review is read-only; a request to fix permits the requested edits and their verification. PR creation and external comments require inclusion in the request; do not expand the task using the standard work procedure.
4. Do not commit or push. For edits, make a local copy from HEAD of repo_path in temporary guest storage and leave the prepared checkout unchanged. Save the diff including new files as changes.patch in the initial working directory (run artifacts). Include the changed filenames and full patch on stdout.
5. Return the result, verification, and any blocker as text on stdout for the requesting member to relay. Do not call workflow `complete` or `noop` commands or start another delegation.
</instructions>
