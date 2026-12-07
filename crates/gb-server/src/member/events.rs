//! Domain payload assembly, above the existing shared activity store.
use gb_base::shared_writes::Writer;
use gb_observability::{activity::ActivityEvents, redaction::Redactor};
use serde_json::{Value, json};
use std::path::{Path, PathBuf};

fn text<'a>(value: &'a Value, key: &str) -> &'a str {
    value[key].as_str().unwrap_or("")
}
pub fn target_record(target: &Value) -> (Value, Value) {
    let entry = json!({"label":text(target,"label"),"title":text(target,"title").trim(),"url":text(target,"url")});
    let attributes = json!({"target.provider":text(target,"provider"),"target.kind":text(target,"kind"),
        "target.label":entry["label"],"target.url":entry["url"],"target.title":entry["title"]});
    (entry, attributes)
}
pub fn target(target: &Value, action: &str, merged: Option<bool>) -> Value {
    let (mut entry, mut attributes) = target_record(target);
    let kind = text(target, "kind");
    if let Some(merged) = merged {
        entry["merged"] = merged.into();
    }
    attributes["target.action"] = action.into();
    let mut payload = json!({"action":action});
    payload[kind] = entry;
    json!({"type":format!("{kind}.item"),"payload":payload,"attributes":attributes})
}
pub fn inspected(target: &Value, read_only: bool) -> Value {
    let (entry, mut attributes) = target_record(target);
    attributes["target.action"] = if read_only { "inspected" } else { "" }.into();
    let mut payload = json!({});
    payload[text(target, "kind")] = entry;
    json!({"type":"target.recorded","payload":payload,"attributes":attributes})
}
pub fn pr_created(result: &Value) -> Option<Value> {
    (result["created"] == true).then(|| target(&result["target"], "opened", Some(false)))
}
pub fn ticket_closed(result: &Value) -> Option<Value> {
    (result["target"]["closed"] == true).then(|| target(&result["target"], "closed", None))
}
pub fn ticket_commented(result: &Value) -> Value {
    let (entry, mut attributes) = target_record(&result["target"]);
    attributes["target.action"] = "commented".into();
    json!({"type":"ticket.comment","payload":{"action":"commented","ticket":entry,"comment":{"id":result["id"],"url":text(result,"url")}},"attributes":attributes})
}
pub fn pushed(result: &Value, provider: &str) -> Option<Value> {
    if result["pushed"] != true {
        return None;
    }
    let branch = text(result, "branch");
    Some(
        json!({"type":"repository.push","payload":{"action":"push","ref":if branch.is_empty(){String::new()}else{format!("refs/heads/{branch}")},
        "commits":result.get("commits").cloned().unwrap_or(json!([]))},"attributes":{"target.action":"push","target.provider":provider}}),
    )
}
pub fn completed(run_id: &str, attempt: u64, recovered: bool, status: &str) -> Value {
    json!({"type":"workflow.completed","attributes":{"workflow.completion":"recorded"},"payload":{"run_id":run_id,"attempt":attempt,"recovered":recovered,"status":status}})
}
pub fn completion_missing(run_id: &str, attempt: u64, max_attempts: u64, error: &str) -> Value {
    json!({"type":"workflow.completion_missing","attributes":{"workflow.completion":"missing"},"payload":{"run_id":run_id,"attempt":attempt,"max_attempts":max_attempts,"error":error}})
}
pub fn rate_limited(
    run_id: &str,
    subject_id: &str,
    source_event_id: &str,
    retry_after_at: &str,
    retry_after_text: &str,
) -> Value {
    json!({"type":"workflow.rate_limited","attributes":{"error.category":"rate_limited","rate_limit.retry_after_at":retry_after_at,"rate_limit.retry_after_text":retry_after_text},
        "payload":{"category":"rate_limited","retry_after_at":retry_after_at,"retry_after_text":retry_after_text,"run_id":run_id,"subject_id":subject_id,"source_event_id":source_event_id}})
}
/// Correlation is explicit and cannot be exchanged by concurrent invocations.
pub fn record(
    workspace: &Path,
    writer: &mut Writer<'_>,
    event: Value,
    correlation: &Value,
    redactor: &Redactor,
) -> anyhow::Result<Option<PathBuf>> {
    let mut result = correlation.as_object().cloned().unwrap_or_default();
    let mut attributes = result
        .remove("attributes")
        .and_then(|v| v.as_object().cloned())
        .unwrap_or_default();
    if let Some(extra) = event["attributes"].as_object() {
        attributes.extend(
            extra
                .iter()
                .filter(|(_, v)| {
                    !v.is_null()
                        && *v != false
                        && v.as_f64() != Some(0.0)
                        && *v != ""
                        && v.as_array().is_none_or(|a| !a.is_empty())
                        && v.as_object().is_none_or(|o| !o.is_empty())
                })
                .map(|(k, v)| (k.clone(), v.clone())),
        );
    }
    if let Some(event) = event.as_object() {
        result.extend(event.clone());
    }
    if result.get("source").is_none_or(|v| v == "") {
        result.insert(
            "source".into(),
            attributes
                .get("target.provider")
                .cloned()
                .unwrap_or("".into()),
        );
    }
    result.insert("attributes".into(), attributes.into());
    result.insert("kind".into(), "event".into());
    result
        .entry("timestamp")
        .or_insert_with(|| chrono::Utc::now().to_rfc3339().into());
    let shared = if gb_observability::activity::is_domain_activity_event(
        result["type"].as_str().unwrap_or(""),
    ) {
        Some(ActivityEvents::open(workspace).record(
            writer,
            &Value::Object(result.clone()),
            redactor,
        )?)
    } else {
        None
    };
    let local = redactor.local(result.into());
    gb_observability::Diagnostics::open(workspace).record(local.as_object().unwrap().clone());
    Ok(shared)
}
