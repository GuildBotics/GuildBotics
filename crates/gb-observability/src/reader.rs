//! Reading the index and command transcripts written by either host.

use crate::diagnostics::{Diagnostics, read_records, safe_id};
use crate::runs::RunStore;
use serde_json::{Map, Value, json};
use std::collections::{BTreeMap, BTreeSet};

fn text<'a>(value: &'a Value, key: &str) -> &'a str {
    value[key].as_str().unwrap_or("")
}

fn stamp(value: &Value) -> (i64, String) {
    let s = text(value, "timestamp");
    (
        chrono::DateTime::parse_from_rfc3339(s)
            .map(|d| d.timestamp_micros())
            .or_else(|_| {
                chrono::NaiveDateTime::parse_from_str(s, "%Y-%m-%dT%H:%M:%S%.f")
                    .or_else(|_| chrono::NaiveDateTime::parse_from_str(s, "%Y-%m-%d %H:%M:%S%.f"))
                    .map(|d| d.and_utc().timestamp_micros())
            })
            .unwrap_or(0),
        s.into(),
    )
}

/// Selects traces and how much of the diagnostics store is searched.
pub struct TraceSearch<'a> {
    pub source: Option<&'a str>,
    pub person: Option<&'a str>,
    pub command: Option<&'a str>,
    pub query: Option<&'a str>,
    pub attr_key: Option<&'a str>,
    pub attr_value: Option<&'a str>,
    pub include_assistant: bool,
    /// Prioritize live runs and label unfinished runs from older instances as interrupted.
    pub prefer_running_in: Option<&'a str>,
    pub include_system: bool,
    pub search_transcripts: bool,
    pub limit: usize,
}

impl Diagnostics {
    /// Only local work declarations enrich the shared activity timeline.
    pub fn activity_targets(&self) -> std::io::Result<Vec<Value>> {
        Ok(self
            .indexed()
            .unwrap_or_default()
            .into_iter()
            .filter(|r| r.get("type").and_then(Value::as_str) == Some("target.recorded"))
            .collect())
    }

    pub fn transcript_exists(&self, id: &str) -> bool {
        self.sessions
            .join(format!("{}.jsonl", crate::diagnostics::safe_id(id)))
            .is_file()
    }
    fn run_store(&self) -> Option<RunStore> {
        let workspace = self
            .index
            .parent()
            .and_then(|p| p.parent())
            .and_then(|p| p.parent())
            .and_then(|p| p.parent())?;
        Some(RunStore::open(workspace))
    }

    fn completion_summaries(&self) -> BTreeMap<(String, String), String> {
        self.run_store()
            .and_then(|runs| runs.summaries_by_subject().ok())
            .unwrap_or_default()
    }
    fn indexed(&self) -> std::io::Result<Vec<Value>> {
        let mut records = read_records(&self.index)?;
        let start = records
            .len()
            .saturating_sub(crate::diagnostics::INDEX_RETAINED);
        Ok(records.drain(start..).map(Value::Object).collect())
    }

    /// Execution summaries use the index, never transcript I/O as searchable text.
    pub fn traces(
        &self,
        source: Option<&str>,
        person: Option<&str>,
        query: Option<&str>,
        attr_key: Option<&str>,
        attr_value: Option<&str>,
        limit: usize,
    ) -> std::io::Result<Value> {
        self.search_traces(TraceSearch {
            source,
            person,
            command: None,
            query,
            attr_key,
            attr_value,
            limit,
            include_assistant: true,
            prefer_running_in: None,
            include_system: true,
            search_transcripts: false,
        })
    }

    pub fn search_traces(&self, search: TraceSearch<'_>) -> std::io::Result<Value> {
        self.search_traces_formatted(search, &english_trigger)
    }

