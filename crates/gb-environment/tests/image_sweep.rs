//! The runtime retains tagged images and snapshot bases. This
//! drives the real runtime store on images and snapshot descriptors written
//! here, without booting a microVM; one test per process, as the runtime is.
use gb_environment::{image::device_architecture, runtime, snapshot::snapshots_dir};
use gb_vm::sdk as microsandbox;
use sha2::{Digest, Sha256};
use std::path::{Path, PathBuf};

const TAG: &str = "test/sweep:dev";
const CURRENT: &str = "guildbotics-bbbbbbbbbbbbbbbb";

fn hex(bytes: &[u8]) -> String {
    let digest: String = Sha256::digest(bytes)
        .iter()
        .map(|b| format!("{b:02x}"))
        .collect();
    format!("sha256:{digest}")
}

fn tar(files: &[(&str, &[u8])]) -> Vec<u8> {
    let mut tar = tar::Builder::new(Vec::new());
    for (name, bytes) in files {
        let mut header = tar::Header::new_gnu();
        header.set_size(bytes.len() as u64);
        header.set_mode(0o644);
        header.set_cksum();
        tar.append_data(&mut header, name, *bytes).unwrap();
    }
    tar.into_inner().unwrap()
}

/// A `docker save` archive of a base layer every version shares and one of
/// its own, with the diff ID of its own layer.
fn archive(path: &Path, tag: &str, content: &str) -> String {
    let layers = [
        tar(&[("base.txt", b"shared base\n")]),
        tar(&[("version.txt", content.as_bytes())]),
    ];
    let ids: Vec<String> = layers.iter().map(|l| hex(l)).collect();
    let config = serde_json::to_vec(&serde_json::json!({
        "architecture": device_architecture(), "os": "linux",
        "config": {"Cmd": ["/bin/sh"]},
        "rootfs": {"type": "layers", "diff_ids": ids},
    }))
    .unwrap();
    let config_name = format!("{}.json", &hex(&config)[7..]);
    let names: Vec<String> = ids
        .iter()
        .map(|id| format!("{}/layer.tar", &id[7..]))
        .collect();
    let manifest = serde_json::to_vec(&serde_json::json!([
        {"Config": config_name, "RepoTags": [tag], "Layers": names}
    ]))
    .unwrap();
    let mut files: Vec<(&str, &[u8])> = vec![("manifest.json", &manifest), (&config_name, &config)];
    for (name, layer) in names.iter().zip(&layers) {
        files.push((name, layer));
    }
    std::fs::write(path, tar(&files)).unwrap();
    ids[1].clone()
}

/// Load an archive and return the manifest digest the store holds it under.
async fn load(home: &Path, archive: &Path) -> String {
    let loaded = runtime::load_image(home, archive, None).await.unwrap();
    microsandbox::Image::inspect(&loaded[0].0)
        .await
        .unwrap()
        .handle
        .manifest_digest()
        .unwrap()
        .to_owned()
}

/// A snapshot descriptor as the runtime writes one after a build.
fn snapshot(workspace: &Path, name: &str, manifest: &str) -> PathBuf {
    let path = snapshots_dir(workspace).join(name);
    std::fs::create_dir_all(&path).unwrap();
    std::fs::write(path.join("upper.ext4"), vec![0; 4096]).unwrap();
    let descriptor = serde_json::json!({
        "schema": 1, "artifact": "snapshot", "scope": "disk",
        "created_at": "2026-11-12T00:00:00Z", "parent": null,
        "image": {"ref": TAG, "manifest_digest": manifest},
        "source_sandbox": null,
        "state": {"kind": "file", "format": "raw", "fstype": "ext4",
            "upper": {"file": "upper.ext4", "size_bytes": 4096, "integrity": null}},
        "labels": {}, "extensions": {}, "requires": [],
    });
    std::fs::write(path.join("snapshot.json"), descriptor.to_string()).unwrap();
    path
}

fn layer(home: &Path, diff_id: &str) -> bool {
    home.join("cache/layers")
        .join(format!("{}.erofs", diff_id.replace(':', "_")))
        .exists()
}

