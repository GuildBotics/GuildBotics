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

/// Starts an enrolled runner that takes member runs, whose image cache holds
/// `images` and whose snapshots `plant` lays out beforehand, while a workspace
/// of the Hub declares [`IMAGE`] with `digests` by CPU. Returns the member VM
/// preparation the Hub's runner view shows once it ends, and the snapshots
/// the runner then holds.
async fn prepared(
    digests: Option<Value>,
    images: Vec<ImageInfo>,
    plant: impl FnOnce(&Path),
) -> (Value, BTreeSet<String>) {
    use branvil::test_support::input;
    let root = tempfile::tempdir().unwrap();
    let data = root.path().join("hub");
    let hub = Arc::new(crate::auth::ServerAuth::open(&data, 8765).unwrap());
    let native = hosted(
        root.path(),
        "\n[ci.runner_limits.fixture-runner]\nmember_runs_enabled = true\n",
        Some(hub.clone()),
    );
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
    let branvil = native.fixture.as_ref().unwrap();
    let owner = &branvil.owner;
    owner
        .members_create(input(json!({"name":"fixture-runner","kind":"runner"})))
        .await
        .unwrap();
    let label = input(json!({"label":"runner"}));
    let token = owner
        .members_issue_token("fixture-runner".into(), label)
        .await
        .unwrap()
        .token;
    let runner = root.path().join("runner");
    let vm_home = runner.join("msb-home");
    let snapshots = gb_environment::snapshot::snapshots_dir(&vm_home);
    std::fs::create_dir_all(&snapshots).unwrap();
    plant(&snapshots);
    let _machine = gb_environment::runtime::double::install_at(
        &vm_home,
        Arc::new(|_| unreachable!("the runner runs no member")),
    );
    let _images = gb_runner::runner::executor::double::hold(&vm_home, images);
    let worker = crate::runner_member::worker::Worker::new(runner.join("member-runs"), vm_home);
    let api = gb_runner::runner::Api::new(branvil.data.base_url(), &token);
    let serving = tokio::spawn(
        Arc::new(
            gb_runner::runner::Runner::new(api, runner.join("work"))
                .idle_wait(Duration::from_millis(50))
                .member_runs(Some(Arc::new(worker))),
        )
        .serve(|| Arc::new(branvil::test_support::Fake::new())),
    );
    let owner_token = std::fs::read_to_string(hub.owner_token_path()).unwrap();
    let diagnostics = format!("{}/api/v1/admin/diagnostics", branvil.data.base_url());
    let client = reqwest::Client::new();
    let preparation = tokio::time::timeout(Duration::from_secs(30), async {
        loop {
            let view: Value = client
                .get(&diagnostics)
                .bearer_auth(owner_token.trim())
                .send()
                .await
                .unwrap()
                .json()
                .await
                .unwrap();
            let rows = view["runner"]["runners"].as_array().cloned();
            let row = rows
                .into_iter()
                .flatten()
                .find(|r| r["name"] == "fixture-runner");
            let preparation = row.map(|row| {
                assert_eq!(row["member_runs_enabled"], true, "{row}");
                row["member_run_preparation"].clone()
            });
            if let Some(ended) =
                preparation.filter(|p| p["state"] == "ready" || p["state"] == "failed")
            {
                break ended;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    })
    .await
    .expect("the runner's preparation ended");
    serving.abort();
    let entries = std::fs::read_dir(&snapshots).unwrap().flatten();
    let built = entries.filter(|entry| entry.file_type().unwrap().is_dir());
    let names = built.map(|entry| entry.file_name().into_string().unwrap());
    (preparation, names.collect())
}

/// A member snapshot that cannot be built shows the runner failed at the
/// snapshot, and leaves it without one.
#[tokio::test(flavor = "multi_thread")]
async fn a_member_snapshot_that_fails_to_build_shows_the_runner_failed_at_the_snapshot() {
    // A file in the snapshot's place keeps the microVM stand-in from making it.
    let (preparation, snapshots) = prepared(None, vec![], |dir| {
        std::fs::write(dir.join(snapshot(None)), "").unwrap();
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
    let (preparation, snapshots) = prepared(None, vec![], |dir| {
        std::fs::create_dir(dir.join(old)).unwrap();
    })
    .await;
    assert_eq!(preparation, json!({"state":"ready"}));
    assert_eq!(snapshots, BTreeSet::from([snapshot(None)]));
}