    pub fn search_traces_formatted(
        &self,
        search: TraceSearch<'_>,
        trigger: &dyn Fn(&str) -> String,
    ) -> std::io::Result<Value> {
        let TraceSearch {
            source,
            person,
            command,
            query,
            attr_key,
            attr_value,
            limit,
            include_assistant,
            prefer_running_in,
            include_system,
            search_transcripts,
        } = search;
        let mut groups: BTreeMap<String, Vec<Value>> = BTreeMap::new();
        let indexed = self.indexed()?;
        for record in &indexed {
            let id = text(record, "trace_id").to_owned();
            if !id.is_empty() {
                groups.entry(id).or_default().push(record.clone());
            }
        }
        let mut summaries = Vec::new();
        let completions = std::cell::OnceCell::new();
        for (id, records) in groups {
            let mut summary = summary(&id, &records, trigger, |attrs, person| {
                completed_title(
                    completions.get_or_init(|| self.completion_summaries()),
                    attrs,
                    person,
                )
            });
            if source.is_some_and(|s| !s.is_empty() && text(&summary, "source") != s)
                || person.is_some_and(|s| !s.is_empty() && text(&summary, "person_id") != s)
                || command.is_some_and(|name| text(&summary, "command") != name)
            {
                continue;
            }
            if let (Some(k), Some(v)) = (
                attr_key.filter(|s| !s.is_empty()),
                attr_value.filter(|s| !s.is_empty()),
            ) && summary["attributes"].get(k).map(display).as_deref() != Some(v)
            {
                continue;
            }
            if !include_assistant
                && ["author:", "troubleshoot:"]
                    .iter()
                    .any(|prefix| text(&summary, "command").starts_with(prefix))
            {
                continue;
            }
            if !matches_query(&summary, &records, query) {
                let found = if search_transcripts {
                    let path = self.sessions.join(format!("{}.jsonl", safe_id(&id)));
                    let query = query.unwrap_or_default().to_lowercase();
                    read_records(&path)?.into_iter().any(|record| {
                        ["message", "type", "span"].iter().any(|key| {
                            record
                                .get(*key)
                                .and_then(Value::as_str)
                                .is_some_and(|value| value.to_lowercase().contains(&query))
                        }) || ["payload", "attributes"].iter().any(|key| {
                            record
                                .get(*key)
                                .filter(|value| !value.is_null() && **value != json!({}))
                                .is_some_and(|value| {
                                    value.to_string().to_lowercase().contains(&query)
                                })
                        })
                    })
                } else {
                    false
                };
                if !found {
                    continue;
                }
            }
            if let Some(instance) = prefer_running_in
                && summary["status"] == "running"
                && summary["attributes"]["server.instance_id"] != instance
            {
                summary["status"] = "interrupted".into();
            }
            summaries.push(summary);
        }
        if include_system
            && source.is_none()
            && person.is_none()
            && command.is_none()
            && attr_key.is_none()
        {
            summaries.extend(system_summaries(&indexed, false).into_iter().filter(|s| {
                let id = text(s, "trace_id").strip_prefix("system:").unwrap_or("");
                let records: Vec<_> = indexed
                    .iter()
                    .filter(|r| {
                        r["attributes"]["system_session_id"] == id
                            && matches!(text(r, "type"), "system.started" | "system.finished")
                    })
                    .cloned()
                    .collect();
                matches_query(s, &records, query)
            }));
        }
        summaries.sort_by_key(|s| {
            std::cmp::Reverse((
                prefer_running_in.is_some() && s["status"] == "running",
                stamp(&json!({"timestamp":s["started_at"]})),
            ))
        });
        summaries.truncate(limit);
        if let Some(runs) = self.run_store() {
            for summary in &mut summaries {
                add_runner(&runs, summary);
            }
        }
        Ok(json!({"traces":summaries}))
    }

    /// The newest system session is stored on disk and can be read offline.
    pub fn latest_system_records(&self, limit: usize) -> std::io::Result<Value> {
        let indexed = self.indexed()?;
        let id = indexed.iter().rev().find_map(|record| {
            (text(record, "type") == "system.started")
                .then(|| record["attributes"]["system_session_id"].as_str())
                .flatten()
        });
        let Some(id) = id else {
            return Ok(json!({"trace_id":"", "records":[]}));
        };
        let mut records: Vec<_> =
            read_records(&self.sessions.join(format!("{}.jsonl", safe_id(id))))?
                .into_iter()
                .map(Value::Object)
                .collect();
        records.sort_by_key(stamp);
        let start = records.len().saturating_sub(limit);
        Ok(json!({
            "trace_id": format!("system:{id}"),
            "records": records.drain(start..).map(|r| record(&r)).collect::<Vec<_>>(),
        }))
    }

    pub fn trace_detail(&self, id: &str) -> std::io::Result<Value> {
        self.trace_detail_formatted(id, &english_trigger)
    }

