//! Current member status derived from the shared run journal.
use crate::api::{ApiError, Shared};
use axum::{
    extract::State,
    http::{HeaderMap, StatusCode},
    response::{IntoResponse, Response},
};
use chrono::{DateTime, Duration, Utc};
use gb_observability::{
    activity::ActivityEvents,
    runs::{RunState, RunStore},
    timeline::parse_timestamp,
};
use serde_json::{Value, json};
use std::{collections::BTreeMap, path::Path};

pub(crate) async fn read(State(api): State<Shared>, headers: HeaderMap) -> Response {
    let workspace = match crate::workspace::for_request(&api, &headers).await {
        Ok(Some(workspace)) => workspace,
        Ok(None) => {
            return ApiError::new(StatusCode::BAD_REQUEST, "config_not_found", &headers)
                .into_response();
        }
        Err(refused) => return refused,
    };
    let selected = api.selected();
    let runtime = if selected.workspace.as_ref() == Some(&workspace) {
        selected.service.view().await
    } else {
        Value::Null
    };
    let result = tokio::task::spawn_blocking(move || observed_rate_limits(&workspace, Utc::now()))
        .await
        .map_err(anyhow::Error::from)
        .and_then(|result| result);
    crate::screens::answer(
        result.map(|rate_limits| json!({
            "active_works": runtime["active_works"].as_array().cloned().unwrap_or_default(),
            "member_routines": runtime["scheduler"]["member_routines"].as_array().cloned().unwrap_or_default(),
            "rate_limits": rate_limits,
        })),
        &headers,
    )
}

fn observed_rate_limits(workspace: &Path, now: DateTime<Utc>) -> anyhow::Result<Value> {
    let start = now - Duration::days(1);
    let mut limits = BTreeMap::new();
    for event in ActivityEvents::open(workspace).list_between(start, now)? {
        if event["kind"] != "workflow.rate_limited" {
            continue;
        }
        let Some(person) = event["member_id"].as_str() else {
            continue;
        };
        let rate = |field: &str| {
            event["attributes"][format!("rate_limit.{field}")]
                .as_str()
                .filter(|value| !value.is_empty())
                .or_else(|| event["payload"][field].as_str())
                .unwrap_or_default()
        };
        let (Some(at), Some(retry)) = (
            event["occurred_at"].as_str().and_then(parse_timestamp),
            parse_timestamp(rate("retry_after_at")),
        ) else {
            continue;
        };
        if retry <= now {
            continue;
        }
        let current = limits
            .entry(person.to_owned())
            .or_insert((at, retry, Value::Null));
        if retry >= current.1 {
            *current = (
                at,
                retry,
                json!({
                    "retry_after_at": rate("retry_after_at"),
                    "retry_after_text": rate("retry_after_text"),
                }),
            );
        }
    }
    if !limits.is_empty() {
        for run in RunStore::open(workspace).records_between(start, now)? {
            if run.source != "manual"
                && run.status == RunState::Succeeded
                && let Some((limited_at, _, _)) = limits.get(&run.member_id)
                && parse_timestamp(&run.started_at).is_some_and(|at| at > *limited_at)
            {
                limits.remove(&run.member_id);
            }
        }
    }
    Ok(json!(
        limits
            .into_iter()
            .map(|(person, (_, _, rate))| (person, rate))
            .collect::<BTreeMap<_, _>>()
    ))
}
