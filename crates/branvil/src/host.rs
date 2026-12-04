//! The embedding host's authentication. Its owner is Branvil's owner: the
//! host's owner Bearer token and its browser session both identify them.

pub enum Denied {
    Unauthorized,
    CsrfMismatch,
}

pub trait Host: Send + Sync {
    /// Return the live session's CSRF value, checking a supplied write value.
    fn check(&self, cookie: &str, csrf: Option<&str>) -> Result<String, Denied>;
    /// Whether `token` is the host owner's Bearer token.
    fn owner_token(&self, token: &str) -> bool;

    fn member_usage(&self, _runner: &str) -> gb_runner::ci::api::Usage {
        gb_runner::ci::api::Usage::default()
    }

    fn member_work_waiting(&self) -> bool {
        false
    }

    fn member_subjects(&self, _runner: &str) -> Vec<String> {
        Vec::new()
    }

    fn member_subject_closed(&self, _subject: &str) {}

    fn member_runner_deleted(&self, _runner: &str, _workspaces: &[std::path::PathBuf]) {}

    fn place_hub_member_run(&self, _capacity: &crate::api::MemberRunCapacity) -> bool {
        false
    }

    fn member_runs_for_runner(
        &self,
        _runner: &str,
        _report: &gb_runner::ci::api::RunnerReport,
        _capacity: Option<&crate::api::MemberRunCapacity>,
    ) -> Option<gb_runner::member_run::ClaimedWork> {
        None
    }

    /// The host's client release for `target`, so a runner updates itself
    /// with its own token: the manifest, or with `binary` the executable.
    fn runner_client(
        &self,
        _target: &str,
        _binary: bool,
        _headers: &axum::http::HeaderMap,
    ) -> axum::response::Response {
        axum::response::IntoResponse::into_response(axum::http::StatusCode::NOT_FOUND)
    }

    fn member_runner_request(
        &self,
        _runner: String,
        _route: MemberRunnerRoute,
        _request: axum::extract::Request,
    ) -> std::pin::Pin<Box<dyn Future<Output = axum::response::Response> + Send + '_>> {
        Box::pin(async {
            axum::response::IntoResponse::into_response(axum::http::StatusCode::NOT_FOUND)
        })
    }
}

pub enum MemberRunnerRoute {
    Preparation { enabled: bool },
    Package,
    Stream(String),
    Heartbeat(String),
}