/// Write the SDK's rootfs reference for a running sandbox without booting it.
fn sandbox_reference(home: &Path, manifest: Option<&str>) {
    let status = std::process::Command::new("python3")
        .args(["-I", "-S", "-c", r#"
import sqlite3
import sys

with sqlite3.connect(sys.argv[1]) as db:
    db.execute("PRAGMA foreign_keys = ON")
    if sys.argv[2]:
        sandbox = db.execute(
            "INSERT INTO sandbox (name, config, status, ephemeral) VALUES (?, ?, ?, ?)",
            ("image-sweep-fixture", "{}", "Running", False),
        ).lastrowid
        manifest, = db.execute(
            "SELECT id FROM manifest WHERE digest = ?", (sys.argv[2],)
        ).fetchone()
        db.execute(
            "INSERT INTO sandbox_rootfs (sandbox_id, manifest_id, mode, root_disk_kind) VALUES (?, ?, ?, ?)",
            (sandbox, manifest, "erofs", "managed"),
        )
    else:
        db.execute("DELETE FROM sandbox WHERE name = ?", ("image-sweep-fixture",))
"#])
        .arg(home.join("db/msb.db"))
        .arg(manifest.unwrap_or_default())
        .status()
        .unwrap();
    assert!(status.success());
}

async fn held() -> Vec<(String, String)> {
    let mut held: Vec<_> = microsandbox::Image::list()
        .await
        .unwrap()
        .iter()
        .filter(|h| !gb_vm::digest_reference(h.reference()))
        .map(|h| {
            (
                h.reference().to_owned(),
                h.manifest_digest().unwrap().to_owned(),
            )
        })
        .collect();
    held.sort();
    held
}

#[tokio::test]
async fn tagged_and_snapshot_images_stay_and_unused_versions_go() {
    let root = tempfile::Builder::new()
        .prefix("gb")
        .tempdir_in("/tmp")
        .unwrap();
    let home = root.path().join("msb");
    let (built, other, gone) = (
        root.path().join("built"),
        root.path().join("other"),
        root.path().join("gone"),
    );
    let indexed = [snapshots_dir(&built), snapshots_dir(&other)];

    let v1 = archive(&root.path().join("v1.tar"), TAG, "one\n");
    let m1 = load(&home, &root.path().join("v1.tar")).await;
    let stale_layer = archive(&root.path().join("stale.tar"), "test/stale:x", "stale\n");
    let stale = load(&home, &root.path().join("stale.tar")).await;
    let unused_layer = archive(&root.path().join("unused.tar"), "test/unused:x", "unused\n");
    load(&home, &root.path().join("unused.tar")).await;
    for tag in ["test/stale:x", "test/unused:x"] {
        microsandbox::Image::remove(tag, false).await.unwrap();
    }
    let ci_archive = root.path().join("ci.tar");
    let ci_layer = archive(&ci_archive, "test/ci:dev", "ci\n");
    // The old CLI loaded images through the SDK archive API. A runner using
    // the same store can inspect the old image and verify its boot metadata.
    let [image] = microsandbox::Image::load(&ci_archive, vec![])
        .await
        .unwrap()
        .try_into()
        .unwrap();
    gb_vm::verify_cached_image(&image).await.unwrap();
    let ci = image.manifest_digest().unwrap().to_owned();
    // Indexed while it exists, then gone: its row outlives it.
    let gone_path = snapshot(&gone, "guildbotics-cccccccccccccccc", &stale)
        .canonicalize()
        .unwrap();
    microsandbox::Snapshot::reindex(snapshots_dir(&gone))
        .await
        .unwrap();
    std::fs::remove_dir_all(&gone_path).unwrap();
    // The previous build of this workspace and another workspace's, of v1.
    let previous = snapshot(&built, "guildbotics-aaaaaaaaaaaaaaaa", &m1);
    let shared = snapshot(&other, "guildbotics-dddddddddddddddd", &m1);

    // Reloading the tag leaves v1 with no reference: only its snapshots name it.
    let m2_layer = archive(&root.path().join("v2.tar"), TAG, "two\n");
    let m2 = load(&home, &root.path().join("v2.tar")).await;
    let current = snapshot(&built, CURRENT, &m2);
    let prebuilt = snapshot(&built, "guildbotics-eeeeeeeeeeeeeeee", &m2);

    // A load in progress defers the sweep, removing nothing.
    {
        let _loading = gb_base::files::FileLock::try_hold(&home.join("images.lock"))
            .unwrap()
            .unwrap();
        assert_eq!(
            runtime::sweep_images(&home, &indexed).await.unwrap_err(),
            "An image load or a build is starting"
        );
        assert!(layer(&home, &unused_layer));
    }

    // A build in the gone snapshot's directory may be putting a new one there.
    let building = gb_base::files::FileLock::try_hold(&snapshots_dir(&gone).join("build.lock"))
        .unwrap()
        .unwrap();
    runtime::retire(&home, &built, CURRENT, &indexed)
        .await
        .unwrap();
    assert!(!previous.exists(), "the previous image's snapshot goes");
    assert!(current.exists() && prebuilt.exists() && shared.exists());
    assert_eq!(
        held().await,
        vec![("test/ci:dev".into(), ci.clone()), (TAG.into(), m2.clone())]
    );
    assert!(layer(&home, &v1), "another workspace's snapshot keeps v1");
    assert!(layer(&home, &unused_layer));
    assert!(
        rows().await.contains(&gone_path),
        "a building directory keeps its rows"
    );
    assert!(layer(&home, &stale_layer));
    drop(building);

    // Once the other workspace drops its snapshot, v1 goes; shared layers stay.
    std::fs::remove_dir_all(&shared).unwrap();
    gb_vm::sweep_images(&home, &indexed).await.unwrap();
    assert!(!layer(&home, &v1));
    assert!(
        !rows().await.contains(&gone_path),
        "the row of a removed snapshot goes"
    );
    assert!(!layer(&home, &stale_layer));
    assert!(!layer(&home, &unused_layer));
    assert!(layer(&home, &ci_layer));
    assert_eq!(
        held().await,
        vec![("test/ci:dev".into(), ci), (TAG.into(), m2.clone())]
    );
    let base = hex(&tar(&[("base.txt", b"shared base\n")]));
    assert!(layer(&home, &base));

    // A runner can prune an obsolete snapshot without dropping the synchronized
    // tag in its shared SDK home, even after that tag's last snapshot is gone.
    let runner_index = [
        snapshots_dir(&home),
        snapshots_dir(&built),
        snapshots_dir(&other),
    ];
    let runner_old = snapshot(&home, "guildbotics-1111111111111111", &m2);
    let runner_current = snapshot(&home, "guildbotics-2222222222222222", &m2);
    let default = snapshot(&home, "guildbotics-3333333333333333", &m2);
    gb_environment::snapshot::prune_except(
        &home,
        default.file_name().unwrap().to_str().unwrap(),
        |name| runner_current.ends_with(name),
        |path| async move { runtime::remove_snapshot(path).await.map(|()| true) },
    )
    .await
    .unwrap();
    assert!(!runner_old.exists());
    assert!(runner_current.exists() && default.exists());
    runtime::remove_snapshot(runner_current).await.unwrap();
    runtime::remove_snapshot(default).await.unwrap();
    runtime::remove_snapshot(current).await.unwrap();
    runtime::remove_snapshot(prebuilt).await.unwrap();
    gb_vm::sweep_images(&home, &runner_index).await.unwrap();
    assert_eq!(
        microsandbox::Image::inspect(TAG)
            .await
            .unwrap()
            .handle
            .manifest_digest(),
        Some(m2.as_str()),
    );
    assert!(layer(&home, &base));

    let running_archive = root.path().join("running.tar");
    let running_layer = archive(&running_archive, "test/running:x", "running\n");
    let running = load(&home, &running_archive).await;
    microsandbox::Image::remove("test/running:x", false)
        .await
        .unwrap();
    sandbox_reference(&home, Some(&running));
    gb_vm::sweep_images(&home, &indexed).await.unwrap();
    assert!(layer(&home, &running_layer));
    sandbox_reference(&home, None);
    gb_vm::sweep_images(&home, &indexed).await.unwrap();
    assert!(!layer(&home, &running_layer));

    // Snapshots in different workspaces can share a name and protect both images.
    let v3 = archive(&root.path().join("v3.tar"), "test/three:x", "three\n");
    let m3 = load(&home, &root.path().join("v3.tar")).await;
    let first = snapshot(&built, "guildbotics-ffffffffffffffff", &m3);
    let second = snapshot(&other, "guildbotics-ffffffffffffffff", &m2);
    runtime::sweep_images(&home, &indexed).await.unwrap();
    let registered = rows().await;
    assert!(registered.contains(&first.canonicalize().unwrap()));
    assert!(registered.contains(&second.canonicalize().unwrap()));
    assert!(layer(&home, &m2_layer));
    assert!(layer(&home, &v3));
}

/// What a capture leaves: the artifact in a group directory of the SDK's, of
/// the capture directory, indexed there.
async fn captured(workspace: &Path, manifest: &str) -> PathBuf {
    let group = snapshots_dir(workspace).join(".capture/guildbotics-build-fixture");
    std::fs::create_dir_all(&group).unwrap();
    std::fs::write(
        group.join("group.json"),
        r#"{"schema":"microsandbox.snapshot-group/1","head":null}"#,
    )
    .unwrap();
    std::fs::write(group.join(".group.lock"), "").unwrap();
    let artifact = group.join("snap_fixture");
    std::fs::rename(snapshot(workspace, "fixture", manifest), &artifact).unwrap();
    microsandbox::Snapshot::reindex(group.parent().unwrap())
        .await
        .unwrap();
    artifact
}

#[tokio::test]
async fn a_capture_becomes_the_recipes_snapshot_and_replaces_the_one_there() {
    let root = tempfile::Builder::new()
        .prefix("gb")
        .tempdir_in("/tmp")
        .unwrap();
    let home = root.path().join("msb");
    let workspace = root.path().join("workspace");
    let directory = snapshots_dir(&workspace);
    let indexed = [directory.clone()];
    let layer_of = archive(&root.path().join("v1.tar"), TAG, "one\n");
    let first = load(&home, &root.path().join("v1.tar")).await;
    archive(&root.path().join("v2.tar"), TAG, "two\n");
    let second = load(&home, &root.path().join("v2.tar")).await;

    for manifest in [&first, &second] {
        let artifact = captured(&workspace, manifest).await;
        assert_eq!(rows().await.len(), 1 + usize::from(manifest == &second));
        let path = runtime::place_snapshot(&directory, CURRENT, &artifact)
            .await
            .unwrap();
        assert_eq!(path, directory.join(CURRENT));
        assert_eq!(
            gb_environment::snapshot::ready(&workspace, CURRENT).unwrap(),
            path
        );
        assert!(!directory.join(".capture").exists());
        // The index names the snapshot, and no longer the capture.
        assert_eq!(rows().await, vec![path.canonicalize().unwrap()]);
        assert_eq!(
            microsandbox::Snapshot::open(path.to_string_lossy())
                .await
                .unwrap()
                .manifest()
                .image
                .manifest_digest,
            *manifest
        );
        // An image only the snapshot names stays while it is there.
        runtime::sweep_images(&home, &indexed).await.unwrap();
        assert_eq!(layer(&home, &layer_of), manifest == &first);
        if manifest == &first {
            // One the runtime cannot read is replaced all the same.
            std::fs::remove_file(path.join("snapshot.json")).unwrap();
        }
    }
    runtime::remove_snapshot(directory.join(CURRENT))
        .await
        .unwrap();
    assert!(rows().await.is_empty());
}

async fn rows() -> Vec<PathBuf> {
    microsandbox::Snapshot::list()
        .await
        .unwrap()
        .iter()
        .map(|s| s.path().unwrap().to_owned())
        .collect()
}
