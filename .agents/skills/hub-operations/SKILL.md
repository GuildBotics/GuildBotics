---
name: hub-operations
description: Use when installing, updating, recovering or troubleshooting the Linux, macOS or Windows Hub (scripts/hub-server.sh), configuring SSH forwarding, or connecting another machine to it as a client or CI runner.
---

# Hub operations

Usage, checks and messages are in `scripts/hub-server.sh`, `scripts/hub-forward.{sh,ps1}`, `go/internal/hubcli/update.go` and `--help`. Below is only what they do not say. On macOS use `HUB="$HOME/Library/Application Support/GuildBotics/Hub"`.

## Ground rules

- `install`, `update`, `recover`, `restart`, `uninstall`, `auto-*` and answering macOS dialogs are the owner's actions in the Hub account (desktop session on macOS or Windows). Propose them; do not run them unasked.
- The Hub checkout (the checkout in the Windows update task, Linux update unit or `~/Library/LaunchAgents/local.guildbotics.update.plist`) belongs to automatic update: never edit, commit, switch or reset it. It is its own `git clone`, never a linked worktree.
- Never delete `builds/current`, `builds/update-from` or `builds/update-to` under `$HUB` by hand. On Windows these three names end in `.exe`.

## Windows 11 x86_64 tasks

- Use Git Bash from Git for Windows in the Hub user's ordinary desktop session. Enable hardware virtualization and **Windows Hypervisor Platform** and restart first. Put Git, Go, MinGW-w64 gcc, Node.js 24 and npm on PATH. Check `go env GOARCH CGO_ENABLED CC` for amd64, 1 and the compiler. The installer probes the hypervisor before building. No signing identity is needed.
- Set `HUB="$(cygpath -u "$USERPROFILE")/.guildbotics-hub/Hub"`. State and logs stay outside AppData. Use local NTFS directories under trusted parents. The installer creates a private Hub directory here and under any separate storage, with access for the Hub user, SYSTEM and Administrators. It refuses an existing unprotected Hub directory. Leave shared parent permissions intact. If you plan to accept SSH forwarding with separate storage, choose a dedicated private directory for `GUILDBOTICS_HUB_STORAGE` before installation. Forwarding checks this directory itself as well as the paths you specify.
- From the dedicated release clone, set an absolute `GUILDBOTICS_CODE_HOST_DATA_DIR` and run `scripts/hub-server.sh install`, then `scripts/hub-server.sh auto-install`. Paths can use `/d/data` or a quoted Windows path such as `'D:\data'`. Inspect the recorded settings in `$HUB/task.env` without sourcing it. The tasks and builds use the recorded PATH. The updater also records the absolute paths of Git and its shell.
- Check `scripts/hub-server.sh status` and in PowerShell run `Get-ScheduledTask -TaskName 'GuildBotics-S-*-Hub*' | Select-Object TaskName,State,Actions`. Look for `GuildBotics-<SID>-hub-Hub` and `GuildBotics-<SID>-update-Hub` for this user, both running. For a copy the last component is `Hub-<instance>`. Read `$HUB/logs/guildbotics.log` and `$HUB/logs/guildbotics-update.log`. The PID in `$HUB/hub.pid` belongs to the server child.
- Credential Manager requires an interactive sign-in. Lock the session to leave the Hub running. Signing out stops both tasks. After a restart they wait for sign-in. For automatic sign-in after Windows updates, enable **Settings → Accounts → Sign-in options → Additional settings → Use my sign-in info to automatically finish setting up after an update** when available. Verify the tasks after reboot and sign in manually if needed.

## Linux user services

- Use `HUB="${XDG_STATE_HOME:-$HOME/.local/state}/guildbotics/Hub"` and `units="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"`. Keep the same XDG roots for all operations. The units are `local.guildbotics.service` and `local.guildbotics.update.service`. Logs are `$HUB/logs/guildbotics.log` and `$HUB/logs/guildbotics-update.log`.
- Before installing or upgrading an existing Linux Hub, have the administrator run `systemctl mask sleep.target suspend.target hibernate.target hybrid-sleep.target` as root. This disables sleep system-wide across reboots so the Hub can accept work even when idle. Run the installer as the Hub owner.
- Check read/write access to `/dev/kvm`, systemd 256+ with user-scoped credentials, TPM2 and the host key, and `systemctl --user status`. From the dedicated clone set LANG, PATH and an absolute GUILDBOTICS_CODE_HOST_DATA_DIR, then run `scripts/hub-server.sh install` and `scripts/hub-server.sh auto-install`. Both services use the PATH and LANG recorded at install. No signing identity is needed.
- Check `loginctl show-user "$USER" -p Linger` for yes and `systemctl --user status local.guildbotics.service local.guildbotics.update.service` for two running services. Inspect individual settings with `grep '^Environment="LANG=' "$units/local.guildbotics.service"`. Lingering starts the user manager at boot.
- On Linux, install creates or validates the device key and the per-origin Git token store in `$GUILDBOTICS_HOME/hub/{guildbotics-device,guildbotics-git}.cred` (default machine root `~/.guildbotics`). Both units load them with `LoadCredentialEncrypted=`. SSH commands use `systemd-creds --user` with the same machine root. A Git cache miss rechecks the encrypted file before requesting a new token from the running Hub.
- Check `grep '^LoadCredentialEncrypted=' "$units"/local.guildbotics{,.update}.service` and run `guildbotics secrets --identities status` as the Hub owner over SSH. To check both files without displaying secrets, run `for name in guildbotics-device guildbotics-git; do systemd-creds --user decrypt --name="$name" "${GUILDBOTICS_HOME:-$HOME/.guildbotics}/hub/$name.cred" - >/dev/null || break; done`. If a key is missing or cannot be decrypted, check the user, machine root, TPM2 and host key before reinstalling. A new key cannot open existing secrets.