    pub fn trace_detail_formatted(
        &self,
        id: &str,
        trigger: &dyn Fn(&str) -> String,
    ) -> std::io::Result<Value> {
        let path = self.sessions.join(format!(
            "{}.jsonl",
            safe_id(id.strip_prefix("system:").unwrap_or(id))
        ));
        let mut summary = if id.starts_with("system:") {
            system_summaries(&self.indexed()?, true)
                .into_iter()
                .find(|s| s["trace_id"] == id)
                .unwrap_or(Value::Null)
        } else {
            let indexed: Vec<_> = self
                .indexed()?
                .into_iter()
                .filter(|r| text(r, "trace_id") == id)
                .collect();
            if indexed.is_empty() {
                Value::Null
            } else {
                summary(id, &indexed, trigger, |attrs, person| {
                    completed_title(&self.completion_summaries(), attrs, person)
                })
            }
        };
        if let Some(runs) = self.run_store() {
            add_runner(&runs, &mut summary);
        }
        let mut records: Vec<Value> = read_records(&path)?
            .into_iter()
            .map(Value::Object)
            .collect();
        records.sort_by_key(stamp);
        let mut records = crate::streams::collapse(records);
        if let Some(workspace) = self.index.ancestors().nth(4) {
            let mut audit = Vec::new();
            for path in crate::activity::children(
                &workspace.join(".guildbotics/state/documents/memory_events"),
            )? {
                if path.extension().is_some_and(|e| e == "jsonl") {
                    audit.extend(
                        read_records(&path)?
                            .into_iter()
                            .map(Value::Object)
                            .filter(|r| text(r, "trace_id") == id),
                    );
                }
            }
            audit.reverse();
            audit.sort_by_key(|r| std::cmp::Reverse(stamp(r)));
            audit.truncate(1000);
            records.extend(audit);
        }
        records.sort_by_key(stamp);
        Ok(
            json!({"trace_id":id,"summary":summary,"records":records.iter().map(record).collect::<Vec<_>>(),"transcript_available":path.is_file()}),
        )
    }
}

fn add_runner(runs: &RunStore, summary: &mut Value) {
    let id = text(summary, "trace_id");
    if !id.is_empty()
        && !id.starts_with("system:")
        && let Ok(Some(run)) = runs.read(id)
        && let Some(runner) = run.runner()
    {
        summary["runner"] = runner.into();
    }
}

fn display(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        Value::Bool(true) => "True".into(),
        Value::Bool(false) => "False".into(),
        Value::Null => "None".into(),
        _ => v.to_string(),
    }
}

fn summary(
    id: &str,
    records: &[Value],
    trigger: &dyn Fn(&str) -> String,
    completion: impl FnOnce(&Map<String, Value>, &str) -> String,
) -> Value {
    let mut result = json!({"trace_id":id,"source":"","person_id":"","command":"","workflow":"","title":"",
        "started_at":"","updated_at":"","status":"info","event_count":0,"log_count":0,"error_count":0,"span_count":0,"attributes":{}});
    if id.starts_with("system:") {
        result["source"] = "system".into();
        result["command"] = "Global / system".into();
    }
    let mut status = crate::TraceStatus::default();
    let mut spans = BTreeSet::new();
    let mut sorted: Vec<_> = records.iter().collect();
    sorted.sort_by_key(|r| stamp(r));
    for r in &sorted {
        status.add(r);
        let timestamp = text(r, "timestamp");
        if !timestamp.is_empty() {
            if result["started_at"] == "" {
                result["started_at"] = timestamp.into();
            }
            result["updated_at"] = timestamp.into();
        }
        for key in ["source", "person_id", "command", "workflow"] {
            if result[key] == "" && r[key].is_string() {
                result[key] = r[key].clone();
            }
        }
        if !text(r, "span_id").is_empty() {
            spans.insert(text(r, "span_id"));
        }
        let event = text(r, "type");
        let error = event.ends_with(".failed");
        match text(r, "kind") {
            "event" => {
                increment(&mut result, "event_count");
                if error {
                    increment(&mut result, "error_count");
                }
                if event.ends_with(".finished") || error {
                    for key in ["event_count", "log_count", "error_count", "span_count"] {
                        if r["payload"][key].is_u64() {
                            result[key] = r["payload"][key].clone();
                        }
                    }
                }
            }
            "log" => {
                increment(&mut result, "log_count");
                if ["ERROR", "CRITICAL"].contains(&text(r, "level").to_uppercase().as_str()) {
                    increment(&mut result, "error_count");
                }
            }
            _ => {}
        }
    }
    result["status"] = status.resolve().into();
    result["span_count"] = result["span_count"]
        .as_u64()
        .unwrap_or(0)
        .max(spans.len() as u64)
        .into();
    let ordered: Vec<_> = sorted.into_iter().cloned().collect();
    result["attributes"] = crate::first_seen_attributes(&ordered).into();
    let title = crate::resolve_trace_title(
        &ordered,
        result["attributes"].as_object().unwrap(),
        text(&result, "command"),
        text(&result, "workflow"),
        id,
        || {
            completion(
                result["attributes"].as_object().unwrap(),
                text(&result, "person_id"),
            )
        },
        trigger,
    );
    result["title"] = title.into();
    result
}

fn matches_query(summary: &Value, records: &[Value], query: Option<&str>) -> bool {
    let Some(q) = query.filter(|s| !s.is_empty()) else {
        return true;
    };
    let mut searchable = ["trace_id", "source", "person_id", "command", "workflow"]
        .iter()
        .map(|k| text(summary, k).to_owned())
        .collect::<Vec<_>>();
    searchable.push(summary["attributes"].to_string());
    for r in records {
        match text(r, "kind") {
            "event" => searchable.push(text(r, "type").into()),
            "log" => searchable.push(text(r, "message").into()),
            "memory" => searchable.push(format!("{} {}", text(r, "type"), r["payload"])),
            _ => {}
        }
    }
    searchable
        .join(" ")
        .to_lowercase()
        .contains(&q.to_lowercase())
}

