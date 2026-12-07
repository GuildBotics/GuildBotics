//! Entry contracts of `member git`. Each command goes in as the workflow
//! guest's member argv through the broker, or as a Hub request; the embedded
//! Branvil is the code host behind it, and [`Vm`] answers the process jobs the
//! host sends to the command's microVM.
use super::Native;
use super::tests::{Support, fixture};
use crate::member::{Executor as _, MemberRequest, Phase};
use branvil::agent::port::{CreatePullRequest, MAX_PAGE_BYTES, UpdateTicket};
use branvil::test_support::input;
use gb_environment::{
    Failure, Sentence,
    broker::{Invocation, Result as Reply},
    guest_process::{Channel, Job, Output, Process},
};
use serde_json::{Value, json};
use std::{
    os::unix::fs::PermissionsExt,
    path::{Path, PathBuf},
    process::Stdio,
    sync::{Arc, Mutex},
};
use tokio::io::AsyncWriteExt;

const REPO: &str = "acme/demo";
/// A repository of another workspace: readable, outside the write scope.
const FORK: &str = "fork/repo";
const MEMBER: &str = "Fixture Member <fixture@example.invalid>";

/// Each case is an independent contract with its own service.
macro_rules! cases {
    ($helper:ident; $($case:ident($($arg:expr),*);)*) => {
        $(#[tokio::test]
        async fn $case() { super::$helper($($arg),*).await; })*
    };
}

