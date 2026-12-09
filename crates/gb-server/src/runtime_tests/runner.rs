use super::*;
use gb_runner::{ci::images::architecture, runner::executor::ImageInfo};
use std::collections::BTreeSet;

/// The custom image a workspace declares.
const IMAGE: &str = "example/member-image:dev";
fn digest() -> String {
    format!("sha256:{}", "d".repeat(64))
}
fn other_cpu() -> &'static str {
    if architecture() == "arm64" {
        "amd64"
    } else {
        "arm64"
    }
}
/// The declared image, held under [`IMAGE`] as built for `cpu`.
fn held(cpu: &str) -> Vec<ImageInfo> {
    vec![ImageInfo {
        reference: IMAGE.into(),
        architecture: Some(cpu.into()),
        digest: format!("sha256:{}", "e".repeat(64)),
        config_digest: digest(),
        size_bytes: 0,
        created_at: String::new(),
    }]
}
/// The member snapshot built from the image of `digest`, or the default one.
fn snapshot(digest: Option<&str>) -> String {
    let templates = gb_base::home::python_package().join("templates");
    gb_environment::recipe::Recipe::load(&templates)
        .unwrap()
        .name(digest)
}

/// An enrolled runner machine serving the Hub, with its microVM and image
/// cache stand-ins; it stops when dropped.
struct Machine {
    _root: tempfile::TempDir,
    runner: std::path::PathBuf,
    native: Native,
    owner: String,
    api: gb_runner::runner::Api,
    _serving: tokio_util::task::AbortOnDropHandle<anyhow::Result<()>>,
    _stand_ins: (
        gb_environment::runtime::double::Installed,
        gb_runner::runner::executor::double::Held,
    ),
}
impl Machine {
    /// Starts a runner that takes member runs when `enabled`, whose image
    /// cache holds `images` and whose files `plant` lays out beforehand, while
    /// a workspace of the Hub declares [`IMAGE`] with `digests` by CPU.
    async fn start(
        enabled: bool,
        digests: Option<Value>,
        images: Vec<ImageInfo>,
        plant: impl FnOnce(&Path),
    ) -> Self {
        use branvil::test_support::input;
        let root = tempfile::tempdir().unwrap();
        let data = root.path().join("hub");
        let hub = Arc::new(crate::auth::ServerAuth::open(&data, 8765).unwrap());
        let limits =
            format!("\n[ci.runner_limits.fixture-runner]\nmember_runs_enabled = {enabled}\n");
        let native = hosted(root.path(), &limits, Some(hub.clone()));
        if let Some(digests) = digests {
            // A workspace without a team, so that only its declaration is read.
            let declared = root.path().join("declared");
            let file = declared
                .join(".guildbotics/config")
                .join(gb_config::agent_environment::PATH);
            std::fs::create_dir_all(file.parent().unwrap()).unwrap();
            let image = json!({"image":{"reference":IMAGE,"digests":digests}});
            std::fs::write(file, image.to_string()).unwrap();
            let registry = json!([declared]).to_string();
            std::fs::write(data.join("workspaces.json"), registry).unwrap();
        }
        let owner = &native.fixture.as_ref().unwrap().owner;
        let name = "fixture-runner";
        let runner = input(json!({"name":name,"kind":"runner"}));
        owner.members_create(runner).await.unwrap();
        let label = input(json!({"label":"runner"}));
        let token = owner.members_issue_token(name.into(), label).await;
        let base = native.fixture.as_ref().unwrap().data.base_url();
        let api = gb_runner::runner::Api::new(base, &token.unwrap().token);
        let runner = root.path().join("runner");
        let vm_home = runner.join("msb-home");
        std::fs::create_dir_all(gb_environment::snapshot::snapshots_dir(&vm_home)).unwrap();
        plant(&runner);
        let stand_ins = (
            gb_environment::runtime::double::install_at(
                &vm_home,
                Arc::new(|_| unreachable!("the runner runs no member")),
            ),
            gb_runner::runner::executor::double::hold(&vm_home, images),
        );
        let worker = crate::runner_member::worker::Worker::new(runner.join("member-runs"), vm_home);
        let serving = Arc::new(
            gb_runner::runner::Runner::new(api.clone(), runner.join("work"))
                .idle_wait(Duration::from_millis(50))
                .member_runs(Some(Arc::new(worker))),
        )
        .serve(|| Arc::new(branvil::test_support::Fake::new()));
        Self {
            owner: std::fs::read_to_string(hub.owner_token_path()).unwrap(),
            _serving: tokio_util::task::AbortOnDropHandle::new(tokio::spawn(serving)),
            _stand_ins: stand_ins,
            _root: root,
            runner,
            native,
            api,
        }
    }
    /// The owner's request to `path` of Branvil's API.
    fn owner(&self, method: reqwest::Method, path: &str) -> reqwest::RequestBuilder {
        let base = self.native.fixture.as_ref().unwrap().data.base_url();
        let url = format!("{base}/api/v1/admin/{path}");
        reqwest::Client::new()
            .request(method, url)
            .bearer_auth(self.owner.trim())
    }
    /// The runner's row of the Hub's runner view, once `shown` holds of it.
    async fn row(&self, shown: impl Fn(&Value) -> bool) -> Value {
        let row = async {
            loop {
                let view = self.owner(reqwest::Method::GET, "diagnostics").send().await;
                let view: Value = view.unwrap().json().await.unwrap();
                let rows = view["runner"]["runners"].as_array().cloned();
                let mut rows = rows.into_iter().flatten();
                if let Some(row) = rows.find(|r| r["name"] == "fixture-runner" && shown(r)) {
                    break row;
                }
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
        };
        tokio::time::timeout(Duration::from_secs(30), row)
            .await
            .unwrap()
    }
}

/// The runner's member snapshot directory.
fn snapshots_of(runner: &Path) -> std::path::PathBuf {
    gb_environment::snapshot::snapshots_dir(&runner.join("msb-home"))
}

/// Starts an enrolled runner that takes member runs, as [`Machine::start`]
/// does. Returns the member VM preparation the Hub's runner view shows once it
/// ends, and the snapshots the runner then holds.
async fn prepared(
    digests: Option<Value>,
    images: Vec<ImageInfo>,
    plant: impl FnOnce(&Path),
) -> (Value, BTreeSet<String>) {
    let machine = Machine::start(true, digests, images, plant).await;
    let ended = |row: &Value| {
        let state = &row["member_run_preparation"]["state"];
        state == "ready" || state == "failed"
    };
    let row = machine.row(ended).await;
    assert_eq!(row["member_runs_enabled"], true, "{row}");
    let entries = std::fs::read_dir(snapshots_of(&machine.runner)).unwrap();
    let built = entries
        .flatten()
        .filter(|e| e.file_type().unwrap().is_dir());
    let names = built.map(|e| e.file_name().into_string().unwrap());
    (row["member_run_preparation"].clone(), names.collect())
}

/// A member snapshot that cannot be built shows the runner failed at the
/// snapshot, and leaves it without one.
#[tokio::test(flavor = "multi_thread")]
async fn a_member_snapshot_that_fails_to_build_shows_the_runner_failed_at_the_snapshot() {
    // A file in the snapshot's place keeps the microVM stand-in from making it.
    let (preparation, snapshots) = prepared(None, vec![], |runner| {
        std::fs::write(snapshots_of(runner).join(snapshot(None)), "").unwrap();
    })
    .await;
    assert_eq!(preparation, json!({"state":"failed","reason":"snapshot"}));
    assert!(snapshots.is_empty(), "{snapshots:?}");
}

/// A custom image the Hub declares for the runner's CPU, which the runner
/// holds, becomes a member snapshot beside the default one.
#[tokio::test(flavor = "multi_thread")]
async fn a_declared_custom_image_the_runner_holds_becomes_its_snapshot() {
    let digests = json!({architecture(): digest()});
    let (preparation, snapshots) = prepared(Some(digests), held(architecture()), |_| {}).await;
    assert_eq!(preparation, json!({"state":"ready"}));
    let custom = snapshot(Some(&digest()));
    assert_eq!(snapshots, BTreeSet::from([snapshot(None), custom]));
}

/// A declared custom image the runner does not hold shows it missing; the
/// default snapshot is still built.
#[tokio::test(flavor = "multi_thread")]
async fn a_declared_custom_image_the_runner_lacks_shows_it_missing() {
    let digests = json!({architecture(): digest()});
    let (preparation, snapshots) = prepared(Some(digests), vec![], |_| {}).await;
    let missing = json!({"state":"failed","reason":"image_missing"});
    assert_eq!(preparation, missing);
    assert_eq!(snapshots, BTreeSet::from([snapshot(None)]));
}

/// The declared image held as built for another CPU shows it mismatched, and
/// no snapshot is built from it.
#[tokio::test(flavor = "multi_thread")]
async fn a_custom_image_held_for_another_cpu_shows_it_mismatched() {
    let digests = json!({architecture(): digest()});
    let (preparation, snapshots) = prepared(Some(digests), held(other_cpu()), |_| {}).await;
    let mismatched = json!({"state":"failed","reason":"image_mismatch"});
    assert_eq!(preparation, mismatched);
    assert_eq!(snapshots, BTreeSet::from([snapshot(None)]));
}

/// A custom image the Hub declares only for another CPU shows the runner's
/// CPU missing from it.
#[tokio::test(flavor = "multi_thread")]
async fn a_custom_image_declared_only_for_another_cpu_shows_the_architecture_missing() {
    let digests = json!({other_cpu(): digest()});
    let (preparation, snapshots) = prepared(Some(digests), vec![], |_| {}).await;
    let other = json!({"state":"failed","reason":"image_architecture"});
    assert_eq!(preparation, other);
    assert_eq!(snapshots, BTreeSet::from([snapshot(None)]));
}

/// Once the current member snapshot is built, the runner deletes the ones of
/// earlier recipes.
#[tokio::test(flavor = "multi_thread")]
async fn a_runner_deletes_old_member_snapshots_once_the_current_one_is_built() {
    let old = "guildbotics-0123456789abcdef";
    let (preparation, snapshots) = prepared(None, vec![], |runner| {
        std::fs::create_dir(snapshots_of(runner).join(old)).unwrap();
    })
    .await;
    assert_eq!(preparation, json!({"state":"ready"}));
    assert_eq!(snapshots, BTreeSet::from([snapshot(None)]));
}

/// A runner that already holds the current member snapshot builds nothing:
/// it is ready, and keeps the snapshots of earlier recipes until it builds.
#[tokio::test(flavor = "multi_thread")]
async fn a_runner_holding_the_current_member_snapshot_builds_nothing() {
    let old = "guildbotics-0123456789abcdef";
    let (preparation, snapshots) = prepared(None, vec![], |runner| {
        std::fs::create_dir(snapshots_of(runner).join(snapshot(None))).unwrap();
        std::fs::create_dir(snapshots_of(runner).join(old)).unwrap();
    })
    .await;
    assert_eq!(preparation, json!({"state":"ready"}));
    assert_eq!(snapshots, BTreeSet::from([snapshot(None), old.into()]));
}

/// A custom image's snapshot that failed to build is not built again until
/// its retry is due: the runner shows it failed at the snapshot meanwhile.
#[tokio::test(flavor = "multi_thread")]
async fn a_custom_snapshot_that_just_failed_waits_for_its_retry() {
    let digests = json!({architecture(): digest()});
    let custom = snapshot(Some(&digest()));
    let (preparation, snapshots) = prepared(Some(digests), held(architecture()), |runner| {
        let failed = snapshots_of(runner).join(format!("{custom}.failed"));
        std::fs::write(failed, "broke\n").unwrap();
    })
    .await;
    assert_eq!(preparation, json!({"state":"failed","reason":"snapshot"}));
    assert_eq!(snapshots, BTreeSet::from([snapshot(None)]));
}

/// A runner that does not take member runs learns only that from the Hub: no
/// member snapshot and none of the custom images declared for its CPU. It
/// prepares nothing, so once member runs are turned on the Hub shows no
/// preparation of it until it prepares.
#[tokio::test(flavor = "multi_thread")]
async fn a_runner_that_takes_no_member_runs_prepares_nothing() {
    let digests = json!({architecture(): digest()});
    // The runner removes its former build caches on every round, before it
    // asks whether to prepare: their going marks a round's end.
    let former = |runner: &Path| runner.join("member-runs/build-cache");
    let plant = |runner: &Path| std::fs::create_dir_all(former(runner)).unwrap();
    let machine = Machine::start(false, Some(digests), vec![], plant).await;
    let asked = machine
        .api
        .member_request(reqwest::Method::GET, "preparation");
    let given: Value = asked.send().await.unwrap().json().await.unwrap();
    let given_parts = json!([given["enabled"], given["snapshot"], given["images"]]);
    assert_eq!(given_parts, json!([false, null, []]), "{given}");
    until(|| !former(&machine.runner).exists()).await;
    let on = machine.owner(
        reqwest::Method::PUT,
        "ci/runners/fixture-runner/member-runs",
    );
    let on = on.json(&json!({"enabled":true})).send().await.unwrap();
    on.error_for_status().unwrap();
    // The next round is 20 seconds away; a report after the switch tells
    // what the runner holds of the last one.
    let seen = machine.row(|_| true).await["last_seen_at"].clone();
    let row = machine.row(|row| row["last_seen_at"] != seen).await;
    assert_eq!(row["member_runs_enabled"], true, "{row}");
    assert_eq!(row["member_run_preparation"], Value::Null, "{row}");
}
