//! Activity sessions are shared lifecycles, enriched by their fact records.
use chrono::{DateTime, Datelike, FixedOffset, Timelike};
use serde_json::{Value, json};

pub fn lifecycle_from_run(r: &crate::runs::RunRecord) -> Value {
    json!({"trace_id":r.run_id,"person_id":r.member_id,"source":r.source,"command":r.work_kind,"status":r.status,"started_at":r.started_at,"ended_at":r.finished_at.as_deref().unwrap_or(""),"attributes":r.attributes,"summary":if r.result.is_some(){r.safe_summary.as_str()}else{""},"has_evidence":r.result.is_some()||!r.provider_evidence.is_empty()})
}
pub fn lifecycle_from_session(r: &Value) -> Value {
    let mut lifecycle = json!({"trace_id":text(r,"trace_id"),"person_id":text(r,"person_id"),"source":"interactive","command":text(r,"command"),"status":text(r,"status"),"started_at":text(r,"started_at"),"ended_at":text(r,"last_seen_at"),"attributes":r.get("attributes").filter(|v|v.is_object()).cloned().unwrap_or(json!({})),"summary":"","has_evidence":true});
    if let Some(targets) = r.get("targets").filter(|v| v.is_array()) {
        lifecycle["targets"] = targets.clone();
    }
    lifecycle
}

fn text<'a>(v: &'a Value, key: &str) -> &'a str {
    v[key].as_str().unwrap_or("")
}
fn first(values: &[&Value]) -> String {
    values
        .iter()
        .find_map(|v| v.as_str().filter(|s| !s.is_empty()))
        .unwrap_or("")
        .into()
}
fn time(v: &Value, key: &str) -> Option<DateTime<FixedOffset>> {
    parse_timestamp(text(v, key))
}
pub fn parse_timestamp(value: &str) -> Option<DateTime<FixedOffset>> {
    DateTime::parse_from_rfc3339(value)
        .ok()
        .or_else(|| {
            chrono::NaiveDateTime::parse_from_str(&value.replace(' ', "T"), "%Y-%m-%dT%H:%M:%S%.f")
                .ok()
                .map(|v| v.and_utc().fixed_offset())
        })
        .or_else(|| {
            chrono::NaiveDate::parse_from_str(value, "%Y-%m-%d")
                .ok()
                .map(|v| v.and_hms_opt(0, 0, 0).unwrap().and_utc().fixed_offset())
        })
        .filter(|v| v.nanosecond() < 1_000_000_000 && (1..=9999).contains(&v.year()))
        .map(|v| v.with_nanosecond(v.nanosecond() / 1000 * 1000).unwrap())
}
pub fn iso_timestamp(value: DateTime<FixedOffset>) -> String {
    let mut result = value.format("%Y-%m-%dT%H:%M:%S").to_string();
    let micros = value.timestamp_subsec_micros();
    if micros != 0 {
        result.push_str(&format!(".{micros:06}"));
    }
    result.push_str(&value.format("%:z").to_string());
    result
}
fn link(kind: &str, label: String, url: String, timestamp: &str) -> Value {
    json!({"kind":kind,"label":label,"url":url,"timestamp":timestamp})
}
pub fn dedupe(links: Vec<Value>) -> Vec<Value> {
    let mut result: Vec<Value> = vec![];
    let specific = |v: &Value| matches!(text(v, "kind"), "ticket" | "pull_request" | "commit");
    let key = |v: &Value| {
        if text(v, "url").is_empty() {
            format!("{}:label:{}", text(v, "kind"), text(v, "label"))
        } else {
            text(v, "url").into()
        }
    };
    for item in links {
        if let Some(existing) = result.iter_mut().find(|v| key(v) == key(&item)) {
            if !specific(existing) && specific(&item) {
                *existing = item;
            }
        } else {
            result.push(item);
        }
    }
    result
}
fn attribute_links(a: &Value, stamp: &str) -> Vec<Value> {
    let url = text(a, "target.url");
    let label = text(a, "target.label");
    if url.is_empty() && label.is_empty() {
        return vec![];
    }
    let kind = match text(a, "target.kind") {
        "ticket" => "ticket",
        "pull_request" => "pull_request",
        _ => "external",
    };
    let label = if label.is_empty() {
        url.into()
    } else {
        crate::target_reference_label(text(a, "target.kind"), label)
    };
    vec![link(kind, label, url.into(), stamp)]
}
pub fn links(record: &Value) -> Vec<Value> {
    let a = &record["attributes"];
    if crate::is_read_only_action(a) {
        return vec![];
    }
    let p = &record["payload"];
    let stamp = text(record, "timestamp");
    let mut result = attribute_links(a, stamp);
    let sources: Vec<_> = p["source"]
        .as_array()
        .into_iter()
        .flatten()
        .filter(|v| v.is_object())
        .collect();
    for source in &sources {
        let url = text(source, "url");
        if !url.is_empty() {
            let title = if sources.len() == 1 {
                text(p, "title")
            } else {
                ""
            };
            result.push(link(
                "external",
                if title.is_empty() {
                    url.into()
                } else {
                    title.into()
                },
                url.into(),
                stamp,
            ));
        }
    }
    let label = first(&[&p["title"], &a["memory.doc_id"], &a["memory.path"]]);
    if !label.is_empty() {
        let mut query = url::form_urlencoded::Serializer::new(String::new());
        for (key, value) in [
            ("tab", "memory"),
            ("doc_id", text(a, "memory.doc_id")),
            ("memory_trace_id", text(record, "trace_id")),
            ("timestamp", stamp),
            ("action", text(a, "memory.action")),
            ("person_id", text(record, "person_id")),
        ] {
            if !value.is_empty() {
                query.append_pair(key, value);
            }
        }
        result.push(link(
            "doc",
            label,
            format!("/diagnostics?{}", query.finish()),
            stamp,
        ));
    }
    for c in p["commits"]
        .as_array()
        .into_iter()
        .flatten()
        .filter(|v| v.is_object())
    {
        let url = first(&[&c["url"], &c["html_url"]]);
        let sha = first(&[&c["id"], &c["sha"]]);
        if url.is_empty() && sha.is_empty() {
            continue;
        }
        let message = text(c, "message").trim().lines().next().unwrap_or("");
        let label = if !message.is_empty() {
            message.into()
        } else if !sha.is_empty() {
            sha.chars().take(7).collect()
        } else {
            url.clone()
        };
        result.push(link("commit", label, url, stamp));
    }
    dedupe(result)
}

