<h1>GuildBotics</h1>

[English](https://github.com/GuildBotics/GuildBotics/blob/main/README.md) • [日本語](https://github.com/GuildBotics/GuildBotics/blob/main/README.ja.md)

GuildBotics runs AI CLI tools such as Claude Code, Codex and Grok Build as members of your development team. Each member has its own name, accounts, roles and memory. The AI CLI tool does the investigation, coding and judgment; every external action the member takes (commits, pull requests, comments, chat posts, memory writes) goes through one CLI, `guildbotics member`, which executes and records it.

GuildBotics includes a code host with repositories, pull requests, CI and tickets. Use it in place of GitHub, or have a repository follow a GitHub repository and send only finished pull requests there. You work with the same member in two ways: **together**, by calling it into your AI CLI session in the repository you have open, or by **delegating** a ticket or a Slack message, which it carries through to a pull request or a reply.

## Important Notice (Disclaimer)

- This software is in alpha version. There is a very high possibility of breaking incompatible changes in the future, and malfunctions are expected to occur frequently, so use in production environments is not recommended.
- The author and distributor assume no responsibility for malfunctions of this software or damages caused thereby. In particular, due to malfunctions or runaway of AI agents, there is a possibility of fatal destruction to the system in use or external services, data loss, and leakage of confidential data. Use at your own risk and verify in an isolated test environment.

## What You Need

- The Hub, where GuildBotics and the members run: Linux with KVM and systemd user services, an Apple Silicon Mac with macOS 14 or later, or Windows 11 (x86_64) with hardware virtualization and Windows Hypervisor Platform enabled. Building the Hub requires Git (Git for Windows with Git Bash on Windows), Node.js 24 with npm, Go at the version in `go.mod` or later, and a C compiler (gcc on Linux, the Xcode Command Line Tools on Mac, MinGW-w64 gcc on Windows).
- An API key for OpenAI, Anthropic or Google Gemini, and an account for Claude Code, Codex or Grok Build. Read [AI CLI tools and your contracts](#ai-cli-tools-and-your-contracts) before you choose one.
- Other machines (Windows, Linux or macOS) need only an OpenSSH client. On Windows, enable the built-in OpenSSH Client from Optional Features. A Mac has the same hardware and macOS requirements as the Hub. The Hub builds the client they install, only for the operating systems the owner picks. Building in the isolated environment of a dedicated image takes a few minutes to download the first time and uses about 5 GB of disk. A Hub on a Mac builds the macOS client without it. Enable the OpenSSH server on Linux or Remote Login on macOS on the Hub.
- On Windows, turn off **Smart App Control** first, both on the Hub and on other machines. GuildBotics is built locally and is not signed, so Windows can block it while Smart App Control is on, and there is no way to allow a single app. Turn it off in evaluation mode too, because Windows can later turn it on by itself. The setting is under **Windows Security → App & browser control → Smart App Control settings**. Turning it off removes, for the whole machine, the protection that blocks unsigned apps with no known reputation. Read [Microsoft’s explanation](https://support.microsoft.com/en-us/windows/smart-app-control-frequently-asked-questions-285ea03d-fa88-4d56-882e-6698afdb7003) first for when it can be turned on again.
- For a Hub already running on Windows 11 Pro x64, accepting other machines requires the built-in OpenSSH Server, 64-bit Windows PowerShell and Go at the version in `go.mod`. Setup can add the server. Check that the firewall permits SSH (TCP 22) from the intended machines. Keep the Hub port on loopback.

To send chat instructions to a member while work is in progress, we recommend at least **two slots in total** across machines that accept member runs, including the Hub if it accepts them. The work and the chat each use one slot. If you have only one such machine, open it under **Settings → Machines** and set **Member runs → Parallel runs** to at least 2, provided it has enough CPU and memory. CI jobs have their own slots (**CI → Parallel jobs**) but use the same memory, so leave enough memory for the jobs that run at the same time.

## AI CLI Tools and Your Contracts

GuildBotics is open source software that automates work in an environment you manage. It does not bundle the AI CLI tools, resell the providers' services, or receive fees or rewards when you install or use them. You choose the tools, and you or your organization contract with the provider and bear the cost. Choosing a tool in GuildBotics does not accept the provider's terms for you.

- **Whether a use is allowed depends on the tool and on who starts the run.** Summarizing a channel where other people also write, on a schedule you set, is different from letting anyone who posts start a run on your plan. The latter lets other people use your account, which the providers' terms prohibit. In the chat, only the one human member a Hub can have (you) and your AI members start an AI CLI tool. Give the Owner and Member roles only to machines that you alone use.
- **Review the remaining risks of each tool and decide for yourself.** The Hub keeps and relays the login of Codex and Grok Build, and the published terms do not settle whether that is allowed. For Claude Code, they do not settle whether other software may start unattended runs on your plan. A tool you select runs for your own requests, for the schedules and patrols you set up, and for work that reads what others wrote. A post by someone else alone never starts it.
- **You sign in to Claude Code yourself on each machine that runs it.** Anthropic's terms prohibit other products from keeping or relaying a Claude.ai login, so the Hub never holds it. Members work with Claude Code only on the machines you chose and signed in on. Runs with matching images, network and DNS settings can run together up to the machine’s parallel run limit and available capacity. More concurrent runs use up your plan allowance faster. Run `guildbotics environment login claude --local` in a terminal of that machine.
- **Runs use your plan, and some plans allow extra charges.** Check usage and limits with the provider. The LLM API key you enter in GuildBotics is a separate contract.

**Read the terms and select**, next to each tool in the settings, shows the charges, where the login is kept, the data sent, the judgment for each use with its grounds, and what is still unclear. To decline, leave the tool unselected. To stop, clear all of its machines and save. On the Hub, `guildbotics environment terms codex` (or `claude`, `grok`) prints the same before you install anything.

## Getting Started

Copy the `stable/` tag from the [latest stable release](https://github.com/GuildBotics/GuildBotics/releases/latest). If none exists yet, wait for the first stable release. Use a dedicated clone and replace `stable/...` below with that tag. On macOS, obtain an Apple Development certificate and run `export GUILDBOTICS_HUB_SIGNING_IDENTITY='certificate name'` first. If you are restoring a backup, follow [Restore a backup](#restore-a-backup) before running `install` below.

On Linux, check that the Hub user has read and write access to `/dev/kvm` and that systemd 256 or later with user credentials, TPM2 and the host key are available. To keep the Hub available while idle, have an administrator disable sleep system-wide with `systemctl mask sleep.target suspend.target hibernate.target hybrid-sleep.target`. Install as the Hub user.

On Windows, enable **Windows Hypervisor Platform** in **Turn Windows features on or off** and restart. Sign in as the Hub user and run the commands in **Git Bash** without elevation. Check that `go env CGO_ENABLED` prints `1` and the build tools are on PATH. Use the default home directory under your Windows profile.

```sh
git clone --branch stable/... https://github.com/GuildBotics/GuildBotics.git
cd GuildBotics
export GUILDBOTICS_CODE_HOST_DATA_DIR="$HOME/.guildbotics/data/code-host"
scripts/hub-server.sh install
scripts/hub-server.sh auto-install
"$HOME/.guildbotics/bin/guildbotics" open
```

On Windows, the Hub and updater start at sign-in. They need the signed-in user's Credential Manager. Locking the desktop leaves them running. Signing out stops them, and after a restart they wait for sign-in. For Windows updates, open **Settings → Accounts → Sign-in options → Additional settings** and turn on **Use my sign-in info to automatically finish setting up after an update** if available. Check `scripts/hub-server.sh status` after a restart. Some restarts still need a manual sign-in.

Installation enables lingering on Linux so the service starts at boot. On macOS, choose Always Allow for Keychain access. If downloads fail during installation, retry from the install command once connectivity returns.

If the installed CLI is outside your PATH, use `"$HOME/.guildbotics/bin/guildbotics"` for `guildbotics` below.

In **First setup**, click **New workspace**, enter a name such as `acme` and click **Create**. The Hub chooses a storage location. You can also use **Workspace** at the top left (**…** in the collapsed sidebar) and select **+ New workspace…**. If you use the sidebar, open **Settings** after creation.

1. In **Workspace**, describe the project and choose the default language for agents.
2. **LLM / AI CLI tools**: choose the default LLM and AI CLI tool and enter the LLM API key.
3. In **Members**, add at least one active member. Leave **Chat** under **Integrations** set to **Not used** if you do not need it.
4. Click **Create initial settings**.

Then in **Settings**:

1. **Agent execution environment**: click **Read the terms and select** for each AI CLI tool. Choose the machines that should run it and click **Save selection**. Skip machines used only for CI. Turning on **Member runs** under **Settings → Machines** starts downloads for tools already selected for that machine. For a new machine, select its tools here.
   - Codex and Grok Build require the Hub. Saving lets the Hub keep, refresh and relay your login. Earlier download-only selections stay stopped until you save them again.
   - From the CLI, run `guildbotics environment terms codex` (or `grok`) and review the printed `environment select` command. Keep `--machine hub-runner` and add `--machine <runner>` for each additional machine. Running the command allows the same login handling.
2. Saving also starts building the environment. If it does not start, click **Build**. Once the environment is **Ready**, log in: to Codex and Grok Build with **Log in** next to the tool, to Claude Code by running `guildbotics environment login claude --local` in a terminal of each machine you selected.
3. **Verification**: click **Validate settings**. Run the `translate` command in **Edit Command** to see the LLM answer.

To keep the settings on another disk, make only `.guildbotics` itself a link. If `local`, `local/run`, or `local/run/shared-write.lock` below it is a link, GuildBotics refuses to open the workspace: replace the link with a real directory, or delete the linked lock file, and open it again. A link inside `config` must stay inside `config`, and a link at `local/debug.env`, `local/secrets.json`, or `local/secrets.enc.json` inside `.guildbotics`: GuildBotics does not read team, transcript, or debug settings, or saved API keys and tokens, that a link takes elsewhere. While it cannot read the saved keys and tokens, it neither uses nor changes them: put the workspace's own files back in place of the links. While it cannot read `config/transcripts.yml`, it removes no old transcripts, so replace the link with a real file to resume the cleanup. Let only the OS account that runs GuildBotics write to `.guildbotics` and `~/.guildbotics/data`, and do not open one folder from two Hubs, for example on a network drive. If a lock file is replaced while in use, or a drive does not share locks, simultaneous saves can overwrite each other. In that case stop the other writer and restore the settings from a backup.

A command file or `commands` directory in `config` that a link takes outside `config` is neither offered nor run. GuildBotics uses the next command of the same name instead, such as the bundled one, and reports the command as not found when there is none. Put the real file in `config`.

### From a ticket to your first PR and CI check

This example uses the Hub alone to run a Linux job for a repository without an upstream.

1. In **Settings → Machines**, open the Hub row and turn on **Member runs** and **CI**.
2. Open **Settings → Agent execution environment → Images → Add image**. Select **Pull from a registry**, enter `debian:bookworm` and click **Add**. For a local image, select **Load from a file on the Hub** and enter the absolute path to a trusted archive. When the operation finishes, click **Copy reference**. Jobs never pull images automatically.
3. Create the repository in **Settings → Repositories**. In your local Git repository, run `git remote add origin <clone-url>` with the **Clone URL**. If `origin` already exists, change its destination with `git remote set-url origin <clone-url>`.
4. On the default branch, put this `.guildbotics-ci.toml` at the repository root. Set `image` to the reference you copied. This job checks that the checkout contains the pipeline file.

   ```toml
   [[jobs]]
   name = "checkout"
   required = true
   image = "debian:bookworm"
   commands = ["test -f .guildbotics-ci.toml"]
   ```

5. Commit the file on the local default branch (for example, `main`). From the repository root, run `guildbotics member git push --person alice --repo-path . --workspace-mode current`, replacing `alice` with your member's ID. A direct push to the default branch is allowed only when it creates the branch.
6. In **Settings → Members**, edit the assignee. On the **Patrol** tab, turn on **Configure patrol commands for this member**, select **Ticket-driven workflow** (`workflows/ticket_driven_workflow`) under **Patrol commands** and save. Without this command the member will skip Ready tickets.
7. Under **Automation → Patrol commands**, turn on **Include in service run** and click **Run**. If the service is running, stop and start it to apply the changes.
8. In **Ticket management**, describe the next change in a ticket, assign it to the member and set **Progress** to **Ready**. Patrol starts the work and the member opens a PR. Check that `checkout` succeeds in the PR's checks.

### Hub updates

The service checks for stable releases about every five minutes and updates automatically. Owners can opt into previews under **Settings → Machines → the Hub row → Hub updates**. Returning to stable never downgrades the Hub. Existing installations keep their source until you choose.

Turn off **Update automatically** to check availability only until you turn it back on. Fixes also stop. **Update now** advances through any required starts to the displayed release only. When the banner requests manual work, open **View instructions** for each step, follow them in order and confirm once. The steps are available offline.

## Use It from Another Machine

| Role | Access | Choose for |
|---|---|---|
| Owner | Use the GuildBotics screens | Machines where you use the screens (also select Member for interactive development) |
| Member | Call agents in interactive mode | Machines running Claude Code, Codex or other interactive agents (also select Owner to use the screens) |
| Runner | Run isolated environments for member runs and CI | A Windows or Linux x86_64 worker or an Apple Silicon Mac |
| Backup | Receive and copy Hub backups | A backup destination |

1. Prepare the Hub once, then restart the Hub as its owner.

   - On Linux or macOS, an administrator runs `sudo sh scripts/hub-server.sh forward-setup` and checks `sudo sh scripts/hub-server.sh forward-status`.
   - On Windows, build `go build -o target/keys.exe ./go/cmd/hub-accept` in the trusted release checkout as the owner. In elevated Windows PowerShell as the same user, from the same directory and with the Hub's environment, run `.\scripts\hub-accept.ps1 forward-setup` and `.\scripts\hub-accept.ps1 forward-status`. Setup creates `gbf<port>` and restarts sshd. Status uses a temporary SYSTEM task to check the effective sshd settings. Use `-InstallDir` for a separate installation and `-PrivatePath` for additional data directories. If the account can read a listed directory, restrict access before continuing. To remove forwarding, disconnect clients, stop the Hub and run `.\scripts\hub-accept.ps1 forward-remove`. Save the SID for profile cleanup after reboot.

   Press **Add machine** in **Settings → Machines** and turn on the operating system of the machine to connect. The join command appears once its client is built, next to the host key fingerprint.
2. On the other machine, use the scripts from the same release. Run `sh scripts/hub-forward.sh join --hub HOST` or on Windows `powershell -File scripts/hub-forward.ps1 -Action join -Hub HOST`. Compare the SSH fingerprint before accepting. The script uses a dedicated key.
3. Compare the machine name and approval code on both screens. Choose roles based on how you use the machine, then approve it.
   - To develop with an interactive agent while using the GuildBotics screens, select **Owner and Member**. Interactive agents running under the same OS account as you can also operate the Hub as the owner.
   - To keep agents from acting as the owner, select **Member only** on the machine that runs them. You can't use the GuildBotics screens on that machine.

   If you can't open the approval screen, run `guildbotics machine list` on the Hub. Then run the command for the roles you chose.
   - For **Owner and Member**, run `guildbotics machine approve CODE --owner --member`. The CLI warns that agents can act as the owner.
   - For **Member only**, run `guildbotics machine approve CODE --member`.

4. Join installs the client and any runner service and opens the browser for owners. Repeat join to change roles. Use `status` to check forwarding and `leave` to retire a machine. For a lost machine, disconnect it on the Hub. If recovered, run leave before joining again. Ordinary Git credentials allow fetch only. Use member Git commands to push.

Set `data_dir` in `[runner]` to an absolute path on the disk you want the runner to use. Edit `<machine root>/runner/config.toml` on a client or the code host’s `config.toml` for the Hub’s own runner. The default is `<machine root>/runner`. Under that directory the runner keeps CI jobs and caches in `work`, sandbox images, disks and snapshots in `msb-home`, member run files in `member-runs` and the client runtime in `runtime`. Before upgrading, remove `[ci.executor] work_dir` and `[ci.microsandbox] home`. Either setting prevents startup. Changing the root does not move existing files.

On a Mac that uses an external disk, run `security find-identity -v -p codesigning` and use the SHA-1 of an Apple Development identity with a Team ID. Join or rejoin with `GUILDBOTICS_CLIENT_SIGNING_IDENTITY='SHA-1' sh scripts/hub-forward.sh join --hub HOST`. The client remembers the identity and signs the managed CLI as `local.guildbotics.client` on every update. After renewing the certificate, repeat `join` with the new SHA-1 for the same Team ID. To stop signing, run `leave` and then `join` without setting `GUILDBOTICS_CLIENT_SIGNING_IDENTITY`. In **System Settings → Privacy & Security → Files and Folders**, allow **Removable Volumes** for `guildbotics` once. Signing is optional for internal storage.

## Backups

Both kinds of backup exclude CI images. Keep separate copies of any archives you cannot fetch again, one per runner CPU architecture.

On the receiving machine use `sh scripts/hub-forward.sh join --hub HOST --backup-dir /mnt/archive --keep-light 24 --keep-full 7` or `powershell -File scripts/hub-forward.ps1 -Action join -Hub HOST -BackupDir D:\Archive -KeepLight 24 -KeepFull 7`. Select Backup when approving, or use `guildbotics machine approve CODE --backup` (add `--runner` if needed). Use a private absolute directory on a filesystem with hard links, outside the managed installation. The receiver controls retention. Repeat join to change it. Leaving or removing the role keeps the copies.

In Settings → Machines, open the Hub and set the interval for light backups (60 minutes by default, excluding CI logs and artifacts) and the daily full backup time (21:00 on the Hub by default). Open a backup machine there to check its destination, retention, last successes and any warnings. The receiver polls once per minute and catches up once per kind after downtime.

### Restore a backup

Keep the original Hub stopped. On a new machine running the same OS, clone the release that made the backup. Copy one completed timestamp directory from `guildbotics-full` or `guildbotics-light` to a private location. Replace `/staging/generation` below with the absolute path to that copy.

Stop just before `install` in [Getting Started](#getting-started). Export the original port (`GUILDBOTICS_SERVER_PORT`, default 7878) and the `GUILDBOTICS_CODE_HOST_DATA_DIR` you will use for installation. Set `GUILDBOTICS_HOME` and `GUILDBOTICS_IDENTITY_ROOT` if you use custom locations. Choose empty restore destinations. As the Hub user, build a temporary CLI in the clone root and restore the backup. Use Git Bash on Windows and a signed-in desktop session on macOS.

```sh
mkdir -p target/restore
cli=./target/restore/guildbotics
if [ "$(go env GOOS)" = windows ]; then cli="$cli.exe"; fi
scripts/go-build.sh -o "$cli" ./go/cmd/guildbotics
if [ "$(go env GOOS)" = linux ]; then "$cli" server hub-credentials; fi
"$cli" server hub-data restore --from /staging/generation
```

If paths change, append `--from-code-host "/old/code-host"` for the original code host path and `--workspace "/old/path=/new/path"` for each workspace you move. See [hub-operations](.agents/skills/hub-operations/SKILL.md#backup-and-restore) for finding the paths and checking a separate copy. After a successful restore with several workspaces, select one with `"$cli" workspace use "/restored/workspace"`. Then run `scripts/hub-server.sh install` and `scripts/hub-server.sh auto-install` in the same environment.

After restore, access stays paused. On the Hub, run `guildbotics machine list`. Compare the backup time with last connections, disconnect lost or unverified machines with `guildbotics machine disconnect ID`, then run `guildbotics machine resume ID` for each trusted machine. Sign in again with `guildbotics open`. If the SSH host key changed, repeat join and verify the new fingerprint on the Hub. A stopped Hub moved by export/import retains its current approvals.

Set the secrets listed by restore and log in to the AI CLI tools again. Under **Settings → Agent execution environment → Images → Add image**, pull or load each Linux image again using the reference in the job's `image` field in `.guildbotics-ci.toml`. For archives, load one per runner CPU architecture. For registry images on other runners, run `guildbotics runner pull IMAGE` on each. Verify that a PR's checks pass as in [your first CI check](#from-a-ticket-to-your-first-pr-and-ci-check).

## Ask an AI CLI

Everything else (Slack, scheduled commands, your own commands, GitHub, settings files, secrets, troubleshooting) is answered by an AI CLI tool reading this repository's code, screens and skills.

- **Where to open it**: for setting up, operating and questions, open it at the root of a GuildBotics clone at the commit the Hub runs. Never in the clone that the automatic update uses. To work as a member, open it in your project's repository; `install` added the `guildbotics` skill.
- **How to ask**: describe the goal, ask for the steps with the files they come from, and let it propose Hub changes (install, update, recover, restart) for you to run. Enter API keys and tokens in the screens or with `guildbotics secrets set`, never in the conversation.

Examples:

- "Work as GuildBotics member alice: fix the failing test, then commit and push as alice."
- "How do I put my project on the GuildBotics code host and have alice take a Ready ticket to a pull request?"
- "Set up Slack for alice and tell me how to check that it receives events."
- "Have alice check dependency alerts every weekday at 9:00 and post them to #dev. Which GitHub permissions and network settings does that need?"
- "Write a custom command that summarizes yesterday's merged pull requests: where it goes, what it may reach, how to run it."
- "Make acme/demo follow GitHub owner/name. Which accounts and permissions does each member need?"
- "The screen cannot connect / AI CLI turns do not start. Check status, diagnostics and logs and tell me what to fix; do not change the Hub."

Points an agent may miss:

- Ticket work and `guildbotics member git` use [repositories on the built-in code host](#from-a-ticket-to-your-first-pr-and-ci-check).
- Commands start in a private directory for each run on the Hub or another runner. The host environment and local checkout stay on the device. Files selected in the editor are read-only. Network access requires permission in the workspace's `intelligences/agent_environment.yml`.
- With a GitHub upstream, every member that authors pull requests needs its own GitHub account; dependency alerts need Dependabot alerts read access.

## License

See [LICENSE](LICENSE). The client for other machines includes third-party software. After joining, or after an update, run `guildbotics licenses` on that machine to read the copyright notices and license texts for the client installed there. It works offline; `guildbotics licenses > licenses.txt` saves them to a file. By using the client you accept those licenses.
