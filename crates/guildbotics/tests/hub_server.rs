//! Exercise the Hub script with a real Git source tree and stubbed OS tools.
#![cfg(unix)]

#[path = "../../gb-base/tests/support/process.rs"]
mod process;

use std::{
    fs,
    os::unix::fs::{PermissionsExt, symlink},
    path::{Path, PathBuf},
    process::{Command, Output},
};

const SCRIPT: &str = include_str!("../../../scripts/hub-server.sh");
const TOOLS: &str = include_str!("../../../tests/fixtures/hub-tools.sh");
const IDENTITY: &str = "0123ABCD";
const IDENTITIES: &str =
    "  1) 0123ABCD \"Apple Development: Fixture (TEAM)\"\n     1 valid identities found\n";

struct Hub {
    temp: tempfile::TempDir,
    home: PathBuf,
    repo: PathBuf,
    path: String,
}

impl Hub {
    fn new() -> Self {
        let temp = tempfile::tempdir().unwrap();
        let root = temp.path();
        // HOME reaches the real directory through a link, as a path may on macOS.
        let home = root.join("home link");
        let repo = root.join("checkout");
        let tools = root.join("tools");
        for directory in [
            &root.join("home with spaces"),
            &repo.join("scripts"),
            &tools,
            &root.join("branvil"),
        ] {
            fs::create_dir_all(directory).unwrap();
        }
        symlink(root.join("home with spaces"), &home).unwrap();
        fs::write(repo.join("scripts/hub-server.sh"), SCRIPT).unwrap();
        // As Git checks it out, so that guidance can run it by its path.
        fs::set_permissions(
            repo.join("scripts/hub-server.sh"),
            fs::Permissions::from_mode(0o755),
        )
        .unwrap();
        fs::write(
            repo.join("hub-update.json"),
            "{\"manual_update_version\":0,\"instructions\":null}",
        )
        .unwrap();
        fs::write(root.join("os"), "Darwin\n").unwrap();
        fs::write(root.join("identities"), IDENTITIES).unwrap();
        let stub = tools.join("stub");
        fs::write(&stub, TOOLS).unwrap();
        fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();
        for name in [
            "uname",
            "id",
            "launchctl",
            "npm",
            "node",
            "cargo",
            "plutil",
            "security",
            "codesign",
            "rustc",
            "sleep",
        ] {
            symlink(&stub, tools.join(name)).unwrap();
        }
        let path = format!("{}:/usr/local/bin:/usr/bin:/bin", tools.display());
        let hub = Self {
            temp,
            home,
            repo,
            path,
        };
        hub.git(&["init", "-q"]);
        fs::create_dir_all(hub.repo.join("crates/branvil/src")).unwrap();
        hub.schema(10);
        hub.commit("old");
        hub
    }

    fn root(&self) -> &Path {
        self.temp.path()
    }

    fn builds(&self) -> PathBuf {
        self.home
            .join("Library/Application Support/GuildBotics/Hub/builds")
    }

    fn plist(&self) -> PathBuf {
        self.home
            .join("Library/LaunchAgents/local.guildbotics.plist")
    }

    fn command(&self, program: &str) -> Command {
        let mut command = Command::new(program);
        command
            .current_dir(&self.repo)
            .env_clear()
            .env("HOME", &self.home)
            .env("PATH", &self.path)
            .env("FAKE_ROOT", self.root())
            .env("GUILDBOTICS_TEST_BINARY", env!("CARGO_BIN_EXE_guildbotics"))
            .env(
                "GUILDBOTICS_CODE_HOST_DATA_DIR",
                self.root().join("branvil"),
            )
            .env("GIT_CONFIG_GLOBAL", "/dev/null")
            .env("GIT_CONFIG_NOSYSTEM", "1")
            .env("GIT_AUTHOR_NAME", "Fixture")
            .env("GIT_AUTHOR_EMAIL", "fixture@example.test")
            .env("GIT_COMMITTER_NAME", "Fixture")
            .env("GIT_COMMITTER_EMAIL", "fixture@example.test")
            // Older than any build, so extracted sources must not keep this time.
            .env("GIT_AUTHOR_DATE", "2001-01-01T00:00:00Z")
            .env("GIT_COMMITTER_DATE", "2001-01-01T00:00:00Z");
        command
    }

    fn git(&self, args: &[&str]) {
        let result = self.command("git").args(args).output().unwrap();
        assert!(result.status.success(), "{}", text(&result));
    }

    fn commit(&self, name: &str) {
        fs::write(self.repo.join("build-id"), name).unwrap();
        self.git(&["add", "scripts", "build-id", "hub-update.json", "crates"]);
        self.git(&["commit", "-qm", name]);
    }