## Signing identity (macOS)

- Builds are signed so macOS keeps grants across updates: Keychain grants follow the Team ID, the Documents (TCC) grant follows the path and signature.
- Create an "Apple Development" certificate in Xcode → Settings → Apple Accounts → Manage Certificates (a free Personal Team works). Use the SHA-1 from `security find-identity -v -p codesigning` as `GUILDBOTICS_HUB_SIGNING_IDENTITY`.
- Not under "Valid identities only": add Apple's "Worldwide Developer Relations Certification Authority G3" intermediate to the login keychain.
- The first `codesign` asks for the key: login password, then "Always Allow".
- Certificates expire after 1 year. Renew with the same Apple ID and write the new SHA-1 to `$HUB/signing-identity`; the next `update` uses it without prompts.

## Install

- Run `install` and `auto-install` from a plain shell (on macOS, Terminal.app, no development venv): its `PATH` (Git, Go at the `go.mod` version or later, Node.js 24, npm) is recorded and used by every later build. The build installs the microVM runtime the microsandbox SDK pins in `~/.microsandbox` (downloading it unless it is there) and embeds it.
- `GUILDBOTICS_HOME`, `GUILDBOTICS_SERVER_PORT` and `GUILDBOTICS_HUB_STORAGE` are fixed in the unit, plist or Windows task settings at `install`. Changing them or the signing team means `auto-uninstall`, `uninstall`, reinstall.
- `install` neither backs up nor upgrades data, so reinstall from the running build's commit: `git switch --detach "$(basename "$("$HUB/builds/current" server hub-probe --source)")"`, reinstall, check the task settings or unit as above or the macOS plist with `plutil -extract EnvironmentVariables.<KEY> raw`, then back to `main` and `auto-install`.
- First start on macOS: the owner allows Keychain access to service `GuildBotics` / account `agent-environment-credentials` ("Always Allow") and Documents access when workspaces live under `~/Documents`.
- `GUILDBOTICS_HUB_STORAGE`: an existing directory (APFS on macOS), not via a symlink, on a disk mounted before service startup (the running build reads its source there). The old location is not cleaned automatically.

## Update and recovery

- Manual update: fast-forward the Hub checkout to a release commit, then `update`. Advance the stored-format version one release at a time.
- A manual-step release stops automatic update until the owner does the listed tickets' work and presses the confirm button in the update banner.
- Before it stops the running build, `update` builds the clients of every system the running version has one for, in a microVM under `$GUILDBOTICS_HOME/data/build` (the macOS client on a Mac is built directly). If that fails, the Hub keeps running the current version. A Hub with no client turned on under **Add machine** builds nothing.
- A failed commit is not retried; a newer suitable release or a manual fix moves on. Look at the terminal, `$HUB/last-failure`, `~/Library/Logs/guildbotics.log` and `guildbotics-update.log` on macOS, or the Linux or Windows logs above. On Windows use Git Bash for the printed commands. A missing `builds/current.exe` with `builds/update-from.exe` can mean the switch stopped between renames. Run `scripts/hub-server.sh recover` with the same instance. Leave `current.exe.old-*` for the next operation to clean up after the updater exits.
- Previous build cannot check the upgraded data (service disabled): the owner decides what to restore, since writes after the backup may exist. For the code host, put the `branvil-schema-<version>-<time>.redb` copy in place of `branvil.redb`; `backups/` also holds repositories, logs and artifacts. Then `recover`.
- If `$HUB/operation` remains after an interrupted update, run `scripts/hub-server.sh recover` from the Hub checkout with the same instance (Git Bash on Windows). It takes over once it can verify the operation ended. If asked to wait, let the operation finish and retry. If preparation was interrupted or the previous build is still running, follow the printed update command to retry after addressing the cause.
- The `hub-auto-update` loop and the Windows update task normally stay running between checks. To identify active work, inspect command lines in `ps` or Task Manager for `hub-server.sh`, its build or data migration processes, and the updater’s `environment prune`. Only remove an unmarked `$HUB/operation` manually after verifying that none of those operations is active for this instance.
- To end a normal stop waiting for work or CI, on Windows run `"$HUB/builds/current.exe" server stop --force` in Git Bash with the installed machine root and port. This cancels active work. On Linux and macOS find its process with `status` and send SIGTERM.
- Recipe-changing PRs need no snapshot prebuilt before merge: the server rebuilds missing or stale snapshots itself.

## Hub copy for update testing

- Set `GUILDBOTICS_HUB_INSTANCE` and a different `GUILDBOTICS_HOME`, `GUILDBOTICS_CODE_HOST_DATA_DIR` and `GUILDBOTICS_SERVER_PORT`; unset `GUILDBOTICS_IDENTITY_ROOT`; use a separate checkout.

