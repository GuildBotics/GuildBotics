use crate::api::{ApiError, Shared};
use axum::{
    Json,
    extract::State,
    http::{HeaderMap, StatusCode},
    response::{IntoResponse, Response},
};
use chrono::Utc;
use serde_json::json;
use std::sync::Arc;

pub(crate) async fn receive(State(api): State<Shared>, headers: HeaderMap) -> Response {
    let Some(admitted) = api.admit() else {
        return ApiError::new(StatusCode::CONFLICT, "command_workspace_changing", &headers)
            .into_response();
    };
    let selected = api.selected();
    let Some(workspace) = selected.workspace.clone() else {
        return ApiError::new(StatusCode::BAD_REQUEST, "config_not_found", &headers)
            .into_response();
    };
    let identities = api.identity_root.clone();
    let timeout = api.write_timeout;
    let events = api.events.clone();
    let result = api
        .work
        .spawn(async move {
            let _admitted = admitted;
            let result = selected
                .service
                .reset_chat_state(move || {
                    let roots = gb_config::commands::CommandRoots {
                        config: workspace.join(".guildbotics/config"),
                        templates: gb_base::home::python_package().join("templates"),
                    };
                    let team = gb_config::team::Team::load(&roots.config, &identities)?;
                    let project = gb_config::yaml_value(&std::fs::read_to_string(
                        roots.config.join("team/project.yml"),
                    )?)?;
                    let provider = project["services"]["chat_service"]["name"]
                        .as_str()
                        .unwrap_or("")
                        .to_lowercase();
                    let supported =
                        gb_integrations::factory::ChatProvider::parse(&provider).is_some();
                    let mut persons = vec![];
                    for member in &team.members {
                        if !member.is_active || !supported {
                            continue;
                        }
                        let metadata = gb_config::resolved_guest::member(
                            &roots,
                            &identities,
                            &member.person_id,
                        )?;
                        if crate::work_stops::subscriptions(&metadata)
                            .iter()
                            .any(|s| !s.channel_id.is_empty() || !s.channel_name.is_empty())
                        {
                            persons.push(member.person_id.clone());
                        }
                    }
                    let mut writes = gb_base::shared_writes::SharedWrites::new(
                        identities,
                        Some(workspace.clone()),
                    );
                    writes.timeout = timeout;
                    let store = crate::chat_state::Store {
                        workspace,
                        writes: Arc::new(writes),
                        limit: 500,
                    };
                    let channels =
                        store.reset_receive(&provider, &persons, &Utc::now().to_rfc3339())?;
                    Ok(json!({"members_reset":persons.len(),"channels_reset":channels}))
                })
                .await?;
            events.publish(
                "chat.receive_state_reset",
                json!({"members":result["members_reset"],"channels":result["channels_reset"]})
                    .as_object()
                    .unwrap()
                    .clone(),
                crate::events::Origin::default(),
            );
            Ok::<_, anyhow::Error>(result)
        })
        .await
        .map_err(anyhow::Error::from)
        .and_then(|r| r);
    match result {
        Ok(result) => Json(result).into_response(),
        Err(e) => {
            let (status, code) = if e.to_string() == "runtime_running" {
                (StatusCode::CONFLICT, "runtime_running")
            } else if e
                .downcast_ref::<gb_base::shared_writes::SharedWriteBusyError>()
                .is_some()
            {
                (StatusCode::SERVICE_UNAVAILABLE, "config_busy")
            } else {
                (StatusCode::INTERNAL_SERVER_ERROR, "internal_error")
            };
            ApiError::new(status, code, &headers).into_response()
        }
    }
}