    /// Runs `action` as the owner does: install is given the signing identity.
    fn run(&self, action: &str, port: Option<&str>, success: bool) -> Output {
        let mut env = vec![];
        if let Some(port) = port {
            env.push(("GUILDBOTICS_SERVER_PORT", port));
        }
        if action == "install" {
            env.push(("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY));
        }
        self.run_with(action, &env, success)
    }

    fn run_with(&self, action: &str, env: &[(&str, &str)], success: bool) -> Output {
        for file in ["calls", "actions"] {
            fs::write(self.root().join(file), "").unwrap();
        }
        let result = self
            .command("sh")
            .envs(env.iter().copied())
            .args(["scripts/hub-server.sh", action])
            .output()
            .unwrap();
        assert_eq!(result.status.success(), success, "{}", text(&result));
        result
    }

    /// An existing storage directory, by its physical path as the Hub records it.
    fn storage(&self, name: &str) -> PathBuf {
        let path = self.root().join(name);
        fs::create_dir(&path).unwrap();
        fs::canonicalize(path).unwrap()
    }

    /// Records the calls of a real tool, which still does the work.
    fn link_tool(&self, name: &str) {
        let tools = self.root().join("tools");
        symlink(tools.join("stub"), tools.join(name)).unwrap();
    }

    fn calls_contain(&self, call: &str) -> bool {
        self.lines("calls").contains(call)
    }

    fn lines(&self, name: &str) -> String {
        fs::read_to_string(self.root().join(name)).unwrap()
    }

    fn mark(&self, name: &str) {
        fs::write(self.root().join(name), "").unwrap();
    }

    /// Makes launchd's start of `build` fail.
    fn fail_start(&self, build: &str) {
        fs::write(self.root().join("fail-start"), build).unwrap();
    }

    /// The build the running copy names as its source.
    fn installed_build(&self) -> PathBuf {
        let program = fs::read_to_string(self.builds().join("current")).unwrap();
        let source = program
            .lines()
            .find_map(|line| line.strip_prefix("# source: "))
            .unwrap();
        Path::new(source).join("guildbotics-bin")
    }

    /// The executable launchd runs: a copy of the active build signed by `identity`.
    fn assert_runs_signed_by(&self, build: &str, identity: &str) {
        let current = self.builds().join("current");
        assert!(!current.is_symlink());
        let program = fs::read_to_string(current).unwrap();
        assert!(
            program.contains(&format!("# build: {build}\n")),
            "{program}"
        );
        assert!(program.contains(&format!("# signed: {identity} local.guildbotics\n")));
    }

    fn assert_runs_signed(&self, build: &str) {
        self.assert_runs_signed_by(build, IDENTITY);
    }

    /// The update stopped before switching: the old build still runs.
    fn assert_still_runs_old(&self, old: &Path) {
        assert_eq!(self.installed_build(), old);
        self.assert_runs_signed("old");
        assert_eq!(self.lines("holder"), "42\n");
        assert!(!self.lines("calls").contains("current|server|stop"));
        assert!(!self.builds().join("update-from").exists());
    }

    fn install(&self) {
        self.run("install", None, true);
    }

    /// The revision directories that keep a build's source tree.
    fn source_trees(&self) -> Vec<String> {
        let mut trees: Vec<_> = fs::read_dir(self.builds())
            .unwrap()
            .map(|entry| entry.unwrap().path())
            .filter(|path| path.is_dir() && !path.is_symlink())
            .map(|path| path.file_name().unwrap().to_string_lossy().into_owned())
            .collect();
        trees.sort();
        trees
    }

    /// Runs pasted guidance in a shell that sets another Hub's settings, and
    /// returns the settings the Hub program then ran with.
    fn run_guidance(&self, command: &str) -> String {
        let _ = fs::remove_file(self.root().join("settings"));
        self.command("sh")
            .args(["-c", command])
            .env("GUILDBOTICS_HOME", "/other/home")
            .env("GUILDBOTICS_CODE_HOST_DATA_DIR", "/other/branvil")
            .env("GUILDBOTICS_IDENTITY_ROOT", "/other/identity")
            .env("GUILDBOTICS_SERVER_PORT", "1")
            .env("GUILDBOTICS_HUB_INSTANCE", "other")
            .output()
            .unwrap();
        self.lines("settings")
    }

    fn settings(&self, home: &Path) -> String {
        format!(
            "home={} code-host={} identity=unset port=unset\n",
            home.display(),
            self.root().join("branvil").display()
        )
    }

    fn installed_tree(&self) -> String {
        let build = self.installed_build();
        build
            .parent()
            .unwrap()
            .file_name()
            .unwrap()
            .to_string_lossy()
            .into_owned()
    }
}

/// The command a message gives between `before` and `after`.
fn guidance(message: &str, before: &str, after: &str) -> String {
    let rest = &message[message.find(before).expect(before) + before.len()..];
    rest[..rest.find(after).expect(after)].to_owned()
}

fn text(result: &Output) -> String {
    format!(
        "{}{}",
        String::from_utf8_lossy(&result.stdout),
        String::from_utf8_lossy(&result.stderr)
    )
}

fn in_order(haystack: &str, needles: &[&str]) {
    let mut rest = haystack;
    for needle in needles {
        rest = rest
            .split_once(needle)
            .unwrap_or_else(|| panic!("missing {needle:?} in {rest:?}"))
            .1;
    }
}

fn assert_startup_guidance(out: &Output) {
    let output = text(out);
    assert!(output.contains("Keychain access"));
    assert!(output.contains("Documents folder access"));
}

#[test]
fn install_runs_one_server_at_login_and_installs_the_cli() {
    let hub = Hub::new();
    let out = hub.run("install", Some("9876"), true);
    let plist = fs::read_to_string(hub.plist()).unwrap();
    let log = hub.home.join("Library/Logs/guildbotics.log");
    let current = hub.builds().join("current");
    for entry in [
        format!(
            "<key>ProgramArguments</key><array><string>{}</string><string>server</string><string>start</string></array>",
            current.display()
        ),
        format!("<key>PATH</key><string>{}</string>", hub.path),
        "<key>GUILDBOTICS_SERVER_PORT</key><string>9876</string>".into(),
        "<key>RunAtLoad</key><true/>".into(),
        "<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>".into(),
        "<key>ExitTimeOut</key><integer>91</integer>".into(),
        format!(
            "<key>StandardOutPath</key><string>{}</string>",
            log.display()
        ),
        format!(
            "<key>StandardErrorPath</key><string>{}</string>",
            log.display()
        ),
    ] {
        assert!(plist.contains(&entry), "{entry}");
    }
    in_order(
        &hub.lines("calls"),
        &[
            "launchctl|enable|gui/1234/local.guildbotics",
            "launchctl|bootstrap|gui/1234|",
        ],
    );
    in_order(
        &hub.lines("calls"),
        &[
            "security|find-identity|-v|-p|codesigning",
            "npm|ci",
            &format!("codesign|--force|-s|{IDENTITY}|-i|local.guildbotics|"),
            "launchctl|bootstrap|",
        ],
    );
    assert!(hub.lines("actions").contains("old|install\n"));
    assert!(text(&out).contains(log.to_str().unwrap()));
    assert_startup_guidance(&out);
    assert_eq!(
        fs::read_to_string(hub.installed_build().parent().unwrap().join("build-id")).unwrap(),
        "old"
    );
    hub.assert_runs_signed("old");
    // Cargo rebuilds a source tree only when it is newer than the last build.
    let extracted = fs::metadata(hub.installed_build().parent().unwrap().join("build-id"))
        .unwrap()
        .modified()
        .unwrap();
    assert!(extracted > std::time::SystemTime::now() - std::time::Duration::from_secs(3600));
    assert_eq!(
        fs::read_to_string(hub.builds().parent().unwrap().join("signing-identity")).unwrap(),
        format!("{IDENTITY}\n")
    );
}

#[test]
fn install_needs_a_signing_identity_before_building() {
    let hub = Hub::new();
    let out = hub.run_with("install", &[], false);
    assert!(text(&out).contains("GUILDBOTICS_HUB_SIGNING_IDENTITY"));
    assert!(!hub.lines("calls").contains("npm|"));
    assert!(!hub.plist().exists());
}

#[test]
fn install_rejects_unsafe_service_paths() {
    let hub = Hub::new();
    let multiline = hub.root().join("hub\nstate");
    for (key, path) in [
        ("GUILDBOTICS_CODE_HOST_DATA_DIR", "relative"),
        ("GUILDBOTICS_HOME", "relative"),
        ("GUILDBOTICS_HOME", multiline.to_str().unwrap()),
    ] {
        hub.run_with(
            "install",
            &[("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY), (key, path)],
            false,
        );
        assert!(!hub.calls_contain("cargo|"));
        assert!(!hub.calls_contain("launchctl|"));
        assert!(!hub.plist().exists());
    }
}

#[test]
fn install_leaves_an_unspecified_port_to_the_server() {
    let hub = Hub::new();
    hub.install();
    let plist = fs::read_to_string(hub.plist()).unwrap();
    assert!(!plist.contains("GUILDBOTICS_SERVER_PORT"));
    assert!(plist.contains("<key>GUILDBOTICS_CODE_HOST_DATA_DIR</key>"));
}

#[test]
fn install_leaves_an_existing_server_alone() {
    let hub = Hub::new();
    fs::write(hub.root().join("holder"), "999\n").unwrap();
    let out = hub.run("install", None, false);
    assert!(text(&out).contains("A GuildBotics server is running"));
    assert!(!hub.plist().exists());
    assert!(!hub.lines("actions").contains("server|stop"));
    assert!(!hub.lines("calls").contains("launchctl|bootstrap"));
    assert_eq!(hub.lines("holder"), "999\n");
}

#[test]
fn reinstall_replaces_only_a_stopped_agent() {
    let hub = Hub::new();
    hub.install();
    hub.run("install", None, false);
    assert!(!hub.lines("actions").contains("server|stop"));
    assert!(!hub.lines("calls").contains("launchctl|bootout"));
    fs::remove_file(hub.root().join("holder")).unwrap();
    fs::remove_file(hub.root().join("job-pid")).unwrap();
    // The reused build is signed again with the identity given now.
    let renewed = "Apple Development: Renewed (TEAM)";
    fs::write(
        hub.root().join("identities"),
        format!("  1) 4567CDEF \"{renewed}\"\n{IDENTITIES}"),
    )
    .unwrap();
    hub.run_with(
        "install",
        &[("GUILDBOTICS_HUB_SIGNING_IDENTITY", renewed)],
        true,
    );
    in_order(
        &hub.lines("calls"),
        &[
            "launchctl|bootout|",
            "launchctl|enable|",
            "launchctl|bootstrap|",
        ],
    );
    assert!(!hub.lines("calls").contains("npm|"));
    hub.assert_runs_signed_by("old", renewed);
}

#[test]
fn install_leaves_a_different_installed_build_to_update() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    fs::remove_file(hub.root().join("holder")).unwrap();
    fs::remove_file(hub.root().join("job-pid")).unwrap();
    hub.commit("new");
    let out = hub.run("install", None, false);
    assert!(text(&out).contains("A different build is installed. Run:"));
    assert_eq!(hub.installed_build(), old);
    assert!(!hub.lines("calls").contains("launchctl|bootstrap"));
}

#[test]
fn every_unload_waits_until_launchd_no_longer_lists_the_agent() {
    let hub = Hub::new();
    let assert_unloads = |count| {
        let calls = hub.lines("calls");
        let unloads = calls
            .split("launchctl|bootout|")
            .skip(1)
            .collect::<Vec<_>>();
        assert_eq!(unloads.len(), count);
        for unload in unloads {
            assert_eq!(unload.lines().filter(|line| *line == "sleep|1").count(), 1);
        }
    };
    // An install whose start fails leaves no listed job behind.
    hub.mark("slow-bootout");
    hub.fail_start("old");
    hub.run("install", None, false);
    assert_unloads(1);
    assert!(!hub.root().join("loaded").exists());
    fs::remove_file(hub.root().join("slow-bootout")).unwrap();
    fs::remove_file(hub.root().join("fail-start")).unwrap();
    hub.install();
    let old = hub.installed_build();
    // launchd keeps listing the job briefly after bootout returns.
    hub.mark("slow-bootout");
    hub.run("restart", None, true);
    assert_unloads(1);
    assert_eq!(hub.lines("holder"), "42\n");

    hub.commit("new");
    hub.fail_start("new");
    let out = hub.run("update", None, false);
    assert_unloads(2);
    assert!(text(&out).contains("The previous build is running again"));
    assert_eq!(hub.installed_build(), old);

    hub.run("uninstall", None, true);
    assert_unloads(1);
    assert!(!hub.root().join("loaded").exists());
    fs::remove_file(hub.root().join("fail-start")).unwrap();
    hub.install();
    assert_eq!(hub.lines("holder"), "42\n");

    // A reinstall replaces the stopped agent that launchd still lists.
    fs::remove_file(hub.root().join("holder")).unwrap();
    fs::remove_file(hub.root().join("job-pid")).unwrap();
    hub.install();
    assert_unloads(1);
    assert_eq!(hub.lines("holder"), "42\n");
}

#[test]
fn restart_waits_for_graceful_stop_before_bootstrap() {
    let hub = Hub::new();
    hub.install();
    hub.run("restart", None, true);
    in_order(
        &hub.lines("calls"),
        &[
            "current|server|stop",
            "launchctl|bootout|",
            "launchctl|bootstrap|",
        ],
    );
    assert_eq!(hub.lines("holder"), "42\n");
}

#[test]
fn hub_operations_leave_a_server_outside_the_launch_agent_running() {
    let hub = Hub::new();
    hub.install();
    fs::write(hub.root().join("holder"), "999\n").unwrap();

    for action in ["restart", "update"] {
        hub.run(action, None, false);

        assert_eq!(hub.lines("holder"), "999\n");
        assert_eq!(hub.lines("job-pid"), "42\n");
        assert!(!hub.calls_contain("current|server|stop"));
        assert!(!hub.calls_contain("launchctl|bootout|"));
    }
}

#[test]
fn stop_failure_leaves_the_job_and_build_alone() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.mark("fail-stop");
    hub.run("restart", None, false);
    assert!(!hub.lines("calls").contains("launchctl|bootstrap"));
    assert!(!hub.lines("calls").contains("launchctl|bootout"));
    assert_eq!(hub.installed_build(), old);
    assert_eq!(hub.lines("holder"), "42\n");
}

#[test]
fn update_builds_and_rehearses_before_stopping_the_old_server() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    let out = hub.run("update", None, true);
    in_order(
        &hub.lines("calls"),
        &[
            "npm|ci",
            "npm|run|build|--workspace|desktop",
            "cargo|build|--release|--locked|-p|guildbotics|--target-dir|",
            "current|server|hub-data|backup|--to|",
            "guildbotics-bin|server|hub-data|restore|--from|",
            "guildbotics-bin|server|hub-data|upgrade|--data-dir|",
            "current|server|stop",
            "launchctl|bootout|",
            "guildbotics-bin|server|hub-data|upgrade\n",
            "launchctl|bootstrap|",
            "current|install",
            "current|environment|prune",
        ],
    );
    // The identity install recorded signs the new build; macOS does not ask again.
    in_order(
        &hub.lines("calls"),
        &[
            "security|find-identity|",
            "cargo|build|",
            &format!("codesign|--force|-s|{IDENTITY}|-i|local.guildbotics|"),
            "current|server|hub-data|backup|",
        ],
    );
    hub.assert_runs_signed("new");
    assert!(!text(&out).contains("Keychain access"));
    let plist = fs::read_to_string(hub.plist()).unwrap();
    assert!(plist.contains("<key>ExitTimeOut</key><integer>92</integer>"));
    assert!(plist.contains(&format!("<key>PATH</key><string>{}</string>", hub.path)));
    assert_ne!(hub.installed_build(), old);
    assert!(!hub.builds().join("update-from").exists());
}

#[test]
fn an_update_removes_only_builds_that_nothing_runs() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_tree();
    // An interrupted build leaves its source tree behind.
    fs::create_dir_all(hub.builds().join("interrupted/node_modules")).unwrap();
    let elsewhere = hub.root().join("elsewhere");
    fs::create_dir(&elsewhere).unwrap();
    symlink(&elsewhere, hub.builds().join("linked")).unwrap();
    hub.commit("new");
    hub.fail_start("new");
    hub.run("update", None, false);
    // A rollback runs the previous build, from its source tree.
    assert!(hub.source_trees().contains(&old));

    fs::remove_file(hub.root().join("fail-start")).unwrap();
    hub.run("update", None, true);
    let new = hub.installed_tree();
    let mut kept = vec![old.clone(), new.clone()];
    kept.sort();
    assert_eq!(hub.source_trees(), kept);
    assert!(elsewhere.exists());

    // A process started on the old build still runs across two updates.
    let mark = hub.builds().join(&old).join("Cargo.toml");
    fs::write(&mark, "").unwrap();
    let process = fs::File::open(&mark).unwrap();
    process.lock_shared().unwrap();
    for build in ["newer", "newest"] {
        hub.commit(build);
        hub.run("update", None, true);
        assert!(hub.calls_contain("guildbotics-bin|server|hub-prune|--keep|"));
    }
    let newest = hub.installed_tree();
    assert!(hub.builds().join(&old).join("build-id").exists());
    assert!(!hub.source_trees().contains(&new));

    drop(process);
    hub.commit("final");
    hub.run("update", None, true);
    let mut kept = vec![newest, hub.installed_tree()];
    kept.sort();
    assert_eq!(hub.source_trees(), kept);
    assert!(hub.builds().join("current").exists());
}

#[test]
fn a_guildbotics_process_takes_its_source_tree_before_it_starts() {
    let mark = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../Cargo.toml");
    let update = fs::File::open(&mark).unwrap();
    // No other test runs beside this one (.config/nextest.toml), but a process
    // an earlier test started may outlive it for moments; wait for it to end.
    let deadline = std::time::Instant::now() + std::time::Duration::from_secs(10);
    while update.try_lock().is_err() {
        assert!(
            std::time::Instant::now() < deadline,
            "the checkout's tree stays held"
        );
        std::thread::sleep(std::time::Duration::from_millis(50));
    }
    let temp = tempfile::tempdir().unwrap();
    let mut process = Command::new(env!("CARGO_BIN_EXE_guildbotics"))
        .arg("version")
        .env("HOME", temp.path())
        .env("GUILDBOTICS_HOME", temp.path().join("machine"))
        .stdout(std::process::Stdio::null())
        .spawn()
        .unwrap();
    std::thread::sleep(std::time::Duration::from_millis(500));
    // An update holds the tree while it removes it: the process waits.
    assert!(process.try_wait().unwrap().is_none());
    update.unlock().unwrap();
    assert!(process.wait().unwrap().success());
}

