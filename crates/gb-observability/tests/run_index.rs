//! The device's index of the task-run records narrows which records the
//! reads open; the records still decide.
use chrono::{DateTime, Utc};
use gb_base::shared_writes::SharedWrites;
use gb_observability::{
    activity::ActivityEvents,
    redaction::Redactor,
    runs::{RunFinish, RunRecord, RunState, RunStore},
};
use serde_json::json;
use std::{
    collections::BTreeMap,
    path::{Path, PathBuf},
};

type Work = Option<BTreeMap<String, String>>;

fn work(url: &str) -> Work {
    Some([("ticket_url".to_owned(), url.to_owned())].into())
}
fn record(id: &str, url: &str, started: &str) -> RunRecord {
    serde_json::from_value(
        json!({"run_id":id,"work_kind":"ticket","execution_mode":"autonomous",
        "member_id":"alice","device_id":"device","source":"routine","started_at":started,
        "work_identity":{"ticket_url":url}}),
    )
    .unwrap()
}
/// The admission's read, under the workspace's lock as admission holds it.
fn records_of(root: &Path, member: &str, url: &str) -> anyhow::Result<Vec<RunRecord>> {
    SharedWrites::new(root.into(), None)
        .transaction(|w| RunStore::open(root).records_of(w, member, &work(url)))
}
fn at(value: &str) -> DateTime<Utc> {
    DateTime::parse_from_rfc3339(value).unwrap().to_utc()
}
fn day(date: &str) -> (DateTime<Utc>, DateTime<Utc>) {
    (
        at(&format!("{date}T00:00:00Z")),
        at(&format!("{date}T23:59:59Z")),
    )
}
fn journal(root: &Path) -> PathBuf {
    root.join(".guildbotics/local/cache/task-runs/index.jsonl")
}
fn file(root: &Path, id: &str) -> PathBuf {
    root.join(".guildbotics/state/task-runs")
        .join(id)
        .join("result.json")
}
fn ids(records: Vec<RunRecord>) -> Vec<String> {
    let mut ids: Vec<_> = records.into_iter().map(|r| r.run_id).collect();
    ids.sort();
    ids
}

/// A workspace with an index: `old` ran and ended on 1 November, `new`
/// started on 10 November and still runs.
fn indexed() -> (tempfile::TempDir, RunStore, SharedWrites) {
    let root = tempfile::tempdir().unwrap();
    let store = RunStore::open(root.path());
    let writes = SharedWrites::new(root.path().into(), None);
    // The first read builds the index; the saves after it keep it.
    assert!(records_of(root.path(), "alice", "t/1").unwrap().is_empty());
    writes
        .transaction(|w| {
            store.start(
                w,
                record("old", "t/1", "2026-11-01T09:00:00Z"),
                &Redactor::default(),
            )?;
            store.finish(
                w,
                "old",
                RunFinish {
                    state: RunState::Succeeded,
                    summary: "",
                    attributes: BTreeMap::new(),
                    now: "2026-11-01T10:00:00Z",
                },
                &Redactor::default(),
            )?;
            store.start(
                w,
                record("new", "t/2", "2026-11-10T09:00:00Z"),
                &Redactor::default(),
            )
        })
        .unwrap();
    assert!(journal(root.path()).is_file());
    (root, store, writes)
}

#[test]
fn reads_open_only_the_records_the_index_names_for_their_question() {
    let (root, store, _) = indexed();
    let (start, end) = day("2026-11-10");
    assert_eq!(ids(store.records_between(start, end).unwrap()), ["new"]);
    // Rewritten without the store into a run of the window and of `new`'s
    // work: the reads that the index sets it aside from do not open it.
    let mut moved = record("old", "t/2", "2026-11-10T08:00:00Z");
    moved.finished_at = None;
    std::fs::write(
        file(root.path(), "old"),
        serde_json::to_vec(&moved).unwrap(),
    )
    .unwrap();
    assert_eq!(ids(store.records_between(start, end).unwrap()), ["new"]);
    assert_eq!(
        ids(records_of(root.path(), "alice", "t/2").unwrap()),
        ["new"]
    );
    // A broken record outside the window and the work keeps every read
    // working; the reads it answers find it broken as before.
    std::fs::write(file(root.path(), "old"), "broken").unwrap();
    assert_eq!(ids(store.records_between(start, end).unwrap()), ["new"]);
    assert_eq!(
        ids(records_of(root.path(), "alice", "t/2").unwrap()),
        ["new"]
    );
    let (start, end) = day("2026-11-01");
    assert!(store.records_between(start, end).unwrap().is_empty());
    assert!(records_of(root.path(), "alice", "t/1").is_err());
    assert!(records_of(root.path(), "bob", "t/1").unwrap().is_empty());
}

