<h1>GuildBotics</h1>

GuildBotics runs AI CLI tools such as Claude Code, Codex and Grok Build as members of your development team. Each member has its own name, accounts, roles and memory. The AI CLI tool does the investigation, coding and judgment; every external action the member takes (commits, pull requests, comments, chat posts, memory writes) goes through one CLI, `guildbotics member`, which executes and records it. GuildBotics includes a code host with repositories, pull requests, CI and tickets, and can follow a GitHub repository.

## Important Notice (Disclaimer)

- This software is in alpha version. There is a very high possibility of breaking incompatible changes in the future, and malfunctions are expected to occur frequently, so use in production environments is not recommended.
- The author and distributor assume no responsibility for malfunctions of this software or damages caused thereby. In particular, due to malfunctions or runaway of AI agents, there is a possibility of fatal destruction to the system in use or external services, data loss, and leakage of confidential data. Use at your own risk and verify in an isolated test environment.

## Getting Started

The Hub runs on an Apple Silicon Mac with Git, the Rust toolchain pinned in `rust-toolchain.toml`, and Node.js 24.

```sh
git clone https://github.com/GuildBotics/GuildBotics.git
cd GuildBotics
npm ci && npm run build --workspace desktop
cargo build --locked -p guildbotics
target/debug/guildbotics install
"$HOME/.guildbotics/bin/guildbotics" server start
```

In another terminal, run `"$HOME/.guildbotics/bin/guildbotics" open` and follow **First setup** in the browser. `install` also adds the `guildbotics` skill to the AI CLI tools it finds; ask one of them to work as a member, or to set up, operate or troubleshoot GuildBotics, and it reads this repository's code and skills to do so.

## License

See [LICENSE](LICENSE).
