//! The maintenance of the code host's data against a stopped service (the
//! code host's part of `guildbotics server hub-data`) and the runner's
//! credential.

use crate::common;

use common::*;

fn text(out: &std::process::Output) -> String {
    format!(
        "{}{}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    )
}

#[test]
fn runner_doctor_distinguishes_a_missing_runtime_from_an_old_installation() {
    let dir = tempfile::tempdir().unwrap();
    let home = dir.path().join("runtime");
    let configured_home = toml::Value::String(home.to_str().unwrap().to_owned());
    let work = toml::Value::String(dir.path().join("work").to_str().unwrap().to_owned());
    std::fs::write(
        dir.path().join("config.toml"),
        format!("[ci.microsandbox]\nhome = {configured_home}\n[ci.executor]\nwork_dir = {work}\n"),
    )
    .unwrap();
    let doctor = || {
        branvil_command()
            .args(["runner", "doctor"])
            .env("GUILDBOTICS_CODE_HOST_DATA_DIR", dir.path())
            .env("GUILDBOTICS_RUNNER_URL", "http://127.0.0.1:9")
            .env_remove("GUILDBOTICS_TEST_VM_DATA")
            .env_remove("GUILDBOTICS_RUNNER_TOKEN")
            .output()
            .unwrap()
    };
    let missing = doctor();
    assert_eq!(missing.status.code(), Some(1), "{}", text(&missing));
    assert!(text(&missing).contains("microVM runtime is missing"));

    let (executable, firmware) = if cfg!(target_os = "macos") {
        ("bin/msb", "lib/libkrunfw.5.dylib")
    } else {
        ("bin/msb", "lib/libkrunfw.so.5.6.1")
    };
    for file in [executable, firmware] {
        let path = home.join(file);
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, []).unwrap();
    }
    std::fs::write(home.join("version"), "old-runtime").unwrap();
    let outdated = doctor();
    assert_eq!(outdated.status.code(), Some(1), "{}", text(&outdated));
    assert!(text(&outdated).contains("is version \"old-runtime\", expected"));
}

#[tokio::test]
async fn maintenance_refuses_a_running_service_and_the_runner_needs_its_own_token() {
    let mut w = World::new().await;
    let dir = w.dir.path().to_path_buf();
    // The runner never falls back to the owner's credential.
    let out = branvil_command()
        .args(["runner", "--url", &w.server.url, "--work-dir"])
        .arg(dir.join("runner-work"))
        .env_remove("GUILDBOTICS_RUNNER_TOKEN")
        .output()
        .unwrap();
    assert!(!out.status.success());
    assert!(
        text(&out).contains("runner token is needed"),
        "{}",
        text(&out)
    );
    // Offline commands refuse a running service, then work once it stops.
    let out = w.server.cli(&w.owner, &["admin", "check"]);
    assert!(!out.status.success());
    assert!(text(&out).contains("already open"), "{}", text(&out));
    w.server.stop();
    let out = w.server.cli(&w.owner, &["admin", "reindex"]);
    assert!(out.status.success(), "{}", text(&out));
    let out = w.server.cli(&w.owner, &["admin", "check"]);
    assert!(out.status.success(), "{}", text(&out));
    assert!(text(&out).contains("indexes: ok"));
}

/// After the Go build's upgrade, `branvil.redb` is the file the upgrade puts
/// in its place, and the data is in `branvil.db`. This build refuses that
/// directory from its check, its upgrade and its server, and changes none
/// of the files in it.
#[tokio::test]
async fn a_store_moved_to_the_go_build_is_refused_and_left_unchanged() {
    let temporary = tempfile::tempdir().unwrap();
    let data = temporary.path().join("data");
    std::fs::create_dir(&data).unwrap();
    let fixture = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("tests/fixtures/schema-58/moved-branvil.redb");
    std::fs::copy(&fixture, data.join("branvil.redb")).unwrap();
    std::fs::write(data.join("branvil.db"), "the Go build's store").unwrap();
    std::fs::write(data.join("config.toml"), "[ci]\nqueue_max = 9\n").unwrap();
    let files = || {
        std::fs::read_dir(&data)
            .unwrap()
            .map(|e| e.unwrap().path())
            .filter(|p| p.is_file())
            .map(|p| (p.clone(), std::fs::read(&p).unwrap()))
            .collect::<std::collections::BTreeMap<_, _>>()
    };
    let before = files();
    for what in ["check", "upgrade", "reindex"] {
        let out = branvil_command()
            .args(["admin", what, "--data-dir"])
            .arg(&data)
            .output()
            .unwrap();
        assert!(!out.status.success(), "{what}: {}", text(&out));
        assert!(
            text(&out).contains("branvil.redb"),
            "{what}: {}",
            text(&out)
        );
    }
    let mut serve = async_branvil_command();
    serve
        .args(["serve", "--listen", "127.0.0.1:0", "--data-dir"])
        .arg(&data)
        .env("GUILDBOTICS_TEST_VAULT", temporary.path().join("vault"))
        .kill_on_drop(true);
    let out = tokio::time::timeout(std::time::Duration::from_secs(20), serve.output())
        .await
        .expect("serve did not refuse the data directory")
        .unwrap();
    assert!(!out.status.success(), "{}", text(&out));
    assert!(text(&out).contains("branvil.redb"), "{}", text(&out));
    assert_eq!(files(), before);
}