#[test]
fn hub_prune_removes_every_unused_build_it_can() {
    if process::rerun(
        "hub_server::hub_prune_removes_every_unused_build_it_can",
        true,
        &[],
    ) {
        return;
    }
    let temp = tempfile::tempdir().unwrap();
    let builds = temp.path().join("builds");
    for tree in ["kept", "unused", "interrupted", "held", "stuck/inner"] {
        fs::create_dir_all(builds.join(tree)).unwrap();
    }
    for tree in ["kept", "unused", "held", "stuck"] {
        fs::write(builds.join(tree).join("Cargo.toml"), "").unwrap();
    }
    fs::write(builds.join("stuck/inner/file"), "").unwrap();
    fs::set_permissions(
        builds.join("stuck/inner"),
        fs::Permissions::from_mode(0o500),
    )
    .unwrap();
    fs::write(builds.join("current"), "").unwrap();
    let elsewhere = temp.path().join("elsewhere");
    fs::create_dir(&elsewhere).unwrap();
    symlink(&elsewhere, builds.join("linked")).unwrap();
    let process = fs::File::open(builds.join("held/Cargo.toml")).unwrap();
    process.lock_shared().unwrap();

    let out = Command::new(env!("CARGO_BIN_EXE_guildbotics"))
        .args(["server", "hub-prune", "--keep", "kept"])
        .arg(&builds)
        .env("HOME", temp.path())
        .env("GUILDBOTICS_HOME", temp.path().join("machine"))
        .output()
        .unwrap();
    fs::set_permissions(
        builds.join("stuck/inner"),
        fs::Permissions::from_mode(0o700),
    )
    .unwrap();
    // A build that cannot be removed fails the run, after the others.
    assert!(!out.status.success());
    assert!(text(&out).contains("is in use"));
    for (entry, kept) in [
        ("kept", true),
        ("unused", false),
        ("interrupted", false),
        ("held", true),
        ("stuck", true),
        ("current", true),
        ("linked", true),
    ] {
        assert_eq!(
            builds.join(entry).symlink_metadata().is_ok(),
            kept,
            "{entry}"
        );
    }
    assert!(elsewhere.exists());
}

#[test]
fn an_update_keeps_the_build_the_installed_cli_runs() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_tree();
    hub.mark("fail-install");
    hub.commit("new");
    // Every new build fails to install the CLI, which stays the old build.
    hub.run("update", None, false);
    let new = hub.installed_tree();
    hub.commit("newer");
    hub.run("update", None, false);
    // The server ran new until this update, and the CLI still runs old.
    let mut kept = vec![old, new, hub.installed_tree()];
    kept.sort();
    assert_eq!(hub.source_trees(), kept);
}

#[test]
fn rehearsal_failure_leaves_the_running_build_alone() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    hub.mark("fail-rehearsal");
    hub.run("update", None, false);
    assert_eq!(hub.installed_build(), old);
    assert_eq!(hub.lines("holder"), "42\n");
    assert!(!hub.lines("calls").contains("current|server|stop"));
    let state = hub.builds().parent().unwrap().to_path_buf();
    assert!(
        fs::read_to_string(state.join("last-failure"))
            .unwrap()
            .contains("rehearsal")
    );
    assert!(!state.join("operation").exists());
}

#[test]
fn an_identity_missing_from_the_keychain_stops_the_update_before_building() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    // Only another certificate is valid; its name merely contains the identity.
    fs::write(
        hub.root().join("identities"),
        format!("  1) 4567CDEF \"Apple Development: {IDENTITY} (TEAM)\"\n"),
    )
    .unwrap();
    let out = hub.run("update", None, false);
    assert!(text(&out).contains("not a valid code signing identity"));
    assert!(!hub.lines("calls").contains("npm|"));
    hub.assert_still_runs_old(&old);
}

#[test]
fn a_signature_without_a_team_id_is_never_installed() {
    let hub = Hub::new();
    hub.mark("no-team");
    let out = hub.run("install", None, false);
    assert!(text(&out).contains("has no Team ID"));
    assert!(!hub.plist().exists());
    assert!(!hub.builds().join("current").exists());

    fs::remove_file(hub.root().join("no-team")).unwrap();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    hub.mark("no-team");
    let out = hub.run("update", None, false);
    assert!(text(&out).contains("has no Team ID"));
    hub.assert_still_runs_old(&old);
}

#[test]
fn an_update_keeps_the_team_the_running_build_was_signed_for() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    fs::write(hub.root().join("team"), "OTHERTEAM1").unwrap();
    let out = hub.run("update", None, false);
    assert!(text(&out).contains("the running build is signed for FIXTURE123"));
    hub.assert_still_runs_old(&old);

    // A running copy whose Team ID cannot be read is not taken as any team.
    let current = hub.builds().join("current");
    let unsigned = fs::read_to_string(&current)
        .unwrap()
        .replace("# team: FIXTURE123\n", "");
    fs::write(&current, unsigned).unwrap();
    let out = hub.run("update", None, false);
    assert!(text(&out).contains("the running build is signed for ."));
    assert_eq!(hub.installed_build(), old);

    // Changing teams takes a new install, which macOS asks about once.
    hub.run("uninstall", None, true);
    hub.install();
    let program = fs::read_to_string(hub.builds().join("current")).unwrap();
    assert!(program.contains("# build: new\n"));
    assert!(program.contains("# team: OTHERTEAM1\n"));
}

#[test]
fn a_failed_signing_stops_the_update_before_switching() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    hub.mark("fail-sign");
    hub.run("update", None, false);
    hub.assert_still_runs_old(&old);
    let failure = fs::read_to_string(hub.builds().parent().unwrap().join("last-failure")).unwrap();
    assert!(failure.contains("during signing"));
}

#[test]
fn update_needs_the_identity_recorded_by_install() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    fs::remove_file(hub.builds().parent().unwrap().join("signing-identity")).unwrap();
    hub.commit("new");
    let out = hub.run("update", None, false);
    assert!(!hub.lines("calls").contains("npm|"));
    hub.assert_still_runs_old(&old);
    // Pasted where the shell sets another Hub's data, it reinstalls this Hub.
    let message = text(&out);
    hub.run_guidance(&format!(
        "{} uninstall",
        guidance(&message, "recorded: run ", " uninstall")
    ));
    assert!(!hub.plist().exists());
    let install = guidance(&message, "then: ", " install.").replace("<identity>", IDENTITY);
    assert_eq!(
        hub.run_guidance(&format!("{install} install")),
        hub.settings(&hub.home.join(".guildbotics"))
    );
    assert!(fs::read_to_string(hub.plist()).unwrap().contains(&format!(
        "<key>GUILDBOTICS_CODE_HOST_DATA_DIR</key><string>{}</string>",
        hub.root().join("branvil").display()
    )));
}

#[test]
fn failed_start_returns_to_the_previous_compatible_build() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    hub.fail_start("new");
    let out = hub.run("update", None, false);
    let plist = fs::read_to_string(hub.plist()).unwrap();
    assert!(plist.contains("<key>ExitTimeOut</key><integer>91</integer>"));
    assert_eq!(hub.installed_build(), old);
    hub.assert_runs_signed("old");
    assert_eq!(hub.lines("holder"), "42\n");
    assert!(text(&out).contains("The previous build is running again"));
    assert!(!hub.builds().join("update-from").exists());
    // The old build was the last to start; the failure record then names it.
    assert!(
        hub.lines("actions")
            .ends_with("old|server|hub-probe|--ready\nold|server|hub-probe|--source\n")
    );
    assert!(
        fs::read_to_string(hub.builds().parent().unwrap().join("last-failure"))
            .unwrap()
            .contains(&format!(
                "active revision: {}",
                old.parent().unwrap().file_name().unwrap().to_str().unwrap()
            ))
    );
    assert!(!hub.lines("actions").contains("|environment|prune\n"));
    assert!(!hub.lines("actions").contains("|install\n"));
}

#[test]
fn failed_start_with_an_incompatible_schema_stays_stopped_for_recovery() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    hub.fail_start("new");
    hub.mark("change-schema");
    let out = hub.run("update", None, false);
    assert_eq!(hub.installed_build(), old);
    assert!(!hub.root().join("loaded").exists());
    assert!(hub.builds().join("update-from").exists());
    assert!(text(&out).contains("cannot check the live data"));
    let out = hub.run("restart", None, false);
    fs::remove_file(hub.root().join("new-schema")).unwrap();
    // Pasted where the shell names a copy, the guidance recovers this Hub.
    hub.run_guidance(&guidance(&text(&out), "Run: ", "\n"));
    assert_eq!(hub.lines("holder"), "42\n");
    assert!(!hub.builds().join("update-from").exists());
}

#[test]
fn asset_install_failure_keeps_the_activated_build_and_can_be_retried() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    hub.mark("change-schema");
    hub.mark("fail-install");
    let out = hub.run("update", None, false);
    let new = hub.installed_build();
    assert_ne!(new, old);
    assert_eq!(hub.lines("holder"), "42\n");
    assert!(hub.root().join("loaded").exists());
    assert!(!hub.builds().join("update-from").exists());
    assert!(text(&out).contains("installing the CLI and skill"));
    assert!(hub.lines("actions").contains("new|environment|prune"));
    let failure = fs::read_to_string(hub.builds().parent().unwrap().join("last-failure")).unwrap();
    assert!(failure.contains("installing the CLI and skill"));
    assert!(failure.contains(new.parent().unwrap().file_name().unwrap().to_str().unwrap()));
    assert!(failure.contains("Z: Hub update failed"));
    assert_eq!(hub.lines("actions").matches("old|server|stop").count(), 1);
    assert!(!hub.lines("actions").contains("new|server|stop"));
    // The CLI that was installed still runs the old build, from its source tree.
    assert!(old.exists());
    let retry = guidance(&text(&out), "installation with: ", "\n");
    assert_eq!(
        hub.run_guidance(&retry),
        hub.settings(&hub.home.join(".guildbotics"))
    );

    fs::remove_file(hub.root().join("fail-install")).unwrap();
    hub.run("update", None, true);
    assert_eq!(hub.installed_build(), new);
    assert!(hub.lines("actions").contains("new|install"));
    assert!(!hub.lines("calls").contains("launchctl|bootstrap"));
}

#[test]
fn recover_keeps_a_ready_build_after_an_interrupted_activation() {
    let hub = Hub::new();
    hub.install();
    let running = fs::read(hub.builds().join("current")).unwrap();
    hub.commit("new");
    hub.mark("change-schema");
    hub.run("update", None, true);
    let new = hub.installed_build();
    // Stopped after the switch: the copy that ran before is still kept.
    let pending = hub.builds().join("update-from");
    fs::write(&pending, running).unwrap();
    fs::set_permissions(&pending, fs::Permissions::from_mode(0o755)).unwrap();

    hub.run("recover", None, true);
    assert_eq!(hub.installed_build(), new);
    assert!(!hub.builds().join("update-from").exists());
    assert!(!hub.lines("actions").contains("server|stop"));
    assert!(hub.lines("actions").contains("new|install"));

    // A later failed update returns to the build that ran, which reads the data.
    hub.commit("newer");
    hub.fail_start("newer");
    let out = hub.run("update", None, false);
    assert!(text(&out).contains("The previous build is running again"));
    assert_eq!(hub.installed_build(), new);
    assert_eq!(hub.lines("holder"), "42\n");
}

