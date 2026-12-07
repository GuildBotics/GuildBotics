//! The command and diagnostics screens' read API.

use crate::api::{ApiError, Shared};
use axum::{
    Json,
    extract::{Path, Query, State},
    http::{HeaderMap, StatusCode},
    response::{IntoResponse, Response},
};
use gb_config::team::Team;
use gb_observability::Diagnostics;
use serde::Deserialize;
use serde_json::{Value, json};

fn error_is_missing(e: &anyhow::Error) -> bool {
    e.downcast_ref::<std::io::Error>()
        .is_some_and(|e| e.kind() == std::io::ErrorKind::NotFound)
}

pub(crate) fn answer(result: anyhow::Result<Value>, headers: &HeaderMap) -> Response {
    match result {
        Ok(value) => Json(value).into_response(),
        Err(e) => {
            tracing::error!("cannot read screen data: {e:#}");
            if error_is_missing(&e) {
                ApiError::new(StatusCode::BAD_REQUEST,"config_not_found",headers).context(json!({"path":e.downcast_ref::<gb_config::ConfigFile>().map(|f|f.path().display().to_string()).unwrap_or_default()})).into_response()
            } else {
                ApiError::new(StatusCode::INTERNAL_SERVER_ERROR,"internal_error",headers).context(json!({"error_type":if e.downcast_ref::<std::io::Error>().is_some(){"OSError"}else{"RuntimeError"}})).into_response()
            }
        }
    }
}

pub(crate) async fn config_status(
    State(api): State<Shared>,
    axum::Extension(host): axum::Extension<crate::api::EmbeddedHost>,
    headers: HeaderMap,
) -> Response {
    match crate::workspace::for_request(&api, &headers).await {
        Ok(workspace) => Json(status_for(&api, host, workspace.as_deref()).await).into_response(),
        Err(refused) => refused,
    }
}

/// Where the selected workspace keeps what, as the setup screens show it.
pub(crate) async fn status(api: &crate::api::Api, host: crate::api::EmbeddedHost) -> Value {
    status_for(api, host, api.selected().workspace.as_deref()).await
}

async fn status_for(
    api: &crate::api::Api,
    host: crate::api::EmbeddedHost,
    workspace: Option<&std::path::Path>,
) -> Value {
    let input_store_problem = api.inputs.problem().await;
    let workspace_name = match workspace {
        Some(root) => crate::workspace::execution_name(api.branvil.get(), root)
            .ok()
            .flatten(),
        None => None,
    };
    let config = workspace.map(|w| w.join(".guildbotics/config"));
    let project = config.as_ref().map(|c| c.join("team/project.yml"));
    let language = crate::client::language().await;
    let workspace_problem = gb_workspace::selection::registered(&api.data)
        .err()
        .map(|error| crate::workspace::registry_error(error, language).to_string())
        .unwrap_or_default();
    json!({"branvil_available":host.0,"workspace_problem":workspace_problem,"input_store_problem":input_store_problem,
        "cwd":"",
        "workspace":workspace,"workspace_name":workspace_name,"config_dir":config,"project_file":project,
        "project_file_exists":project.as_ref().is_some_and(|p| p.exists()),"storage_dir":workspace,
        "machine_state_dir":api.data,
        "workspace_state_dir":workspace.as_ref().map(|w|w.join(".guildbotics/state")),
        "workspace_local_dir":workspace.as_ref().map(|w|w.join(".guildbotics/local"))})
}

/// The team as the command executor picker shows it. A member whose
/// configuration cannot be loaded, or whose identity this machine does not
/// have, is listed too, and the `problem` says why, so that it can be
/// repaired or taken out.
pub(crate) async fn team(State(api): State<Shared>, headers: HeaderMap) -> Response {
    let workspace = match crate::workspace::for_request(&api, &headers).await {
        Ok(Some(workspace)) => workspace,
        Ok(None) => return Json(empty_team()).into_response(),
        Err(refused) => return refused,
    };
    let config = workspace.join(".guildbotics/config");
    let language = crate::i18n::language(
        headers
            .get("x-guildbotics-language")
            .and_then(|v| v.to_str().ok())
            .unwrap_or(""),
    );
    let identity_root = api.identity_root.clone();
    let stored = match crate::config_api::members(&api, workspace).await {
        Ok(stored) => stored,
        Err(e) => return answer(Err(e), &headers),
    };
    let summary = |member: &gb_setup::PersonSummary| {
        let mut roles = member.roles.clone();
        roles.sort();
        json!({"person_id": member.person_id, "name": member.name, "person_type": member.person_type,
            "is_active": member.is_active, "roles": roles})
    };
    if !config.join("team/project.yml").exists() {
        let mut team = empty_team();
        team["members"] = json!(stored.iter().map(summary).collect::<Vec<_>>());
        return Json(team).into_response();
    }
    answer(
        (|| match Team::load(&config, &identity_root) {
            Ok(team) => {
                let mut answer = team.screen_summary(&config, &identity_root)?;
                let waiting: Vec<_> = stored.iter().filter(|m| !m.identity).collect();
                let members = answer["members"].as_array_mut().expect("members");
                members.extend(waiting.iter().map(|m| summary(m)));
                answer["problem"] = json!(
                    waiting
                        .iter()
                        .map(|m| {
                            let path = identity_root
                                .join(".guildbotics/config/team/members")
                                .join(&m.person_id)
                                .join("identity.yml");
                            crate::i18n::t(
                                language,
                                "member_config.identity_missing",
                                &[("path", &path.display().to_string())],
                            )
                        })
                        .collect::<Vec<_>>()
                        .join("\n")
                );
                Ok(answer)
            }
            Err(error)
                if error
                    .downcast_ref::<gb_config::ConfigFile>()
                    .is_some_and(|file| {
                        file.path().components().any(|c| c.as_os_str() == "members")
                    }) =>
            {
                let project = std::fs::read_to_string(config.join("team/project.yml"))
                    .ok()
                    .and_then(|text| gb_config::yaml_value(&text).ok())
                    .unwrap_or(json!({}));
                let code =
                    gb_config::team::language_code(project["language"].as_str().unwrap_or(""));
                Ok(
                    json!({"project": {"name": project["name"].as_str().unwrap_or(""),
                    "language_code": code,
                    "language_name": match code.as_str() {"ja" => "日本語", "en" => "English", other => other}},
                    "members": stored.iter().map(summary).collect::<Vec<_>>(),
                    "default_person_id": "", "problem": format!("{error}")}),
                )
            }
            Err(error) => Err(error),
        })(),
        &headers,
    )
}