fn system_summaries(indexed: &[Value], include_latest: bool) -> Vec<Value> {
    let mut groups: BTreeMap<String, Vec<Value>> = BTreeMap::new();
    let mut order = Vec::new();
    for r in indexed {
        if !matches!(text(r, "type"), "system.started" | "system.finished") {
            continue;
        }
        let Some(id) = r["attributes"]["system_session_id"]
            .as_str()
            .filter(|s| !s.is_empty())
        else {
            continue;
        };
        if !groups.contains_key(id) {
            order.push(id.to_string());
        }
        groups.entry(id.into()).or_default().push(r.clone());
    }
    let latest = order.last();
    groups
        .into_iter()
        .filter_map(|(id, records)| {
            if Some(&id) == latest && !include_latest {
                return None;
            }
            let mut s = summary(
                &format!("system:{id}"),
                &records,
                &english_trigger,
                |_, _| String::new(),
            );
            if Some(&id) != latest && !records.iter().any(|r| r["type"] == "system.finished") {
                s["status"] = "interrupted".into();
            }
            Some(s)
        })
        .collect()
}

fn completed_title(
    summaries: &BTreeMap<(String, String), String>,
    attrs: &Map<String, Value>,
    person: &str,
) -> String {
    let attr = |key| attrs.get(key).and_then(Value::as_str).unwrap_or("");
    let provider = attr("chat.provider").trim();
    let subject = if provider.is_empty() {
        attr("target.url").to_string()
    } else {
        format!(
            "{provider}:{}:{}:{}",
            attr("chat.channel"),
            attr("chat.thread"),
            attr("event_id")
        )
    };
    summaries
        .get(&(subject, person.into()))
        .cloned()
        .unwrap_or_default()
}

fn increment(result: &mut Value, key: &str) {
    result[key] = (result[key].as_u64().unwrap_or(0) + 1).into();
}

fn record(raw: &Value) -> Value {
    let mut result = Map::new();
    for key in [
        "kind",
        "timestamp",
        "span",
        "source",
        "person_id",
        "command",
        "workflow",
        "type",
        "level",
        "message",
    ] {
        result.insert(key.into(), text(raw, key).into());
    }
    for key in ["trace_id", "span_id", "parent_id", "call_id"] {
        result.insert(key.into(), raw.get(key).cloned().unwrap_or(Value::Null));
    }
    for key in ["attributes", "payload"] {
        result.insert(
            key.into(),
            raw.get(key)
                .filter(|v| v.is_object())
                .cloned()
                .unwrap_or(json!({})),
        );
    }
    result.insert(
        "presentation".into(),
        crate::presentations::presentation(raw),
    );
    result.into()
}

fn english_trigger(provider: &str) -> String {
    let provider = provider
        .chars()
        .enumerate()
        .map(|(i, c)| {
            if i == 0 {
                c.to_uppercase().collect::<String>()
            } else {
                c.to_lowercase().collect()
            }
        })
        .collect::<String>();
    format!("{provider} thread")
}

#[cfg(test)]
mod activity_window_tests {
    use super::*;

    #[test]
    fn shared_activity_survives_missing_or_unreadable_local_diagnostics() {
        let root = tempfile::tempdir().unwrap();
        let store = Diagnostics::open(root.path());
        assert!(store.activity_targets().unwrap().is_empty());
        std::fs::create_dir_all(&store.index).unwrap();
        assert!(store.activity_targets().unwrap().is_empty());
        std::fs::remove_dir(&store.index).unwrap();
        std::fs::write(&store.index, "{\"type\":\"log\"}\n").unwrap();
        assert!(store.activity_targets().unwrap().is_empty());
    }

    #[test]
    fn activity_targets_use_the_same_bounded_window_as_the_frozen_reader() {
        let root = tempfile::tempdir().unwrap();
        let store = Diagnostics::open(root.path());
        std::fs::create_dir_all(store.index.parent().unwrap()).unwrap();
        let mut lines = String::from("{\"type\":\"target.recorded\",\"trace_id\":\"expired\"}\n");
        for _ in 0..crate::diagnostics::INDEX_RETAINED - 1 {
            lines.push_str("{\"type\":\"log\"}\n");
        }
        lines.push_str("{\"type\":\"target.recorded\",\"trace_id\":\"retained\"}\n");
        std::fs::write(&store.index, lines).unwrap();
        let targets = store.activity_targets().unwrap();
        assert_eq!(targets.len(), 1);
        assert_eq!(targets[0]["trace_id"], "retained");
    }
}