### Remove the test copy

1. Keep the test environment and checkout. Verify the instance name is set, the port belongs to the copy and both data directories are private to it. In the platform-specific `HUB` path above, replace the final `Hub` with `Hub-$GUILDBOTICS_HUB_INSTANCE`. On Windows, disconnect test clients and use Git Bash. Run `sh scripts/hub-server.sh auto-uninstall`, then `sh scripts/hub-server.sh uninstall`. Stop on any failure. On Windows verify both tasks for that instance are gone. Its logs and launchers live inside its own `$HUB`. Keep the installed CLI of any other instance.

   If you ran `forward-setup` on Windows, open elevated Windows PowerShell as the same owner in the test checkout. Set and verify the copy's `GUILDBOTICS_HUB_INSTANCE` and `GUILDBOTICS_SERVER_PORT`. Run `.\scripts\hub-accept.ps1 forward-remove` and save the printed SID and username for profile cleanup after reboot. This removes only the copy's Include, drop-in, user and helper. Keep the shared SSH service and firewall rules. Return to Git Bash for the remaining steps.

2. As the installing user, set `key="credential.http://127.0.0.1:${GUILDBOTICS_SERVER_PORT}.helper"` and check `git config --global --get-all "$key"`. Run `git config --global --unset-all "$key"` only if the entries are exactly an empty reset followed by the test copy's CLI with `git-credential`. If mixed with other entries, review them manually before deleting the CLI. Preserve unrelated helpers.
3. Before deleting files, use `readlink` to identify installer links such as `~/.guildbotics/bin/guildbotics`. Unlink only those pointing into the copy. On macOS, also remove the test logs `~/Library/Logs/guildbotics-$GUILDBOTICS_HUB_INSTANCE.log` and `~/Library/Logs/guildbotics-$GUILDBOTICS_HUB_INSTANCE-update.log` only if exclusive to the copy. A second instance named `$GUILDBOTICS_HUB_INSTANCE-update` shares the update log.
4. Clear the read-only Go modules with `GOMODCACHE="$HUB/go/mod" go clean -modcache`. If using separate storage, substitute `$GUILDBOTICS_HUB_STORAGE/Hub-$GUILDBOTICS_HUB_INSTANCE` for `$HUB` in that command. Then remove the verified test directories (`$HUB`, `$GUILDBOTICS_HOME`, `$GUILDBOTICS_CODE_HOST_DATA_DIR` and any separate instance storage).
5. On Linux or macOS, if you ran `forward-setup`, disconnect test clients. As root on the Hub, use the test port for `<port>` throughout. Remove `/etc/ssh/sshd_config.d/00-guildbotics-<port>.conf`. Only after `sshd -t` succeeds, reload sshd (`systemctl reload sshd` or `systemctl reload ssh` on Linux, `launchctl kickstart -k system/com.openssh.sshd` on macOS).

   Still as root, verify `/etc/guildbotics-forward/<port>/managed` exists before removing the account or directory. If missing, stop. On Linux record the UID of `gbf<port>`, run `userdel gbf<port>` and undo the setup mask with `systemctl unmask user@<uid>.service`. On macOS, if `com.apple.access_ssh` exists and lists the account, run `dseditgroup -o edit -d gbf<port> -t user com.apple.access_ssh` first. Then remove the macOS account with `dscl . -delete /Users/gbf<port>`. After successful account removal, delete `/etc/guildbotics-forward/<port>/`.

6. As the installing user, restore the original Hub's environment and run its `builds/current install` to restore the AI CLI user skills overwritten by the copy.

#### Windows forwarding profile cleanup

1. Reboot Windows after removing the account. In elevated Windows PowerShell, set `$sid` to the recorded SID. Check `$profileKey = "HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\$sid"` and compare `ProfileImagePath` with the expected `C:\Users\gbf<port>`. Stop on any mismatch, reused name, reparse point, unexpected files or loaded profile.
2. Run `$p = Get-CimInstance Win32_UserProfile -Filter "SID='$sid'"`. If present, verify `LocalPath`, `Loaded` is false and `Special` is false, then run `$p | Remove-CimInstance`. Verify both the directory and the registry key are gone even if the command succeeds.
3. If removal reports a missing file (0x80070002) and leaves both behind, recheck those safeguards. In an elevated Command Prompt use `rd /s /q "C:\Users\gbf<port>"` with the verified port. Only once the folder is gone, remove the matching registration in elevated PowerShell with `Remove-Item -LiteralPath $profileKey -Recurse`. Check both paths again. Leave other profiles alone.

## First setup and the first ticket

- Open the Hub with `"${GUILDBOTICS_HOME:-$HOME/.guildbotics}/bin/guildbotics" open` (default home `~/.guildbotics`). From **First setup → New workspace**, enter a name and click **Create**. The Hub allocates the directory. The top-left **Workspace** selector (**…** when collapsed) also offers **+ New workspace…** and opens the board. Return through **Settings**. Describe the project, select the LLM and AI CLI tool, enter the provider key, add an active member and create the initial settings.
- In **Settings → Machines** enable member runs and CI on the Hub. In **Agent execution environment**, select the tool and machines after reviewing the terms, build if necessary, wait for readiness and sign in. Use **Verification → Validate settings**. For Linux CI, add the image under **Images → Add image** before pushing the initial default branch. Copy its reference into the job's `image` in `.guildbotics-ci.toml`. See [the first PR example](../../../README.md#from-a-ticket-to-your-first-pr-and-ci-check).
- Edit the member's **Patrol** tab, enable **Configure patrol commands for this member**, select **Ticket-driven workflow** (`workflows/ticket_driven_workflow`) and save. In **Automation → Patrol commands**, enable **Include in service run** and start or restart the service. Assign a Ready ticket and verify the member opens a PR and the checks succeed.

