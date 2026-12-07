//! Bounded per-device memory journals.
use anyhow::{Result, ensure};
use gb_base::{files::SHARED_RECORD_SCHEMA_VERSION, shared_writes::SharedWrites};
use serde_json::{Value, json};
use std::{
    fs,
    path::{Path, PathBuf},
};
pub struct Audit<'a> {
    pub writes: &'a SharedWrites,
    pub directory: &'a Path,
    pub device_id: &'a str,
    pub max_bytes: usize,
}
impl Audit<'_> {
    pub fn path(&self) -> Result<PathBuf> {
        ensure!(
            !self.device_id.is_empty()
                && self
                    .device_id
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-'),
            "cli.member.memory_device_id"
        );
        Ok(self.directory.join(format!("{}.jsonl", self.device_id)))
    }
    pub fn record(&self, mut item: Value) -> Result<()> {
        item["schema_version"] = SHARED_RECORD_SCHEMA_VERSION.into();
        let mut line = serde_json::to_string(&item)?;
        let original_size = line.len() + 1;
        if line.len() + 1 > self.max_bytes {
            let mut compact = item.as_object().cloned().unwrap_or_default();
            for key in ["attributes", "payload", "message"] {
                compact.remove(key);
            }
            compact.insert(
                "message".into(),
                "memory audit payload omitted because it exceeded the file limit".into(),
            );
            let attributes = item["attributes"]
                .as_object()
                .into_iter()
                .flat_map(|m| m.iter())
                .filter(|(k, _)| {
                    [
                        "memory.action",
                        "memory.doc_id",
                        "memory.scope",
                        "memory.kind",
                    ]
                    .contains(&k.as_str())
                })
                .map(|(k, v)| (k.clone(), v.clone()))
                .collect::<serde_json::Map<_, _>>();
            compact.insert("attributes".into(), attributes.into());
            compact.insert(
                "payload".into(),
                json!({"truncated":true,"original_size_bytes":original_size}),
            );
            line = serde_json::to_string(&compact)?;
        }
        if line.len() + 1 > self.max_bytes {
            line = serde_json::to_string(
                &json!({"truncated":true,"original_size_bytes":original_size}),
            )?;
        }
        if line.len() + 1 > self.max_bytes {
            return Ok(());
        }
        let path = self.path()?;
        self.writes.transaction(|writer| {
            let size = match fs::metadata(&path) {
                Ok(m) => m.len() as usize,
                Err(e) if e.kind() == std::io::ErrorKind::NotFound => 0,
                Err(e) => return Err(e.into()),
            };
            if size + line.len() < self.max_bytes {
                return writer.append_text(&path, &(line + "\n"));
            }
            let current = fs::read_to_string(&path)?;
            let mut retained = vec![line];
            let mut size = retained[0].len() + 1;
            for line in current.lines().rev() {
                if size + line.len() + 1 > self.max_bytes {
                    break;
                }
                retained.push(line.into());
                size += line.len() + 1;
            }
            retained.reverse();
            writer.write_text(&path, &(retained.join("\n") + "\n"))
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_journal_keeps_its_newest_whole_rows_within_its_bound_and_compacts_an_oversized_row() {
        let d = tempfile::tempdir().unwrap();
        let writes = SharedWrites::new(d.path().into(), None);
        let directory = d.path().join(".guildbotics/state/documents/memory_events");
        let audit = Audit {
            writes: &writes,
            directory: &directory,
            device_id: "one",
            max_bytes: 800,
        };
        assert!(!audit.path().unwrap().exists());
        for i in 0..20 {
            audit
                .record(json!({"kind":"memory","person_id":"aiko","payload":{"index":i}}))
                .unwrap();
        }
        let journal = fs::read_to_string(audit.path().unwrap()).unwrap();
        assert!(journal.len() <= 800);
        let indexes = journal
            .lines()
            .map(|line| serde_json::from_str::<Value>(line).unwrap()["payload"]["index"].clone())
            .collect::<Vec<_>>();
        assert_eq!(indexes.last().unwrap(), 19);
        assert!(indexes.len() < 20);
        // A row over the bound keeps only its identifying attributes.
        audit
            .record(json!({"payload":{"large":"x".repeat(1000)},
                "attributes":{"memory.action":"get","memory.path":"documents/team/x"}}))
            .unwrap();
        let journal = fs::read_to_string(audit.path().unwrap()).unwrap();
        let last: Value = serde_json::from_str(journal.lines().last().unwrap()).unwrap();
        assert!(last["message"].as_str().unwrap().contains("omitted"));
        assert_eq!(last["attributes"], json!({"memory.action":"get"}));
        assert_eq!(last["payload"]["truncated"], true);
        // A row that cannot fit at all leaves the journal as it was.
        let tiny = Audit {
            max_bytes: 10,
            ..audit
        };
        tiny.record(json!({"message":"x".repeat(100)})).unwrap();
        assert_eq!(fs::read_to_string(audit.path().unwrap()).unwrap(), journal);
        assert!(
            Audit {
                device_id: "../bad",
                ..audit
            }
            .record(json!({}))
            .is_err()
        );
    }
}