#[test]
fn a_rollback_restores_the_copy_that_ran_whatever_happened_to_its_build() {
    let hub = Hub::new();
    hub.install();
    // A refused reinstall for another team signs the stored build again.
    let other = "Apple Development: Other (TEAM)";
    fs::write(
        hub.root().join("identities"),
        format!("  1) 4567CDEF \"{other}\"\n{IDENTITIES}"),
    )
    .unwrap();
    fs::write(hub.root().join("team"), "OTHERTEAM1").unwrap();
    let out = hub.run_with(
        "install",
        &[("GUILDBOTICS_HUB_SIGNING_IDENTITY", other)],
        false,
    );
    assert!(text(&out).contains("A GuildBotics server is running"));
    fs::remove_file(hub.root().join("team")).unwrap();

    hub.commit("new");
    hub.fail_start("new");
    let out = hub.run("update", None, false);
    assert!(text(&out).contains("The previous build is running again"));
    hub.assert_runs_signed("old");
    assert!(
        fs::read_to_string(hub.builds().join("current"))
            .unwrap()
            .contains("# team: FIXTURE123\n")
    );
}

#[test]
fn update_stops_before_any_change_without_the_renamed_setting() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    let plist = fs::read_to_string(hub.plist()).unwrap();
    let kept: String = plist
        .lines()
        .filter(|line| !line.starts_with("<key>GUILDBOTICS_CODE_HOST_DATA_DIR</key>"))
        .map(|line| format!("{line}\n"))
        .collect();
    fs::write(hub.plist(), kept).unwrap();
    hub.commit("new");
    let out = hub.run("update", None, false);
    assert!(text(&out).contains("The LaunchAgent has no GUILDBOTICS_CODE_HOST_DATA_DIR"));
    assert_eq!(hub.installed_build(), old);
    // Only the failure report's read of the active revision ran.
    assert_eq!(hub.lines("actions"), "old|server|hub-probe|--source\n");
}

#[test]
fn a_candidate_that_becomes_ready_as_launchd_reports_an_exit_stays_running() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    hub.mark("change-schema");
    hub.fail_start("new");
    hub.mark("ready-after-exit");
    hub.run("update", None, true);
    assert_ne!(hub.installed_build(), old);
    assert_eq!(hub.lines("holder"), "42\n");
    assert!(!hub.builds().join("update-from").exists());
    assert!(!hub.lines("actions").contains("new|server|stop"));
}

#[test]
fn update_keeps_only_three_complete_backup_generations() {
    let hub = Hub::new();
    hub.install();
    let backups = hub.builds().parent().unwrap().join("backups");
    for (stamp, complete) in [
        ("2000", true),
        ("2001", true),
        ("2002", true),
        ("2003", false),
    ] {
        let path = backups.join(format!("hub-update-{stamp}"));
        fs::create_dir_all(&path).unwrap();
        if complete {
            fs::write(path.join("manifest.json"), "").unwrap();
        }
    }
    hub.commit("new");
    hub.run("update", None, true);
    assert!(!backups.join("hub-update-2000").exists());
    for stamp in ["2001", "2002"] {
        assert!(backups.join(format!("hub-update-{stamp}")).exists());
    }
    assert!(!backups.join("hub-update-2003").exists());
    assert_eq!(fs::read_dir(backups).unwrap().count(), 3);
}

#[test]
fn uninstall_drains_and_removes_the_agent() {
    let hub = Hub::new();
    hub.install();
    hub.run("uninstall", None, true);
    assert!(!hub.plist().exists());
    assert!(!hub.root().join("loaded").exists());
    in_order(
        &hub.lines("calls"),
        &["current|server|stop", "launchctl|bootout|"],
    );
}

#[test]
fn missing_agent_names_the_install_command() {
    let hub = Hub::new();
    for action in ["update", "restart"] {
        assert!(text(&hub.run(action, None, false)).contains("Run:"));
    }
}

#[test]
fn only_macos_is_supported() {
    let hub = Hub::new();
    fs::write(hub.root().join("os"), "Linux\n").unwrap();
    assert!(text(&hub.run("install", None, false)).contains("macOS"));
    assert!(!hub.plist().exists());
}

impl Hub {
    fn schema(&self, version: u64) {
        fs::write(
            self.repo.join("crates/branvil/src/store.rs"),
            format!("pub const SCHEMA_VERSION: u64 = {version};\n"),
        )
        .unwrap();
    }

    fn sha(&self) -> String {
        String::from_utf8(
            self.command("git")
                .args(["rev-parse", "HEAD"])
                .output()
                .unwrap()
                .stdout,
        )
        .unwrap()
        .trim()
        .into()
    }

    fn releases(&self, commits: &[&str]) {
        let releases: Vec<_> = commits
            .iter()
            .map(|sha| serde_json::json!({"name": format!("release/{sha}"), "sha": sha}))
            .collect();
        fs::write(
            self.root().join("releases"),
            serde_json::json!({"since_on_main":true,"releases":releases}).to_string(),
        )
        .unwrap();
    }

    fn auto_candidate(&self) {
        self.git(&["branch", "-M", "main"]);
        let remote = self.root().join("origin.git");
        self.git(&["clone", "--bare", ".", remote.to_str().unwrap()]);
        self.git(&["remote", "add", "origin", remote.to_str().unwrap()]);
        self.commit("new");
        self.git(&["push", "origin", "main"]);
        self.git(&["reset", "--hard", "HEAD^"]);
    }

    fn record_interrupted_update(&self, attempted: &str) {
        fs::write(
            self.builds().parent().unwrap().join("auto-update.json"),
            serde_json::json!({"attempt": attempted, "result": "updating"}).to_string(),
        )
        .unwrap();
    }

    fn auto_state(&self) -> serde_json::Value {
        serde_json::from_str(
            &fs::read_to_string(self.builds().parent().unwrap().join("auto-update.json")).unwrap(),
        )
        .unwrap()
    }
}

#[test]
fn auto_update_ignores_unreleased_main_and_installs_latest_release() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    let released = String::from_utf8(
        hub.command("git")
            .args(["rev-parse", "origin/main"])
            .output()
            .unwrap()
            .stdout,
    )
    .unwrap()
    .trim()
    .to_owned();
    hub.releases(&[]);
    hub.run("auto-once", None, true);
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("old");
    assert!(!hub.root().join("notifications").exists());
    hub.git(&["merge", "--ff-only", "origin/main"]);
    hub.commit("unreleased");
    hub.git(&["push", "origin", "main"]);
    hub.git(&["reset", "--hard", "HEAD^^"]);
    hub.releases(&[&released]);
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("new");
    // The unreleased tip still does not cause another update.
    hub.releases(&[]);
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("new");
    assert!(!hub.root().join("notifications").exists());
    hub.git(&["merge", "--ff-only", "origin/main"]);
    hub.commit("later");
    hub.git(&["push", "origin", "main"]);
    hub.git(&["reset", "--hard", "HEAD^"]);
    fs::remove_file(hub.root().join("releases")).unwrap();
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("later");
}

#[test]
fn auto_update_selects_latest_compatible_schema_and_advances_one_step() {
    for versions in [[11, 12], [10, 10], [12, 12]] {
        let hub = Hub::new();
        hub.install();
        hub.auto_candidate();
        hub.git(&["merge", "--ff-only", "origin/main"]);
        hub.schema(versions[0]);
        hub.commit("c1");
        let c1 = hub.sha();
        hub.schema(versions[1]);
        hub.commit("c2");
        let c2 = hub.sha();
        hub.git(&["push", "origin", "main"]);
        hub.git(&["reset", "--hard", "HEAD~3"]);
        hub.releases(&[&c2, &c1]);
        hub.run("auto-once", None, true);
        match versions {
            [11, 12] => {
                hub.assert_runs_signed("c1");
                hub.releases(&[&c2]);
                hub.run("auto-once", None, true);
                hub.assert_runs_signed("c2");
            }
            [10, 10] => hub.assert_runs_signed("c2"),
            _ => {
                hub.run("auto-once", None, true);
                hub.assert_runs_signed("old");
                assert_eq!(hub.lines("notifications").lines().count(), 1);
                assert!(hub.lines("notifications").contains(": migration:"));
            }
        }
    }
}

#[test]
fn removed_hub_checks_command_is_rejected() {
    let output = Command::new(env!("CARGO_BIN_EXE_guildbotics"))
        .args(["server", "hub-checks"])
        .output()
        .unwrap();
    assert!(!output.status.success());
}

#[test]
fn failed_candidate_is_not_retried_but_a_newer_release_is() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.fail_start("new");
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("old");
    fs::remove_file(hub.root().join("fail-start")).unwrap();
    hub.run("auto-once", None, true);
    assert!(!hub.lines("calls").contains("npm|"));
    assert!(
        hub.lines("notifications")
            .contains("a newer release is required for automatic retry")
    );
    hub.commit("newer");
    hub.git(&["push", "origin", "main"]);
    hub.git(&["reset", "--hard", "HEAD^"]);
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("newer");
}

#[test]
fn checkout_outside_first_parent_notifies_once() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.commit("local");
    for _ in 0..2 {
        hub.run("auto-once", None, true);
    }
    hub.assert_runs_signed("old");
    assert_eq!(hub.lines("notifications").lines().count(), 1);
    assert!(
        hub.lines("notifications")
            .contains("Checkout cannot fast-forward to the release")
    );
}

#[test]
fn auto_update_resumes_only_a_previously_running_service_even_after_rollback() {
    for running in [true, false] {
        for rollback in [true, false] {
            let hub = Hub::new();
            hub.install();
            hub.auto_candidate();
            hub.mark("service-autostart");
            if running {
                hub.mark("service-running");
            }
            if rollback {
                hub.fail_start("new");
            }
            hub.run("auto-once", None, true);
            assert_eq!(hub.root().join("service-running").exists(), running);
            assert_eq!(
                hub.auto_state()["result"],
                if rollback { "failed" } else { "success" }
            );
            if rollback {
                hub.assert_runs_signed("old");
                fs::remove_file(hub.root().join("fail-start")).unwrap();
                hub.run("auto-once", None, true);
                assert!(!hub.lines("calls").contains("npm|"));
                hub.assert_runs_signed("old");
                assert_eq!(hub.lines("notifications").lines().count(), 1);
            } else {
                hub.assert_runs_signed("new");
            }
        }
    }
}

#[test]
fn auto_update_uses_service_intent_at_stop_instead_of_before_build() {
    for running in [false, true] {
        let hub = Hub::new();
        hub.install();
        hub.auto_candidate();
        if running {
            hub.mark("service-running");
        }
        hub.mark(if running {
            "stop-during-build"
        } else {
            "start-during-build"
        });
        hub.run("auto-once", None, true);
        assert_eq!(hub.root().join("service-running").exists(), !running);
        assert_eq!(hub.lines("actions").contains("service|start"), !running);
        assert!(
            !hub.builds()
                .parent()
                .unwrap()
                .join("service-before")
                .exists()
        );
    }
}

#[test]
fn failed_build_does_not_restore_service() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.mark("fail-build");
    hub.run("auto-once", None, true);
    let actions = hub.lines("actions");
    assert!(actions.contains("server|hub-phase|--clear"), "{actions}");
    assert!(!actions.contains("service|start"));
    assert!(!actions.contains("service|stop"));
    assert!(
        !hub.builds()
            .parent()
            .unwrap()
            .join("service-before")
            .exists()
    );
}

#[test]
fn update_from_a_build_without_the_service_state_request_completes_without_resuming() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.mark("no-service-state");
    hub.mark("service-running");
    hub.run("auto-once", None, true);
    assert_eq!(hub.auto_state()["result"], "success");
    hub.assert_runs_signed("new");
    let actions = hub.lines("actions");
    assert!(actions.contains("old|server|stop\n"), "{actions}");
    assert!(!actions.contains("service|start"));
    assert!(!actions.contains("service|stop"));
    assert!(
        !hub.builds()
            .parent()
            .unwrap()
            .join("service-before")
            .exists()
    );
}