fn empty_team() -> Value {
    json!({"project":{"name":"","language_code":"en","language_name":"English"},"members":[],"default_person_id":"","problem":""})
}

pub(crate) async fn files(State(api): State<Shared>, headers: HeaderMap) -> Response {
    let workspace = match crate::command_catalog::workspace(&api, &headers).await {
        Ok(workspace) => workspace,
        Err(refused) => return refused,
    };
    answer(
        workspace.roots.shared_files(&workspace.team.language),
        &headers,
    )
}

pub(crate) async fn file(
    State(api): State<Shared>,
    Path(id): Path<String>,
    headers: HeaderMap,
) -> Response {
    let workspace = match crate::command_catalog::workspace(&api, &headers).await {
        Ok(workspace) => workspace,
        Err(refused) => return refused,
    };
    let (roots, team) = (workspace.roots, workspace.team);
    let Some(path) = roots.selected_file(&id, &team.language) else {
        return ApiError::new(StatusCode::NOT_FOUND, "command_file_not_found", &headers)
            .key("command_file_not_found.unknown", vec![("file_id", id)])
            .into_response();
    };
    answer(roots.file_detail(&path, &team.language), &headers)
}

#[derive(Default, Deserialize)]
pub(crate) struct Filters {
    source: Option<String>,
    person_id: Option<String>,
    command: Option<String>,
    q: Option<String>,
    attr_key: Option<String>,
    attr_value: Option<String>,
    limit: Option<usize>,
    #[serde(default)]
    prefer_running: bool,
}

pub(crate) async fn traces(
    State(api): State<Shared>,
    query: Result<Query<Filters>, axum::extract::rejection::QueryRejection>,
    headers: HeaderMap,
) -> Response {
    let filters = match query {
        Ok(Query(f)) if f.limit.is_none_or(|l| (1..=1000).contains(&l)) => f,
        _ => {
            return ApiError::new(
                StatusCode::UNPROCESSABLE_ENTITY,
                "validation_error",
                &headers,
            )
            .into_response();
        }
    };
    let workspace = match crate::workspace::for_request(&api, &headers).await {
        Ok(Some(workspace)) => workspace,
        Ok(None) => return Json(json!({"traces":[]})).into_response(),
        Err(refused) => return refused,
    };
    answer(
        Diagnostics::open(&workspace)
            .search_traces_formatted(
                gb_observability::TraceSearch {
                    source: filters.source.as_deref(),
                    person: filters.person_id.as_deref(),
                    command: filters.command.as_deref(),
                    query: filters.q.as_deref(),
                    attr_key: filters.attr_key.as_deref(),
                    attr_value: filters.attr_value.as_deref(),
                    limit: filters.limit.unwrap_or(200),
                    include_assistant: true,
                    prefer_running_in: filters.prefer_running.then_some(api.instance_id.as_str()),
                    include_system: true,
                    search_transcripts: false,
                },
                &|provider| chat_trigger(&headers, provider),
            )
            .map_err(Into::into),
        &headers,
    )
}

pub(crate) async fn trace(
    State(api): State<Shared>,
    Path(id): Path<String>,
    headers: HeaderMap,
) -> Response {
    let workspace = match crate::workspace::for_request(&api, &headers).await {
        Ok(Some(workspace)) => workspace,
        Ok(None) => {
            return Json(
                json!({"trace_id":id,"summary":null,"records":[],"transcript_available":false}),
            )
            .into_response();
        }
        Err(refused) => return refused,
    };
    answer(
        Diagnostics::open(&workspace)
            .trace_detail_formatted(&id, &|provider| chat_trigger(&headers, provider))
            .map_err(Into::into),
        &headers,
    )
}

fn chat_trigger(headers: &HeaderMap, provider: &str) -> String {
    let language = crate::i18n::language(
        headers
            .get("x-guildbotics-language")
            .and_then(|s| s.to_str().ok())
            .unwrap_or(""),
    );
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
    crate::i18n::t(
        language,
        "observability.trace_title.chat_trigger",
        &[("provider", &provider)],
    )
}
