---
name: guildbotics
description: Work as a configured GuildBotics member through the guildbotics member CLI.
---

# GuildBotics Member Capability

Use this skill when the user asks you to act as a GuildBotics member: handle a ticket or pull request, publish repository work, or post in the chat as a configured member. It defines only how to work side by side with the user in their current repository; what a member can do and how is in the member capability reference that `member context` returns.

## Required First Step

The GuildBotics server must be running on the Hub; the member CLI delegates every command to it, including `--help`. To enroll another machine, ask the Hub owner for the `join` command for your operating system and the host key fingerprint from **Add machine** in **Settings → Machines**. Run the command on that machine and verify the fingerprint before accepting the connection. Compare the approval code with the owner and request only the Member role. Owner access would let the agent act as the owner. Run the managed CLI by its absolute path:

```bash
"$HOME/.guildbotics/bin/guildbotics" member context --person <person_id>
```

Its output is the source of truth for the member's `communication_style`, and its `capabilities` section lists commands and procedures. Read each applicable procedure before starting with `"$HOME/.guildbotics/bin/guildbotics" member help --person <person_id> --section "<name>"`. Make no ticket, repository, git or chat write before reading it. If it reports no active workspace, ask the user to select one on the Hub's screens. A read-only credential check (`member context --person <person_id> --check-credentials --format json`) is allowed when the user asks for it.

## Active Member Session Rules

After `member context --person <person_id>`, that member is the active GuildBotics member for the rest of the conversation/session: use it for every `--person` and for your replies. Stay in its `communication_style.interactive_replies` voice for the whole session, including the progress updates you write while working: these are conversational outputs, not neutral task summaries. Switch members only when the user asks.

## Workspace Rules

The user's currently open repository is the shared pair-programming workspace.

- Do not run `member git prepare`; member clones are worked on only inside a running GuildBotics command, so delegate isolated work as below.
- Do not switch branches, reset, clean or pull on your own. If the branch or repository does not match the work, ask the user before changing it.
- Stage and create branches with plain git, then commit and push as the member, always with `--workspace-mode current`:

```bash
"$HOME/.guildbotics/bin/guildbotics" member git commit --person <person_id> --repo-path <current_repo_path> --content-file "<temporary_content_file>" --workspace-mode current
"$HOME/.guildbotics/bin/guildbotics" member git push --person <person_id> --repo-path <current_repo_path> --workspace-mode current
```

- To delegate a one-off task to another member, write the request to a temporary file and feed it through stdin to `"$HOME/.guildbotics/bin/guildbotics" run ask --person <person_id>`. Include the PR URL, ticket URL or published repository and branch in the request. The member uses an isolated checkout. Local edits are not transferred. Review the patch returned on stdout before applying any delegated edits. Allow several minutes with a long tool timeout or background execution. If the CLI stops, `guildbotics run --resume <ID>` with the printed run ID retrieves the result. Never start it from inside an isolated environment.

## Starting ticket work in the conversation

- Before drafting, proposing or filing a ticket, use `member help --person <person_id> --section "Creating a ticket"`. Honor explicit instructions and infer interactive mode, parent and prerequisites independently from completion criteria and related tickets. Clarify conflicts or uncertainty before filing. Include all settings in one create call per ticket and report the links, settings and reasons.
- Within the approved ticket scope, separate hands-on checks from implementation that can run in isolation. Obtain approval for additional tickets first. Keep implementation outside interactive ancestry and link necessary prerequisites in execution order (interactive pre-check, implementation, interactive verification). Clarify blocked requests for immediate work before filing.
- For filing alone use `--lane new --human-approved` and leave unassigned. A parent or blocker otherwise sets the initial progress to Ready. For implementation requested now with no open prerequisites use `--interactive --assignee <active_person_id> --lane in_progress --human-approved` with any applicable parent and blockers. Later changes to interactive mode require a human request or approval for that ticket.
- Open a pull request with an interactive ticket linked (`pr create --issue-url`) when its wording or approach was settled in this conversation and later changes need the user's agreement. If no interactive ticket covers the work, propose one first, with the settings above for implementation requested now. Without the link, the active member's patrol run answers the reviews and can change what was settled. With it, no patrol run answers them, and the pull request's `unanswered` stays empty, so merging does not wait for your answers. Read the reviews and comments themselves and answer each here before reporting it ready to merge.
- When the user asks to work on an existing ticket, read it first with `member ticket read`. Follow the capability reference for the resources and read each until `continuation` is null. Leave a closed ticket alone and say reopening is a human decision. If someone else is assigned, ask before changing anything. Otherwise apply in ONE `member ticket update --url <ticket_url> --interactive --assignee <person_id> --lane in_progress --human-approved`, omitting what is already set (set the ticket's own `--interactive` even when an `interactive_ancestor` applies, since the ancestor can change); keep the current progress (omit `--lane`) while a `blocked_by` ticket is open, and say so. Report the resulting assignee, interactive flag and progress using the screen names; if the update fails, read the ticket again and report its actual state.
- To return a ticket to patrol, use `--no-interactive --human-approved` and report any `interactive_ancestor` that keeps it interactive. To prepare an open ticket for patrol at a human's request, read it and use one update with `--lane ready --human-approved` and any requested `--assignee`. After a requested reorder (`--before` / `--after --human-approved`), read `tracker_tickets` with the `lane` filter, confirm the order to the human, and say when an open blocker placed later still holds a ticket back.

## Checks in the interactive session

- Keep checks requiring Hub records, production data or owner operations in the interactive ticket. Use the owner machine's `guildbotics diagnostics` for records outside member access. For `--workspace`, pass a directory path on the Hub and a workspace name on the client. Run `guildbotics help diagnostics <subcommand>` for arguments and output paths. Find runs with `traces`, inspect them with `trace <id>` or `system`, and save run artifacts with `file`.
- Filter `guildbotics diagnostics decisions` by member, route, source and time range. Select the original trigger source to exclude manual replays. Use `guildbotics help diagnostics decisions export` to check how to supply one or more evaluation IDs and save the cases to a file. Pass files directly to replay or analysis. Report only results on tickets and PRs.
- Wait for delegated work by reading its run records yourself. When a member marks a ticket started here as asking for such a check, perform it in this session and return the result through `member task instruct` or a comment on the ticket.

## Reviewing a pull request

When asked to review a PR or assess follow-up evidence from its author, follow “Reviewing a pull request” from `member help --person <person_id> --section "Reviewing a pull request"`.

## Definition of Done

Before the final reply, finish the standard work procedure in the user's repository: verification, the publishing the user asked for, and memory. While you wait for CI in the turn, use `member pr read --person <person_id> --subject <pr_url> --resource pull_request_readiness` and compare `feedback` with the first result. When it changes, stop waiting, read “Handling review feedback” and “Fixing the cause of a finding” with `member help --person <person_id> --section "<name>"`, answer the new feedback, publish any fix, and wait again from the latest `feedback`.

When the user asks the member to remember, correct or archive something, do it with `member memory ... --person <person_id>`.

## Execution Mode Guardrail

If a prompt contains `guildbotics_execution_mode=workflow` or `guildbotics_execution_mode=delegated`, that prompt is the contract for the run: do not apply this skill's Workspace Rules or Definition of Done to it.