#[test]
fn auto_once_resumes_interrupted_update_after_server_returns() {
    for after_update in [false, true] {
        let hub = Hub::new();
        hub.install();
        let saved = hub.builds().parent().unwrap().join("service-before");
        if after_update {
            hub.auto_candidate();
            hub.mark("service-running");
            hub.mark("unresponsive-after-update");
        } else {
            fs::write(&saved, r#"{"service_running":true}"#).unwrap();
            hub.mark("unresponsive");
        }
        hub.run("auto-once", None, true);
        assert!(saved.exists());
        assert!(!hub.lines("actions").contains("service|start"));
        assert!(
            hub.lines("notifications")
                .contains("Server is unavailable; service resume remains pending")
        );
        fs::remove_file(hub.root().join("unresponsive")).unwrap();
        hub.run("auto-once", None, true);
        assert!(hub.root().join("service-running").exists());
        assert!(!saved.exists());
    }
}

#[test]
fn auto_update_defers_unsafe_states_and_reports_actionable_blockers() {
    for condition in ["dirty", "service-error", "image", "manual"] {
        let hub = Hub::new();
        hub.install();
        hub.auto_candidate();
        match condition {
            "dirty" => fs::write(hub.repo.join("untracked"), "change").unwrap(),
            "service-error" => hub.mark(condition),
            "image" => fs::write(
                hub.root().join("environment"),
                r#"{"image":{"reference":"custom:latest","present":false}}"#,
            )
            .unwrap(),
            "manual" => {
                hub.git(&["merge", "--ff-only", "origin/main"]);
                fs::write(
                    hub.repo.join("hub-update.json"),
                    r#"{"manual_update_version":1,"instructions":"https://hub.example/workspaces/team/repos/project/tickets/1"}"#,
                )
                .unwrap();
                hub.commit("manual");
                hub.git(&["push", "origin", "main"]);
                hub.git(&["reset", "--hard", "HEAD~2"]);
            }
            _ => unreachable!(),
        }
        hub.run("auto-once", None, true);
        hub.assert_runs_signed("old");
        assert!(!hub.lines("actions").contains("server|stop"));
        assert!(!hub.lines("notifications").is_empty());
        hub.run("auto-once", None, true);
        assert_eq!(hub.lines("notifications").lines().count(), 1);
    }
}

#[test]
fn automatic_update_waits_for_confirmation_of_all_manual_steps_in_the_release() {
    use gb_base::hub_update::{self, Status};

    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    let running = hub.sha();
    hub.git(&["merge", "--ff-only", "origin/main"]);
    let ticket =
        |version| format!("https://hub.example/workspaces/team/repos/project/tickets/{version}");
    for version in [1, 2] {
        fs::write(
            hub.repo.join("hub-update.json"),
            serde_json::json!({"manual_update_version":version,"instructions":ticket(version)})
                .to_string(),
        )
        .unwrap();
        hub.commit(&format!("manual-{version}"));
    }
    hub.commit("release-with-manual-work");
    let release = hub.sha();
    hub.schema(12);
    hub.commit("newer-incompatible-release");
    let newer = hub.sha();
    hub.git(&["push", "origin", "main"]);
    hub.git(&["reset", "--hard", &running]);
    hub.releases(&[&newer, &release]);

    let builds = hub.builds();
    let directory = builds.parent().unwrap();
    let pending = || {
        let Some(Status::Manual(manual)) = hub_update::status(directory).unwrap() else {
            panic!("manual update should be waiting");
        };
        manual
    };
    hub.run("auto-once", None, true);
    let manual = pending();
    assert_eq!(manual.sha, release);
    assert_eq!(manual.release, format!("release/{release}"));
    assert_eq!(
        manual
            .steps
            .iter()
            .map(|step| step.version)
            .collect::<Vec<_>>(),
        [1, 2]
    );
    assert_eq!(
        manual
            .steps
            .iter()
            .map(|step| step.ticket.clone())
            .collect::<Vec<_>>(),
        [ticket(1), ticket(2)]
    );
    in_order(&hub.lines("notifications"), &[&ticket(1), &ticket(2)]);
    assert_eq!(hub.sha(), running);
    hub.assert_runs_signed("old");

    // A confirmation from a release with only the first step cannot authorize both.
    let mut previous = manual.clone();
    previous.steps.pop();
    previous.confirm(directory).unwrap();
    hub.run("auto-once", None, true);
    assert_eq!(pending(), manual);
    assert_eq!(hub.sha(), running);
    assert_eq!(
        hub.lines("notifications")
            .matches("Manual update required")
            .count(),
        1
    );

    manual.confirm(directory).unwrap();
    hub.run("auto-once", None, true);
    assert_eq!(hub.sha(), release);
    hub.assert_runs_signed("release-with-manual-work");
    assert_eq!(hub.auto_state()["result"], "success");
    assert_eq!(hub_update::status(directory).unwrap(), None);
}

#[test]
fn auto_update_reports_missing_snapshot_after_activation() {
    for snapshot in ["stale", "ready"] {
        let hub = Hub::new();
        hub.install();
        hub.auto_candidate();
        if snapshot != "ready" {
            hub.mark("fail-prune");
        }
        fs::write(
            hub.root().join("environment"),
            format!(r#"{{"image":{{"reference":null}},"snapshot":{{"state":"{snapshot}"}}}}"#),
        )
        .unwrap();
        hub.run("auto-once", None, true);
        hub.assert_runs_signed("new");
        assert_eq!(
            hub.root().join("notifications").exists(),
            snapshot == "stale"
        );
        assert!(hub.lines("actions").contains("new|install"));
        if snapshot == "stale" {
            assert!(hub.lines("notifications").contains("environment build"));
            assert!(
                !hub.lines("notifications")
                    .contains("a new commit is required")
            );
        }
    }
}

#[test]
fn auto_update_finishes_snapshot_cleanup_on_a_later_pass() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.mark("fail-prune");
    fs::create_dir(hub.root().join("obsolete-snapshot")).unwrap();
    fs::write(
        hub.root().join("environment"),
        r#"{"snapshot":{"state":"building"}}"#,
    )
    .unwrap();
    hub.run("auto-once", None, true);
    assert!(!hub.root().join("notifications").exists());
    assert!(hub.root().join("obsolete-snapshot").exists());
    let state_path = hub.builds().parent().unwrap().join("auto-update.json");
    let state: serde_json::Value = serde_json::from_slice(&fs::read(&state_path).unwrap()).unwrap();
    assert!(state["snapshotCleanup"]["sha"].is_string());
    assert!(state["snapshotCleanup"]["workspace"].is_string());
    // An update still in flight must retain its rollback snapshot.
    fs::write(hub.builds().join("update-from"), "previous").unwrap();
    fs::write(
        hub.root().join("environment"),
        r#"{"snapshot":{"state":"ready"}}"#,
    )
    .unwrap();
    hub.run("auto-once", None, true);
    assert_eq!(
        hub.lines("actions").matches("|environment|prune").count(),
        0
    );
    assert!(hub.root().join("obsolete-snapshot").exists());
    fs::remove_file(hub.builds().join("update-from")).unwrap();
    let operation = hub.builds().parent().unwrap().join("operation");
    fs::create_dir(&operation).unwrap();
    hub.run("auto-once", None, true);
    assert!(!hub.lines("actions").contains("|environment|prune"));
    assert!(hub.root().join("obsolete-snapshot").exists());
    fs::remove_dir(operation).unwrap();
    // A failed prune is retained for another pass, even with a ready snapshot.
    hub.run("auto-once", None, true);
    assert!(hub.root().join("obsolete-snapshot").exists());
    assert!(hub.auto_state()["snapshotCleanup"].is_object());
    fs::remove_file(hub.root().join("fail-prune")).unwrap();
    hub.run("auto-once", None, true);
    assert_eq!(
        hub.lines("actions").matches("|environment|prune").count(),
        1
    );
    let state: serde_json::Value = serde_json::from_slice(&fs::read(&state_path).unwrap()).unwrap();
    assert!(state.get("snapshotCleanup").is_none());
    assert!(!hub.root().join("obsolete-snapshot").exists());
    assert!(hub.lines("actions").contains(&format!(
        "|environment|prune|--workspace|{}",
        hub.root().join("workspace").display()
    )));
    hub.run("auto-once", None, true);
    assert_eq!(
        hub.lines("actions").matches("|environment|prune").count(),
        0
    );
}

#[test]
fn auto_cleanup_errors_never_prevent_a_new_release_update() {
    for failure in ["status", "state"] {
        let hub = Hub::new();
        hub.install();
        hub.auto_candidate();
        hub.mark("fail-prune");
        hub.run("auto-once", None, true);
        assert!(hub.auto_state()["blockers"]["snapshot"].is_object());
        fs::remove_file(hub.root().join("fail-prune")).unwrap();
        match failure {
            "status" => hub.mark("fail-status"),
            "state" => {
                fs::write(
                    hub.root().join("environment"),
                    r#"{"snapshot":{"state":"unknown"}}"#,
                )
                .unwrap();
            }
            _ => unreachable!(),
        }
        hub.commit("newer");
        hub.git(&["push", "origin", "main"]);
        hub.git(&["reset", "--hard", "HEAD^"]);
        hub.run("auto-once", None, true);
        hub.assert_runs_signed("newer");
        assert!(
            hub.lines("notifications")
                .contains("snapshot: Snapshot cleanup failed")
        );
        assert!(!hub.lines("notifications").contains("preflight:"));
        for marker in ["fail-prune", "fail-status", "environment"] {
            let path = hub.root().join(marker);
            if path.exists() {
                fs::remove_file(path).unwrap();
            }
        }
        hub.run("auto-once", None, true);
        assert!(hub.auto_state()["blockers"].get("snapshot").is_none());
        assert!(hub.auto_state().get("snapshotCleanup").is_none());
    }
}

#[test]
fn a_cleanup_lock_that_cannot_be_released_keeps_the_update_retryable() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.mark("fail-prune");
    hub.run("auto-once", None, true);
    fs::remove_file(hub.root().join("fail-prune")).unwrap();
    hub.mark("block-cleanup-unlock");
    hub.commit("newer");
    hub.git(&["push", "origin", "main"]);
    hub.git(&["reset", "--hard", "HEAD^"]);
    let attempt = hub.auto_state()["attempt"].clone();
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("new");
    assert_eq!(hub.auto_state()["attempt"], attempt);
    let operation = hub.builds().parent().unwrap().join("operation");
    fs::remove_file(operation.join("held")).unwrap();
    fs::remove_dir(operation).unwrap();
    fs::remove_file(hub.root().join("block-cleanup-unlock")).unwrap();
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("newer");
}

#[test]
fn failed_pre_update_reads_leave_the_same_revision_retryable() {
    for failure in ["workspace", "failure-record", "intent-save"] {
        let hub = Hub::new();
        hub.install();
        hub.auto_candidate();
        let last_failure = hub.builds().parent().unwrap().join("last-failure");
        if failure == "workspace" {
            hub.mark("fail-workspace");
        } else if failure == "intent-save" {
            hub.mark("fail-intent-save");
        } else {
            fs::create_dir(&last_failure).unwrap();
        }
        hub.run("auto-once", None, true);
        hub.assert_runs_signed("old");
        assert!(hub.auto_state().get("attempt").is_none());
        assert!(hub.auto_state().get("result").is_none());
        if failure == "workspace" {
            fs::remove_file(hub.root().join("fail-workspace")).unwrap();
        } else if failure == "intent-save" {
            fs::remove_file(hub.root().join("fail-intent-save")).unwrap();
        } else {
            fs::remove_dir(last_failure).unwrap();
        }
        hub.run("auto-once", None, true);
        hub.assert_runs_signed("new");
        assert_eq!(hub.auto_state()["result"], "success");
    }
}

