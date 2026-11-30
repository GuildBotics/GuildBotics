//! This device's index of the task-run records. It only narrows which
//! records a read opens: every decision is still made from the records.
//!
//! The index is a journal under `local/cache`, rebuilt from the records when
//! it is missing, unreadable or of another version. A save appends to it
//! rather than rewriting it: before the record is written, a line saying the
//! run must be opened for every question; after, the run's new keys. A save
//! that stops between the two leaves the first, so a candidate is never
//! missed, only added. A run directory the index does not name (one written
//! by a writer that does not keep the index) is opened for every question.
use crate::runs::{RunRecord, RunState};
use gb_base::files::FileLock;
use serde::{Deserialize, Serialize};
use std::{
    collections::BTreeMap,
    io::{Read, Seek, SeekFrom, Write},
    path::{Path, PathBuf},
    time::Duration,
};

/// The version of the journal's lines; another version is rebuilt.
const VERSION: u64 = 1;
/// A rebuild reads every record, so a save may wait for one to end.
const LOCK_TIMEOUT: Duration = Duration::from_secs(120);

/// What the reads ask of a run, copied from its record.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub(crate) struct Keys {
    member: String,
    identity: Option<BTreeMap<String, String>>,
    started: String,
    finished: Option<String>,
    running: bool,
}

impl Keys {
    pub(crate) fn of(record: &RunRecord) -> Self {
        Self {
            member: record.member_id.clone(),
            identity: record.work_identity.clone(),
            started: record.started_at.clone(),
            finished: record.finished_at.clone(),
            running: record.status == RunState::Running,
        }
    }
}

/// The question a read asks; a run whose keys are unknown answers every one.
pub(crate) enum Question<'a> {
    /// Its record overlaps the window, as `RunStore::records_between` judges.
    Between(chrono::DateTime<chrono::Utc>, chrono::DateTime<chrono::Utc>),
    /// It is this member's run of this work.
    Work(&'a str, &'a Option<BTreeMap<String, String>>),
    /// It is still running.
    Running,
}

impl Question<'_> {
    fn answers(&self, keys: &Keys) -> bool {
        let time = |v: &str| chrono::DateTime::parse_from_rfc3339(v).ok();
        match self {
            Self::Between(start, end) => {
                time(&keys.started).is_some_and(|t| t <= *end)
                    && keys
                        .finished
                        .as_deref()
                        .and_then(time)
                        .is_none_or(|t| t >= *start)
            }
            Self::Work(member, identity) => keys.member == *member && keys.identity == **identity,
            Self::Running => keys.running,
        }
    }
}

#[derive(Serialize, Deserialize)]
struct Header {
    version: u64,
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct Line {
    id: String,
    /// None: open the record for every question.
    keys: Option<Keys>,
}

pub(crate) struct RunIndex {
    /// The records' directory, `state/task-runs`.
    records: PathBuf,
    /// The journal's directory, `local/cache/task-runs`.
    dir: PathBuf,
}

/// The journal read: each run's last line, and how many lines it took.
struct Journal {
    runs: BTreeMap<String, Option<Keys>>,
    lines: usize,
}

impl RunIndex {
    pub(crate) fn open(workspace: &Path) -> Self {
        Self {
            records: workspace.join(".guildbotics/state/task-runs"),
            dir: workspace.join(".guildbotics/local/cache/task-runs"),
        }
    }

    fn journal(&self) -> PathBuf {
        self.dir.join("index.jsonl")
    }

    fn lock(&self) -> anyhow::Result<FileLock> {
        Ok(FileLock::hold(&self.dir.join("index.lock"), LOCK_TIMEOUT)?)
    }

