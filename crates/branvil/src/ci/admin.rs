//! The owner's CI settings (`/api/v1/admin/ci`, Settings → CI): the runner,
//! the job resources, the runner's image cache, and which repositories let jobs
//! use the network. See `settings.rs` for what is stored where, and
//! `docs/api.md` ("CI settings").

use std::collections::BTreeMap;
use std::path::PathBuf;

use axum::Router;
use axum::extract::{Path as RoutePath, State};
use axum::http::StatusCode;
use axum::response::{IntoResponse, Response};
use serde::{Deserialize, Serialize};

use super::config::JobLimits as Limits;
use super::pipeline::valid_image;
use super::settings::Loaded;
use super::supervise::AUTO_RUNNER;
use crate::app::Shared;
use crate::auth::Caller;
use crate::error::{AppError, AppResult};
use crate::http::J;
use crate::model::Repo;
use crate::runner::executor::{ImageInfo, Microsandbox};
use crate::store::{self, Rd};

#[derive(Serialize)]
struct View {
    runner: serde_json::Value,
    executor: ExecutorView,
    limits: Limits,
    images: ImagesView,
    operation: Option<super::settings::Operation>,
    repositories: Vec<RepoNetwork>,
}

#[derive(Serialize)]
struct ExecutorView {
    msb: Option<PathBuf>,
    problem: Option<String>,
    home: PathBuf,
}

#[derive(Serialize)]
struct ImagesView {
    error: Option<String>,
    cached: Vec<Cached>,
    missing: Vec<Missing>,
}

#[derive(Serialize)]
struct Cached {
    /// What a pipeline writes as a job's `image`.
    reference: String,
    /// The configuration digest: which version of the tag it is.
    digest: String,
    size_bytes: u64,
    created_at: String,
    /// The repositories whose default-branch pipelines run it.
    used_by: Vec<UsedBy>,
}

/// An image pipelines name that the cache does not hold.
#[derive(Serialize)]
struct Missing {
    image: String,
    repositories: Vec<UsedBy>,
}

#[derive(Serialize, Clone)]
struct UsedBy {
    repository: String,
    jobs: Vec<String>,
}

#[derive(Serialize)]
struct RepoNetwork {
    path: String,
    ci_network: bool,
}

fn cached(i: &ImageInfo) -> Cached {
    Cached {
        reference: i.reference.clone(),
        digest: i.config_digest.clone(),
        size_bytes: i.size_bytes,
        created_at: i.created_at.clone(),
        used_by: Vec::new(),
    }
}

async fn view(app: &Shared) -> AppResult<View> {
    let settings = app.ci.settings();
    let ms = settings.microsandbox(AUTO_RUNNER).await;
    let (msb, problem) = match ms.runtime_binary() {
        Ok(path) => (Some(path), None),
        Err(error) => (None, Some(error)),
    };
    let repos: Vec<Repo> = app.store.read(|r| r.prefix_all(store::REPOS, &[])).await?;
    // Which repositories' default-branch pipelines name each image.
    let mut uses: BTreeMap<String, Vec<UsedBy>> = BTreeMap::new();
    for repo in &repos {
        let mut by_image: BTreeMap<String, Vec<String>> = BTreeMap::new();
        for job in app.ci.default_jobs(repo).await {
            by_image.entry(job.image).or_default().push(job.name);
        }
        for (image, jobs) in by_image {
            uses.entry(image).or_default().push(UsedBy {
                repository: repo.path.clone(),
                jobs,
            });
        }
    }
    let required_images: Vec<_> = uses.keys().cloned().collect();
    let mut images = ImagesView {
        error: None,
        cached: Vec::new(),
        missing: Vec::new(),
    };
    if msb.is_some() {
        match ms.images().await {
            Ok(list) => images.cached = list.iter().map(cached).collect(),
            Err(e) => images.error = Some(e),
        }
    }
    for (image, repositories) in uses {
        if msb.is_some() && images.error.is_none() {
            // Without the lock: a load in progress holds it for minutes.
            match ms.inspect(&image).await {
                Ok(Some(held)) => {
                    if let Some(c) = images
                        .cached
                        .iter_mut()
                        .find(|c| c.reference == held.reference)
                    {
                        c.used_by.extend(repositories);
                        continue;
                    }
                }
                Ok(None) => {}
                Err(e) => images.error = Some(e),
            }
        }
        images.missing.push(Missing {
            image,
            repositories,
        });
    }
    Ok(View {
        runner: app.ci.runner_diagnostics(Some(&required_images)).await?,
        executor: ExecutorView {
            msb,
            problem,
            home: ms.home().to_path_buf(),
        },
        limits: settings.limits(),
        images,
        operation: settings.operation(),
        repositories: repos
            .into_iter()
            .map(|r| RepoNetwork {
                path: r.path,
                ci_network: r.ci_network,
            })
            .collect(),
    })
}