#[test]
fn auto_update_notifies_when_a_running_snapshot_build_fails() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.mark("fail-prune");
    fs::write(
        hub.root().join("environment"),
        r#"{"snapshot":{"state":"building"}}"#,
    )
    .unwrap();
    hub.run("auto-once", None, true);
    assert!(!hub.root().join("notifications").exists());
    fs::write(
        hub.root().join("environment"),
        r#"{"snapshot":{"state":"failed"}}"#,
    )
    .unwrap();
    hub.run("auto-once", None, true);
    assert!(hub.lines("notifications").contains("Snapshot is failed"));
    hub.run("auto-once", None, true);
    assert_eq!(hub.lines("notifications").lines().count(), 1);
}

#[test]
fn auto_update_discards_snapshot_cleanup_after_rollback() {
    let hub = Hub::new();
    hub.install();
    let old = fs::read(hub.builds().join("current")).unwrap();
    hub.auto_candidate();
    hub.mark("fail-prune");
    fs::create_dir(hub.root().join("obsolete-snapshot")).unwrap();
    fs::write(
        hub.root().join("environment"),
        r#"{"snapshot":{"state":"building"}}"#,
    )
    .unwrap();
    hub.run("auto-once", None, true);
    fs::write(hub.builds().join("current"), old).unwrap();
    fs::write(
        hub.root().join("environment"),
        r#"{"snapshot":{"state":"ready"}}"#,
    )
    .unwrap();
    hub.run("auto-once", None, true);
    assert_eq!(
        hub.lines("actions").matches("|environment|prune").count(),
        0
    );
    assert!(hub.root().join("obsolete-snapshot").exists());
}

#[test]
fn recover_starts_the_saved_candidate_when_live_data_has_already_been_upgraded() {
    let hub = Hub::new();
    hub.install();
    let old = fs::read(hub.builds().join("current")).unwrap();
    hub.commit("new");
    hub.mark("change-schema");
    hub.run("update", None, true);
    let new = fs::read(hub.builds().join("current")).unwrap();
    for name in ["holder", "job-pid", "loaded"] {
        fs::remove_file(hub.root().join(name)).unwrap();
    }
    // A reboot interrupted activation, leaving old current and upgraded data.
    for (name, bytes) in [
        ("current", old.clone()),
        ("update-from", old),
        ("update-to", new),
    ] {
        fs::write(hub.builds().join(name), bytes).unwrap();
        fs::set_permissions(hub.builds().join(name), fs::Permissions::from_mode(0o755)).unwrap();
    }
    hub.run("recover", None, true);
    hub.assert_runs_signed("new");
    assert!(!hub.builds().join("update-from").exists());
    assert!(!hub.builds().join("update-to").exists());
}

#[test]
fn auto_agent_registration_preserves_build_path_and_leaves_server_running() {
    let hub = Hub::new();
    hub.install();
    fs::write(
        hub.repo.join("rust-toolchain.toml"),
        include_str!("../../../rust-toolchain.toml"),
    )
    .unwrap();
    hub.mark("auto-loaded");
    hub.run("auto-install", None, true);
    assert!(hub.calls_contain("sleep|1"));
    let plist = hub
        .home
        .join("Library/LaunchAgents/local.guildbotics.update.plist");
    let contents = fs::read_to_string(&plist).unwrap();
    assert!(contents.contains("local.guildbotics.update"));
    // launchd runs the loop from the signed build, not an interpreter.
    assert!(contents.contains(&format!(
        "<key>ProgramArguments</key><array><string>{}</string><string>server</string><string>hub-auto-update</string><string>--checkout</string><string>{}</string></array>",
        hub.builds().join("current").display(),
        hub.repo.canonicalize().unwrap().display()
    )));
    assert!(contents.contains(&hub.path));
    assert_eq!(hub.lines("holder"), "42\n");
    hub.run("auto-uninstall", None, true);
    assert!(!plist.exists());
    assert_eq!(hub.lines("holder"), "42\n");
}

#[test]
fn a_hub_copy_runs_beside_the_hub_under_its_own_names() {
    let hub = Hub::new();
    let copy = [("GUILDBOTICS_HUB_INSTANCE", "copy")];
    let copy_home = hub.root().join("copy home");
    let state = hub
        .home
        .join("Library/Application Support/GuildBotics/Hub-copy");
    let agents = hub.home.join("Library/LaunchAgents");
    let logs = hub.home.join("Library/Logs");
    hub.run_with(
        "install",
        &[
            copy[0],
            ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
            ("GUILDBOTICS_HOME", copy_home.to_str().unwrap()),
        ],
        true,
    );
    let mut calls = hub.lines("calls");
    let plist = fs::read_to_string(agents.join("local.guildbotics.copy.plist")).unwrap();
    assert!(plist.contains(&format!(
        "<key>ProgramArguments</key><array><string>{}</string>",
        state.join("builds/current").display()
    )));
    assert!(plist.contains(&logs.join("guildbotics-copy.log").display().to_string()));
    in_order(
        &hub.lines("calls"),
        &[
            // The same program keeps the Hub's signing identifier.
            &format!("codesign|--force|-s|{IDENTITY}|-i|local.guildbotics|"),
            "launchctl|enable|gui/1234/local.guildbotics.copy",
            "launchctl|bootstrap|gui/1234|",
        ],
    );
    hub.auto_candidate();
    // Guidance runs the copy's build with the copy's settings.
    hub.mark("fail-prune");
    fs::write(
        hub.root().join("environment"),
        r#"{"image":{"reference":null},"snapshot":{"state":"missing"}}"#,
    )
    .unwrap();
    let out = hub.run_with("auto-once", &copy, true);
    calls += &hub.lines("calls");
    let notifications = hub.lines("notifications");
    for command in [
        guidance(&text(&out), "run: ", "\n"),
        format!(
            "{} environment build",
            guidance(&notifications, "Next: run ", " environment build")
        ),
    ] {
        assert_eq!(hub.run_guidance(&command), hub.settings(&copy_home));
    }
    assert!(state.join("auto-update.json").exists());
    assert!(
        fs::read_to_string(state.join("builds/current"))
            .unwrap()
            .contains("# build: new\n")
    );
    fs::write(
        hub.repo.join("rust-toolchain.toml"),
        include_str!("../../../rust-toolchain.toml"),
    )
    .unwrap();
    hub.run_with("auto-install", &copy, true);
    calls += &hub.lines("calls");
    let auto = fs::read_to_string(agents.join("local.guildbotics.copy.update.plist")).unwrap();
    assert!(auto.contains("<key>GUILDBOTICS_HUB_INSTANCE</key><string>copy</string>"));
    assert!(
        auto.contains(
            &logs
                .join("guildbotics-copy-update.log")
                .display()
                .to_string()
        )
    );
    assert!(calls.contains("launchctl|enable|gui/1234/local.guildbotics.copy.update"));
    assert!(calls.contains("launchctl|bootout|gui/1234/local.guildbotics.copy\n"));
    // Nothing of the Hub's own agents or state is touched.
    assert!(!hub.builds().exists());
    assert!(!hub.plist().exists());
    assert!(!agents.join("local.guildbotics.update.plist").exists());
    assert!(!calls.contains("gui/1234/local.guildbotics|"));
    assert!(!calls.contains("gui/1234/local.guildbotics\n"));
    assert!(!calls.contains("gui/1234/local.guildbotics.update"));

    // Guidance for the copy names it, so that pasting it leaves the Hub alone.
    fs::create_dir(state.join("operation")).unwrap();
    hub.run_with("auto-once", &copy, true);
    fs::remove_dir(state.join("operation")).unwrap();
    fs::write(state.join("builds/update-from"), "interrupted").unwrap();
    hub.run_with("auto-once", &copy, true);
    let notifications = hub.lines("notifications");
    assert!(notifications.contains("Hub copy copy (GUILDBOTICS_HUB_INSTANCE=copy) "));
    let out = hub.run_with("restart", &copy, false);
    for command in [
        guidance(&text(&out), "Run: ", "\n"),
        guidance(
            &notifications[notifications.find(": recovery: ").unwrap()..],
            "Next: run ",
            ".\n",
        ),
    ] {
        // Pasted where the shell names another copy, it recovers this copy.
        assert!(command.ends_with(" recover"), "{command}");
        fs::write(state.join("builds/update-from"), "interrupted").unwrap();
        fs::write(hub.root().join("calls"), "").unwrap();
        hub.run_guidance(&command);
        assert!(!state.join("builds/update-from").exists());
        assert!(!hub.calls_contain("Hub-other"));
    }

    // "update" would be the Hub's own automatic update agent.
    for name in ["Copy/1", "update"] {
        let out = hub.run_with("restart", &[("GUILDBOTICS_HUB_INSTANCE", name)], false);
        assert!(text(&out).contains("GUILDBOTICS_HUB_INSTANCE must be"));
        assert!(!hub.lines("calls").contains("launchctl"));
    }
}

