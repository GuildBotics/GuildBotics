//! Device-local service settings, independent of shared configuration.
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};

#[derive(Debug)]
pub struct InvalidSettings {
    pub(crate) path: PathBuf,
    pub(crate) reason: String,
}
impl std::fmt::Display for InvalidSettings {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}: {}", self.path.display(), self.reason)
    }
}
impl std::error::Error for InvalidSettings {}

#[derive(Debug)]
struct InvalidValues;
impl std::fmt::Display for InvalidValues {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("invalid service settings values")
    }
}
impl std::error::Error for InvalidValues {}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(default, deny_unknown_fields)]
pub struct Settings {
    pub start_with_server: bool,
    pub keep_awake: bool,
    pub scheduled: bool,
    pub routine: bool,
    pub event_queue: bool,
    pub routine_interval_minutes: u16,
    pub max_consecutive_errors: u8,
    pub max_in_progress_tickets: u8,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            start_with_server: false,
            keep_awake: false,
            scheduled: true,
            routine: true,
            event_queue: true,
            routine_interval_minutes: 3,
            max_consecutive_errors: 3,
            max_in_progress_tickets: 2,
        }
    }
}

#[derive(Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
pub struct Change {
    pub start_with_server: Option<bool>,
    pub keep_awake: Option<bool>,
    pub scheduled: Option<bool>,
    pub routine: Option<bool>,
    pub event_queue: Option<bool>,
    pub routine_interval_minutes: Option<u16>,
    pub max_consecutive_errors: Option<u8>,
    pub max_in_progress_tickets: Option<u8>,
}

impl Settings {
    pub fn validate(&self) -> anyhow::Result<()> {
        if !(self.scheduled || self.routine || self.event_queue)
            || !(1..=1440).contains(&self.routine_interval_minutes)
            || !(1..=20).contains(&self.max_consecutive_errors)
            || !(1..=20).contains(&self.max_in_progress_tickets)
        {
            return Err(InvalidValues.into());
        }
        Ok(())
    }

    pub fn path(workspace: &Path) -> PathBuf {
        workspace.join(".guildbotics/local/service.yml")
    }

    pub fn read(workspace: &Path) -> anyhow::Result<Self> {
        let path = Self::path(workspace);
        let result: anyhow::Result<Self> = (|| {
            let Some(bytes) = gb_base::files::read_if_present(&path)? else {
                return Ok(Self::default());
            };
            let text = std::str::from_utf8(&bytes)?;
            anyhow::ensure!(!text.trim().is_empty(), "empty settings");
            let settings: Self = serde_saphyr::from_str(text)?;
            settings.validate()?;
            Ok(settings)
        })();
        result.map_err(|error| {
            InvalidSettings {
                path,
                reason: error.to_string(),
            }
            .into()
        })
    }

    pub fn write(&self, workspace: &Path) -> anyhow::Result<()> {
        self.validate()?;
        gb_base::files::atomic_write(
            &Self::path(workspace),
            serde_saphyr::to_string(self)?.as_bytes(),
        )?;
        Ok(())
    }

    /// Serialize read/merge/write so concurrent screens retain each other's changes.
    pub fn update(workspace: &Path, change: Change) -> anyhow::Result<Self> {
        let _lock = gb_base::files::FileLock::hold(
            &workspace.join(".guildbotics/local/run/service-settings.lock"),
            std::time::Duration::from_secs(30),
        )?;
        let mut settings = Self::read(workspace)?;
        macro_rules! merge { ($($field:ident),*) => { $(if let Some(value) = change.$field { settings.$field = value; })* }; }
        merge!(
            start_with_server,
            keep_awake,
            scheduled,
            routine,
            event_queue,
            routine_interval_minutes,
            max_consecutive_errors,
            max_in_progress_tickets
        );
        settings.write(workspace)?;
        Ok(settings)
    }
}

pub(crate) async fn get(
    axum::extract::State(api): axum::extract::State<crate::api::Shared>,
    headers: axum::http::HeaderMap,
) -> axum::response::Response {
    route(api, headers, None).await
}

pub(crate) async fn patch(
    axum::extract::State(api): axum::extract::State<crate::api::Shared>,
    headers: axum::http::HeaderMap,
    crate::api::Body(change): crate::api::Body<Change>,
) -> axum::response::Response {
    route(api, headers, Some(change)).await
}

async fn route(
    api: crate::api::Shared,
    headers: axum::http::HeaderMap,
    change: Option<Change>,
) -> axum::response::Response {
    use crate::api::ApiError;
    use axum::{Json, http::StatusCode, response::IntoResponse};
    let Some(workspace) = api.selected().workspace.clone() else {
        return ApiError::new(StatusCode::BAD_REQUEST, "config_not_found", &headers)
            .into_response();
    };
    let result = tokio::task::spawn_blocking(move || match change {
        None => Settings::read(&workspace),
        Some(change) => Settings::update(&workspace, change),
    })
    .await;
    match result {
        Ok(Ok(settings)) => Json(settings).into_response(),
        Ok(Err(error)) => {
            if let Some(invalid) = error.downcast_ref::<InvalidSettings>() {
                let path = invalid.path.display().to_string();
                return ApiError::new(
                    StatusCode::BAD_REQUEST,
                    "service_settings_invalid",
                    &headers,
                )
                .key(
                    "service_settings_invalid",
                    vec![("path", path.clone()), ("reason", invalid.reason.clone())],
                )
                .context(serde_json::json!({"path":path}))
                .into_response();
            }
            if let Some(invalid) = error.downcast_ref::<InvalidValues>() {
                return ApiError::new(
                    StatusCode::UNPROCESSABLE_ENTITY,
                    "validation_error",
                    &headers,
                )
                .context(serde_json::json!({"errors": [{"msg": invalid.to_string()}]}))
                .into_response();
            }
            tracing::error!("cannot save service settings: {error:#}");
            ApiError::new(
                StatusCode::INTERNAL_SERVER_ERROR,
                "internal_error",
                &headers,
            )
            .into_response()
        }
        Err(error) => {
            tracing::error!("service settings task failed: {error}");
            ApiError::new(
                StatusCode::INTERNAL_SERVER_ERROR,
                "internal_error",
                &headers,
            )
            .into_response()
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn numeric_limits_accept_both_endpoints() {
        for (interval, errors, tickets, valid) in [
            (1, 1, 1, true),
            (1440, 20, 20, true),
            (0, 1, 1, false),
            (1441, 1, 1, false),
            (1, 0, 1, false),
            (1, 21, 1, false),
            (1, 1, 0, false),
            (1, 1, 21, false),
        ] {
            let settings = Settings {
                routine_interval_minutes: interval,
                max_consecutive_errors: errors,
                max_in_progress_tickets: tickets,
                ..Settings::default()
            };
            assert_eq!(settings.validate().is_ok(), valid, "{settings:?}");
        }
    }

    #[test]
    fn invalid_files_name_the_path_and_are_preserved() {
        let dir = tempfile::tempdir().unwrap();
        let path = Settings::path(dir.path());
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        for content in [
            b"keep_awake: [".as_slice(),
            b"",
            b"- a list\n",
            b"routine_interval_minutes: 0\n",
            b"scheduled: false\nroutine: false\nevent_queue: false\n",
            b"unknown: 1\n",
            b"\xff\xfe",
        ] {
            std::fs::write(&path, content).unwrap();
            assert!(
                format!("{:#}", Settings::read(dir.path()).unwrap_err())
                    .contains(path.to_str().unwrap())
            );
            assert_eq!(std::fs::read(&path).unwrap(), content);
        }
    }
}
