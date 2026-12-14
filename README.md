<h1>GuildBotics</h1>

[English](https://github.com/GuildBotics/GuildBotics/blob/main/README.md) • [日本語](https://github.com/GuildBotics/GuildBotics/blob/main/README.ja.md)

GuildBotics runs AI CLI tools such as Claude Code, Codex and Grok Build as members of your development team. Each member has its own name, accounts, roles and memory. The AI CLI tool does the investigation, coding and judgment; every external action the member takes (commits, pull requests, comments, chat posts, memory writes) goes through one CLI, `guildbotics member`, which executes and records it.

GuildBotics includes a code host with repositories, pull requests, CI and tickets. Use it in place of GitHub, or have a repository follow a GitHub repository and send only finished pull requests there. You work with the same member in two ways: **together**, by calling it into your AI CLI session in the repository you have open, or by **delegating** a ticket or a Slack message, which it carries through to a pull request or a reply.

## Important Notice (Disclaimer)

- This software is in alpha version. There is a very high possibility of breaking incompatible changes in the future, and malfunctions are expected to occur frequently, so use in production environments is not recommended.
- The author and distributor assume no responsibility for malfunctions of this software or damages caused thereby. In particular, due to malfunctions or runaway of AI agents, there is a possibility of fatal destruction to the system in use or external services, data loss, and leakage of confidential data. Use at your own risk and verify in an isolated test environment.

## What You Need

- The Hub, where GuildBotics and the members run: Linux with KVM access and systemd user services, or an Apple Silicon Mac. Both need Git, Go at the version in `go.mod` or later (`scripts/hub-server.sh` builds with it), and Node.js 24 with npm.
- An API key for OpenAI, Anthropic or Google Gemini, and an account for Codex, Claude Code or Grok Build.
- Other machines (Windows, Linux or macOS) need only an OpenSSH client. Enable the OpenSSH server on Linux or Remote Login on macOS on the Hub.

## Getting Started

On the Hub:

```sh
git clone https://github.com/GuildBotics/GuildBotics.git
cd GuildBotics
npm ci && npm run build --workspace desktop
scripts/go-build.sh --embed-runtime -o target/go/guildbotics ./go/cmd/guildbotics
target/go/guildbotics install
"$HOME/.guildbotics/bin/guildbotics" server start
```

In another terminal, run `"$HOME/.guildbotics/bin/guildbotics" open`. The browser opens the screens (`http://127.0.0.1:7878`) with a link that expires after 60 seconds. On Linux, make sure the user service can access an unlocked Secret Service keyring. On macOS, allow Keychain access for `GuildBotics` with **Always Allow**.

In **First setup**:

1. **Workspace**: the folder that holds the project's GuildBotics settings. Keep it outside your repositories, for example `~/teams/myproject` next to `~/repos/myproject`.
2. **LLM / AI CLI tools**: choose the default LLM and AI CLI tool and enter the LLM API key.
3. **Agent execution environment**: click **Build**, then **Log in** to the AI CLI tool.
4. **Members**: add at least one member.
5. Click **Create initial settings**, then **Settings → Verification → Validate settings**. Run the `translate` command in **Edit Command** to see the LLM answer.

To run the Hub as a user service and update it automatically, ask an AI CLI in the clone (below) to set up `scripts/hub-server.sh install` and `auto-install`. Use a separate clone for automatic updates. On Linux, installation enables lingering so the service starts at boot. Only macOS needs an Apple Development signing identity.

## Use It from Another Machine

1. Add the machine's public key (`ssh-keygen -t ed25519` creates one) to the Hub's `~/.ssh/authorized_keys`.
2. Run `ssh <Hub>` once and accept the host key after comparing it with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the Hub.
3. Get `scripts/hub-forward.sh` (macOS, Linux) or `scripts/hub-forward.ps1` (Windows) from this repository and keep the port forwarded:
   - `sh hub-forward.sh install --hub <Hub> --port 7878`; on Linux, to use a key through ssh-agent, add `--agent-socket <stable absolute path of the agent socket>`.
   - `powershell -ExecutionPolicy Bypass -File hub-forward.ps1 -Action install -Hub <Hub> -Port 7878`
4. Run `ssh <Hub> '~/.guildbotics/bin/guildbotics open --print'` and open the printed link in the browser.
5. For the CLI, download the client in **Settings → This machine**, run its `install`, then `guildbotics connect` and approve in the browser. It updates itself to the Hub's build.
   On an Apple Silicon Mac, choose **macOS (Apple Silicon)**. In the download directory, run `chmod +x guildbotics` and `./guildbotics install`. If macOS blocks the first launch, verify that you downloaded `guildbotics` from your own Hub. Only then go to **System Settings → Privacy & Security**, choose **Open Anyway** for `guildbotics`, and retry `./guildbotics install`. Make sure `~/.local/bin` is on your PATH before connecting. The client uses macOS Keychain through `/usr/bin/security` for the member CLI and the Git helper installed by `install`.
6. To make a Windows or Linux machine a CI runner, run `guildbotics runner join` and approve the runner in the browser.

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

- Ticket work and `guildbotics member git` act on code host repositories: create the repository in **Settings → Repositories** and point your checkout's `origin` at the repository's **Clone URL**.
- Commands start in a private directory for each run on the Hub or another runner. The host environment and local checkout stay on the device. Files selected in the editor are read-only. Network access requires permission in the workspace's `intelligences/agent_environment.yml`.
- With a GitHub upstream, every member that authors pull requests needs its own GitHub account; dependency alerts need Dependabot alerts read access.

## License

See [LICENSE](LICENSE).