    /// The ids of the runs whose record may answer `question`. A run
    /// directory the index does not know is always one of them.
    pub(crate) fn candidates(&self, question: &Question<'_>) -> anyhow::Result<Vec<String>> {
        let journal = match self.read() {
            Some(journal) if journal.lines <= 2 * journal.runs.len() + 1024 => journal,
            // Too many superseded lines: write each run's last one only.
            Some(_) | None => self.rebuild().unwrap_or_else(|e| {
                // Without an index every run is a candidate, as in a full scan.
                tracing::warn!("cannot rebuild the index of the task runs: {e:#}");
                Journal {
                    runs: BTreeMap::new(),
                    lines: 0,
                }
            }),
        };
        // Deciding on work fails when the records cannot be listed, as the
        // full scan of `RunStore::records` did; the screens' reads skip them.
        let dirs = match question {
            Question::Work(..) => crate::activity::children(&self.records)?,
            _ => crate::activity::readable_children(&self.records),
        };
        let mut ids = vec![];
        for dir in dirs {
            let Some(id) = dir.file_name().and_then(|n| n.to_str()) else {
                continue;
            };
            match journal.runs.get(id) {
                Some(Some(keys)) if !question.answers(keys) => {}
                _ => ids.push(id.to_owned()),
            }
        }
        Ok(ids)
    }

    /// The journal as it is, or None when it must be rebuilt: missing,
    /// unreadable, damaged or of another version.
    fn read(&self) -> Option<Journal> {
        parse(&std::fs::read(self.journal()).ok()?)
    }

    /// Writes the journal anew from the records, or from the journal itself
    /// when it is still readable and only long.
    fn rebuild(&self) -> anyhow::Result<Journal> {
        let _lock = self.lock()?;
        let runs = match self.read() {
            Some(journal) => journal.runs,
            None => {
                let mut runs = BTreeMap::new();
                for dir in crate::activity::readable_children(&self.records) {
                    let Some(id) = dir.file_name().and_then(|n| n.to_str()) else {
                        continue;
                    };
                    // A record that cannot be read stays a candidate of
                    // every question rather than an apparent absence.
                    let keys = match gb_base::files::read_if_present(&dir.join("result.json")) {
                        Ok(None) => continue,
                        Ok(Some(bytes)) => serde_json::from_slice::<RunRecord>(&bytes)
                            .ok()
                            .map(|r| Keys::of(&r)),
                        Err(_) => None,
                    };
                    runs.insert(id.to_owned(), keys);
                }
                runs
            }
        };
        let mut text = line(&Header { version: VERSION });
        for (id, keys) in &runs {
            text.push_str(&line(&Line {
                id: id.clone(),
                keys: keys.clone(),
            }));
        }
        gb_base::files::atomic_write(&self.journal(), text.as_bytes())?;
        Ok(Journal {
            lines: runs.len() + 1,
            runs,
        })
    }

    /// Runs `write`, the save of run `id`'s record, which leaves it with
    /// `keys`. A journal not there yet is left to be rebuilt from the records.
    pub(crate) fn save(
        &self,
        id: &str,
        keys: Keys,
        write: impl FnOnce() -> anyhow::Result<()>,
    ) -> anyhow::Result<()> {
        let path = self.journal();
        let _lock = match self.lock() {
            Ok(lock) => lock,
            // Where the cache cannot be a directory, no journal can be kept
            // or rebuilt: the record is saved without the index.
            Err(_) if !self.dir.is_dir() => return write(),
            // Another holder may be rebuilding: its journal could be written
            // after the record, so nothing is saved.
            Err(e) => return Err(e),
        };
        if !path.is_file() {
            return write();
        }
        let pending = Line {
            id: id.into(),
            keys: None,
        };
        if let Err(e) = self.append(&path, &pending, true) {
            // An index that cannot learn of the save must not answer with
            // the run's old keys: it is dropped, and rebuilt by a later read.
            forget(&path, &e)?;
            return write();
        }
        write()?;
        // The record is saved: without this line its run stays a candidate
        // of every question, which costs a read, not an answer.
        if let Err(e) = self.append(
            &path,
            &Line {
                id: id.into(),
                keys: Some(keys),
            },
            false,
        ) {
            tracing::warn!("cannot index task run {id}: {e:#}");
        }
        Ok(())
    }

