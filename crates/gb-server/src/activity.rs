//! Shared activity, with only transcript availability tied to this device.
use crate::api::{ApiError, Shared};
use axum::{
    extract::Query,
    http::{HeaderMap, StatusCode},
    response::{IntoResponse, Response},
};
use chrono::{DateTime, FixedOffset, Utc};
use gb_observability::timeline::parse_timestamp;
use gb_observability::{
    Diagnostics,
    activity::ActivityEvents,
    interactive::InteractiveSessions,
    runs::{RunRecord, RunStore},
};
use serde::Deserialize;
use serde_json::{Value, json};
use std::path::Path;
fn text<'a>(v: &'a Value, key: &str) -> &'a str {
    v[key].as_str().unwrap_or("")
}
fn parsed(s: &str) -> Option<DateTime<Utc>> {
    parse_timestamp(s).map(|v| v.to_utc())
}
#[derive(Default, Deserialize)]
pub(crate) struct Window {
    start: Option<String>,
    end: Option<String>,
}
pub(crate) struct ParsedWindow {
    pub(crate) start: DateTime<FixedOffset>,
    pub(crate) end: DateTime<FixedOffset>,
}
fn window(q: &Window, headers: &HeaderMap) -> Result<ParsedWindow, ApiError> {
    let end = q
        .end
        .as_deref()
        .and_then(parse_timestamp)
        .unwrap_or_else(|| parse_timestamp(&Utc::now().to_rfc3339()).unwrap());
    let start = q
        .start
        .as_deref()
        .and_then(parse_timestamp)
        .unwrap_or(end - chrono::Duration::days(7));
    if start > end {
        return Err(ApiError::new(
            StatusCode::BAD_REQUEST,
            "invalid_ticket_timeline_range",
            headers,
        )
        .context(
            json!({"start":q.start.as_deref().unwrap_or(""),"end":q.end.as_deref().unwrap_or("")}),
        ));
    }
    Ok(ParsedWindow { start, end })
}
/// The window, workspace and language of a read of the shared activity.
pub(crate) async fn prepare(
    api: &Shared,
    headers: &HeaderMap,
    query: Result<Query<Window>, axum::extract::rejection::QueryRejection>,
) -> Result<(ParsedWindow, std::path::PathBuf, &'static str), Response> {
    let Ok(Query(q)) = query else {
        return Err(ApiError::new(
            StatusCode::UNPROCESSABLE_ENTITY,
            "validation_error",
            headers,
        )
        .into_response());
    };
    let parsed = window(&q, headers).map_err(IntoResponse::into_response)?;
    let workspace = match crate::workspace::for_request(api, headers).await {
        Ok(Some(workspace)) => workspace,
        Ok(None) => {
            return Err(
                ApiError::new(StatusCode::BAD_REQUEST, "config_not_found", headers).into_response(),
            );
        }
        Err(refused) => return Err(refused),
    };
    let project = workspace.join(".guildbotics/config/team/project.yml");
    if !project.exists() {
        return Err(
            ApiError::new(StatusCode::BAD_REQUEST, "config_not_found", headers)
                .context(json!({"path":project}))
                .into_response(),
        );
    }
    let language = crate::i18n::language(
        headers
            .get("x-guildbotics-language")
            .and_then(|v| v.to_str().ok())
            .unwrap_or(""),
    );
    Ok((parsed, workspace, language))
}
/// The team's members as the screens list them.
pub(crate) fn members(workspace: &Path, identities: &Path) -> anyhow::Result<Vec<Value>> {
    let config = workspace.join(".guildbotics/config");
    let team = gb_config::team::Team::load(&config, identities)?;
    let summary = team.screen_summary(&config, identities)?;
    Ok(summary["members"].as_array().unwrap_or(&vec![]).iter().map(|m|json!({"person_id":m["person_id"],"name":m["name"],"person_type":m["person_type"],"roles":m["roles"]})).collect())
}
/// The runs and conversations of a window, read once for a request.
pub(crate) struct Lifecycles {
    pub(crate) runs: Vec<RunRecord>,
    pub(crate) conversations: Vec<Value>,
}
impl Lifecycles {
    pub(crate) fn read(
        workspace: &Path,
        start: DateTime<Utc>,
        end: DateTime<Utc>,
    ) -> anyhow::Result<Self> {
        Ok(Self {
            runs: RunStore::open(workspace).records_between(start, end)?,
            conversations: InteractiveSessions::open(workspace).list_between(start, end)?,
        })
    }
}
pub(crate) fn sessions(
    workspace: &Path,
    members: Vec<Value>,
    read: &Lifecycles,
    start: DateTime<Utc>,
    end: DateTime<Utc>,
    language: &str,
) -> anyhow::Result<Vec<Value>> {
    let (lifecycles, records) = facts(workspace, read, start, end)?;
    let store = Diagnostics::open(workspace);
    Ok(gb_observability::timeline::sessions(
        members,
        lifecycles,
        within(records, start, end),
        |id| store.transcript_exists(id),
        |key, params| crate::i18n::t(language, key, params),
    ))
}
/// The lifecycles of the runs and conversations read, and the facts of the
/// window's activity they are built with.
fn facts(
    workspace: &Path,
    read: &Lifecycles,
    start: DateTime<Utc>,
    end: DateTime<Utc>,
) -> anyhow::Result<(Vec<Value>, Vec<Value>)> {
    let mut lifecycles = Vec::new();
    for r in &read.runs {
        let mut lifecycle = gb_observability::timeline::lifecycle_from_run(r);
        if let Some(result) = &r.result {
            lifecycle["outcome"] = json!(result.status);
        }
        lifecycles.push(lifecycle);
    }
    for r in &read.conversations {
        lifecycles.push(gb_observability::timeline::lifecycle_from_session(r));
    }

    // A lifecycle's resumptions are its facts, even outside the window; one
    // still going on may have resumed until now.
    let (from, to) = lifecycles.iter().fold((start, end), |(from, to), l| {
        (
            parsed(text(l, "started_at")).map_or(from, |t| t.min(from)),
            parsed(text(l, "ended_at")).unwrap_or_else(Utc::now).max(to),
        )
    });
    let mut records:Vec<_>=ActivityEvents::open(workspace).list_between(from,to)?.into_iter().map(|r|json!({"kind":"event","type":r["kind"],"timestamp":r["occurred_at"],"trace_id":r["local_trace_id"],"person_id":r["member_id"],"source":r["source"],"command":r["command"],"workflow":r["workflow"],"payload":r["payload"],"attributes":r["attributes"]})).collect();
    records.extend(
        Diagnostics::open(workspace)
            .activity_targets()?
            .into_iter()
            .filter(|r| parsed(text(r, "timestamp")).is_some_and(|t| t >= start && t < end)),
    );
    Ok((lifecycles, records))
}
/// The window's facts, with every resumption kept.
fn within(mut records: Vec<Value>, start: DateTime<Utc>, end: DateTime<Utc>) -> Vec<Value> {
    records.retain(|r| {
        r["type"] == gb_observability::runs::RESUMED_EVENT
            || parsed(text(r, "timestamp")).is_some_and(|t| t >= start && t <= end)
    });
    records
}