pub fn sessions(
    members: Vec<Value>,
    lifecycles: Vec<Value>,
    mut records: Vec<Value>,
    detail: impl Fn(&str) -> bool,
    sentence: impl Fn(&str, &[(&str, &str)]) -> String,
) -> Vec<Value> {
    records.sort_by_key(|r| time(r, "timestamp"));
    sessions_of(&agents(members), lifecycles, &records, detail, &sentence)
}

fn agents(members: Vec<Value>) -> Vec<Value> {
    members
        .into_iter()
        .filter(|m| m["person_type"] != "human")
        .collect()
}

/// `records` are in timestamp order.
fn sessions_of(
    members: &[Value],
    lifecycles: Vec<Value>,
    records: &[Value],
    detail: impl Fn(&str) -> bool,
    sentence: &impl Fn(&str, &[(&str, &str)]) -> String,
) -> Vec<Value> {
    let admitted = |person: &str| members.iter().any(|m| text(m, "person_id") == person);
    // Each lifecycle's facts, found once rather than by a scan per lifecycle.
    let mut by_trace: std::collections::HashMap<&str, Vec<&Value>> =
        std::collections::HashMap::new();
    for r in records {
        if let Some(id) = r["trace_id"].as_str() {
            by_trace.entry(id).or_default().push(r);
        }
    }
    let mut sessions = vec![];
    for lifecycle in lifecycles {
        let id = text(&lifecycle, "trace_id");
        if id.is_empty()
            || !admitted(text(&lifecycle, "person_id"))
            || lifecycle["source"] == "manual"
        {
            continue;
        }
        let Some(start) = time(&lifecycle, "started_at") else {
            continue;
        };
        let facts: Vec<Value> = by_trace
            .get(id)
            .into_iter()
            .flatten()
            .map(|r| (*r).clone())
            .collect();
        let end = time(&lifecycle, "ended_at").unwrap_or_else(|| {
            facts
                .iter()
                .filter_map(|r| time(r, "timestamp"))
                .fold(start, std::cmp::max)
        });
        let mut described = vec![json!({"attributes":lifecycle["attributes"]})];
        described.extend(facts.clone());
        let attrs = crate::first_seen_attributes(&described);
        let worked: Vec<_> = described
            .iter()
            .filter(|r| !crate::is_read_only_action(&r["attributes"]))
            .cloned()
            .collect();
        let mut session_links =
            attribute_links(&Value::Object(crate::first_seen_attributes(&worked)), "");
        session_links.extend(worked.iter().flat_map(links));
        for target in lifecycle["targets"].as_array().into_iter().flatten() {
            session_links.extend(attribute_links(target, ""));
        }
        let session_links = dedupe(session_links);
        let mut status = crate::TraceStatus::default();
        status.observe(text(&lifecycle, "status"));
        for r in &facts {
            status.add(r);
        }
        let interactive = lifecycle["source"] == "interactive";
        if !interactive
            && matches!(status.resolve(), "success" | "running" | "info")
            && !facts.iter().any(|r| r["type"] == "workflow.rate_limited")
            && lifecycle["has_evidence"] != true
            && session_links.is_empty()
            && ![
                "target.label",
                "target.url",
                "target.kind",
                "memory.doc_id",
                "memory.path",
                "memory.title",
                "memory.action",
            ]
            .iter()
            .any(|k| {
                attrs
                    .get(*k)
                    .is_some_and(|v| !v.is_null() && !v.as_str().unwrap_or("").trim().is_empty())
            })
            && !facts.iter().any(|r| r["kind"] == "memory")
        {
            continue;
        }
        let title = crate::resolve_trace_title(
            &facts,
            &attrs,
            text(&lifecycle, "command"),
            "",
            id,
            || text(&lifecycle, "summary").into(),
            |provider| {
                sentence(
                    "observability.trace_title.chat_trigger",
                    &[(
                        "provider",
                        match provider {
                            "slack" => "Slack",
                            "local" => "Local",
                            "branvil" => "GuildBotics",
                            p => p,
                        },
                    )],
                )
            },
        );
        let segments = segments(&facts, start, end, status.resolve());
        // Python's datetime year range fits in an i64 count of microseconds.
        let duration = (end - start)
            .num_microseconds()
            .expect("bounded datetime range");
        let mut session = json!({"trace_id":id,"person_id":lifecycle["person_id"],"source":lifecycle["source"],"command":lifecycle["command"],"workflow":"","title":title,"mode":if interactive {"interactive"} else {"workflow"},"status":status.resolve(),"started_at":iso_timestamp(start),"ended_at":iso_timestamp(end),"duration_seconds":(duration as f64/1_000_000.0).max(0.0),"links":session_links,"detail_available":detail(id)});
        if let Some(runner) = attrs.get("runner").and_then(Value::as_str) {
            session["runner"] = runner.into();
        }
        sessions.push(session);
        let session = sessions.last_mut().expect("just pushed");
        // Only a resumed run has more than one stretch to tell apart.
        if segments.len() > 1 {
            session["segments"] = segments.into();
        }
        if let Some(outcome) = lifecycle.get("outcome") {
            session["outcome"] = outcome.clone();
        }
    }
    sessions.sort_by_key(|r| time(r, "started_at"));
    sessions
}

/// The stretches a lifecycle actually ran: a run resumed under the same
/// record stood still from each `stopped_at` until its resumption.
fn segments(
    facts: &[Value],
    start: DateTime<FixedOffset>,
    end: DateTime<FixedOffset>,
    status: &str,
) -> Vec<Value> {
    let mut result = vec![];
    let mut from = start;
    for fact in facts
        .iter()
        .filter(|r| r["type"] == crate::runs::RESUMED_EVENT)
    {
        let p = &fact["payload"];
        let (Some(stopped), Some(resumed)) = (time(p, "stopped_at"), time(fact, "timestamp"))
        else {
            continue;
        };
        if stopped < from || resumed < stopped || resumed > end {
            continue;
        }
        result.push(json!({"started_at":iso_timestamp(from),"ended_at":iso_timestamp(stopped),"status":p["stopped_status"]}));
        from = resumed;
    }
    result.push(
        json!({"started_at":iso_timestamp(from),"ended_at":iso_timestamp(end),"status":status}),
    );
    result
}