## Backup and restore

The backup service replaces external scheduling and transfer scripts. On the receiving machine use `sh scripts/hub-forward.sh join --hub HOST --backup-dir /mnt/archive --keep-light 24 --keep-full 7` or `powershell -File scripts/hub-forward.ps1 -Action join -Hub HOST -BackupDir D:\Archive -KeepLight 24 -KeepFull 7`. Select Backup when approving, or use `guildbotics machine approve CODE --backup` (add `--runner` if needed). Use a private absolute directory on a filesystem with hard links, outside the managed installation. The receiver controls retention. Repeat join to change it. Leaving or removing the role keeps the copies.

In Settings → Machines, open the Hub and set the interval for light backups (60 minutes by default, excluding CI logs and artifacts) and the daily full backup time (21:00 on the Hub by default). Open a backup machine there to check its destination, retention, last successes and any warnings. The receiver polls once per minute and catches up once per kind after downtime.

Neither backup includes CI images. Keep the trusted source archives for all CPU architectures separately if they cannot be pulled again.

This assumes the Hub distributes trusted client binaries. Keep a separate offline copy inaccessible to the Hub to protect against a compromised software distributor.

Restore on the same operating system as the source Hub. On Windows use Git Bash as the Hub user and a private NTFS staging folder. To recover, keep the lost Hub stopped and copy one completed timestamp directory under `guildbotics-full` or `guildbotics-light` to a private staging directory on the machine that will run the Hub. Preserve its structure and leave the original untouched. On a fresh machine, build a temporary CLI from the root of the release clone matching the backup before `install` creates records. This build needs no embedded VM runtime.

```sh
mkdir -p target/restore
cli=./target/restore/guildbotics
if [ "$(go env GOOS)" = windows ]; then cli="$cli.exe"; fi
scripts/go-build.sh -o "$cli" ./go/cmd/guildbotics
```

For an inspection copy, run `"$cli" server hub-data restore --from /staging/generation --data-dir /new/empty/dir`, then `"$cli" server hub-data check --data-dir /new/empty/dir`.

Before installing or starting the new Hub, export the settings it will be installed with (`GUILDBOTICS_HOME`, `GUILDBOTICS_IDENTITY_ROOT` unless it is the default, `GUILDBOTICS_CODE_HOST_DATA_DIR`) and the original `GUILDBOTICS_SERVER_PORT`, so recorded URLs stay valid. On macOS work in the owner's desktop session, where the keychain opens. On Windows sign in as the original Hub user so Credential Manager is available. On Linux first run `"$cli" server hub-credentials` as the Hub user. Then restore without `--data-dir`:

```sh
"$cli" server hub-data restore --from /staging/generation \
  --from-code-host "$old_code_host" --workspace "$old_workspace=$new_workspace"
```