#[test]
fn auto_update_uses_the_agents_identity_root_instead_of_the_shells() {
    for installed in [Some("identity"), None] {
        let hub = Hub::new();
        let identity = installed.map(|name| hub.root().join(name).display().to_string());
        let mut env = vec![("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY)];
        if let Some(identity) = &identity {
            env.push(("GUILDBOTICS_IDENTITY_ROOT", identity));
        }
        hub.run_with("install", &env, true);
        hub.auto_candidate();
        hub.mark("fail-releases");
        hub.run_with(
            "auto-once",
            &[("GUILDBOTICS_IDENTITY_ROOT", "/unrelated/identity")],
            true,
        );
        assert_eq!(
            hub.lines("notify-identity-root"),
            format!("{}\n", identity.unwrap_or_default())
        );
    }
}

#[test]
fn the_loop_ends_once_the_active_build_is_another() {
    let hub = Hub::new();
    hub.install();
    let current = hub.builds().join("current");
    let built = fs::read_to_string(&current).unwrap();
    // The loop under test is this checkout's build: make it the active one.
    let checkout = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../..")
        .canonicalize()
        .unwrap();
    let source = built
        .lines()
        .find(|line| line.starts_with("# source: "))
        .unwrap();
    fs::write(
        &current,
        built.replace(source, &format!("# source: {}", checkout.display())),
    )
    .unwrap();
    let start = || {
        hub.command(env!("CARGO_BIN_EXE_guildbotics"))
            .args(["server", "hub-auto-update", "--checkout"])
            .arg(&hub.repo)
            .env("GUILDBOTICS_HUB_UPDATE_INTERVAL", "1")
            .stderr(std::process::Stdio::null())
            .spawn()
            .unwrap()
    };
    use std::time::{Duration, Instant};

    fs::write(hub.root().join("calls"), "").unwrap();
    let mut running = start();
    let deadline = Instant::now() + Duration::from_secs(10);
    let still_active = loop {
        if running.try_wait().unwrap().is_some() {
            break false;
        }
        if hub
            .lines("calls")
            .matches("current|server|hub-probe|--source")
            .count()
            >= 2
        {
            break running.try_wait().unwrap().is_none();
        }
        if Instant::now() >= deadline {
            break false;
        }
        std::thread::sleep(Duration::from_millis(20));
    };
    if running.try_wait().unwrap().is_none() {
        running.kill().unwrap();
    }
    running.wait().unwrap();
    assert!(still_active, "the active build did not enter a second tick");

    // Another build became active: launchd starts the loop from it.
    fs::write(&current, built).unwrap();
    let mut superseded = start();
    let ended = (0..300).find_map(|_| {
        std::thread::sleep(std::time::Duration::from_millis(100));
        superseded.try_wait().unwrap()
    });
    if ended.is_none() {
        superseded.kill().unwrap();
    }
    assert!(ended.is_some_and(|status| status.success()));
}

#[test]
fn auto_registration_refuses_every_operation_before_bootout() {
    for action in ["auto-install", "auto-uninstall"] {
        let hub = Hub::new();
        hub.install();
        let lock = hub.builds().parent().unwrap().join("operation");
        fs::create_dir(&lock).unwrap();
        let out = hub.run(action, None, false);
        assert!(text(&out).contains("Another Hub operation"));
        assert!(!hub.lines("calls").contains("launchctl|bootout"));
        assert!(lock.exists());
        assert_eq!(hub.lines("holder"), "42\n");
    }
}

#[test]
fn auto_state_notifications_follow_each_episode_instead_of_the_commit() {
    for stage in ["operation", "recovery", "preflight", "service"] {
        let hub = Hub::new();
        hub.install();
        hub.auto_candidate();
        hub.releases(&[]);
        for episode in 1..=2 {
            let file = match stage {
                "operation" => hub.builds().parent().unwrap().join("operation"),
                "recovery" => hub.builds().join("update-from"),
                "preflight" => hub.root().join("origin.git"),
                _ => hub.root().join("unresponsive"),
            };
            match stage {
                "operation" => fs::create_dir(&file).unwrap(),
                "preflight" => fs::rename(&file, hub.root().join("offline.git")).unwrap(),
                _ => fs::write(&file, "").unwrap(),
            }
            if stage == "service" {
                fs::remove_file(hub.root().join("releases")).ok();
            }
            hub.run("auto-once", None, true);
            hub.assert_runs_signed("old");
            assert!(!hub.lines("actions").contains("server|stop"));
            if stage == "operation" {
                // Ordinary short operations do not notify, and a new lock has a fresh delay.
                assert_eq!(hub.root().join("notifications").exists(), episode > 1);
                let mut state = hub.auto_state();
                state["blockers"][stage]["since"] = serde_json::json!(0);
                fs::write(
                    hub.builds().parent().unwrap().join("auto-update.json"),
                    state.to_string(),
                )
                .unwrap();
                hub.run("auto-once", None, true);
            }
            assert_eq!(hub.lines("notifications").lines().count(), episode);
            hub.run("auto-once", None, true);
            assert_eq!(hub.lines("notifications").lines().count(), episode);
            match stage {
                "operation" => fs::remove_dir(&file).unwrap(),
                "preflight" => fs::rename(hub.root().join("offline.git"), &file).unwrap(),
                _ => fs::remove_file(&file).unwrap(),
            }
            if ["operation", "recovery"].contains(&stage) {
                continue;
            }
            // Allow service status to succeed without actually running update.
            if stage == "service" {
                hub.mark("fail-sign");
            }
            hub.run("auto-once", None, true);
            if stage == "service" {
                // A failed update would suppress the next status read; clear only test attempt.
                let mut state = hub.auto_state();
                state["attempt"] = serde_json::Value::Null;
                fs::write(
                    hub.builds().parent().unwrap().join("auto-update.json"),
                    state.to_string(),
                )
                .unwrap();
                fs::remove_file(hub.root().join("fail-sign")).unwrap();
                // Selection starts after HEAD; restore the pre-attempt checkout
                // so this test can exercise another service failure episode.
                hub.git(&["reset", "--hard", "HEAD^"]);
                // Keep only the service notices in this test's observation.
                let notices = hub.lines("notifications");
                fs::write(
                    hub.root().join("notifications"),
                    notices
                        .lines()
                        .filter(|line| line.contains(": service:"))
                        .map(|line| format!("{line}\n"))
                        .collect::<String>(),
                )
                .unwrap();
            }
        }
    }
}

#[test]
fn auto_failed_update_notification_contains_its_stage_and_recovery_requirement() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.fail_start("new");
    hub.mark("change-schema");
    hub.run("auto-once", None, true);
    let notice = hub.lines("notifications");
    assert!(notice.contains("activating the new build"));
    assert!(notice.contains("recovery required"));
    let status = &hub.auto_state()["update_failure"];
    assert_eq!(status["kind"], "failed");
    assert_eq!(status["stage"], "update");
    assert!(
        status["reason"]
            .as_str()
            .unwrap()
            .contains("activating the new build")
    );
    assert!(status["next"].as_str().unwrap().contains("recover"));
}

#[test]
fn a_manual_update_past_an_attempt_clears_failure_without_reporting_an_interruption() {
    for result in ["failed", "updating"] {
        for newer_release_pending in [false, true] {
            let hub = Hub::new();
            hub.install();
            hub.auto_candidate();
            if result == "failed" {
                hub.mark("fail-build");
                hub.run("auto-once", None, true);
                fs::remove_file(hub.root().join("fail-build")).unwrap();
                assert_eq!(hub.auto_state()["update_failure"]["stage"], "update");
            } else {
                hub.git(&["merge", "--ff-only", "origin/main"]);
                hub.record_interrupted_update(&hub.sha());
                fs::write(hub.root().join("notifications"), "").unwrap();
            }
            assert_eq!(hub.auto_state()["result"], result);
            hub.commit("manual-recovery");
            hub.git(&["push", "origin", "main"]);
            hub.run("update", None, true);
            hub.assert_runs_signed("manual-recovery");

            if newer_release_pending {
                // A newer release exists, but cannot be installed until the next schema step.
                hub.schema(12);
                hub.commit("incompatible-release");
                hub.git(&["push", "origin", "main"]);
                hub.git(&["reset", "--hard", "HEAD^"]);
            }

            hub.run("auto-once", None, true);
            assert!(hub.auto_state()["update_failure"].is_null(), "{result}");
            let notices = hub.lines("notifications");
            assert!(!notices.contains("Previous automatic attempt"), "{notices}");
            if newer_release_pending {
                assert_eq!(hub.auto_state()["status"]["stage"], "requirements");
            }
        }
    }
}

#[test]
fn a_lagging_update_checkout_skips_releases_already_in_the_running_build() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    let checkout_head = hub.sha();
    hub.git(&["merge", "--ff-only", "origin/main"]);
    let attempted = hub.sha();
    hub.record_interrupted_update(&attempted);

    hub.commit("manual-recovery");
    hub.git(&["push", "origin", "main"]);
    let manual = hub.root().join("manual-checkout");
    hub.git(&[
        "worktree",
        "add",
        "--detach",
        manual.to_str().unwrap(),
        "HEAD",
    ]);
    hub.git(&["reset", "--hard", &checkout_head]);
    let updated = hub
        .command("sh")
        .current_dir(&manual)
        .args(["scripts/hub-server.sh", "update"])
        .output()
        .unwrap();
    assert!(updated.status.success(), "{}", text(&updated));
    hub.assert_runs_signed("manual-recovery");

    hub.releases(&[&attempted]);
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("manual-recovery");
    assert_eq!(hub.sha(), checkout_head);
    assert!(hub.auto_state()["update_failure"].is_null());

    hub.git(&["merge", "--ff-only", "origin/main"]);
    hub.commit("next-release");
    let next = hub.sha();
    hub.git(&["push", "origin", "main"]);
    hub.git(&["reset", "--hard", &checkout_head]);
    hub.releases(&[&next, &attempted]);
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("next-release");
}

#[test]
fn a_missing_historical_attempt_does_not_stay_visible_or_block_a_new_release() {
    for result in ["failed", "updating"] {
        let hub = Hub::new();
        hub.install();
        hub.auto_candidate();
        if result == "failed" {
            hub.mark("fail-build");
            hub.run("auto-once", None, true);
            fs::remove_file(hub.root().join("fail-build")).unwrap();
        } else {
            hub.git(&["merge", "--ff-only", "origin/main"]);
            hub.record_interrupted_update(&hub.sha());
            fs::write(hub.root().join("notifications"), "").unwrap();
        }
        let attempted = hub.sha();
        assert_eq!(hub.auto_state()["attempt"], attempted);
        let notices = hub.lines("notifications");

        hub.commit("manual-recovery");
        hub.git(&["push", "origin", "main"]);
        hub.run("update", None, true);
        hub.assert_runs_signed("manual-recovery");

        let remote = format!("file://{}", hub.root().join("origin.git").display());
        fs::rename(&hub.repo, hub.root().join("full-checkout")).unwrap();
        let shallow = hub
            .command("git")
            .current_dir(hub.root())
            .args(["clone", "--depth", "1", &remote])
            .arg(&hub.repo)
            .output()
            .unwrap();
        assert!(shallow.status.success(), "{}", text(&shallow));
        assert!(
            !hub.command("git")
                .args(["cat-file", "-e", &attempted])
                .output()
                .unwrap()
                .status
                .success()
        );

        hub.run("auto-once", None, true);
        assert!(hub.auto_state()["update_failure"].is_null(), "{result}");
        assert_eq!(hub.auto_state()["attempt"], attempted);
        assert_eq!(hub.lines("notifications"), notices);

        hub.commit("next-release");
        hub.git(&["push", "origin", "main"]);
        hub.git(&["reset", "--hard", "HEAD^"]);
        hub.run("auto-once", None, true);
        hub.assert_runs_signed("next-release");
    }
}

#[test]
fn an_interrupted_attempt_still_reports_failure_while_the_old_build_is_running() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.git(&["merge", "--ff-only", "origin/main"]);
    let attempted = hub.sha();
    hub.record_interrupted_update(&attempted);

    for _ in 0..2 {
        hub.run("auto-once", None, true);
    }
    hub.assert_runs_signed("old");
    assert_eq!(hub.auto_state()["update_failure"]["sha"], attempted);
    assert_eq!(
        hub.lines("notifications")
            .matches("Previous automatic attempt ended without an outcome")
            .count(),
        1
    );
}

#[test]
fn auto_retries_unsent_notifications_even_after_the_build_is_current() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    fs::write(
        hub.root().join("environment"),
        r#"{"image":{"reference":null},"snapshot":{"state":"missing"}}"#,
    )
    .unwrap();
    hub.mark("fail-notify");
    hub.run("auto-once", None, true);
    hub.assert_runs_signed("new");
    assert!(!hub.root().join("notifications").exists());
    fs::remove_file(hub.root().join("fail-notify")).unwrap();
    hub.run("auto-once", None, true);
    assert!(hub.lines("notifications").contains("Snapshot is missing"));
    hub.run("auto-once", None, true);
    assert_eq!(hub.lines("notifications").lines().count(), 1);
}

#[test]
fn auto_invalid_migration_is_one_failure_episode() {
    let hub = Hub::new();
    hub.install();
    hub.auto_candidate();
    hub.git(&["merge", "--ff-only", "origin/main"]);
    fs::write(
        hub.repo.join("hub-update.json"),
        r#"{"manual_update_version":"invalid"}"#,
    )
    .unwrap();
    hub.commit("invalid-migration");
    hub.git(&["push", "origin", "main"]);
    hub.git(&["reset", "--hard", "HEAD~2"]);
    for _ in 0..2 {
        hub.run("auto-once", None, true);
    }
    assert_eq!(hub.lines("notifications").lines().count(), 1);
    hub.assert_runs_signed("old");
}

#[test]
fn cleanup_failure_keeps_the_activated_build_and_never_rolls_back() {
    for recovery in [0, 1, 2] {
        let hub = Hub::new();
        hub.install();
        let old = fs::read(hub.builds().join("current")).unwrap();
        hub.commit("new");
        if recovery != 0 {
            hub.run("update", None, true);
            if recovery == 2 {
                let new = fs::read(hub.builds().join("current")).unwrap();
                for name in ["holder", "job-pid", "loaded"] {
                    fs::remove_file(hub.root().join(name)).unwrap();
                }
                for (name, bytes) in [("current", old.clone()), ("update-to", new)] {
                    fs::write(hub.builds().join(name), bytes).unwrap();
                    fs::set_permissions(hub.builds().join(name), fs::Permissions::from_mode(0o755))
                        .unwrap();
                }
            }
            fs::write(hub.builds().join("update-from"), old).unwrap();
        }
        hub.mark("fail-prune");
        let out = hub.run(if recovery != 0 { "recover" } else { "update" }, None, true);
        hub.assert_runs_signed("new");
        assert!(!hub.builds().join("update-from").exists());
        in_order(
            &hub.lines("actions"),
            &["new|install", "new|environment|prune"],
        );
        let prune = guidance(&text(&out), "run: ", "\n");
        assert!(prune.ends_with(" environment prune"));
        assert_eq!(
            hub.run_guidance(&prune),
            hub.settings(&hub.home.join(".guildbotics"))
        );
    }
}