#[test]
fn recovery_opens_only_the_runs_still_running() {
    let (root, store, writes) = indexed();
    std::fs::write(file(root.path(), "old"), "broken").unwrap();
    writes
        .transaction(|w| store.interrupt_running(w, &ActivityEvents::open(root.path())))
        .unwrap();
    assert_eq!(
        store.read("new").unwrap().unwrap().status,
        RunState::Interrupted
    );
    assert_eq!(std::fs::read(file(root.path(), "old")).unwrap(), b"broken");
}

#[test]
fn a_missing_broken_or_other_version_index_is_rebuilt_from_the_records() {
    let (root, store, _) = indexed();
    let (start, end) = day("2026-11-01");
    for damage in [
        None,
        Some("garbage\n".to_owned()),
        Some("{\"version\":0}\n".to_owned()),
        Some("{\"version\":1}\n{\"id\":\"old\",\"keys\":7}\n".to_owned()),
    ] {
        match &damage {
            Some(text) => std::fs::write(journal(root.path()), text).unwrap(),
            None => std::fs::remove_file(journal(root.path())).unwrap(),
        }
        assert_eq!(
            ids(store.records_between(start, end).unwrap()),
            ["old"],
            "{damage:?}"
        );
        assert_eq!(
            ids(records_of(root.path(), "alice", "t/2").unwrap()),
            ["new"],
            "{damage:?}"
        );
    }
    // A record that cannot be read when the index is built is opened for
    // every question: work that may be its own is never taken for absent.
    std::fs::write(file(root.path(), "old"), "broken").unwrap();
    std::fs::remove_file(journal(root.path())).unwrap();
    assert!(records_of(root.path(), "alice", "t/2").is_err());
    let (start, end) = day("2026-11-10");
    assert_eq!(ids(store.records_between(start, end).unwrap()), ["new"]);
}

#[test]
fn a_save_stopped_between_its_record_and_its_index_line_misses_no_candidate() {
    let (root, store, _) = indexed();
    // The line written before the record, its record, and no line after:
    // the run is opened for every question until it is saved again.
    let mut text = std::fs::read_to_string(journal(root.path())).unwrap();
    text.push_str("{\"id\":\"old\",\"keys\":null}\n");
    // A line cut short by the stop is left out.
    text.push_str("{\"id\":\"new\",\"ke");
    std::fs::write(journal(root.path()), text).unwrap();
    let mut moved = record("old", "t/3", "2026-11-10T08:00:00Z");
    moved.finished_at = None;
    std::fs::write(
        file(root.path(), "old"),
        serde_json::to_vec(&moved).unwrap(),
    )
    .unwrap();
    let (start, end) = day("2026-11-10");
    assert_eq!(
        ids(store.records_between(start, end).unwrap()),
        ["new", "old"]
    );
    assert_eq!(
        ids(records_of(root.path(), "alice", "t/3").unwrap()),
        ["old"]
    );
    // The next save starts its lines on a line of their own.
    SharedWrites::new(root.path().into(), None)
        .transaction(|w| {
            store.finish(
                w,
                "old",
                RunFinish {
                    state: RunState::Succeeded,
                    summary: "",
                    attributes: BTreeMap::new(),
                    now: "2026-11-10T08:30:00Z",
                },
                &Redactor::default(),
            )
        })
        .unwrap();
    let (start, end) = day("2026-11-11");
    assert_eq!(ids(store.records_between(start, end).unwrap()), ["new"]);
}

#[test]
fn a_run_written_without_the_store_is_opened_for_every_question() {
    let (root, store, _) = indexed();
    let mut other = record("other", "t/4", "2026-11-10T07:00:00Z");
    other.finished_at = Some("2026-11-10T07:30:00Z".into());
    let path = file(root.path(), "other");
    std::fs::create_dir_all(path.parent().unwrap()).unwrap();
    std::fs::write(path, serde_json::to_vec(&other).unwrap()).unwrap();
    let (start, end) = day("2026-11-10");
    assert_eq!(
        ids(store.records_between(start, end).unwrap()),
        ["new", "other"]
    );
    assert_eq!(
        ids(records_of(root.path(), "alice", "t/4").unwrap()),
        ["other"]
    );
}