async fn get_settings(State(app): State<Shared>, c: Caller) -> AppResult<Response> {
    Ok(axum::Json(data_settings(&app, &c).await?).into_response())
}

/// The CI settings and the operation in progress, for the owner.
pub(crate) async fn data_settings(app: &Shared, c: &Caller) -> AppResult<serde_json::Value> {
    c.require_owner()?;
    serde_json::to_value(view(app).await?).map_err(AppError::internal)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RunnerCiInput {
    enabled: bool,
}

async fn put_runner_ci(
    State(app): State<Shared>,
    c: Caller,
    RoutePath(name): RoutePath<String>,
    J(input): J<RunnerCiInput>,
) -> AppResult<Response> {
    c.require_owner()?;
    app.finish(move |app| async move { app.ci.set_runner_ci(&name, input.enabled).await })
        .await?;
    Ok(axum::Json(view(&app).await?).into_response())
}

async fn put_runner_member_runs(
    State(app): State<Shared>,
    c: Caller,
    RoutePath(name): RoutePath<String>,
    J(input): J<RunnerCiInput>,
) -> AppResult<Response> {
    c.require_owner()?;
    app.finish(move |app| async move { app.ci.set_runner_member_runs(&name, input.enabled).await })
        .await?;
    Ok(axum::Json(view(&app).await?).into_response())
}

async fn put_limits(
    State(app): State<Shared>,
    c: Caller,
    J(input): J<Limits>,
) -> AppResult<Response> {
    c.require_owner()?;
    app.ci.settings().set_limits(None, input).await?;
    Ok(axum::Json(view(&app).await?).into_response())
}

async fn put_runner_limits(
    State(app): State<Shared>,
    c: Caller,
    RoutePath(name): RoutePath<String>,
    J(input): J<Limits>,
) -> AppResult<Response> {
    c.require_owner()?;
    // To its end, as the deletion it takes turns with: stopped between the
    // file and the saved state, the deletion would not see what to remove.
    app.finish(move |app| async move { app.ci.set_runner_limits(&name, input).await })
        .await?;
    Ok(axum::Json(view(&app).await?).into_response())
}

/// Deletes a stopped runner member (`Ci::delete_runner`).
async fn delete_runner(
    State(app): State<Shared>,
    c: Caller,
    RoutePath(name): RoutePath<String>,
) -> AppResult<Response> {
    c.require_owner()?;
    app.finish(move |app| async move {
        let admission = app.ci.machine_admission().await;
        app.ci.delete_runner(&name).await?;
        if let Some(host) = app.host.get().cloned() {
            let workspaces = crate::api::DataApi::new(app.clone())
                .execution_roots()
                .inspect_err(|error| {
                    tracing::warn!("cannot read workspaces for runner deletion: {error}")
                })
                .unwrap_or_default();
            if let Err(error) = tokio::task::spawn_blocking(move || {
                let _admission = admission;
                host.member_runner_deleted(&name, &workspaces);
            })
            .await
            {
                tracing::warn!("cannot collect deleted member runner records: {error}");
            }
        }
        AppResult::Ok(())
    })
    .await?;
    Ok(axum::Json(view(&app).await?).into_response())
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PullInput {
    reference: String,
}

async fn pull(State(app): State<Shared>, c: Caller, J(input): J<PullInput>) -> AppResult<Response> {
    c.require_owner()?;
    let reference = input.reference.trim().to_string();
    if !valid_image(&reference) {
        return Err(AppError::invalid(format!(
            "'{reference}' is not an image reference by tag ([registry/]name[:tag]): pipelines name an image by its tag."
        )));
    }
    app.ci.settings().begin("pull", &reference)?;
    let worker = app.clone();
    tokio::spawn(async move {
        let settings = worker.ci.settings();
        let ms = settings.microsandbox(AUTO_RUNNER).await;
        settings.end(
            async {
                let _lock = ms.lock_images(true, || {}).await?;
                ms.pull(&reference).await?;
                let info = ms
                    .inspect(&reference)
                    .await?
                    .ok_or("The SDK did not register the pulled image")?;
                Ok(vec![Loaded {
                    reference: info.reference,
                }])
            }
            .await,
        );
    });
    Ok((StatusCode::ACCEPTED, axum::Json(view(&app).await?)).into_response())
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct LoadInput {
    path: String,
}

async fn load(State(app): State<Shared>, c: Caller, J(input): J<LoadInput>) -> AppResult<Response> {
    Ok((
        StatusCode::ACCEPTED,
        axum::Json(data_load(&app, &c, &input.path).await?),
    )
        .into_response())
}

/// Starts loading an archive on this machine into the automatic runner.
pub(crate) async fn data_load(
    app: &Shared,
    c: &Caller,
    path: &str,
) -> AppResult<serde_json::Value> {
    c.require_owner()?;
    let path = PathBuf::from(path.trim());
    if !path.is_absolute() {
        return Err(AppError::invalid(
            "Give the absolute path of the archive on the Hub.",
        ));
    }
    match std::fs::symlink_metadata(&path) {
        Ok(m) if m.is_file() => {}
        Ok(_) => {
            return Err(AppError::invalid(format!(
                "{} is not a regular file.",
                path.display()
            )));
        }
        Err(e) => {
            return Err(AppError::invalid(format!(
                "{} cannot be read: {e}",
                path.display()
            )));
        }
    }
    app.ci.settings().begin("load", &path.to_string_lossy())?;
    let worker = app.clone();
    tokio::spawn(async move {
        let settings = worker.ci.settings();
        let ms = settings.microsandbox(AUTO_RUNNER).await;
        settings.end(store_archive(&ms, worker.layout.root.clone(), path).await);
    });
    data_settings(app, c).await
}

async fn store_archive(
    ms: &Microsandbox,
    root: PathBuf,
    path: PathBuf,
) -> Result<Vec<Loaded>, String> {
    let destination = root.clone();
    let archive = tokio::task::spawn_blocking(move || super::images::save(&destination, &path))
        .await
        .map_err(|e| e.to_string())?
        .map_err(|e| e.to_string())?;
    if archive
        .images
        .iter()
        .all(|i| i.architecture == super::images::architecture())
    {
        let path = super::images::path(&root, &archive.id).map_err(|e| e.to_string())?;
        let _lock = ms.lock_images(true, || {}).await?;
        let names = ms.load(&path).await?;
        Ok(names
            .into_iter()
            .map(|reference| Loaded { reference })
            .collect())
    } else {
        Ok(archive
            .images
            .iter()
            .map(|i| Loaded {
                reference: i.reference.clone(),
            })
            .collect())
    }
}

loopback_auth::classified_routes!(pub fn routes() -> Router<Shared>, ROUTES,
    ("/admin/ci", (get, get_settings, OwnerSession)),
    ("/admin/ci/runners/{name}/ci", (put, put_runner_ci, OwnerSession)),
    ("/admin/ci/runners/{name}/member-runs", (put, put_runner_member_runs, OwnerSession)),
    ("/admin/ci/limits", (put, put_limits, OwnerSession)),
    ("/admin/ci/runners/{name}", (delete, delete_runner, OwnerSession)),
    ("/admin/ci/runners/{name}/limits", (put, put_runner_limits, OwnerSession)),
    ("/admin/ci/images/pull", (post, pull, OwnerSession)),
    ("/admin/ci/images/load", (post, load, OwnerSession)),
);

#[cfg(test)]
mod tests {
    #[tokio::test]
    async fn foreign_archive_is_stored_without_touching_the_executor() {
        let root = tempfile::tempdir().unwrap();
        let foreign = if super::super::images::architecture() == "arm64" {
            "amd64"
        } else {
            "arm64"
        };
        let archive = super::super::images::tests::docker(foreign, "1");
        let ms =
            crate::runner::executor::Microsandbox::runner(root.path().join("cache"), "test", None);
        let loaded =
            super::store_archive(&ms, root.path().to_path_buf(), archive.path().to_path_buf())
                .await
                .unwrap();
        assert_eq!(loaded[0].reference, "test/image:dev");
        assert_eq!(
            super::super::images::list(root.path()).unwrap()[0].images[0].architecture,
            foreign
        );
        assert!(!ms.home().exists());
    }
}