    fn append(&self, path: &Path, entry: &Line, durable: bool) -> anyhow::Result<()> {
        let mut file = std::fs::OpenOptions::new()
            .read(true)
            .append(true)
            .open(path)?;
        let mut text = line(entry);
        // A line cut short by a stop goes on its own, not into this one.
        if file.seek(SeekFrom::End(0))? > 0 {
            let mut last = [0u8];
            file.seek(SeekFrom::End(-1))?;
            file.read_exact(&mut last)?;
            if last[0] != b'\n' {
                text.insert(0, '\n');
            }
        }
        file.write_all(text.as_bytes())?;
        if durable {
            // On disk before the record it stands for is.
            file.sync_data()?;
        }
        Ok(())
    }

    /// Forgets the journal after the records were changed without it.
    pub(crate) fn discard(workspace: &Path) -> anyhow::Result<()> {
        let index = Self::open(workspace);
        // Without the directory no journal is kept, nor one being rebuilt:
        // a rebuild creates it before reading a record.
        if !index.dir.is_dir() {
            return Ok(());
        }
        // Waits for a rebuild that may have read records before they changed.
        let _lock = index.lock()?;
        match std::fs::remove_file(index.journal()) {
            Err(e) if e.kind() != std::io::ErrorKind::NotFound => Err(e.into()),
            _ => Ok(()),
        }
    }
}

/// Drops the journal at `path` that could not learn of a save, under the
/// lock. A save fails only when the journal can neither learn of it nor be
/// dropped.
fn forget(path: &Path, cause: &anyhow::Error) -> anyhow::Result<()> {
    tracing::warn!("cannot keep the index of the task runs: {cause:#}");
    match std::fs::remove_file(path) {
        Err(e) if path.is_file() => {
            Err(anyhow::Error::new(e).context("the index of the task runs is out of date"))
        }
        _ => Ok(()),
    }
}

fn line(value: &impl Serialize) -> String {
    let mut text = serde_json::to_string(value).expect("index lines serialize");
    text.push('\n');
    text
}

/// A journal whose every complete line reads, under this version's header.
/// The last line, without its newline, was being written: it is left out.
fn parse(bytes: &[u8]) -> Option<Journal> {
    let mut lines: Vec<&[u8]> = bytes.split(|b| *b == b'\n').collect();
    lines.pop();
    let (header, entries) = lines.split_first()?;
    if serde_json::from_slice::<Header>(header).ok()?.version != VERSION {
        return None;
    }
    let mut runs = BTreeMap::new();
    for entry in entries {
        let entry: Line = serde_json::from_slice(entry).ok()?;
        runs.insert(entry.id, entry.keys);
    }
    Some(Journal {
        runs,
        lines: lines.len(),
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_save_stopped_after_its_first_line_leaves_the_run_a_candidate_of_every_question() {
        let root = tempfile::tempdir().unwrap();
        let index = RunIndex::open(root.path());
        let record: RunRecord = serde_json::from_value(serde_json::json!({"run_id":"r",
            "work_kind":"ticket","execution_mode":"autonomous","member_id":"alice",
            "device_id":"d","started_at":"2026-11-01T00:00:00Z","status":"succeeded",
            "finished_at":"2026-11-01T01:00:00Z"}))
        .unwrap();
        let path = index.records.join("r/result.json");
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(&path, serde_json::to_vec(&record).unwrap()).unwrap();
        assert!(index.candidates(&Question::Running).unwrap().is_empty());
        let mut running = record.clone();
        running.status = RunState::Running;
        let stopped = index.save("r", Keys::of(&running), || anyhow::bail!("stopped"));
        assert!(stopped.is_err());
        assert_eq!(index.candidates(&Question::Running).unwrap(), ["r"]);
        index.save("r", Keys::of(&record), || Ok(())).unwrap();
        assert!(index.candidates(&Question::Running).unwrap().is_empty());
    }
}