/// These guards survive schema changes; only the previous-schema fixture
/// below needs to move when the stored format changes.
#[tokio::test]
async fn an_upgraded_database_serves_only_after_a_successful_check() {
    let dir = tempfile::tempdir().unwrap();
    let data = schema_58_data(dir.path()).await;
    let db = data.join("branvil.redb");
    let settings = "[ci]\nqueue_max = 9\n";
    std::fs::write(data.join("config.toml"), settings).unwrap();
    as_previous_schema(&db);
    let admin = |what: &str| {
        branvil_command()
            .args(["admin", what, "--data-dir"])
            .arg(&data)
            .output()
            .unwrap()
    };
    async fn refuses_to_serve(data: &std::path::Path, why: &str) {
        let mut serve = async_branvil_command();
        serve
            .args(["serve", "--listen", "127.0.0.1:0", "--data-dir"])
            .arg(data)
            .env("GUILDBOTICS_TEST_VAULT", data.with_file_name("vault"))
            .kill_on_drop(true);
        let out = tokio::time::timeout(std::time::Duration::from_secs(20), serve.output())
            .await
            .expect("serve did not refuse the database")
            .unwrap();
        assert!(!out.status.success(), "{}", text(&out));
        assert!(text(&out).contains(why), "{}", text(&out));
    }
    let unchecked = "has not passed `guildbotics server hub-data check` since";
    // The previous version's data, its configuration included, is refused
    // with the upgrade named, before the configuration is read.
    let upgrade = "run `guildbotics server hub-data upgrade`";
    refuses_to_serve(&data, upgrade).await;
    let out = admin("check");
    assert!(!out.status.success(), "{}", text(&out));
    assert!(text(&out).contains(upgrade), "{}", text(&out));
    let out = admin("upgrade");
    assert!(out.status.success(), "{}", text(&out));
    assert!(text(&out).contains("upgraded"), "{}", text(&out));
    assert_eq!(
        std::fs::read_to_string(data.join("config.toml")).unwrap(),
        settings
    );
    let out = admin("upgrade");
    assert!(out.status.success(), "{}", text(&out));
    assert!(
        text(&out).contains("already has schema version"),
        "{}",
        text(&out)
    );
    refuses_to_serve(&data, unchecked).await;
    {
        let database = redb::Database::open(&db).unwrap();
        let txn = database.begin_write().unwrap();
        {
            let mut cards = txn
                .open_table(redb::TableDefinition::<&[u8], &[u8]>::new("ix_cards"))
                .unwrap();
            let key = redb::ReadableTable::iter(&cards)
                .unwrap()
                .next()
                .unwrap()
                .unwrap()
                .0
                .value()
                .to_vec();
            cards.remove(key.as_slice()).unwrap();
        }
        txn.commit().unwrap();
    }
    let out = admin("check");
    assert_eq!(out.status.code(), Some(1), "{}", text(&out));
    assert!(text(&out).contains("index problem"), "{}", text(&out));
    refuses_to_serve(&data, unchecked).await;
    let out = admin("reindex");
    assert!(out.status.success(), "{}", text(&out));
    // A reindex does not mark the database checked.
    refuses_to_serve(&data, unchecked).await;
    // The check reads the configuration the server reads next.
    let config = data.join("config.toml");
    let converted = std::fs::read_to_string(&config).unwrap();
    std::fs::write(&config, format!("{converted}\nunknown = 1\n")).unwrap();
    let out = admin("check");
    assert!(!out.status.success(), "{}", text(&out));
    assert!(text(&out).contains("unknown field"), "{}", text(&out));
    std::fs::write(&config, converted).unwrap();
    let out = admin("check");
    assert!(out.status.success(), "{}", text(&out));
    assert!(text(&out).contains("indexes: ok"), "{}", text(&out));
    let checked = tables(&db);
    let out = admin("upgrade");
    assert!(out.status.success(), "{}", text(&out));
    assert!(
        text(&out).contains("already has schema version"),
        "{}",
        text(&out)
    );
    assert_eq!(tables(&db), checked);
    let server = Server::start(dir.path());
    assert_reads_as_schema_58(&server, "/me").await;
}