#[test]
fn saves_append_to_the_index_and_only_when_its_keys_change() {
    let (root, store, writes) = indexed();
    let lines = || {
        std::fs::read_to_string(journal(root.path()))
            .unwrap()
            .lines()
            .count()
    };
    let before = lines();
    writes
        .transaction(|w| {
            let seed = store.read("new")?.unwrap();
            store.append(
                w,
                seed,
                &json!({"kind":"evidence","evidence_type":"reply"}),
                "2026-11-10T09:30:00Z",
                &Redactor::default(),
            )?;
            store.record_runner(w, "new", "runner", false)
        })
        .unwrap();
    assert_eq!(lines(), before);
    // Superseded lines are dropped once they outnumber the runs.
    for i in 0..600 {
        writes
            .transaction(|w| {
                let mut r = record(&format!("r{i}"), "t/9", "2026-11-12T00:00:00Z");
                r.finished_at = None;
                store.start(w, r, &Redactor::default())?;
                store.finish(
                    w,
                    &format!("r{i}"),
                    RunFinish {
                        state: RunState::Succeeded,
                        summary: "",
                        attributes: BTreeMap::new(),
                        now: "2026-11-12T00:01:00Z",
                    },
                    &Redactor::default(),
                )
            })
            .unwrap();
    }
    assert!(lines() > 2 * 602 + 1024);
    let (start, end) = day("2026-11-12");
    // The 600 runs of the day, and `new`, still running since the 10th.
    assert_eq!(store.records_between(start, end).unwrap().len(), 601);
    assert_eq!(lines(), 603);
}

#[test]
fn an_index_that_cannot_be_read_or_rebuilt_leaves_every_run_a_candidate() {
    let (root, store, _) = indexed();
    std::fs::remove_file(journal(root.path())).unwrap();
    std::fs::create_dir_all(journal(root.path()).join("blocked")).unwrap();
    let (start, end) = day("2026-11-01");
    assert_eq!(ids(store.records_between(start, end).unwrap()), ["old"]);
    assert_eq!(
        ids(records_of(root.path(), "alice", "t/2").unwrap()),
        ["new"]
    );
}

#[test]
fn a_cache_that_cannot_be_used_leaves_the_saves_and_reads_working() {
    let finish = |w: &mut gb_base::shared_writes::Writer<'_>, store: &RunStore, id: &str| {
        store
            .finish(
                w,
                id,
                RunFinish {
                    state: RunState::Succeeded,
                    summary: "",
                    attributes: BTreeMap::new(),
                    now: "2026-11-10T10:00:00Z",
                },
                &Redactor::default(),
            )
            .map(|_| ())
    };
    // A workspace whose cache is blocked by a file from the start, and one
    // whose index existed before its cache was blocked.
    let fresh = tempfile::tempdir().unwrap();
    let cache = fresh.path().join(".guildbotics/local/cache/task-runs");
    std::fs::create_dir_all(cache.parent().unwrap()).unwrap();
    std::fs::write(&cache, "blocked").unwrap();
    let (blocked, ..) = indexed();
    let cache = blocked.path().join(".guildbotics/local/cache/task-runs");
    std::fs::remove_dir_all(&cache).unwrap();
    std::fs::write(&cache, "blocked").unwrap();
    // The index keeps no lock of its own whose place could be blocked.
    let (locked, ..) = indexed();
    std::fs::create_dir_all(
        locked
            .path()
            .join(".guildbotics/local/cache/task-runs/index.lock"),
    )
    .unwrap();
    for root in [fresh.path(), blocked.path(), locked.path()] {
        let store = RunStore::open(root);
        SharedWrites::new(root.into(), None)
            .transaction(|w| {
                store.start(
                    w,
                    record("late", "t/5", "2026-11-10T09:30:00Z"),
                    &Redactor::default(),
                )?;
                finish(w, &store, "late")
            })
            .unwrap();
        let (start, end) = day("2026-11-10");
        assert!(ids(store.records_between(start, end).unwrap()).contains(&"late".to_owned()));
        assert_eq!(ids(records_of(root, "alice", "t/5").unwrap()), ["late"]);
    }
    // Reads do not take the lock the saves wait for, to rebuild into a cache
    // that cannot hold a journal: here they would wait for this transaction.
    let started = std::time::Instant::now();
    SharedWrites::new(fresh.path().into(), None)
        .transaction(|_| {
            let (start, end) = day("2026-11-10");
            let found = RunStore::open(fresh.path()).records_between(start, end)?;
            assert_eq!(ids(found), ["late"]);
            Ok(())
        })
        .unwrap();
    assert!(started.elapsed() < std::time::Duration::from_secs(10));
    // Once the cache can be used again, the index is rebuilt from the records.
    std::fs::remove_file(&cache).unwrap();
    let store = RunStore::open(blocked.path());
    let (start, end) = day("2026-11-11");
    assert_eq!(ids(store.records_between(start, end).unwrap()), ["new"]);
    assert!(journal(blocked.path()).is_file());
}