- The records go to the identity root, the code host directory, the port's server registrations and each workspace's `.guildbotics`. None may hold records yet. Workspaces return to their old paths (the `roots` in the backup's `manifest.json`) unless moved with `--workspace`. Omit `--from-code-host` when the code host directory is unchanged. Upstream credentials are named after that path, and restore refuses a wrong one.
- Member clones are not backed up. `member git prepare` creates them again from the code host. The code host's CI work and microsandbox directories return to this machine's defaults.
- Secret stores open only with the device key that sealed them: the macOS login keychain, Windows Credential Manager, or `$GUILDBOTICS_HOME/hub` on Linux. Otherwise restore empties them and prints what to set again: each secret (`guildbotics secrets ... set`), the upstream accounts and the webhook URL. Backups never include AI CLI tool logins. Sign in again with `guildbotics environment login`.
- With several workspaces, choose one with `"$cli" workspace use WORKSPACE_DIR`. Then have the owner install the Hub and automatic updates with the same settings.

Access stays paused. On the Hub, run `guildbotics machine list`. Compare the backup time with last connections, disconnect lost or unverified machines with `guildbotics machine disconnect ID`, then run `guildbotics machine resume ID` for each trusted machine. Disconnect every machine detached since the backup before resuming any. Sign in again with `guildbotics open`. If the SSH host key changed, verify the new fingerprint against the Hub on each machine and repeat join. A stopped Hub moved by export/import retains its current approvals.

Before resuming CI, read the Linux jobs' `image` fields in each repository's `.guildbotics-ci.toml`. In **Settings → Agent execution environment → Images → Add image**, pull each registry reference by tag on the Hub or load the original archive from its absolute path on the Hub. For archives, register each runner CPU architecture again (CLI equivalent: `guildbotics environment image load --ci IMAGE.tar`). For registry images on additional runners, run `guildbotics runner pull IMAGE` on each. Check that CI is on in **Settings → Machines** and confirm a PR check succeeds. See the archive precautions below before loading.

- To keep the secrets when the old machine still runs, use the transfer below instead.
- To replace live data, stop the Hub, move its records aside and restore into the emptied locations at the same port.

## Transfer a stopped macOS Hub to Linux

1. Use Hub binaries built from the same commit. Before stopping, take a normal backup. Record the Mac service's absolute home, identity, code host and port settings. Stop updates, both Hubs and runners as above and keep them stopped throughout. On the Mac run in the owner's desktop session with those settings exported. On Linux use a fresh, private, absolute `GUILDBOTICS_HOME` on one filesystem, unset `GUILDBOTICS_IDENTITY_ROOT`, set `GUILDBOTICS_CODE_HOST_DATA_DIR="$GUILDBOTICS_HOME/data/code-host"` and export the **same** `GUILDBOTICS_SERVER_PORT` on both sides (default 7878). This preserves the loopback BaseURL. Do not start the new service to provision it.
2. On Linux run `guildbotics server hub-credentials` as the service user to prepare systemd credentials. On each machine run `guildbotics server hub-data transfer-key`. Verify these **public** keys directly on the two consoles or via authenticated SSH before using them as `mac_public` and `linux_public`. Never accept a key from the archive. Never transfer the device keys.
3. Use a nonexistent absolute export path outside the source trees. Protect the directory as a full backup. Only secret stores and tool logins are encrypted, the whole tree is authenticated. Transfer the complete directory over SSH without renaming or adding files, outside the Linux home tree. Allow space on Linux for a private copy, the restored data and a compacted database.

   ```sh
   # Mac
   guildbotics server hub-data export --peer "$linux_public" --to "$export_dir"
   rsync -a "$export_dir/" "$linux_host:$incoming/"
   # Linux
   guildbotics server hub-data import --peer "$mac_public" --from "$incoming"
   guildbotics server hub-data check
   ```

4. On interruption keep services stopped. Repeat export if the directory was never published. Repeat import with the same archive, settings and keys. Leave `$GUILDBOTICS_HOME/.hub-import` intact for resumption. A different archive needs a fresh destination. Never merge a partial import with an existing Hub.
5. Identity is under `identity`, registered workspace records under `workspaces/<number>`. Only the workspace records covered by backup travel. The code host carries its Git repositories, tickets, PRs, runner registrations, attachments, CI logs and artifacts. App token digests survive. The Linux server creates its own device ID and owner token. Browser sessions and active interactive conversations end. Built clients and their build environment (`data/clients`, `data/build`), Git credential cache, clones, snapshots and VMs are local. CI work and VM directories revert to Linux defaults. Keep historical device IDs in completed runs.
6. Have the owner install on Linux with those settings. Check the selected workspace, a registered client and runner, upstream access, webhook delivery, a tool login, a repository and CI history before enabling updates. Keep the Mac stopped for rollback. Securely retire the transfer copies after acceptance.

## Move a stopped Hub

1. Record the canonical absolute paths of `GUILDBOTICS_HOME`, `GUILDBOTICS_CODE_HOST_DATA_DIR`, `GUILDBOTICS_IDENTITY_ROOT`, `GUILDBOTICS_HUB_STORAGE`, each workspace and the code host's `config.toml` setting `[runner] data_dir` (including its `work`, `msb-home`, `member-runs` and client `runtime` subdirectories). Include the defaults under the machine root (`identity`, the runner root `runner` and the Hub runtime `data/msb`). Take a backup. Have the owner stop automatic updates and the Hub (`auto-uninstall`, then `uninstall` on macOS), and stop runners using these directories. Keep both copies offline until verification.
2. Enable ownership on the destination volume. Check the owner of the volume root and each top-level destination folder with `ls -ld`. Give the Hub user ownership of its folders and access through every parent. Use real directories throughout. Symlinks cannot redirect the Hub. An encrypted volume locks on unmount and needs its password to mount again. Ensure it is unlocked before login services start.
3. Copy each distinct tree, including hidden files and the encrypted identity store, into an empty destination. Use a sparse-aware copy such as `rsync -aHS "$source/" "$destination/"`. Compare allocated space with `du -sk` on both trees and verify file contents. Check the CI cache separately. A `tar -S` transfer expanded 30 GB to 171 GB. Keep the source intact. On a different machine the destination keychain must already be able to unlock the copied store. Relocation does not transfer device keys.
4. Set the four environment variables above to their new absolute paths and set `[runner] data_dir` to the new absolute runner root in the copied code host configuration. Use a CLI of the same release as the data. Supply the recorded old paths even if the old disk is gone. Repeat `--workspace` for every changed root. Use disjoint pairs with existing destinations.

   ```sh
   guildbotics server hub-data relocate \
     --from-home "$old_home" --from-code-host "$old_code_host" \
     --workspace "$old_workspace=$new_workspace"
   guildbotics server hub-data check
   ```

5. If interrupted, keep the Hub stopped and rerun the same command. It updates the copied records in place, including the names of upstream credentials and the webhook, disk descriptors and snapshot indexes. Existing backup manifests still describe their original sources. After the check passes, have the owner reinstall with the new settings and original port. Verify the selected workspace, run an isolated command and a CI job, and confirm upstream access and webhook delivery before enabling automatic updates or retiring the source.

## Other machines

| Role | Access | Choose for |
|---|---|---|
| Owner | Use the GuildBotics screens | Machines where you use the screens (also select Member for interactive development) |
| Member | Call agents in interactive mode | Machines running Claude Code, Codex or other interactive agents (also select Owner to use the screens) |
| Runner | Run isolated environments for member runs and CI | A Windows or Linux x86_64 worker or an Apple Silicon Mac |
| Backup | Receive and copy Hub backups | A backup destination |

1. Prepare forwarding once on the Hub. The owner then restarts the Hub.

   - Linux and macOS: an administrator runs `sudo sh scripts/hub-server.sh forward-setup` and checks `sudo sh scripts/hub-server.sh forward-status`.
   - Windows: as owner, build `go build -o target/keys.exe ./go/cmd/hub-accept` in the trusted release checkout. Keep that binary for comparisons. In elevated 64-bit Windows PowerShell as the same owner, use the Hub's working directory and environment (including the explicit port and instance of a copy). Run `.\scripts\hub-accept.ps1 forward-setup` and `.\scripts\hub-accept.ps1 forward-status`. Pass the installed Hub directory as `-InstallDir` and include the instance directory under separate storage, relocated workspaces and other private roots in `-PrivatePath`. Check any reported paths for inherited Users and Authenticated Users access. Restrict access only on dedicated private directories. If a shared parent is listed, use dedicated storage following **Install**. The script adds OpenSSH Server if absent, preserves existing firewall rules, and starts or restarts sshd. Check TCP 22 from the intended network. Both commands check effective settings via a temporary SYSTEM task. Only the dedicated local account runs key lookups and session watches. To remove only forwarding, disconnect clients and stop the Hub. Run `.\scripts\hub-accept.ps1 forward-remove` in the same elevated environment used for setup. Save the printed SID and username and follow **Windows forwarding profile cleanup**.

   Press **Add machine** in **Settings → Machines** and turn on the operating system of the machine to connect. The join command appears once its client is built, next to the host key fingerprint.
2. On the other machine, use the scripts from the same release. Run `sh scripts/hub-forward.sh join --hub HOST` or on Windows `powershell -File scripts/hub-forward.ps1 -Action join -Hub HOST`. Compare the SSH fingerprint before accepting. The script uses a dedicated key.
3. Compare the machine name and approval code on both screens. Choose roles based on how you use the machine, then approve it. Give the Owner and Member roles only to machines that the owner alone uses.
   - To develop with an interactive agent while using the GuildBotics screens, select **Owner and Member**. Interactive agents running under the same OS account as you can also operate the Hub as the owner.
   - To keep agents from acting as the owner, select **Member only** on the machine that runs them. You can't use the GuildBotics screens on that machine.

   If you can't open the approval screen, run `guildbotics machine list` on the Hub. Then run the command for the roles you chose.
   - For **Owner and Member**, run `guildbotics machine approve CODE --owner --member`. The CLI warns that agents can act as the owner.
   - For **Member only**, run `guildbotics machine approve CODE --member`.

4. Join installs the client and any runner service and opens the browser for owners. Repeat join to change roles. Use `status` to check forwarding and `leave` to retire a machine. For a lost machine, disconnect it on the Hub. If recovered, run leave before joining again. Ordinary Git credentials allow fetch only. Use member Git commands to push.

Set `data_dir` in `[runner]` to an absolute path on the disk you want the runner to use. Edit `<machine root>/runner/config.toml` on a client or the code host’s `config.toml` for the Hub’s own runner. The default is `<machine root>/runner`. Under that directory the runner keeps CI jobs and caches in `work`, sandbox images, disks and snapshots in `msb-home`, member run files in `member-runs` and the client runtime in `runtime`. Before upgrading, remove `[ci.executor] work_dir` and `[ci.microsandbox] home`. Either setting prevents startup. Changing the root does not move existing files.

On a Mac that uses an external disk, run `security find-identity -v -p codesigning` and use the SHA-1 of an Apple Development identity with a Team ID. Join or rejoin with `GUILDBOTICS_CLIENT_SIGNING_IDENTITY='SHA-1' sh scripts/hub-forward.sh join --hub HOST`. The client remembers the identity and signs the managed CLI as `local.guildbotics.client` on every update. After renewing the certificate, repeat `join` with the new SHA-1 for the same Team ID. To stop signing, run `leave` and then `join` without setting `GUILDBOTICS_CLIENT_SIGNING_IDENTITY`. In **System Settings → Privacy & Security → Files and Folders**, allow **Removable Volumes** for `guildbotics` once. Signing is optional for internal storage.

On an Apple Silicon Mac, join from the desktop session. The runner uses the login Keychain and a per-user LaunchAgent. Check it with `launchctl print gui/$(id -u)/guildbotics-runner-7878` (adjust the port). Read the latest startup errors in `guildbotics-runner-7878.log` and `hub-forward.log` under `${GUILDBOTICS_HOME:-$HOME/.guildbotics}`. Each LaunchAgent replaces its log on startup. On an amd64 Hub, publish a Linux arm64 image for these runners with `guildbotics environment image load --ci IMAGE.tar` in the Branvil workspace.

Before adding a CI image archive, with that command or with **Add image** in **Settings → Agent execution environment**, prepare the file as follows. The Hub opens the file once, copies it into its data directory, inspects the copy, and registers and loads only that copy. It refuses relative paths, anything but a regular file, and links anywhere in the path. The command resolves links first and prints the path it uses. Three things remain yours to ensure:

- Nothing writes to the file during the import. The Hub cannot tell a file being rewritten from a finished one, so the copy can mix old and new content. Let `docker save` finish first, and keep the file unchanged until the image is shown as added.
- Only you, or the account that runs the Hub, can write to the file and its folders. Anyone else who can may replace the image before the Hub opens it. Avoid shared and temporary folders such as `/tmp`. Use a folder of your own, for example `mkdir -m 700 ~/ci-images`, that the Hub's account can read.
- You trust where the image came from. The inspection checks the archive's format, CPU and tags, not what the image contains, and CI jobs and agent environments run it. For an archive from elsewhere, compare its SHA-256 with the one its provider publishes before adding it.

If the Hub refuses the path, or the copy or its inspection fails, the images registered before stay as they were. A failure to load is different: the Hub registers the copy before loading it into its own runner. The new version then stays registered, and the Hub deletes the previous archive unless another registered image still uses it. CI jobs of that CPU no longer run on the previous version, even where a runner still holds it, and each runner, the Hub's included, keeps trying to load the new one. So before replacing an image, keep the archive of the version in use.

The command reports only that the load failed, so after any import that started but did not succeed, check what is registered:

1. Wait until **Settings → Agent execution environment** no longer shows an image being added. Interrupting the command or closing the dialog does not stop the import.
2. Read `ci/images/catalog.json` under the code host's data directory (`GUILDBOTICS_CODE_HOST_DATA_DIR`, by default `$GUILDBOTICS_HOME/data/code-host`). Each entry's `id` is the SHA-256 of its archive, so compare it with `sha256sum IMAGE.tar` (`shasum -a 256` on macOS). The **Images** list in the settings shows the Hub runner's cache, not what is registered.
3. To use the new version, fix the cause and add its archive again, whether or not it is registered. If the archive itself is damaged, create it again first. Adding the same damaged file does not help.
4. To return to the previous version when the new one is registered, add the previous archive again. It replaces the new version because the tag and CPU are the same. If that import fails too, repeat these steps.

If you suspect a bad copy was added, replace it in the same way with a correct archive of the same tag and CPU.

To also run CI jobs with `os = "macos"` on that Mac, each in a macOS VM of its own, prepare it as follows. It needs macOS 26 or later and about 100 GB of free space. `guildbotics runner doctor` shows what is still missing on its `macOS VM` line, and so does the runner's detail in **Settings → Machines**. Without this preparation the runner keeps running Linux jobs.

1. Install the tools with `brew install openai/tools/tart openai/tools/softnet`.
2. Let Softnet restrict the VMs' network: `sudo chown root "$(realpath /opt/homebrew/bin/softnet)"`, then `sudo chmod u+s "$(realpath /opt/homebrew/bin/softnet)"`. `brew upgrade` removes this permission, so grant it again after each upgrade.
3. Build and register the image of each repository's macOS jobs while no macOS job runs. The repository decides what is in its image and how to build it. An image is a stopped Tart VM named `image-<SHA-256>` under `TART_HOME=DIRECTORY/tart`, where DIRECTORY is the `macOS VM directory` that `guildbotics runner doctor` prints, with the Tart guest agent inside. Name it after a SHA-256 of its contents, then record it in `DIRECTORY/images.json` under the name the jobs give as `image`: `{"NAME": "sha256:<SHA-256>"}`.
4. Keep the Mac from sleeping on AC power (`sudo pmset -c sleep 0`). A macOS VM needs the unlocked login Keychain, so log in after a restart. While the Mac is asleep, logged out or updating, its jobs wait and the checks of pull requests show which machine they wait for. To let them fail instead, turn off the machine's CI or disconnect the machine.

For the macOS jobs of the GuildBotics repository itself, do step 3 with `scripts/macos-ci-image.sh DIRECTORY` from a checkout. Run it again after the Go version in `go.mod` changes or to take up a newer macOS.

### Windows CI on a joined Windows 11 Pro x64 runner

Linux jobs continue to use Microsandbox. Jobs with `os = "windows"` use a separate Hyper-V isolated container for each attempt and share the machine's CI limits. They need an interactive administrator session. The CLI and the Hub tunnel stay at ordinary privilege. Keep the scheduled task at Limited unless the owner explicitly opts into Windows jobs.

1. Check [Windows container prerequisites](https://learn.microsoft.com/en-us/virtualization/windowscontainers/deploy-containers/system-requirements). Enable Hyper-V, Containers and the Hyper-V PowerShell module, restart, sign in and install Git for Windows under Program Files. Agree on a maintenance window with the owner. Pause assignments at the Hub, drain both CI and member runs, disable and stop only the joined user's `guildbotics-runner-<SID>-<port>` task. Keep its previous task definition for rollback. Leave the tunnel running.
2. From an elevated session of the same user, prepare a **new, administrator-owned** `%ProgramFiles%\GuildBotics\WindowsCI` (ROOT below). Only Administrators and SYSTEM may change ROOT, its ancestors, contents, task definition and temporary files. Use owner Administrators with an inheritable full-control ACL for SYSTEM and Administrators only (SDDL `O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)`) on ROOT before creating any children. Reject user-owned directories, inherited write access, junctions or symbolic links. Do not reuse user runtime or configuration directories. Place the Hub's Windows client with the embedded supervisor at `ROOT\setup\guildbotics.exe`. Before running it, compare its SHA-256 with the digest in `$GUILDBOTICS_HOME/data/clients` obtained on the authenticated Hub through an independent trusted channel. Do not take the digest from the same download or a local forwarding port.
3. On the Hub itself run `guildbotics server windows-release-key` to create or read the public key. The private seed stays in the encrypted Hub vault. Transfer the public key through the same independent trusted channel as the initial SHA-256. Never enroll a key supplied by the local forwarding port.

   To use another disk, do this **before setup**, with the task stopped. Create a fresh local NTFS directory such as `D:\GuildBoticsRunner` with the owner and inheritable ACL from step 2. Check the entire path including the volume root. Administrators, SYSTEM or TrustedInstaller must own the ancestors. The volume root may grant Modify to Authenticated Users. On every ancestor, including the volume root, reject grants to other accounts of Delete subfolders and files, Change permissions, Take ownership, Generic Write or Generic All. On intermediate directories also reject Delete and Write attributes. Avoid junctions, mount points and symbolic links. Choose another location if the checks fail. Do not loosen permissions or change the ACL of a shared volume to make setup pass.

   Create `ROOT\runner` under the protected ACL if needed. In `ROOT\runner\config.toml` set:

   ```toml
   [runner]
   data_dir = 'D:\GuildBoticsRunner'
   ```

   Without this setting the data stays in `ROOT\runner`. Setup and startup check the selected directory and create or check `work`, `msb-home`, `member-runs`, `runtime` and `native` under it. Keep the configuration, binaries, release key and update staging under ROOT. Changing disks does not migrate data. Repeat steps 5–7 for every required image and verify the new paths in doctor. For an existing public network, preserve the protected `native\network.json` registration under the new protected `native` directory while stopped and verify the switch before resuming. Never recreate an existing NAT.

4. Use the joined port in `GUILDBOTICS_SERVER_PORT`. From ROOT run `.\setup\guildbotics.exe runner windows-setup <verified SHA-256 hex> <Hub public key hex>`. For public networking, add `--subnet <unused-private-IPv4-/24> --dns <public-IPv4-resolver>` once, **only** after checking HCN, WinNAT, Hyper-V, WSL and VPN routes and obtaining approval to create the dedicated NAT. Never replace an existing network. The runner checks the dedicated switch and installs its WFP blocks before attaching an endpoint. Without this setup, networked jobs fail to start. Offline jobs have no endpoint.
5. Choose a compatible Windows Server Core release on [Microsoft Container Registry](https://mcr.microsoft.com/en-us/product/windows/servercore/tags). From the signed-in development machine, fetch the tag index with `Invoke-RestMethod https://mcr.microsoft.com/v2/windows/servercore/manifests/ltsc2022 -Headers @{Accept="application/vnd.docker.distribution.manifest.list.v2+json"}`. Select the approved `windows/amd64` child manifest digest from `manifests` for the intended OS build. Confirm it against the trusted image recipe. From ROOT run `.\bin\guildbotics.exe runner windows-image <job-image-name> sha256:<manifest-hex>`. The command downloads the pinned manifest and blobs directly from MCR, verifies them before HCS import and registers the image. Use only approved images supporting ContainerUser, PowerShell and tar. Keep the imported License.txt. Do not run repository scripts as administrator.
6. For custom tools, build on the target without elevation and pass the absolute path of a trusted local OCI image layout as the final argument to `windows-image`. Pin its child manifest independently. Supply the manifest, config and all gzip layers under `blobs/sha256/`. Keep the recipe in the consuming repository. Do not redistribute Windows images through GuildBotics. Check the [Microsoft terms](https://learn.microsoft.com/en-us/virtualization/windowscontainers/images-eula) and License.txt. The intended use is building and testing the owner’s software on their own Windows 11 Pro development machine, including scheduled unattended tests while signed in. Reassess the applicable agreements for remote-only machines, multiple users, third-party CI hosting or redistribution.
7. Check the Interactive / Highest task and the runner detail on the Hub. To diagnose the protected installation use `.\bin\guildbotics.exe runner doctor` with `GUILDBOTICS_HOME` set to ROOT in the elevated shell only. Verify Linux and Windows images and member capacity before resuming assignments. Log in after restart. The protected worker verifies a fresh Hub signature, target, version, SHA-256 and a startup probe before its supervisor replaces it automatically. The ordinary CLI installer stays separate. To replace the supervisor or rotate the pinned key, repeat the drain, independent verification and setup without network flags. If necessary restore the disabled previous task with the original Limited principal before restarting it.

Linux runners need x86_64, glibc 2.36+, Git, libcap-ng, systemd 256+, and read/write access to `/dev/kvm`. Join from a desktop session. The service loads an encrypted systemd credential and uses lingering to start after reboot. Check `journalctl --user -u guildbotics-runner-<port>`.
Clients use the Hub's workspace selection. Keep only the managed Git helper for the Hub origin.
- GitHub upstream: the reader needs Checks and Actions read-only (classic: `repo`). Point the owner webhook at a channel no member watches.