/// Fixture Git on the host, without system or user configuration.
fn run_git(path: &Path, args: &[&str], stdin: &[u8]) -> std::process::Output {
    let mut child = std::process::Command::new("git")
        .args(args)
        .current_dir(path)
        .env("GIT_CONFIG_GLOBAL", "/dev/null")
        .env("GIT_CONFIG_NOSYSTEM", "1")
        .env("GIT_AUTHOR_NAME", "Fixture")
        .env("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
        .env("GIT_COMMITTER_NAME", "Fixture")
        .env("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    let mut input = child.stdin.take().unwrap();
    let stdin = stdin.to_vec();
    let writer = std::thread::spawn(move || std::io::Write::write_all(&mut input, &stdin));
    let output = child.wait_with_output().unwrap();
    writer.join().unwrap().unwrap();
    output
}
fn git_input(path: &Path, args: &[&str], stdin: &[u8]) -> String {
    let output = run_git(path, args, stdin);
    assert!(
        output.status.success(),
        "{args:?}: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    String::from_utf8_lossy(&output.stdout).trim().into()
}
fn git(path: &Path, args: &[&str]) -> String {
    git_input(path, args, b"")
}
fn stage(path: &Path, value: &str) {
    std::fs::write(path.join("readme"), value).unwrap();
    git(path, &["add", "readme"]);
}
fn executable(path: &Path, script: &str) {
    std::fs::write(path, script).unwrap();
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o700)).unwrap();
}

/// A failure of the command's microVM.
#[derive(Clone)]
enum Fault {
    /// A process with this argument does not run.
    Fail(&'static str),
    /// `rm` exits with status 1 and removes nothing.
    RmStatus,
    /// `rm` removes the clone's `.git` and then the VM fails.
    PartialRm,
    /// The next `times` processes with an argument containing `word` exit
    /// with `code` and print `stdout` without running.
    Exit {
        word: &'static str,
        code: i32,
        stdout: &'static [u8],
        times: usize,
    },
}
/// A process the host asked of the VM: its cwd, argv and environment.
type Launch = (PathBuf, Vec<String>, Vec<(String, String)>);
/// The command's microVM. Its clone disk is mounted at the same guest path
/// as on the host, which on Unix is the host path itself, and it runs every
/// process without the host's environment.
#[derive(Default)]
struct Vm {
    launches: Mutex<Vec<Launch>>,
    fault: Mutex<Option<Fault>>,
}
impl Vm {
    fn fail(&self, fault: Option<Fault>) {
        *self.fault.lock().unwrap() = fault;
    }
    /// The processes the host asked for since the last call.
    fn launches(&self) -> Vec<Launch> {
        std::mem::take(&mut self.launches.lock().unwrap())
    }
    async fn relay(self: Arc<Self>, mut jobs: tokio::sync::mpsc::Receiver<Job>) {
        while let Some(job) = jobs.recv().await {
            let _ = job.reply.send(self.run(job.process).await);
        }
    }
    async fn run(&self, process: Process) -> Result<Output, Failure> {
        let cwd = PathBuf::from(&process.cwd);
        self.launches.lock().unwrap().push((
            cwd.clone(),
            process.argv.clone(),
            process.env.clone(),
        ));
        let removes = process.argv[0] == "rm";
        let fault = self.fault.lock().unwrap().clone();
        match fault {
            Some(Fault::RmStatus) if removes => {
                return Ok(Output {
                    code: 1,
                    stdout: vec![],
                    stderr: vec![],
                });
            }
            Some(Fault::PartialRm) if removes => {
                let slot = cwd.join(process.argv.last().unwrap());
                std::fs::remove_dir_all(slot.join(".git")).unwrap();
                return Err(Failure::Runtime(Sentence::Text("partial removal".into())));
            }
            Some(Fault::Fail(word)) if process.argv.iter().any(|v| v == word) => {
                return Err(Failure::Runtime(Sentence::Text("injected failure".into())));
            }
            Some(Fault::Exit {
                word,
                code,
                stdout,
                times,
            }) if process.argv.iter().any(|v| v.contains(word)) => {
                self.fail((times > 1).then_some(Fault::Exit {
                    word,
                    code,
                    stdout,
                    times: times - 1,
                }));
                return Ok(Output {
                    code,
                    stdout: stdout.to_vec(),
                    stderr: vec![],
                });
            }
            _ => {}
        }
        let started = |error: std::io::Error| {
            Failure::Command(Sentence::Key(
                "capabilities.member_git.guest_start_failed",
                vec![("reason", error.to_string())],
            ))
        };
        let mut child = tokio::process::Command::new(&process.argv[0])
            .args(&process.argv[1..])
            .current_dir(&cwd)
            .env_clear()
            .env("PATH", std::env::var_os("PATH").unwrap_or_default())
            .env("GIT_CONFIG_GLOBAL", "/dev/null")
            .env("GIT_CONFIG_NOSYSTEM", "1")
            .env("GUILDBOTICS_TEST_GUEST", "1")
            .envs(process.env)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()
            .map_err(started)?;
        let mut input = child.stdin.take().unwrap();
        let stdin = process.stdin;
        let (_, output) = tokio::join!(
            async move {
                // A process may exit without reading its input.
                let _ = input.write_all(&stdin).await;
            },
            child.wait_with_output()
        );
        let output = output.map_err(started)?;
        if output.stdout.len() > process.limit {
            return Err(Failure::Command(Sentence::Key(
                "capabilities.member_git.guest_stdout_limit",
                vec![("reason", process.limit.to_string())],
            )));
        }
        Ok(Output {
            code: output.status.code().unwrap_or(1),
            stdout: output.stdout,
            stderr: output.stderr,
        })
    }
}

/// The work a workflow command runs for: its kind and identity.
type Work<'a> = (&'a str, &'a str);
fn manual(identity: &str) -> Work<'_> {
    ("manual", identity)
}
fn succeeded(reply: Reply) -> Value {
    assert_eq!(reply.exit_code, 0, "{}", reply.stderr);
    serde_json::from_str(&reply.stdout).unwrap()
}
/// The command failed with the diagnostic of `key`.
fn refused(reply: &Reply, key: &str, args: &[(&str, &str)]) {
    assert_ne!(reply.exit_code, 0);
    assert_eq!(
        reply.stderr,
        format!("Error: {}\n", crate::i18n::t("en", key, args))
    );
}
fn repo_path(result: &Value) -> PathBuf {
    PathBuf::from(result["repo_path"].as_str().unwrap())
}

struct Entry {
    temp: tempfile::TempDir,
    native: Native,
    /// The service's own bare repository of `acme/demo`.
    bare: PathBuf,
    /// Another pusher's clone. It writes to the service's disk without its
    /// hooks, as the service's own fixture commits do.
    seed: PathBuf,
    /// The member's clone disk, which the command's VM mounts.
    clones: PathBuf,
    vm: Arc<Vm>,
}
impl Entry {
    /// `acme/demo`, whose main has one commit with a readme.
    async fn new() -> Self {
        let temp = tempfile::tempdir().unwrap();
        let native = fixture(temp.path());
        let repos = native.fixture.as_ref().unwrap().root.join("repos");
        let bare = repos.join(format!("{REPO}.git"));
        let seed = temp.path().join("seed");
        std::fs::create_dir(&seed).unwrap();
        git(&seed, &["init", "-qb", "main"]);
        let receive = format!(
            "git -c core.hooksPath={} receive-pack",
            temp.path().join("no-hooks").display()
        );
        for (remote, repository) in [("origin", REPO), ("fork", FORK)] {
            let url = repos.join(format!("{repository}.git"));
            git(&seed, &["remote", "add", remote, url.to_str().unwrap()]);
            git(
                &seed,
                &["config", &format!("remote.{remote}.receivepack"), &receive],
            );
        }
        stage(&seed, "first\n");
        git(&seed, &["commit", "-qm", "first"]);
        git(&seed, &["push", "-q", "origin", "main"]);
        git(&bare, &["symbolic-ref", "HEAD", "refs/heads/main"]);
        let clones = native.workspace.join(".guildbotics/local/clones/aiko");
        std::fs::create_dir_all(&clones).unwrap();
        Self {
            temp,
            native,
            bare,
            seed,
            clones,
            vm: Default::default(),
        }
    }
    fn service(&self) -> &Support {
        self.native.fixture.as_ref().unwrap()
    }
    /// The member's own agent, for preparing the service's state.
    fn agent(&self) -> branvil::agent::CodeAgent {
        branvil::agent::CodeAgent::new(
            self.service().data.clone(),
            "acme".into(),
            "aiko".into(),
            "Aiko".into(),
        )
    }
    /// The member's workspace for `fork/repo`, from the same first commit.
    async fn fork(&self) -> PathBuf {
        let owner = &self.service().owner;
        owner
            .repos_create_workspace(input(json!({"name":"fork"})))
            .await
            .unwrap();
        owner
            .repos_create(input(json!({"path":FORK,"labels":["bug"]})))
            .await
            .unwrap();
        git(&self.seed, &["push", "-q", "fork", "main"]);
        let bare = self.service().root.join(format!("repos/{FORK}.git"));
        git(&bare, &["symbolic-ref", "HEAD", "refs/heads/main"]);
        bare
    }
    /// A commit of the seed's main, pushed to the service.
    fn advance(&self, value: &str) -> String {
        stage(&self.seed, value);
        git(&self.seed, &["commit", "-qm", "remote"]);
        git(&self.seed, &["push", "-q", "origin", "main"]);
        git(&self.seed, &["rev-parse", "HEAD"])
    }
    /// A new branch of the service's main with one commit of `file`.
    fn branch(&self, branch: &str, file: &str, body: &str) -> String {
        git(&self.seed, &["fetch", "-q", "origin"]);
        git(&self.seed, &["checkout", "-qB", branch, "origin/main"]);
        std::fs::write(self.seed.join(file), body).unwrap();
        git(&self.seed, &["add", file]);
        git(&self.seed, &["commit", "-qm", branch]);
        git(
            &self.seed,
            &["push", "-q", "origin", &format!("HEAD:refs/heads/{branch}")],
        );
        let head = git(&self.seed, &["rev-parse", "HEAD"]);
        git(&self.seed, &["checkout", "-q", "main"]);
        head
    }
    /// An open ticket of `acme/demo`, created by the owner.
    async fn ticket(&self, title: &str) -> String {
        self.service()
            .owner
            .tickets_create_ticket(REPO, input(json!({"title":title})))
            .await
            .unwrap()
            .url
    }
    /// The member's pull request of a new branch from main.
    async fn pull(&self, branch: &str) -> String {
        self.branch(branch, "readme", branch);
        self.agent()
            .create_pull_request(CreatePullRequest {
                repository: REPO.into(),
                head: branch.into(),
                base: "main".into(),
                title: branch.into(),
                body: String::new(),
                public_text: None,
                draft: false,
                tickets: vec![],
            })
            .await
            .unwrap()
            .written
            .target
            .url
    }
    fn invocation(&self, (kind, identity): Work<'_>) -> Invocation {
        Invocation {
            chat_subject: None,
            repair: false,
            person_id: "aiko".into(),
            run_id: String::new(),
            trace_id: String::new(),
            work_kind: kind.into(),
            work_identity: identity.into(),
            cwd: self.clones.clone(),
            access: gb_wire::CommandAccess {
                read_only: false,
                inspects: vec![],
            },
        }
    }
    /// The workflow guest of `work` runs `member <arguments>`.
    async fn member(&self, work: Work<'_>, arguments: &[&str], stdin: &str) -> Reply {
        let invocation = self.invocation(work);
        let guest = Channel::new();
        let relay = tokio::spawn(self.vm.clone().relay(guest.take().await.unwrap()));
        let handler = self.native.broker(invocation.clone(), guest).unwrap();
        let reply = handler(
            arguments.iter().map(|v| (*v).to_owned()).collect(),
            stdin.into(),
            invocation,
        )
        .await;
        relay.abort();
        reply
    }
    /// `member git <command> --person aiko <options>`.
    async fn command(&self, work: Work<'_>, command: &str, options: &[&str], stdin: &str) -> Reply {
        let mut arguments = vec!["git", command, "--person", "aiko"];
        arguments.extend_from_slice(options);
        self.member(work, &arguments, stdin).await
    }
    async fn prepare_for(&self, work: Work<'_>, repo: &str, branch: &str) -> Reply {
        self.command(work, "prepare", &["--repo", repo, "--branch", branch], "")
            .await
    }
    /// The clone a manual work prepares for `branch` of `acme/demo`.
    async fn prepare(&self, work: &str, branch: &str) -> PathBuf {
        repo_path(&succeeded(
            self.prepare_for(manual(work), REPO, branch).await,
        ))
    }
    async fn commit(&self, work: &str, path: &Path, message: &str) -> Reply {
        let path = path.to_str().unwrap();
        self.command(
            manual(work),
            "commit",
            &["--repo-path", path, "--content-stdin"],
            message,
        )
        .await
    }
    async fn push(&self, work: &str, path: &Path) -> Reply {
        let path = path.to_str().unwrap();
        self.command(manual(work), "push", &["--repo-path", path], "")
            .await
    }
    async fn publish(&self, work: &str, path: &Path, message: &str) -> Reply {
        let path = path.to_str().unwrap();
        self.command(
            manual(work),
            "publish",
            &["--repo-path", path, "--content-stdin"],
            message,
        )
        .await
    }
    /// `member git show` of `acme/demo`'s default branch.
    async fn show(&self, paths: &[&str]) -> Reply {
        let paths = paths.iter().map(|path| format!("--path={path}"));
        let options = ["--repo".to_owned(), REPO.to_owned()]
            .into_iter()
            .chain(paths)
            .collect::<Vec<_>>();
        let options = options.iter().map(String::as_str).collect::<Vec<_>>();
        self.command(manual("show"), "show", &options, "").await
    }
    /// One phase of the interactive client's `git push --workspace-mode current`,
    /// as a Hub request, with the bundle it sends and the one it receives.
    async fn exchange(
        &self,
        phase: Phase,
        data: &Value,
        incoming: Option<&[u8]>,
    ) -> (crate::member::Result, Option<Vec<u8>>) {
        self.exchange_for("push", phase, data, incoming).await
    }
    /// One phase of the interactive client's `git <command> --workspace-mode current`.
    async fn exchange_for(
        &self,
        command: &str,
        phase: Phase,
        data: &Value,
        incoming: Option<&[u8]>,
    ) -> (crate::member::Result, Option<Vec<u8>>) {
        let request = MemberRequest {
            version: "fixture".into(),
            workspace_id: "workspace".into(),
            arguments: [
                "git",
                command,
                "--person",
                "aiko",
                "--repo-path",
                "/never-open-on-host",
                "--workspace-mode",
                "current",
            ]
            .map(str::to_owned)
            .into(),
            stdin: String::new(),
            interactive_host: "fixture-client".into(),
            interactive_thread_key: "thread".into(),
            phase: Some(phase),
            data: data.as_object().unwrap().clone(),
        };
        let source = self.temp.path().join("incoming");
        let outgoing = self.temp.path().join("outgoing");
        let _ = std::fs::remove_file(&outgoing);
        if let Some(bytes) = incoming {
            std::fs::write(&source, bytes).unwrap();
        }
        let reply = self
            .native
            .execute(
                request,
                false,
                incoming.map(|_| source.as_path()),
                &outgoing,
            )
            .await;
        (reply, std::fs::read(&outgoing).ok())
    }
}

#[tokio::test]
async fn git_launches_for_prepare_reuse_and_push_do_not_scale_with_refs() {
    let mut measured = Vec::new();
    for count in [1, 1000] {
        let e = Entry::new().await;
        let head = git(&e.bare, &["rev-parse", "refs/heads/main"]);
        let refs = (0..count)
            .map(|n| format!("create refs/heads/alias/{n} {head}\n"))
            .collect::<String>();
        git_input(&e.bare, &["update-ref", "--stdin"], refs.as_bytes());
        let launches = || {
            e.vm.launches()
                .into_iter()
                .filter(|(_, argv, _)| argv[0] == "git")
                .count()
        };
        let first = e.prepare("one", "ticket/1").await;
        let fresh = launches();
        let reused = e.prepare("two", "ticket/2").await;
        let reuse = launches();
        assert_eq!(first, reused);
        stage(&reused, "local change\n");
        succeeded(e.commit("two", &reused, "local change").await);
        launches();
        succeeded(e.push("two", &reused).await);
        let push = launches();
        assert_eq!(
            git(&e.bare, &["rev-parse", "refs/heads/ticket/2"]),
            git(&reused, &["rev-parse", "HEAD"]),
        );
        measured.push([fresh, reuse, push]);
    }
    assert_eq!(measured[0], measured[1], "fresh prepare, reuse, push");
}

#[tokio::test]
async fn prepare_reuses_clean_cache_refreshes_remote_and_refuses_previous_owner() {
    let e = Entry::new().await;
    let first = e.prepare("one", "ticket/1").await;
    std::fs::create_dir(first.join("target")).unwrap();
    std::fs::write(first.join("target/cache"), "keep").unwrap();
    std::fs::write(first.join(".git/info/exclude"), "target/\n").unwrap();
    let next = e.advance("new remote\n");
    let same = e.prepare("two", "ticket/2").await;
    assert_eq!(first, same);
    assert_eq!(git(&same, &["rev-parse", "HEAD"]), next);
    assert_eq!(
        std::fs::read_to_string(same.join("target/cache")).unwrap(),
        "keep"
    );
    let reassigned = "capabilities.member_git.checkout_reassigned";
    refused(&e.commit("one", &same, "stale").await, reassigned, &[]);
    refused(&e.push("one", &same).await, reassigned, &[]);
}

/// Each unfinished Git state is an independent case.
mod unfinished_population_keeps_owner_index_bytes_and_chosen_branch {
    cases! {
        unfinished;
        staged("staged");
        untracked("untracked");
        unstaged("unstaged");
        history("history");
        divergent("divergent");
        merge("merge");
        cherry("cherry");
        revert("revert");
        autostash("autostash");
        rebase_merge("rebase-merge");
        rebase_apply("rebase-apply");
        sequencer("sequencer");
        bisect("bisect");
        index_lock("index.lock");
        head_lock("HEAD.lock");
        stash("stash");
        worktree("worktree");
        skip_worktree("skip-worktree");
        assume_unchanged("assume-unchanged");
        detached("detached");
        tag("tag");
    }
}
async fn unfinished(state: &str) {
    let e = Entry::new().await;
    let first = e.prepare("one", "ticket/1").await;
    let head = git(&first, &["rev-parse", "HEAD"]);
    match state {
        "staged" => stage(&first, "staged\n"),
        "untracked" => std::fs::write(first.join("untracked"), b"raw\0\xff").unwrap(),
        "unstaged" => {
            git(&first, &["checkout", "-qb", "agent/chosen"]);
            std::fs::write(first.join("readme"), b"raw\0\xff").unwrap();
        }
        "history" | "divergent" => {
            stage(&first, "local\n");
            git(&first, &["commit", "-qm", "local"]);
            if state == "divergent" {
                e.advance("remote\n");
            }
        }
        "skip-worktree" | "assume-unchanged" => {
            git(&first, &["update-index", &format!("--{state}"), "readme"]);
        }
        "detached" => {
            git(&first, &["checkout", "-q", "--detach"]);
        }
        "worktree" => {
            let worktree = e.temp.path().join("wt");
            git(
                &first,
                &[
                    "worktree",
                    "add",
                    "-qb",
                    "other",
                    worktree.to_str().unwrap(),
                ],
            );
        }
        "stash" => {
            stage(&first, "stash\n");
            git(&first, &["stash", "push", "-q"]);
        }
        "tag" => {
            stage(&first, "local\n");
            git(&first, &["commit", "-qm", "local"]);
            git(&first, &["tag", "private"]);
            git(&first, &["reset", "--hard", &head]);
        }
        _ => {
            let name = match state {
                "merge" => "MERGE_HEAD",
                "cherry" => "CHERRY_PICK_HEAD",
                "revert" => "REVERT_HEAD",
                "autostash" => "MERGE_AUTOSTASH",
                "bisect" => "BISECT_LOG",
                v => v,
            };
            if ["rebase-merge", "rebase-apply", "sequencer"].contains(&name) {
                std::fs::create_dir(first.join(".git").join(name)).unwrap();
            } else {
                std::fs::write(first.join(".git").join(name), &head).unwrap();
            }
        }
    }
    let index = std::fs::read(first.join(".git/index")).unwrap();
    let before = git(&first, &["rev-parse", "HEAD"]);
    let second = e.prepare("two", "ticket/2").await;
    assert_ne!(first, second, "{state}");
    assert_eq!(e.prepare("one", "ticket/1").await, first, "{state}");
    assert_eq!(git(&first, &["rev-parse", "HEAD"]), before, "{state}");
    assert_eq!(
        std::fs::read(first.join(".git/index")).unwrap(),
        index,
        "{state}"
    );
    if state == "unstaged" {
        assert_eq!(git(&first, &["branch", "--show-current"]), "agent/chosen");
        assert_eq!(std::fs::read(first.join("readme")).unwrap(), b"raw\0\xff");
    }
}

#[tokio::test]
async fn publish_is_branch_only_keeps_unstaged_work_and_reports_no_pull_requests() {
    let e = Entry::new().await;
    let path = e.prepare("one", "ticket/1").await;
    stage(&path, "ours\n");
    std::fs::write(path.join("untracked"), "keep").unwrap();
    git(&path, &["tag", "private"]);
    git(&path, &["branch", "private"]);
    let result = succeeded(e.publish("one", &path, "message\n").await);
    assert_eq!(result["status"], "published");
    assert_eq!(result["pull_requests"], json!([]));
    assert_eq!(
        git(&e.bare, &["rev-parse", "refs/heads/ticket/1"]),
        result["commit_sha"]
    );
    assert_eq!(
        git(
            &e.bare,
            &["for-each-ref", "--format=%(refname)", "refs/tags/"]
        ),
        ""
    );
    assert!(!git(&e.bare, &["branch", "--format=%(refname)"]).contains("private"));
    assert!(path.join("untracked").is_file());
    assert_eq!(git(&path, &["config", "user.name"]), "Fixture Member");
    let again = succeeded(e.push("one", &path).await);
    assert_eq!(again["status"], "up_to_date");
}

#[tokio::test]
async fn failed_push_keeps_history_and_remote_rejection_is_reported() {
    let e = Entry::new().await;
    let path = e.prepare("one", "main").await;
    stage(&path, "local\n");
    succeeded(e.commit("one", &path, "local").await);
    let expected = git(&path, &["rev-parse", "HEAD"]);
    e.advance("diverged\n");
    let rejected = e.push("one", &path).await;
    assert_ne!(rejected.exit_code, 0);
    let failed = crate::i18n::t(
        "en",
        "capabilities.member_git.push_failed",
        &[("branch", "main"), ("reason", "")],
    );
    assert!(
        rejected.stderr.starts_with(&format!("Error: {failed}")),
        "{}",
        rejected.stderr
    );
    assert!(rejected.stderr.contains("non-fast-forward"));
    let other = e.prepare("two", "other").await;
    assert_ne!(other, path);
    assert_eq!(git(&path, &["rev-parse", "HEAD"]), expected);
    std::fs::remove_dir_all(&e.bare).unwrap();
    assert_ne!(e.push("one", &path).await.exit_code, 0);
}

#[tokio::test]
async fn initialization_and_reassignment_failures_preserve_their_registration() {
    let e = Entry::new().await;
    let failed = |reply: &Reply| {
        refused(
            reply,
            "capabilities.member_git.git_failed_reason",
            &[("reason", "injected failure")],
        )
    };
    e.vm.fail(Some(Fault::Fail("init")));
    failed(&e.prepare_for(manual("one"), REPO, "ticket/1").await);
    e.vm.fail(None);
    let path = e.prepare("one", "ticket/1").await;
    e.vm.fail(Some(Fault::Fail("checkout")));
    failed(&e.prepare_for(manual("two"), REPO, "ticket/2").await);
    e.vm.fail(None);
    refused(
        &e.commit("two", &path, "stale").await,
        "capabilities.member_git.checkout_reassigned",
        &[],
    );
    succeeded(e.commit("one", &path, "noop").await);
}

#[tokio::test]
async fn prepare_prunes_stale_tracking_refs_before_writing_their_replacements() {
    let e = Entry::new().await;
    let head = git(&e.bare, &["rev-parse", "refs/heads/main"]);
    git(&e.bare, &["update-ref", "refs/heads/Feature", &head]);
    let path = e.prepare("one", "ticket/1").await;
    let tracking_refs = || {
        git(
            &path,
            &[
                "for-each-ref",
                "--format=%(refname) %(objectname)",
                "refs/remotes/origin/",
            ],
        )
    };
    for (old, new, batches) in [
        ("Feature", "Feature", 1),
        ("Feature", "feature", 2),
        ("feature", "feature/child", 2),
        ("feature/child", "feature", 2),
        ("feature", "renamed", 2),
    ] {
        if old != new {
            git(&e.bare, &["update-ref", "-d", &format!("refs/heads/{old}")]);
            git(
                &e.bare,
                &["update-ref", &format!("refs/heads/{new}"), &head],
            );
        }
        e.vm.launches();
        assert_eq!(e.prepare("one", "ticket/1").await, path);
        let mut expected = [
            format!("refs/remotes/origin/main {head}"),
            format!("refs/remotes/origin/{new} {head}"),
        ];
        expected.sort();
        assert_eq!(tracking_refs(), expected.join("\n"), "{old} -> {new}");
        // Linux can handle a case-only rename in one batch. Check the batch
        // count as well so CI guards the behavior needed on the Hub volume.
        let actual =
            e.vm.launches()
                .into_iter()
                .filter(|(cwd, argv, _)| {
                    cwd == &path && argv == &["git", "update-ref", "--no-deref", "--stdin"]
                })
                .count();
        assert_eq!(actual, batches, "{old} -> {new}");
    }
    git(&e.bare, &["update-ref", "-d", "refs/heads/renamed"]);
    git(&e.bare, &["update-ref", "refs/heads/recovered", &head]);
    let lock = path.join(".git/refs/remotes/origin/recovered.lock");
    std::fs::write(&lock, "").unwrap();
    assert_ne!(
        e.prepare_for(manual("one"), REPO, "ticket/1")
            .await
            .exit_code,
        0
    );
    assert_eq!(tracking_refs(), format!("refs/remotes/origin/main {head}"));
    std::fs::remove_file(lock).unwrap();
    assert_eq!(e.prepare("one", "ticket/1").await, path);
    assert_eq!(
        tracking_refs(),
        format!("refs/remotes/origin/main {head}\nrefs/remotes/origin/recovered {head}")
    );
}

#[tokio::test]
async fn published_and_tag_history_remains_reusable_after_remote_deletion() {
    let e = Entry::new().await;
    let first = e.prepare("one", "ticket/1").await;
    stage(&first, "published\n");
    succeeded(e.publish("one", &first, "published").await);
    git(&e.bare, &["update-ref", "-d", "refs/heads/ticket/1"]);
    let same = e.prepare("two", "ticket/1").await;
    assert_eq!(same, first);
    assert_eq!(
        git(&same, &["rev-parse", "HEAD"]),
        git(&e.bare, &["rev-parse", "main"])
    );
    git(&e.seed, &["checkout", "-qb", "tag-history"]);
    stage(&e.seed, "tag\n");
    git(&e.seed, &["commit", "-qm", "tag"]);
    git(&e.seed, &["tag", "public"]);
    git(&e.seed, &["push", "-q", "origin", "public"]);
    e.prepare("two", "ticket/1").await;
    let tag = git(&first, &["rev-parse", "public"]);
    git(&e.bare, &["update-ref", "-d", "refs/tags/public"]);
    git(&first, &["checkout", "-qB", "from-tag", "public"]);
    assert_eq!(e.prepare("three", "third").await, first);
    assert_eq!(git(&first, &["rev-parse", "public"]), tag);
}

#[tokio::test]
async fn prepare_retries_an_unbundle_missing_prerequisites_once_with_the_whole_history() {
    let invalid = "capabilities.member_git.invalid_bundle";
    // The guest's unbundle script exits 3 when the bundle's prerequisites are missing.
    let script = "git bundle unbundle";
    for (code, times, unbundles) in [(1, 1, 1), (3, 2, 2), (3, 1, 2)] {
        // A failed clone is a reuse candidate later, so each case starts afresh.
        let e = Entry::new().await;
        e.vm.fail(Some(Fault::Exit {
            word: script,
            code,
            stdout: b"",
            times,
        }));
        let reply = e.prepare_for(manual("one"), REPO, "ticket/1").await;
        let launches = e.vm.launches();
        let scripts = launches
            .iter()
            .filter(|(_, argv, _)| argv.iter().any(|v| v.contains(script)));
        assert_eq!(scripts.count(), unbundles, "{code} x{times}");
        if times == 2 || code != 3 {
            refused(&reply, invalid, &[]);
        } else {
            let path = repo_path(&succeeded(reply));
            assert_eq!(
                git(&path, &["rev-parse", "HEAD"]),
                git(&e.bare, &["rev-parse", "main"])
            );
        }
    }
}

/// The idle clone `first` of work `one` that preparing `two` again discards.
async fn discarded_idle_clone(e: &Entry) -> (PathBuf, PathBuf) {
    let first = e.prepare("one", "ticket/1").await;
    stage(&first, "dirty\n");
    let second = e.prepare("two", "ticket/2").await;
    git(&first, &["reset", "--hard"]);
    (first, second)
}
fn removes(launches: Vec<Launch>) -> bool {
    launches.iter().any(|(_, argv, _)| argv[0] == "rm")
}

#[tokio::test]
async fn idle_cleanup_retries_and_discarded_paths_cannot_publish() {
    let e = Entry::new().await;
    let (first, second) = discarded_idle_clone(&e).await;
    e.vm.fail(Some(Fault::Fail("rm")));
    assert_eq!(e.prepare("two", "ticket/2").await, second);
    assert!(first.is_dir());
    e.vm.fail(None);
    e.prepare("two", "ticket/2").await;
    assert!(!first.exists());
    git(
        e.temp.path(),
        &[
            "clone",
            "-q",
            e.bare.to_str().unwrap(),
            first.to_str().unwrap(),
        ],
    );
    e.vm.launches();
    e.prepare("two", "ticket/2").await;
    assert!(first.join(".git").is_dir());
    assert!(!removes(e.vm.launches()));
    refused(
        &e.commit("one", &first, "stale").await,
        "capabilities.member_git.checkout_reassigned",
        &[],
    );
}

#[tokio::test]
async fn partial_cleanup_retries_without_reading_missing_git_metadata() {
    let e = Entry::new().await;
    let (first, second) = discarded_idle_clone(&e).await;
    e.vm.fail(Some(Fault::PartialRm));
    assert_eq!(e.prepare("two", "ticket/2").await, second);
    assert!(first.exists());
    assert!(!first.join(".git").exists());
    e.vm.fail(None);
    assert_eq!(e.prepare("two", "ticket/2").await, second);
    assert!(!first.exists());
}

#[tokio::test]
async fn cleanup_nonzero_status_retries_but_success_does_not() {
    let e = Entry::new().await;
    let (first, _) = discarded_idle_clone(&e).await;
    e.vm.fail(Some(Fault::RmStatus));
    e.prepare("two", "ticket/2").await;
    assert!(first.exists());
    e.vm.fail(None);
    e.prepare("two", "ticket/2").await;
    assert!(!first.exists());
    e.vm.launches();
    e.prepare("two", "ticket/2").await;
    assert!(!removes(e.vm.launches()));
}

#[tokio::test]
async fn unregistered_commit_worktree_push_and_scope_boundaries() {
    let e = Entry::new().await;
    let manual_clone = e.clones.join("manual");
    git(
        e.temp.path(),
        &[
            "clone",
            "-q",
            e.bare.to_str().unwrap(),
            manual_clone.to_str().unwrap(),
        ],
    );
    stage(&manual_clone, "manual\n");
    let committed = succeeded(e.commit("one", &manual_clone, "manual").await);
    assert_eq!(committed["has_changes"], true);
    refused(
        &e.push("one", &manual_clone).await,
        "capabilities.member_git.checkout_required",
        &[],
    );
    refused(
        &e.publish("one", &e.seed, "outside").await,
        "capabilities.member_git.invalid_path",
        &[],
    );
    let path = e.prepare("one", "ticket/1").await;
    let worktree = e.clones.join("wt");
    git(
        &path,
        &[
            "worktree",
            "add",
            "-qb",
            "feature",
            worktree.to_str().unwrap(),
        ],
    );
    stage(&worktree, "worktree\n");
    let receipt = succeeded(e.publish("one", &worktree, "feature").await);
    assert_eq!(
        git(&e.bare, &["rev-parse", "feature"]),
        receipt["commit_sha"]
    );
    e.fork().await;
    let fork = repo_path(&succeeded(
        e.prepare_for(manual("one"), FORK, "feature").await,
    ));
    let outside = e.push("one", &fork).await;
    assert_ne!(outside.exit_code, 0);
    assert!(outside.stderr.starts_with("Error: "), "{}", outside.stderr);
}

#[tokio::test]
async fn unverifiable_unborn_detached_and_unprepared_pushes_have_actionable_diagnostics() {
    let e = Entry::new().await;
    refused(
        &e.push("one", &e.seed).await,
        "capabilities.member_git.invalid_path",
        &[],
    );
    let path = e.prepare("one", "ticket/1").await;
    stage(&path, "local\n");
    succeeded(e.commit("one", &path, "local").await);
    // The guest answers with a bundle the host cannot verify.
    e.vm.fail(Some(Fault::Exit {
        word: "bundle",
        code: 0,
        stdout: b"not a bundle",
        times: 1,
    }));
    refused(
        &e.push("one", &path).await,
        "capabilities.member_git.invalid_bundle",
        &[],
    );
    let pushed = ["rev-parse", "-q", "--verify", "refs/heads/ticket/1"];
    assert!(!run_git(&e.bare, &pushed, b"").status.success());
    git(&path, &["checkout", "-q", "--orphan", "unborn"]);
    refused(
        &e.push("one", &path).await,
        "capabilities.member_git.branch_empty",
        &[("branch", "unborn")],
    );
    git(&path, &["checkout", "-q", "--detach", "ticket/1"]);
    let detached = "capabilities.member_git.detached";
    refused(&e.push("one", &path).await, detached, &[]);
    stage(&path, "detached\n");
    refused(&e.commit("one", &path, "detached").await, detached, &[]);
}

#[tokio::test]
async fn commit_uses_the_member_identity_unsigned_and_only_staged_changes() {
    let e = Entry::new().await;
    let path = e.prepare("one", "topic").await;
    git(&path, &["config", "user.name", "Original"]);
    for key in ["author.name", "committer.name"] {
        git(&path, &["config", key, "Override"]);
    }
    for key in ["author.email", "committer.email"] {
        git(&path, &["config", key, "override@example.invalid"]);
    }
    git(&path, &["config", "commit.gpgsign", "true"]);
    let first = git(&path, &["rev-parse", "HEAD"]);
    let unchanged = succeeded(e.commit("one", &path, "noop").await);
    assert_eq!(unchanged["has_changes"], false);
    assert_eq!(unchanged["commit_sha"], Value::Null);
    assert_eq!(unchanged["status"], "nothing_staged");
    stage(&path, "staged");
    std::fs::write(path.join("unstaged"), "keep").unwrap();
    let result = succeeded(e.commit("one", &path, "  message  ").await);
    assert_eq!(result["has_changes"], true);
    assert_eq!(result["branch"], "topic");
    assert_ne!(result["commit_sha"], first.as_str());
    assert_eq!(
        git(&path, &["show", "-s", "--format=%an <%ae>", "HEAD"]),
        MEMBER
    );
    assert_eq!(
        git(&path, &["show", "-s", "--format=%cn <%ce>", "HEAD"]),
        MEMBER
    );
    let raw = run_git(&path, &["cat-file", "commit", "HEAD"], b"").stdout;
    let raw = String::from_utf8(raw).unwrap();
    assert_eq!(raw.split_once("\n\n").unwrap().1, "message\n");
    assert_eq!(git(&path, &["config", "author.name"]), "Override");
    assert_eq!(git(&path, &["config", "user.name"]), "Original");
    assert!(git(&path, &["status", "--porcelain"]).contains("unstaged"));
    assert_ne!(e.commit("one", &path, " ").await.exit_code, 0);
}

#[tokio::test]
async fn interactive_exchange_retries_history_and_returns_only_missing_tracking() {
    let e = Entry::new().await;
    let (identity, _) = e.exchange(Phase::Identity, &json!({}), None).await;
    assert_eq!(identity.exit_code, 0, "{}", identity.stderr);
    let identity: Value = serde_json::from_str(&identity.stdout).unwrap();
    assert_eq!(identity["user"], "Fixture Member");
    let remote = format!("{}/git/{REPO}.git", e.service().data.base_url());
    let mut metadata = json!({"remotes":[remote],"repo_path":"/never-open-on-host"});
    let succeeds = |(reply, bytes): (crate::member::Result, Option<Vec<u8>>)| {
        assert_eq!(reply.exit_code, 0, "{}", reply.stderr);
        (serde_json::from_str::<Value>(&reply.stdout).unwrap(), bytes)
    };
    let fails = |(reply, _): (crate::member::Result, Option<Vec<u8>>), key: &str| {
        assert_ne!(reply.exit_code, 0);
        assert_eq!(
            reply.stderr,
            format!("Error: {}\n", crate::i18n::t("en", key, &[]))
        );
    };
    // `git commit` records the receipt its client made in the current checkout.
    let receipt = json!({"repo_path":"/never-open-on-host","branch":"feature",
        "commit_sha":null,"has_changes":false,"status":"nothing_staged"});
    let (recorded, _) = succeeds(
        e.exchange_for("commit", Phase::Record, &receipt, None)
            .await,
    );
    assert_eq!(recorded, receipt);
    let mut unknown = receipt.clone();
    unknown["extra"] = true.into();
    let invalid = "capabilities.member_git.invalid_bundle";
    fails(
        e.exchange_for("commit", Phase::Record, &unknown, None)
            .await,
        invalid,
    );
    let (known, bytes) = succeeds(e.exchange(Phase::Known, &metadata, None).await);
    assert!(bytes.is_none());
    assert!(!known["known"].as_array().unwrap().is_empty());
    let two = json!({"remotes":[remote, remote]});
    fails(
        e.exchange(Phase::Known, &two, None).await,
        "capabilities.member_git.invalid_path",
    );
    git(&e.seed, &["checkout", "-qb", "feature"]);
    stage(&e.seed, "current\n");
    git(&e.seed, &["commit", "-qm", "current"]);
    git(&e.seed, &["tag", "extra"]);
    let head = git(&e.seed, &["rev-parse", "HEAD"]);
    metadata["branch"] = "feature".into();
    metadata["head"] = head.clone().into();
    for incoming in [None, Some(b"not a bundle".as_slice())] {
        let (retry, _) = succeeds(e.exchange(Phase::Push, &metadata, incoming).await);
        assert_eq!(retry["retry"], true);
    }
    let bundle = e.temp.path().join("in.bundle");
    git(
        &e.seed,
        &[
            "bundle",
            "create",
            bundle.to_str().unwrap(),
            "feature",
            "extra",
        ],
    );
    let bundle = std::fs::read(bundle).unwrap();
    let (receipt, _) = succeeds(e.exchange(Phase::Push, &metadata, Some(&bundle)).await);
    assert_eq!(receipt["pushed"], true);
    assert_eq!(git(&e.bare, &["rev-parse", "feature"]), head);
    // Only the requested branch leaves the bundle.
    assert_eq!(git(&e.bare, &["tag", "--list"]), "");
    // A bundle whose branch is not the declared head is refused.
    let main = git(&e.bare, &["rev-parse", "main"]);
    let mut other = metadata.clone();
    other["head"] = main.clone().into();
    fails(
        e.exchange(Phase::Push, &other, Some(&bundle)).await,
        invalid,
    );
    assert_eq!(git(&e.bare, &["rev-parse", "feature"]), head);
    // The client already holds a commit of every tracking ref from the second.
    let mut known = vec![head, main];
    known.extend((0..998).map(|n| format!("{n:040x}")));
    for count in [1, 2, 1000] {
        metadata["known"] = json!(known[..count]);
        let (_, bytes) = succeeds(e.exchange(Phase::Tracking, &metadata, None).await);
        assert!(bytes.is_none());
    }
    metadata["known"] = json!([]);
    let (tracking, bytes) = succeeds(e.exchange(Phase::Tracking, &metadata, None).await);
    assert!(!bytes.unwrap().is_empty());
    assert!(tracking["refs"]["refs/remotes/origin/feature"].is_string());
    metadata["remotes"] = json!(["https://outside.invalid/repo"]);
    let (outside, _) = e.exchange(Phase::Push, &metadata, None).await;
    assert_ne!(outside.exit_code, 0);
}

#[tokio::test]
async fn show_validates_literal_paths_kinds_limits_default_changes_and_failures() {
    let e = Entry::new().await;
    let seed = &e.seed;
    for (name, bytes) in [
        ("literal*", b"literal".as_slice()),
        ("-option", b"dash"),
        ("empty", b""),
        ("binary", b"text\0data"),
        ("invalid", b"\xff"),
    ] {
        std::fs::write(seed.join(name), bytes).unwrap();
    }
    std::fs::create_dir(seed.join("dir")).unwrap();
    std::fs::write(seed.join("dir/規約"), "規約\n").unwrap();
    std::fs::write(seed.join("boundary"), vec![b'x'; MAX_PAGE_BYTES / 2]).unwrap();
    std::fs::write(seed.join("large"), vec![b'x'; MAX_PAGE_BYTES / 2 + 1]).unwrap();
    git(seed, &["add", "."]);
    let blob = git(seed, &["hash-object", "-w", "readme"]);
    let head = git(seed, &["rev-parse", "HEAD"]);
    for entry in [
        format!("120000,{blob},link"),
        format!("160000,{head},module"),
    ] {
        git(seed, &["update-index", "--add", "--cacheinfo", &entry]);
    }
    git(seed, &["commit", "-qm", "objects"]);
    git(seed, &["push", "-q", "origin", "main"]);
    let result = succeeded(
        e.show(&[
            "dir",
            "dir/規約",
            "literal*",
            "-option",
            "empty",
            "binary",
            "invalid",
            "large",
            "boundary",
            "link",
            "module",
            "absent",
        ])
        .await,
    );
    assert_eq!(result["default_branch"], "main");
    let items = result["items"].as_array().unwrap();
    assert_eq!(items[0]["entries"], json!([{"name":"規約","kind":"file"}]));
    assert_eq!(items[1]["content"], "規約\n");
    assert_eq!(items[2]["content"], "literal");
    assert_eq!(items[3]["content"], "dash");
    assert_eq!(items[4]["content"], "");
    assert_eq!(items[5]["status"], "binary");
    assert_eq!(items[6]["status"], "binary");
    assert_eq!(items[7]["status"], "too_large");
    assert_eq!(
        items[8]["content"].as_str().unwrap().len(),
        MAX_PAGE_BYTES / 2
    );
    assert_eq!(items[9]["kind"], "symlink");
    assert_eq!(items[10]["kind"], "submodule");
    assert_eq!(items[11]["kind"], "missing");
    for character in ["x", "規", "\u{1}", "🌏"] {
        std::fs::write(seed.join("escaped"), character.repeat(MAX_PAGE_BYTES / 8)).unwrap();
        git(seed, &["add", "."]);
        git(seed, &["commit", "-qm", "escape"]);
        git(seed, &["push", "-q", "origin", "main"]);
        let reply = e.show(&["escaped"; 20]).await;
        assert!(reply.stdout.len() < MAX_PAGE_BYTES);
        let result = succeeded(reply);
        assert!(
            result["items"]
                .as_array()
                .unwrap()
                .iter()
                .any(|i| i["status"] == "too_large")
        );
    }
    refused(
        &e.show(&["."; MAX_PAGE_BYTES / 512]).await,
        "capabilities.member_git.show_request_large",
        &[],
    );
    for path in ["../bad", "a\\b", "/bad", "a\0b", ""] {
        assert_ne!(e.show(&[path]).await.exit_code, 0, "{path:?}");
    }
    for repository in ["acme", "../x", "/x", "a//b", "a/../b", "a\\b", "a:b", ""] {
        let reply = e
            .command(
                manual("show"),
                "show",
                &["--repo", repository, "--path", "readme"],
                "",
            )
            .await;
        assert_ne!(reply.exit_code, 0, "{repository:?}");
    }
    git(seed, &["checkout", "-qb", "new-default"]);
    stage(seed, "new default\n");
    git(seed, &["commit", "-qm", "new default"]);
    git(seed, &["push", "-q", "origin", "new-default"]);
    let owner = &e.service().owner;
    let revision = owner.repos_get(REPO).await.unwrap().revision;
    owner
        .repos_update(
            REPO,
            input(json!({"revision":revision,"default_branch":"new-default"})),
        )
        .await
        .unwrap();
    let next = succeeded(e.show(&["readme"]).await);
    assert_eq!(next["default_branch"], "new-default");
    assert_eq!(next["items"][0]["content"], "new default\n");
    std::fs::remove_dir_all(&e.bare).unwrap();
    assert_ne!(e.show(&["missing"]).await.exit_code, 0);
}

#[tokio::test]
async fn show_omits_oversized_tree_contents_and_keeps_metadata_within_budget() {
    let e = Entry::new().await;
    let blob = git(&e.seed, &["hash-object", "-w", "readme"]);
    let entries = (0..5000)
        .map(|n| format!("100644 blob {blob}\t{}-{n}\n", "x".repeat(80)))
        .collect::<String>();
    let tree = git_input(&e.seed, &["mktree"], entries.as_bytes());
    let commit = git_input(&e.seed, &["commit-tree", &tree], b"large tree\n");
    git(&e.bare, &["fetch", "-q", e.seed.to_str().unwrap(), &commit]);
    git(&e.bare, &["update-ref", "refs/heads/main", &commit]);
    let result = succeeded(e.show(&["."]).await);
    assert_eq!(result["items"][0]["status"], "too_large");
    assert!(result["items"][0].get("entries").is_none());
}

#[tokio::test]
async fn changing_the_anchor_keeps_unpublished_branches_and_repository_slots_separate() {
    let e = Entry::new().await;
    let path = e.prepare("one", "main").await;
    stage(&path, "local\n");
    succeeded(e.commit("one", &path, "local").await);
    let head = git(&path, &["rev-parse", "HEAD"]);
    let other = e.prepare("one", "other").await;
    assert_ne!(other, path);
    assert_eq!(git(&path, &["rev-parse", "main"]), head);
    e.fork().await;
    let fork = repo_path(&succeeded(e.prepare_for(manual("one"), FORK, "main").await));
    assert_ne!(fork, other);
    // A Hub request runs for no work.
    let out = e.temp.path().join("out");
    let request = MemberRequest {
        version: "fixture".into(),
        workspace_id: "workspace".into(),
        arguments: [
            "git", "prepare", "--person", "aiko", "--repo", REPO, "--branch", "main",
        ]
        .map(str::to_owned)
        .into(),
        stdin: String::new(),
        interactive_host: "fixture-client".into(),
        interactive_thread_key: "thread".into(),
        phase: None,
        data: Default::default(),
    };
    let reply = e.native.execute(request, false, None, &out).await;
    assert_ne!(reply.exit_code, 0);
    assert_eq!(
        reply.stderr,
        format!(
            "Error: {}\n",
            crate::i18n::t("en", "capabilities.member_git.work_required", &[])
        )
    );
    for repository in ["acme", "acme/..", "acme//repo"] {
        refused(
            &e.prepare_for(manual("one"), repository, "main").await,
            "capabilities.member_git.invalid_repository",
            &[("repository", repository)],
        );
    }
    for branch in ["-x", "HEAD", "a..b", "a:b", "refs/heads/../x", "a\nb"] {
        let option = format!("--branch={branch}");
        refused(
            &e.command(manual("one"), "prepare", &["--repo", REPO, &option], "")
                .await,
            "capabilities.member_git.invalid_branch",
            &[("branch", branch)],
        );
    }
}

/// Each planted program or redirection is an independent case.
mod clone_programs_and_redirections_execute_only_in_the_guest_without_credentials {
    cases! {
        planted;
        hook("hook");
        filter("filter");
        fsmonitor("fsmonitor");
        remote("remote");
        gitfile("gitfile");
        worktree("worktree");
        symlink("symlink");
    }
}
async fn planted(plant: &str) {
    let e = Entry::new().await;
    let path = e.prepare("one", "topic").await;
    let trap = e.temp.path().join("trap");
    let bare = e.bare.to_str().unwrap();
    git(
        e.temp.path(),
        &["clone", "-q", bare, trap.to_str().unwrap()],
    );
    let marker = e.temp.path().join("host-executed");
    let script = format!(
        "#!/bin/sh\n[ -n \"$GUILDBOTICS_TEST_GUEST\" ] || touch '{}'\n[ -z \"$GIT_PASSWORD\" ] || touch '{}'\ncat\n",
        marker.display(),
        marker.display()
    );
    executable(&path.join(".git/hooks/pre-commit"), &script);
    executable(&trap.join(".git/hooks/pre-commit"), &script);
    match plant {
        "filter" => {
            let program = path.join("filter");
            executable(&program, &script);
            for key in ["filter.planted.clean", "filter.planted.smudge"] {
                git(&path, &["config", key, program.to_str().unwrap()]);
            }
            std::fs::write(path.join(".gitattributes"), "* filter=planted\n").unwrap();
        }
        "fsmonitor" => {
            let program = path.join("monitor");
            executable(&program, &script);
            git(
                &path,
                &["config", "core.fsmonitor", program.to_str().unwrap()],
            );
        }
        "remote" => {
            git(
                &path,
                &["remote", "set-url", "origin", trap.to_str().unwrap()],
            );
            git(
                &path,
                &["config", &format!("url.{}.insteadOf", trap.display()), bare],
            );
        }
        "gitfile" => {
            std::fs::remove_dir_all(path.join(".git")).unwrap();
            std::fs::write(
                path.join(".git"),
                format!("gitdir: {}/.git\n", trap.display()),
            )
            .unwrap();
        }
        "worktree" => {
            git(&path, &["config", "core.worktree", trap.to_str().unwrap()]);
        }
        "symlink" => {
            std::fs::rename(&path, path.with_file_name("moved")).unwrap();
            std::os::unix::fs::symlink(&trap, &path).unwrap();
        }
        _ => {}
    }
    // The agent stages in the VM too, so no planted program runs on the host.
    let _ =
        e.vm.run(Process {
            argv: ["git", "add", "."].map(str::to_owned).into(),
            cwd: path.to_str().unwrap().into(),
            env: vec![],
            stdin: vec![],
            limit: 1 << 24,
        })
        .await;
    let _ = e.commit("one", &path, "planted").await;
    let _ = e.push("one", &path).await;
    let _ = e.publish("one", &path, "planted").await;
    let _ = e.prepare_for(manual("one"), REPO, "topic").await;
    assert!(!marker.exists(), "{plant}");
    for (_, _, env) in e.vm.launches() {
        assert!(env.iter().all(|(k, _)| {
            [
                "GIT_TERMINAL_PROMPT",
                "GIT_AUTHOR_NAME",
                "GIT_AUTHOR_EMAIL",
                "GIT_COMMITTER_NAME",
                "GIT_COMMITTER_EMAIL",
            ]
            .contains(&k.as_str())
        }));
    }
}

/// A clone of `topic` whose `other` branch conflicts with it; returns the
/// clone, its base, `other`'s head and `topic`'s head.
async fn diverged(e: &Entry) -> (PathBuf, String, String, String) {
    let path = e.prepare("one", "topic").await;
    let base = git(&path, &["rev-parse", "HEAD"]);
    git(&path, &["checkout", "-qb", "other"]);
    stage(&path, "theirs\n");
    git(&path, &["commit", "-qm", "theirs"]);
    let theirs = git(&path, &["rev-parse", "HEAD"]);
    git(&path, &["checkout", "-q", "topic"]);
    stage(&path, "ours\n");
    git(&path, &["commit", "-qm", "ours"]);
    let ours = git(&path, &["rev-parse", "HEAD"]);
    (path, base, theirs, ours)
}

/// Each resolution is an independent case.
mod commit_finishes_conflicted_merge_even_when_the_result_is_ours {
    cases! {
        conflicted_merge;
        ours(true);
        resolved(false);
    }
}
async fn conflicted_merge(ours: bool) {
    let e = Entry::new().await;
    let (path, base, theirs, before) = diverged(&e).await;
    assert!(!run_git(&path, &["merge", "other"], b"").status.success());
    stage(&path, if ours { "ours\n" } else { "resolved\n" });
    let result = succeeded(e.commit("one", &path, "resolved").await);
    assert_eq!(result["has_changes"], true);
    assert!(!path.join(".git/MERGE_HEAD").exists());
    assert_eq!(
        git(&path, &["show", "-s", "--format=%P", "HEAD"]),
        format!("{before} {theirs}")
    );
    assert_ne!(result["commit_sha"], base.as_str());
}

/// Each operation is an independent case.
mod commits_consume_cherry_pick_and_revert_state {
    cases! {
        consumed;
        cherry_pick("cherry-pick");
        revert("revert");
    }
}
async fn consumed(operation: &str) {
    let e = Entry::new().await;
    let (path, _, theirs, ours) = diverged(&e).await;
    assert!(!run_git(&path, &[operation, &theirs], b"").status.success());
    stage(&path, "resolved\n");
    succeeded(e.commit("one", &path, "finish").await);
    assert_eq!(git(&path, &["show", "-s", "--format=%P", "HEAD"]), ours);
    for marker in ["CHERRY_PICK_HEAD", "REVERT_HEAD", "sequencer"] {
        assert!(!path.join(".git").join(marker).exists());
    }
}

#[tokio::test]
async fn commit_reports_a_hook_failure_from_the_guest() {
    let e = Entry::new().await;
    let path = e.prepare("one", "topic").await;
    let marker = path.join("hook-ran");
    executable(
        &path.join(".git/hooks/pre-commit"),
        &format!(
            "#!/bin/sh\nprintf '%s' \"$GUILDBOTICS_TEST_GUEST\" > '{}'\necho 'lint failed' >&2\nexit 1\n",
            marker.display()
        ),
    );
    stage(&path, "staged\n");
    let reply = e.commit("one", &path, "refused").await;
    assert_ne!(reply.exit_code, 0);
    assert!(reply.stderr.contains("lint failed"), "{}", reply.stderr);
    assert_eq!(std::fs::read_to_string(marker).unwrap(), "1");
}

#[tokio::test]
async fn public_tracking_refs_do_not_keep_idle_work_and_a_shallow_clone_receives_all_ancestors() {
    let e = Entry::new().await;
    let path = e.prepare("one", "main").await;
    let baseline = git(&path, &["rev-parse", "HEAD"]);
    stage(&path, "discarded\n");
    git(&path, &["commit", "-qm", "discarded"]);
    let discarded = git(&path, &["rev-parse", "HEAD"]);
    git(&path, &["reset", "--hard", &baseline]);
    git(&path, &["update-ref", "refs/remotes/other/old", &discarded]);
    assert_eq!(e.prepare("two", "topic").await, path);
    // The agent makes its clone shallow; then a tag names an ancestor it lacks.
    e.advance("second\n");
    std::fs::remove_dir_all(&path).unwrap();
    let url = format!("file://{}", e.bare.display());
    let depth = ["clone", "-q", "--depth=1", &url, path.to_str().unwrap()];
    git(e.temp.path(), &depth);
    assert!(path.join(".git/shallow").exists());
    git(&e.seed, &["tag", "old", &baseline]);
    git(&e.seed, &["push", "-q", "origin", "old"]);
    assert_eq!(e.prepare("two", "topic").await, path);
    assert_eq!(git(&path, &["rev-parse", "old"]), baseline);
    git(
        &path,
        &["cat-file", "-e", &format!("{baseline}^{{commit}}")],
    );
}

#[tokio::test]
async fn prepare_dispatch_resolves_ticket_and_fork_heads_and_rejects_invalid_anchors() {
    let e = Entry::new().await;
    let issue = e.ticket("Ticket").await;
    let key = issue.rsplit('/').next().unwrap();
    let fork = e.fork().await;
    git(&e.seed, &["checkout", "-qb", "review"]);
    stage(&e.seed, "review\n");
    git(&e.seed, &["commit", "-qm", "review"]);
    git(&e.seed, &["push", "-q", "fork", "review"]);
    git(&fork, &["rev-parse", "refs/heads/review"]);
    let pr = e
        .service()
        .owner
        .pulls_create(
            FORK,
            input(json!({"title":"Review","head":"review","base":"main"})),
        )
        .await
        .unwrap()
        .pull
        .url;
    let work = manual("ticket");
    let anchor = "capabilities.member_git.prepare_anchor";
    for (options, key, args) in [
        (vec![], anchor, vec![]),
        (vec!["--repo", REPO], anchor, vec![]),
        (vec!["--branch", "branch"], anchor, vec![]),
        (
            vec!["--issue-url", &issue, "--repo", FORK],
            "cli.member.ticket_repository_mismatch",
            vec![
                ("url", issue.as_str()),
                ("repository", REPO),
                ("requested", FORK),
            ],
        ),
        (
            vec!["--pr-url", &pr, "--repo", REPO],
            "cli.member.prepare_repo_pr",
            vec![],
        ),
    ] {
        refused(&e.command(work, "prepare", &options, "").await, key, &args);
    }
    let ticket = succeeded(
        e.command(
            work,
            "prepare",
            &["--issue-url", &issue, "--repo", REPO],
            "",
        )
        .await,
    );
    assert_eq!(ticket["branch"], format!("ticket/{key}"));
    assert_eq!(ticket["base"], "main");
    assert_eq!(ticket["mode"], "issue");
    let path = repo_path(&ticket);
    stage(&path, "staged command body");
    let relative = path.file_name().unwrap().to_str().unwrap();
    let committed = succeeded(
        e.command(
            work,
            "commit",
            &["--repo-path", relative, "--content-stdin"],
            "entire\nmessage\n",
        )
        .await,
    );
    assert_eq!(committed["status"], "committed");
    assert_eq!(git(&path, &["log", "-1", "--format=%B"]), "entire\nmessage");
    let review = succeeded(
        e.command(
            work,
            "prepare",
            &["--issue-url", &issue, "--pr-url", &pr],
            "",
        )
        .await,
    );
    assert_eq!(review["repository"], FORK);
    assert_eq!(review["branch"], "review");
    assert_eq!(review["mode"], "pull_request_review");
}

#[tokio::test]
async fn prepare_by_ticket_starts_from_the_draft_parent_and_keeps_staged_work_when_the_base_changes()
 {
    let e = Entry::new().await;
    let owner = &e.service().owner;
    let parent = e.ticket("parent").await;
    let branch = format!("ticket/{}", parent.rsplit('/').next().unwrap());
    let child = owner
        .tickets_create_ticket(REPO, input(json!({"title":"child", "parent":parent})))
        .await
        .unwrap()
        .url;
    let head = e.branch(&branch, "feature.txt", "parent content");
    let collect = owner
        .pulls_create(
            REPO,
            input(json!({"head":branch,"base":"main","title":"collect","draft":true})),
        )
        .await
        .unwrap()
        .pull;
    let work = manual("collect-child");
    let options = ["--issue-url", child.as_str()];
    let prepare = || e.command(work, "prepare", &options, "");
    let result = succeeded(prepare().await);
    assert_eq!(result["base"], branch);
    let path = repo_path(&result);
    assert_eq!(git(&path, &["rev-parse", "HEAD"]), head);
    stage(&path, "keep my staged work");
    // The parent no longer collects its children, so main is the base again.
    owner
        .pulls_set_open(REPO, collect.number, false)
        .await
        .unwrap();
    let again = succeeded(prepare().await);
    assert_eq!(again["base"], "main");
    assert_eq!(again["repo_path"], result["repo_path"]);
    assert_eq!(git(&path, &["show", ":readme"]), "keep my staged work");
}

#[tokio::test]
async fn push_reports_readiness_for_open_prs_without_waiting_for_checks() {
    let e = Entry::new().await;
    // main requires `test`; no runner ever finishes it.
    std::fs::write(
        e.seed.join(".guildbotics-ci.toml"),
        "[[jobs]]\nname = \"test\"\nrequired = true\nimage = \"docker.io/library/alpine:3.22\"\ncommands = [\"true\"]\n",
    )
    .unwrap();
    git(&e.seed, &["add", "."]);
    git(&e.seed, &["commit", "-qm", "require checks"]);
    git(&e.seed, &["push", "-q", "origin", "main"]);
    let pr = e.pull("topic").await;
    let path = e.prepare("one", "topic").await;
    stage(&path, "ours");
    let result = succeeded(e.publish("one", &path, "ours").await);
    assert_eq!(result["pushed"], true);
    assert_eq!(result["pull_requests"].as_array().unwrap().len(), 1);
    assert_eq!(result["pull_requests"][0]["url"], pr);
    assert_eq!(result["pull_requests"][0]["required_checks"], "running");
}

#[tokio::test]
async fn dirty_selected_checkout_keeps_one_warm_idle_slot() {
    let e = Entry::new().await;
    let first = e.prepare("one", "ticket/1").await;
    stage(&first, "dirty one\n");
    let second = e.prepare("two", "ticket/2").await;
    stage(&second, "dirty two\n");
    let third = e.prepare("three", "ticket/3").await;
    git(&second, &["reset", "--hard"]);
    assert_eq!(e.prepare("one", "ticket/1").await, first);
    assert_eq!(
        usize::from(second.exists()) + usize::from(third.exists()),
        1
    );
    let warm = if second.exists() { second } else { third };
    assert_eq!(e.prepare("four", "ticket/4").await, warm);
}

/// Open work of `kind` on the service: a ticket, or the member's pull request of its own branch.
async fn open_work(e: &Entry, kind: &str, name: &str) -> String {
    if kind == "ticket" {
        e.ticket(name).await
    } else {
        e.pull(name).await
    }
}
/// Ends work: a ticket closed by a patch or a board move, a pull request merged or closed.
async fn end_work(e: &Entry, kind: &str, url: &str, done: bool, merged: bool) {
    let agent = e.agent();
    let owner = &e.service().owner;
    if kind == "ticket" {
        if done {
            let key = agent.ticket_view(url).await.unwrap().key;
            e.service()
                .data
                .agent("aiko", "Aiko")
                .await
                .unwrap()
                .tickets_put_on_board(REPO, &key, input(json!({"lane":"done"})))
                .await
                .unwrap();
            let ticket = agent.ticket_view(url).await.unwrap();
            assert_eq!(
                (ticket.state.as_str(), ticket.lane.as_str()),
                ("closed", "done")
            );
        } else {
            agent
                .update_ticket(
                    url,
                    UpdateTicket {
                        state: Some("closed".into()),
                        ..Default::default()
                    },
                )
                .await
                .unwrap();
        }
    } else {
        let pull = agent.pull_view(url).await.unwrap();
        if merged {
            branvil::test_support::merge(owner, REPO, pull.number, &pull.head_sha, &pull.base_sha)
                .await;
        } else {
            owner
                .pulls_set_open(REPO, pull.number, false)
                .await
                .unwrap();
        }
    }
}

/// Each way of finishing the work is an independent case.
mod active_work_keeps_clean_clones_and_terminal_work_releases_them {
    cases! {
        finished;
        closed_ticket("ticket", false, false);
        done_ticket("ticket", true, false);
        merged_pull_request("pull_request", false, true);
        closed_pull_request("pull_request", false, false);
    }
}
async fn finished(kind: &str, done: bool, merged: bool) {
    let e = Entry::new().await;
    let one = open_work(&e, kind, "work-one").await;
    let two = open_work(&e, kind, "work-two").await;
    let entry = &e;
    let prepare = |work, branch| async move {
        repo_path(&succeeded(
            entry.prepare_for((kind, work), REPO, branch).await,
        ))
    };
    let first = prepare(&one, "ticket/1").await;
    let second = prepare(&two, "ticket/2").await;
    assert_ne!(first, second);
    assert_eq!(prepare(&one, "ticket/1").await, first);
    assert_eq!(prepare(&two, "ticket/2").await, second);
    assert_eq!(git(&first, &["branch", "--show-current"]), "ticket/1");
    end_work(&e, kind, &one, done, merged).await;
    assert_eq!(e.prepare("three", "ticket/3").await, first);
    assert!(second.exists());
}

/// Each kind of excluded work is an independent case.
mod excluded_work_retains_git_based_reuse {
    cases! {
        excluded;
        pull_request_review("pull_request_review");
        ticket_mention("ticket_mention");
        chat("chat");
        manual("manual");
        routine("routine");
    }
}
async fn excluded(kind: &str) {
    let e = Entry::new().await;
    let first = succeeded(e.prepare_for((kind, "one"), REPO, "first").await);
    assert_eq!(e.prepare("two", "second").await, repo_path(&first));
}

#[tokio::test]
async fn active_clones_survive_cleanup_with_one_idle_clone_per_repository() {
    let e = Entry::new().await;
    e.fork().await;
    let repos = [REPO, FORK];
    let mut active = vec![];
    for repo in repos {
        let ticket = e.ticket(repo).await;
        let prepared = e.prepare_for(("ticket", &ticket), repo, "active").await;
        active.push(repo_path(&succeeded(prepared)));
    }
    for repo in repos {
        let mut paths = vec![];
        for work in ["one", "two", "three"] {
            let path = repo_path(&succeeded(e.prepare_for(manual(work), repo, work).await));
            std::fs::write(path.join("dirty"), "keep").unwrap();
            paths.push(path);
        }
        for path in &paths {
            std::fs::remove_file(path.join("dirty")).unwrap();
        }
        let selected = repo_path(&succeeded(
            e.prepare_for(manual("four"), repo, "four").await,
        ));
        let remaining: Vec<_> = paths.into_iter().filter(|p| p.exists()).collect();
        assert_eq!(remaining, [selected]);
    }
    assert!(active.iter().all(|path| path.exists()));
}

#[tokio::test]
async fn author_feedback_keeps_the_ticket_clone_after_the_agent_chooses_a_branch() {
    let e = Entry::new().await;
    let ticket = e.ticket("ticket").await;
    let work = ("ticket", ticket.as_str());
    let first = succeeded(e.prepare_for(work, REPO, "ticket/1").await);
    let path = repo_path(&first);
    git(&path, &["switch", "-qc", "agent/chosen"]);
    let feedback = succeeded(e.prepare_for(work, REPO, "agent/chosen").await);
    assert_eq!(feedback["repo_path"], first["repo_path"]);
    assert_eq!(feedback["branch"], "agent/chosen");
    assert_ne!(e.prepare("other", "other").await, path);
}

/// Each target the service cannot read is an independent case.
mod unreadable_targets_stay_reserved_without_blocking_other_work {
    cases! {
        unreadable;
        ticket_deleted("ticket", true);
        ticket_unknown("ticket", false);
        pull_request_unknown("pull_request", false);
    }
}
/// The work's target is deleted after preparing, or never was one of the service.
async fn unreadable(kind: &str, deleted: bool) {
    let e = Entry::new().await;
    let target = if deleted {
        e.ticket("gone").await
    } else {
        format!("{}/acme/demo/{kind}/999", e.service().data.base_url())
    };
    let first = succeeded(e.prepare_for((kind, &target), REPO, "first").await);
    if deleted {
        let key = target.rsplit('/').next().unwrap();
        e.service()
            .owner
            .tickets_delete_ticket(REPO, key)
            .await
            .unwrap();
    }
    let next = e.prepare("other", "next").await;
    assert_ne!(repo_path(&first), next);
    assert!(repo_path(&first).exists());
}

#[tokio::test]
async fn resumed_work_keeps_identity_but_records_the_canonical_target_kind() {
    let e = Entry::new().await;
    let pr = e.pull("pr-branch").await;
    let resumed = ("ticket", pr.as_str());
    let first = succeeded(e.prepare_for(resumed, REPO, "feature").await);
    let path = repo_path(&first);
    let record_path = e
        .native
        .workspace
        .join(".guildbotics/local/member_git/aiko/checkouts")
        .join(format!(
            "{}.json",
            path.file_name().unwrap().to_str().unwrap()
        ));
    let record: Value = serde_json::from_slice(&std::fs::read(&record_path).unwrap()).unwrap();
    assert_eq!(record["target"], json!(["pull_request", pr]));
    // A file an interrupted write left beside the records is not a checkout.
    std::fs::write(record_path.with_file_name("interrupted.tmp"), "partial").unwrap();
    let mut old = record.clone();
    old["target"] = json!(["ticket", pr]);
    std::fs::write(&record_path, serde_json::to_vec(&old).unwrap()).unwrap();
    git(&path, &["switch", "-qc", "agent/renamed"]);
    let renamed = succeeded(e.prepare_for(resumed, REPO, "agent/renamed").await);
    assert_eq!(renamed["repo_path"], first["repo_path"]);
    let repaired: Value = serde_json::from_slice(&std::fs::read(record_path).unwrap()).unwrap();
    assert_eq!(repaired["target"], json!(["pull_request", pr]));
    let other = e.prepare("other", "other").await;
    assert_ne!(other, path);
    std::fs::write(other.join("dirty"), "keep").unwrap();
    end_work(&e, "pull_request", &pr, false, true).await;
    assert_eq!(e.prepare("final", "final").await, path);
}