#[test]
fn guildbotics_rehearsal_failure_keeps_the_old_server_running() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.commit("new");
    hub.mark("fail-gb-rehearsal");
    hub.run("update", None, false);
    hub.assert_still_runs_old(&old);
}

#[test]
fn guildbotics_live_failure_checks_old_data_and_reports_backups() {
    let hub = Hub::new();
    hub.install();
    hub.commit("new");
    hub.mark("change-gb-schema");
    hub.mark("fail-gb-live");
    let out = hub.run("update", None, false);
    assert!(text(&out).contains("Backups:"));
    assert!(text(&out).contains("/backups"));
    assert!(!hub.root().join("holder").exists());
    assert!(hub.lines("calls").contains("launchctl|disable|"));
    assert!(hub.lines("calls").contains("current|server|hub-data|check"));
    assert!(hub.builds().join("update-from").exists());
}

#[test]
fn update_uses_the_installed_identity_root_instead_of_the_shells_selection() {
    let hub = Hub::new();
    let identity = hub.root().join("identity");
    let name = identity.to_str().unwrap();
    hub.run_with(
        "install",
        &[
            ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
            ("GUILDBOTICS_IDENTITY_ROOT", name),
        ],
        true,
    );
    hub.commit("new");
    hub.run_with(
        "update",
        &[("GUILDBOTICS_IDENTITY_ROOT", "/unrelated/identity")],
        true,
    );
    let plist = fs::read_to_string(hub.plist()).unwrap();
    assert!(plist.contains(&format!(
        "<key>GUILDBOTICS_IDENTITY_ROOT</key><string>{name}</string>"
    )));
    assert!(!plist.contains("/unrelated/identity"));
}

#[test]
fn storage_holds_builds_and_backups_away_from_the_state_directory() {
    let hub = Hub::new();
    let storage = hub.storage("other disk");
    let name = storage.to_str().unwrap();
    let state = hub.builds().parent().unwrap().to_path_buf();
    // A trailing slash is recorded in the one spelling backups are compared by.
    hub.run_with(
        "install",
        &[
            ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
            ("GUILDBOTICS_HUB_STORAGE", &format!("{name}/")),
        ],
        true,
    );
    let held = storage.join("Hub");
    let first = hub.installed_build();
    assert!(first.starts_with(held.join("builds")));
    assert!(held.join("target/release/guildbotics").exists());
    assert!(fs::read_to_string(hub.plist()).unwrap().contains(&format!(
        "<key>GUILDBOTICS_HUB_STORAGE</key><string>{name}</string>"
    )));

    // An update uses the recorded place, whatever the shell sets.
    hub.link_tool("tar");
    hub.commit("new");
    hub.run_with(
        "update",
        &[("GUILDBOTICS_HUB_STORAGE", "/unrelated/storage")],
        true,
    );
    hub.assert_runs_signed("new");
    assert!(hub.installed_build().starts_with(held.join("builds")));
    assert_eq!(fs::read_dir(held.join("backups")).unwrap().count(), 1);
    // The source archive and the rehearsal are written there too.
    let scratch = storage.join("Hub/update-files");
    assert!(hub.calls_contain(&format!(
        "tar|-xmf|{}|-C|",
        scratch.join("source.tar").display()
    )));
    let actions = hub.lines("actions");
    let rehearsal = format!("|--data-dir|{}", scratch.join("rehearsal").display());
    for step in ["restore", "upgrade"] {
        let prefix = format!("new|server|hub-data|{step}|");
        assert!(
            actions
                .lines()
                .any(|line| line.starts_with(&prefix) && line.ends_with(&rehearsal)),
            "{actions}"
        );
    }
    assert!(!scratch.exists());
    // Only what launchd and the lock need stays in the state directory.
    assert!(state.join("builds/current").exists());
    assert!(hub.source_trees().is_empty());
    assert!(!state.join("target").exists());
    assert!(!state.join("backups").exists());
    assert!(!state.join("update-files").exists());

    // The running build is found, and unused builds are pruned, in the storage.
    let out = hub.run("update", None, true);
    assert!(text(&out).contains("The Hub already uses"));
    hub.commit("newer");
    hub.run("update", None, true);
    assert!(!first.parent().unwrap().exists());

    // Moving it takes a new installation: the running build reads its source there.
    let another = hub.storage("another disk");
    let out = hub.run_with(
        "install",
        &[
            ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
            ("GUILDBOTICS_HUB_STORAGE", another.to_str().unwrap()),
        ],
        false,
    );
    assert!(text(&out).contains("GUILDBOTICS_HUB_STORAGE differs"));

    // Guidance to install again keeps the place.
    fs::remove_file(state.join("signing-identity")).unwrap();
    let out = hub.run("update", None, false);
    assert!(text(&out).contains(&format!("GUILDBOTICS_HUB_STORAGE='{name}'")));
}

#[test]
fn an_operation_clears_its_scratch_files_before_it_unlocks() {
    let hub = Hub::new();
    let storage = hub.storage("storage");
    hub.run_with(
        "install",
        &[
            ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
            ("GUILDBOTICS_HUB_STORAGE", storage.to_str().unwrap()),
        ],
        true,
    );
    hub.link_tool("rm");
    hub.run("restart", None, true);
    let lock = hub.builds().parent().unwrap().join("operation");
    in_order(
        &hub.lines("calls"),
        &[
            &format!("rm|-rf|{}\n", storage.join("Hub/update-files").display()),
            &format!("rm|-rf|{}\n", lock.display()),
        ],
    );
}

#[test]
fn storage_cannot_reach_into_the_hubs_state() {
    let hub = Hub::new();
    let state = hub.builds().parent().unwrap().to_path_buf();
    fs::create_dir_all(&state).unwrap();
    for storage in [
        format!("{}/", state.parent().unwrap().display()),
        state.join("builds").display().to_string(),
        state.join("operation").display().to_string(),
    ] {
        let out = hub.run_with(
            "install",
            &[
                ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
                ("GUILDBOTICS_HUB_STORAGE", &storage),
            ],
            false,
        );
        assert!(text(&out).contains("must be outside"), "{storage}");
        assert!(!hub.calls_contain("cargo|"));
        assert!(!state.join("operation").exists());
    }
}

#[test]
fn a_missing_storage_disk_stops_before_anything_changes() {
    let hub = Hub::new();
    let storage = hub.storage("disk");
    hub.run_with(
        "install",
        &[
            ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
            ("GUILDBOTICS_HUB_STORAGE", storage.to_str().unwrap()),
        ],
        true,
    );
    let old = hub.installed_build();
    fs::rename(&storage, hub.root().join("unmounted")).unwrap();
    hub.commit("new");
    for action in ["update", "restart", "recover"] {
        let out = hub.run(action, None, false);
        assert!(text(&out).contains("is not available"), "{action}");
        assert!(!storage.exists(), "{action}");
        assert!(!hub.lines("calls").contains("server|stop"), "{action}");
    }
    assert_eq!(hub.installed_build(), old);
    assert_eq!(hub.lines("holder"), "42\n");
    hub.run("uninstall", None, true);
    assert!(!hub.plist().exists());
}

#[test]
fn a_hub_copy_keeps_its_own_storage() {
    let hub = Hub::new();
    let storage = hub.storage("storage");
    hub.run_with(
        "install",
        &[
            ("GUILDBOTICS_HUB_INSTANCE", "copy"),
            ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
            ("GUILDBOTICS_HUB_STORAGE", storage.to_str().unwrap()),
        ],
        true,
    );
    assert!(storage.join("Hub-copy/target/release/guildbotics").exists());
    assert!(!storage.join("Hub").exists());
}

#[test]
fn storage_must_be_an_existing_absolute_path() {
    let hub = Hub::new();
    let missing = hub.root().join("missing");
    for (storage, message) in [
        (
            "relative/storage",
            "GUILDBOTICS_HUB_STORAGE must be an absolute path.",
        ),
        (missing.to_str().unwrap(), "is not available"),
    ] {
        let out = hub.run_with(
            "install",
            &[
                ("GUILDBOTICS_HUB_SIGNING_IDENTITY", IDENTITY),
                ("GUILDBOTICS_HUB_STORAGE", storage),
            ],
            false,
        );
        assert!(text(&out).contains(message), "{storage}");
    }
    assert!(!hub.repo.join("relative").exists());
    assert!(!missing.exists());
}

#[test]
fn automatic_and_manual_updates_wait_for_client_artifacts() {
    let hub = Hub::new();
    hub.install();
    let old = hub.installed_build();
    hub.auto_candidate();
    hub.mark("missing-clients");
    hub.run("auto-once", None, true);
    assert_eq!(hub.installed_build(), old);
    assert!(hub.lines("notifications").contains("clients"));
    fs::remove_file(hub.root().join("missing-clients")).unwrap();
    hub.run("auto-once", None, true);
    assert_ne!(hub.installed_build(), old);
    // The same-build loop must still attempt to repair its distribution.
    hub.run("auto-once", None, true);
    assert!(
        hub.lines("calls")
            .contains("|server|hub-clients|--checkout|")
    );
    hub.commit("newer");
    hub.mark("missing-clients");
    let before = hub.installed_build();
    let out = hub.run("update", None, false);
    assert_eq!(hub.installed_build(), before);
    assert!(text(&out).contains("Client distribution is unavailable"));
    fs::remove_file(hub.root().join("missing-clients")).unwrap();
    hub.run("update", None, true);
    assert_ne!(hub.installed_build(), before);
}

#[test]
fn maintenance_reason_reaches_the_old_build_without_new_stop_arguments() {
    let hub = Hub::new();
    hub.install();
    let build = hub.installed_build();
    let metadata: serde_json::Value =
        serde_json::from_slice(&fs::read(build.with_file_name("hub-build.json")).unwrap()).unwrap();
    assert!(metadata["tag"].is_null());
    hub.run("restart", None, true);
    assert_eq!(hub.lines("stop-reasons"), "restart\n");
    assert_eq!(hub.lines("stop-interrupts"), "unset\n");
    hub.auto_candidate();
    let tag = "release/2026-11-27-1";
    hub.git(&["tag", "-a", tag, "-m", "Published release", "origin/main"]);
    hub.git(&["push", "origin", tag]);
    hub.git(&["tag", "-d", tag]);
    hub.mark("fail-hub-phase");
    hub.run("auto-once", None, true);
    assert_eq!(hub.auto_state()["result"], "success");
    assert_eq!(hub.lines("stop-reasons"), "restart\nupdate\n");
    // Only an update interrupts the work the patrol starts again.
    assert_eq!(hub.lines("stop-interrupts"), "unset\n1\n");
    let actions = hub.lines("actions");
    assert!(actions.contains("old|server|stop\n"));
    assert!(actions.contains("server|hub-phase|--phase|preparing|--commit|"));
    assert!(actions.contains("|--subject|"));
    let binary = hub.installed_build();
    let source = binary.parent().unwrap();
    let sha = source.file_name().unwrap().to_str().unwrap();
    let metadata: serde_json::Value =
        serde_json::from_slice(&fs::read(source.join("hub-build.json")).unwrap()).unwrap();
    assert_eq!(metadata["sha"], sha);
    assert_eq!(metadata["subject"], "new");
    assert_eq!(metadata["tag"], tag);
}
