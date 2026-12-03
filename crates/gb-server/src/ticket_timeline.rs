//! Each ticket's work in a window, for finding where it waited: the bars of
//! the GuildBotics runs and conversations, joined to the code host's pull
//! requests, reviews and CI attempts by their URLs.
use crate::activity::{ParsedWindow, Window};
use crate::api::{ApiError, Shared};
use axum::{
    Json,
    extract::{Query, State},
    http::{HeaderMap, StatusCode},
    response::{IntoResponse, Response},
};
use branvil::api::{
    AppResult, MemberApi,
    pulls::{HostCheck, PublishedView},
};
use chrono::{DateTime, Utc};
use gb_observability::timeline::{iso_timestamp, parse_timestamp};
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};

fn text<'a>(v: &'a Value, key: &str) -> &'a str {
    v[key].as_str().unwrap_or("")
}

fn time(v: &Value, key: &str) -> Option<DateTime<Utc>> {
    parse_timestamp(text(v, key)).map(|t| t.to_utc())
}

fn clip_start(bar: &mut Value, started: DateTime<Utc>) {
    if time(bar, "started_at").is_some_and(|at| at < started) {
        bar["started_at"] = started.to_rfc3339().into();
    }
}

fn utc(at: &str) -> Option<DateTime<Utc>> {
    parse_timestamp(at).map(|at| at.to_utc())
}

fn merge_wait(upstream: &PublishedView) -> Option<(DateTime<Utc>, Option<DateTime<Utc>>)> {
    let start = utc(upstream.checks_passed_at.as_deref()?)?.max(utc(&upstream.published_at)?);
    let end = match upstream.state.as_str() {
        "open" => None,
        "merged" => Some(utc(upstream.merged_at.as_deref()?)?),
        _ => return None,
    };
    end.is_none_or(|end| end > start).then_some((start, end))
}

pub(crate) async fn read(
    State(api): State<Shared>,
    headers: HeaderMap,
    query: Result<Query<Window>, axum::extract::rejection::QueryRejection>,
) -> Response {
    let (ParsedWindow { start, end }, workspace, language) =
        match crate::activity::prepare(&api, &headers, query).await {
            Ok(prepared) => prepared,
            Err(refused) => return refused,
        };
    let (from, to) = (start.to_utc(), end.to_utc());
    let identities = api.identity_root.clone();
    let root = workspace.clone();
    let read = tokio::task::spawn_blocking(move || {
        // Each record is read once for the request: the team, the runs and
        // the conversations of the window.
        let roster = crate::activity::members(&workspace, &identities)?;
        let read = crate::activity::Lifecycles::read(&workspace, from, to)?;
        // What each run worked on: not every ticket it touched on the way.
        let subjects: BTreeMap<String, String> = read
            .runs
            .iter()
            .filter_map(|r| Some((r.run_id.clone(), r.attributes.get("target.url")?.clone())))
            .collect();
        // The runs still going on: only their record knows, not their last event.
        let running: BTreeSet<String> = read
            .runs
            .iter()
            .filter(|r| r.finished_at.is_none())
            .map(|r| r.run_id.clone())
            .collect();
        // What each conversation worked on, and when.
        let touched: BTreeMap<String, Vec<Value>> = read
            .conversations
            .iter()
            .filter_map(|r| {
                Some((
                    text(r, "trace_id").to_owned(),
                    r["targets"].as_array()?.clone(),
                ))
            })
            .collect();
        let mut sessions =
            crate::activity::sessions(&workspace, roster.clone(), &read, from, to, language)?;
        // A run still going on is in the window however long ago it last
        // recorded something.
        sessions.retain(|s| {
            time(s, "started_at").is_some_and(|t| t <= to)
                && (time(s, "ended_at").is_some_and(|t| t >= from)
                    || s["mode"] == "workflow" && running.contains(text(s, "trace_id")))
        });
        anyhow::Ok((roster, sessions, subjects, running, touched))
    })
    .await;
    let (roster, sessions, subjects, running, touched) = match read {
        Ok(Ok(read)) => read,
        Ok(Err(e)) => return crate::screens::answer(Err(e), &headers),
        Err(_) => {
            return ApiError::new(
                StatusCode::INTERNAL_SERVER_ERROR,
                "internal_error",
                &headers,
            )
            .into_response();
        }
    };
    let Some(data) = api.branvil.get() else {
        return ApiError::new(StatusCode::SERVICE_UNAVAILABLE, "branvil_stopped", &headers)
            .locale("integrations.branvil.api.stopped", vec![])
            .into_response();
    };
    let members: Vec<Value> = roster
        .iter()
        .map(
            |m| json!({"person_id":m["person_id"],"name":m["name"],"person_type":m["person_type"]}),
        )
        .collect();
    // A human member acts on the code host as its owner (`member::native::public`).
    let owner = data.owner_name().unwrap_or_default();
    let people: BTreeMap<String, String> = members
        .iter()
        .map(|m| {
            let account = if m["person_type"] == "human" {
                owner.clone()
            } else {
                text(m, "person_id").to_owned()
            };
            (account, text(m, "person_id").to_owned())
        })
        .collect();
    // A workspace not registered on the code host has no pull requests or
    // closed tickets of its own there.
    let workspace = crate::workspace::execution_name(Some(data), &root)
        .ok()
        .flatten();
    let join = Join {
        data,
        owner: data.owner(),
        people,
        subjects,
        running,
        touched,
        workspace,
        attempts: Default::default(),
        from,
        to,
    };
    let joined = async {
        let tickets = join.tickets(sessions).await?;
        let summary = match &join.workspace {
            Some(name) => join.closed(name).await?,
            None => Value::Null,
        };
        AppResult::Ok((tickets, summary))
    }
    .await;
    match joined {
        Ok((tickets, summary)) => Json(
            json!({"start":iso_timestamp(start),"end":iso_timestamp(end),
            "members":members,"summary":summary,"tickets":tickets}),
        )
        .into_response(),
        Err(e) => {
            tracing::error!("cannot read the ticket timeline: {e}");
            ApiError::new(
                StatusCode::INTERNAL_SERVER_ERROR,
                "internal_error",
                &headers,
            )
            .into_response()
        }
    }
}

struct Join<'a> {
    data: &'a branvil::api::DataApi,
    owner: MemberApi,
    /// person_id by code-host account name.
    people: BTreeMap<String, String>,
    /// The URL each run worked on, by run id.
    subjects: BTreeMap<String, String>,
    /// The ids of the runs still going on.
    running: BTreeSet<String>,
    /// Each pull request's CI attempts, read once per request.
    attempts: std::sync::Mutex<BTreeMap<(String, u64), Vec<Value>>>,
    /// The targets of each conversation, with when it worked on them.
    touched: BTreeMap<String, Vec<Value>>,
    /// The workspace's name on the code host.
    workspace: Option<String>,
    from: DateTime<Utc>,
    to: DateTime<Utc>,
}

/// The tickets and pull requests a session's links name.
type Named = BTreeSet<(String, String)>;

/// The bars of one session: one per stretch it actually ran. A run still
/// going on (`running`) runs until now, its last event being only what it
/// last recorded.
fn bars(session: &Value, running: bool) -> Vec<Value> {
    let segments = session["segments"]
        .as_array()
        .cloned()
        .unwrap_or_else(|| vec![session.clone()]);
    let last = segments.len().saturating_sub(1);
    segments
        .iter()
        .enumerate()
        .map(|(i, segment)| {
            let running = running && i == last;
            let ended = if running {
                json!(Utc::now().max(time(segment, "ended_at").unwrap_or_default()).to_rfc3339())
            } else {
                segment["ended_at"].clone()
            };
            let mut bar = json!({"trace_id":session["trace_id"],"person_id":session["person_id"],
                "mode":session["mode"],"title":session["title"],
                "started_at":segment["started_at"],"ended_at":ended,
                // Only the last stretch has the run's own outcome.
                "outcome":if i == last {session["outcome"].clone()} else {segment["status"].clone()}});
            if running {
                bar["running"] = true.into();
            }
            bar
        })
        .collect()
}

impl Join<'_> {
    fn running(&self, session: &Value) -> bool {
        session["mode"] == "workflow" && self.running.contains(text(session, "trace_id"))
    }

    fn bars(&self, session: &Value, started: DateTime<Utc>) -> Vec<Value> {
        let mut bars = bars(session, self.running(session));
        bars.retain_mut(|bar| {
            clip_start(bar, started);
            time(bar, "ended_at").is_some_and(|end| end >= started)
        });
        bars
    }

    /// A pull request's CI attempts, read once however many rows use them.
    async fn attempts(&self, repo: &str, number: u64) -> AppResult<Vec<Value>> {
        let key = (repo.to_owned(), number);
        if let Some(read) = self.attempts.lock().unwrap().get(&key) {
            return Ok(read.clone());
        }
        let read: Vec<Value> = self
            .owner
            .pull_attempts(repo, number)
            .await?
            .into_iter()
            .map(|a| serde_json::to_value(a).expect("attempts serialize"))
            .collect();
        self.attempts.lock().unwrap().insert(key, read.clone());
        Ok(read)
    }

    fn upstream_checks<'a>(
        &self,
        upstream: &'a PublishedView,
        since: DateTime<Utc>,
    ) -> impl Iterator<Item = (&'a HostCheck, DateTime<Utc>)> + use<'a> {
        let from = self.from.max(since);
        let to = self.to;
        let now = Utc::now();
        upstream.checks.iter().filter_map(move |check| {
            let started = utc(check.started_at.as_deref()?)?;
            let end = match check.completed_at.as_deref() {
                Some(at) => utc(at)?,
                None if upstream.state == "open" && check.status == "in_progress" => now,
                None => return None,
            };
            (started <= to && end >= from && end >= started).then_some((check, started.max(since)))
        })
    }

    fn upstream_activity(&self, upstream: &PublishedView) -> bool {
        self.upstream_checks(upstream, self.from).next().is_some()
            || merge_wait(upstream).is_some_and(|(start, end)| {
                start <= self.to && end.unwrap_or_else(Utc::now) >= self.from
            })
    }

    fn upstream_row(&self, upstream: &PublishedView, since: DateTime<Utc>) -> Value {
        let checks: Vec<_> = self
            .upstream_checks(upstream, since)
            .map(|(check, started)| json!({
                "id":check.id,"name":check.name,"status":check.status,"conclusion":check.conclusion,
                "started_at":started,"completed_at":check.completed_at,
            }))
            .collect();
        json!({
            "host":upstream.host, "checks":checks,
            "merge_wait":merge_wait(upstream).map(|(start, end)| json!({
                "started_at":start.to_rfc3339(),"ended_at":end.map(|end| end.to_rfc3339()),
            })),
        })
    }

    fn person(&self, account: &str) -> String {
        self.people
            .get(account)
            .cloned()
            .unwrap_or_else(|| account.to_owned())
    }

    fn within(&self, at: Option<DateTime<Utc>>) -> bool {
        at.is_some_and(|t| t >= self.from && t <= self.to)
    }

    fn named(&self, session: &Value) -> (Named, Named) {
        let (mut tickets, mut pulls) = (BTreeSet::new(), BTreeSet::new());
        for link in session["links"].as_array().into_iter().flatten() {
            let url = text(link, "url");
            if let Some(item) = self.data.item_of(url, "tickets") {
                tickets.insert(item);
            } else if let Some(item) = self.data.item_of(url, "pulls") {
                pulls.insert(item);
            }
        }
        (tickets, pulls)
    }

    async fn tickets(&self, sessions: Vec<Value>) -> AppResult<Vec<Value>> {
        // The tickets of the window's sessions, in the order their work is
        // first seen.
        let mut order: Vec<String> = vec![];
        let mut worked = vec![];
        for session in sessions {
            let (mut tickets, pulls) = self.named(&session);
            // A run is the work of its own subject; a conversation, of every
            // ticket and pull request it worked on.
            let mut subject_pulls = pulls.clone();
            if session["mode"] == "workflow" {
                let subject = self.subjects.get(text(&session, "trace_id"));
                let subject = subject.map_or("", String::as_str);
                tickets = self.data.item_of(subject, "tickets").into_iter().collect();
                subject_pulls = self.data.item_of(subject, "pulls").into_iter().collect();
            }
            for (repo, number) in &subject_pulls {
                let Ok(number) = number.parse::<u64>() else {
                    continue;
                };
                // A pull request without a ticket of this service has no row.
                if let Ok(pull) = self.owner.pulls_get(repo, number).await {
                    for link in pull.tickets {
                        tickets.extend(self.data.item_of(&link.url, "tickets"));
                    }
                }
            }
            for ticket in &tickets {
                let key = format!("{}#{}", ticket.0, ticket.1);
                if !order.contains(&key) {
                    order.push(key);
                }
            }
            worked.push((session, tickets, pulls));
        }
        // A ticket whose only movement was its CI, with no session in the window.
        for key in self.ci_tickets().await? {
            if !order.contains(&key) {
                order.push(key);
            }
        }
        let mut result = vec![];
        for key in order {
            let (repo, number) = key.split_once('#').expect("ticket keys");
            let ticket = (repo.to_owned(), number.to_owned());
            result.extend(self.ticket(&ticket, &worked).await?);
        }
        Ok(result)
    }

    async fn ticket(
        &self,
        ticket: &(String, String),
        worked: &[(Value, Named, Named)],
    ) -> AppResult<Option<Value>> {
        let (repo, key) = ticket;
        let view = self.owner.tickets_get_ticket(repo, key).await?;
        let Some(started) = view
            .started_at
            .as_deref()
            .and_then(parse_timestamp)
            .map(|t| t.to_utc())
            .filter(|t| *t <= self.to)
        else {
            return Ok(None);
        };
        let linked = self
            .all(&format!("timeline-pulls:{repo}#{key}"), |page| {
                self.owner.tickets_ticket_pulls(repo, key, page)
            })
            .await?;
        let mut events = vec![];
        for c in self
            .all(&format!("timeline-comments:{repo}#{key}"), |page| {
                self.owner.tickets_list_comments(repo, key, page)
            })
            .await?
        {
            events.push(json!({"kind":"comment","at":c.created_at,
                "person_id":self.person(&c.author),"url":c.url}));
        }
        let mut views = vec![];
        for link in linked {
            let Some((pull_repo, number)) = self.data.item_of(&link.url, "pulls") else {
                continue;
            };
            let Ok(number) = number.parse::<u64>() else {
                continue;
            };
            let pull = self.owner.pulls_get(&pull_repo, number).await?;
            views.push((pull_repo, number, self.person(&pull.author), pull));
        }
        // A session belongs to the pull request it named, or else to the one
        // its member authored that was open while it ran; the rest is the
        // ticket's own work. None names its member's own: a review.
        let place = |session: &Value, links: &Named| -> Option<(usize, bool)> {
            let person = text(session, "person_id");
            let (start, end) = (time(session, "started_at"), time(session, "ended_at"));
            let named = views
                .iter()
                .position(|(r, n, ..)| links.contains(&(r.clone(), n.to_string())));
            let authored = || {
                views.iter().position(|(.., author, pull)| {
                    author == person
                        && time(&json!({"t":pull.created_at}), "t") <= end
                        && pull
                            .closed_at
                            .as_ref()
                            .is_none_or(|c| time(&json!({"t":c}), "t") >= start)
                })
            };
            named.or_else(authored).map(|i| (i, views[i].2 != person))
        };
        // A conversation's part in this ticket: from when it last worked on
        // something else before this ticket (or its start) until it last
        // worked on this ticket or one of its pull requests. Its writes come
        // at the end of each piece of work, so their times alone would leave
        // only moments.
        let urls: Vec<&str> = std::iter::once(view.url.as_str())
            .chain(views.iter().map(|(.., pull)| pull.url.as_str()))
            .collect();
        let part = |session: &Value| -> Value {
            let mut part = session.clone();
            let targets = self.touched.get(text(session, "trace_id"));
            let (own, others): (Vec<&Value>, Vec<&Value>) = targets
                .into_iter()
                .flatten()
                .partition(|t| urls.contains(&text(t, "target.url")));
            let first = own.iter().filter_map(|t| time(t, "first_at")).min();
            let last = own.iter().filter_map(|t| time(t, "last_at")).max();
            if let (Some(first), Some(last)) = (first, last) {
                if let Some(before) = others
                    .iter()
                    .filter_map(|t| time(t, "last_at"))
                    .filter(|t| *t <= first)
                    .max()
                {
                    part["started_at"] = before.to_rfc3339().into();
                }
                part["ended_at"] = last.to_rfc3339().into();
            }
            part
        };
        let (mut work, mut rows) = (vec![], vec![(vec![], vec![]); views.len()]);
        for (session, tickets, links) in worked {
            if !tickets.contains(ticket) {
                continue;
            }
            let session = &part(session);
            let bars = self.bars(session, started);
            match place(session, links) {
                Some((i, false)) => rows[i].0.extend(bars),
                Some((i, true)) => rows[i].1.extend(bars),
                None => work.extend(bars),
            }
        }
        let mut pulls = vec![];
        for ((pull_repo, number, author, pull), (work, reviews)) in views.into_iter().zip(rows) {
            let activity = self.owner.pulls_activity(&pull_repo, number).await?;
            for c in activity.comments {
                events.push(json!({"kind":"comment","at":c.created_at,
                    "person_id":self.person(&c.author),"url":c.url}));
            }
            for r in activity.reviews.iter().filter(|r| !r.reply_only) {
                events.push(
                    json!({"kind":"review","at":r.submitted_at,"verdict":r.verdict,
                    "person_id":self.person(&r.author),"url":r.url}),
                );
            }
            for (kind, at) in [
                ("pull_created", Some(&pull.created_at)),
                ("pull_merged", pull.merged_at.as_ref()),
            ] {
                if let Some(at) = at {
                    events.push(json!({"kind":kind,"at":at,"person_id":author,"url":pull.url}));
                }
            }
            let mut jobs: BTreeMap<String, Vec<Value>> = BTreeMap::new();
            for mut a in self.attempts(&pull_repo, number).await? {
                let end = time(&a, "finished_at").unwrap_or_else(Utc::now);
                if end < started.max(self.from) {
                    continue;
                }
                clip_start(&mut a, started);
                if time(&a, "created_at").is_some_and(|t| t <= self.to) {
                    jobs.entry(text(&a, "job").to_owned()).or_default().push(a);
                }
            }
            pulls.push(json!({"url":pull.url,"label":pull.label,"title":pull.title,
                "state":pull.state,"merged":pull.merged,"person_id":author,
                "created_at":pull.created_at,"merged_at":pull.merged_at,"closed_at":pull.closed_at,
                "work":work,"reviews":reviews,
                "upstream":pull.upstream.as_ref().map(|upstream| self.upstream_row(upstream, started)),
                "jobs":jobs.into_iter().map(|(name, attempts)| json!({"name":name,"attempts":attempts})).collect::<Vec<_>>()}));
        }
        events.retain(|e| time(e, "at").is_some_and(|at| at >= started && self.within(Some(at))));
        events.sort_by(|a, b| text(a, "at").cmp(text(b, "at")));
        Ok(Some(
            json!({"url":view.url,"label":format!("#{}", view.key),"title":view.title,
            "state":view.state,"created_at":view.created_at,"closed_at":view.closed_at,
            "started_at":view.started_at,"work":work,"pulls":pulls,"events":events,
            "assignee_person_id":view.assignee.as_ref().map(|assignee| self.person(&assignee.name))}),
        ))
    }

    /// The tickets whose work went on in the window (started by its end, not
    /// closed before it began) and whose pull requests' CI ran or that merged
    /// in it. Only those tickets' pull requests are read.
    async fn ci_tickets(&self) -> AppResult<Vec<String>> {
        let Some(workspace) = &self.workspace else {
            return Ok(vec![]);
        };
        let started = |at: Option<&str>| {
            at.and_then(parse_timestamp)
                .is_some_and(|t| t.to_utc() <= self.to)
        };
        let (mut tickets, mut pulls) = (BTreeSet::new(), BTreeSet::new());
        let open = || branvil::api::tickets::CardQuery {
            state: Some("open".into()),
            comments: Some("none".into()),
            ..Default::default()
        };
        for card in self
            .all(&format!("timeline-cards:{workspace}"), |page| {
                self.owner.tickets_cards(workspace, open(), page)
            })
            .await?
        {
            if started(card.ticket.started_at.as_deref()) {
                tickets.extend(self.data.item_of(&card.ticket.url, "tickets"));
                for pull in card.pull_requests {
                    pulls.extend(self.data.item_of(&pull.url, "pulls"));
                }
            }
        }
        let since = || branvil::api::tickets::ClosedQuery {
            since: Some(self.from.to_rfc3339()),
            until: None,
        };
        let closed = self
            .all(&format!("timeline-since:{workspace}"), |page| {
                self.owner.tickets_closed(workspace, since(), page)
            })
            .await?;
        for item in closed.iter().filter(|item| item.kind == "ticket") {
            let Some((repo, key)) = self.data.item_of(&item.url, "tickets") else {
                continue;
            };
            // One ticket that cannot be read leaves out only itself.
            let read = async {
                let view = self.owner.tickets_get_ticket(&repo, &key).await?;
                if !started(view.started_at.as_deref()) {
                    return AppResult::Ok(vec![]);
                }
                self.all(&format!("timeline-pulls:{repo}#{key}"), |page| {
                    self.owner.tickets_ticket_pulls(&repo, &key, page)
                })
                .await
                .map(|linked| {
                    linked
                        .into_iter()
                        .map(|l| l.url)
                        .chain([view.url])
                        .collect()
                })
            };
            match read.await {
                Ok(urls) => {
                    for url in urls {
                        tickets.extend(self.data.item_of(&url, "tickets"));
                        pulls.extend(self.data.item_of(&url, "pulls"));
                    }
                }
                Err(e) => tracing::warn!("timeline: cannot read {}: {e}", item.url),
            }
        }
        let linked = |url: &str| {
            self.data
                .item_of(url, "pulls")
                .is_some_and(|p| pulls.contains(&p))
        };
        let prefix = format!("{workspace}/");
        let mut candidates = vec![];
        for repo in self
            .all("timeline-repos", |page| self.owner.repos_list(page))
            .await?
            .into_iter()
            .filter(|repo| repo.path.starts_with(&prefix))
        {
            let open = || branvil::api::pulls::PullQuery {
                sort: None,
                state: Some("open".into()),
                head: None,
                base: None,
                post_merge: None,
            };
            candidates.extend(
                self.all(&format!("timeline-open:{}", repo.path), |page| {
                    self.owner.pulls_list(&repo.path, open(), page)
                })
                .await?
                .into_iter()
                .filter(|pull| linked(&pull.url)),
            );
        }
        for item in closed
            .iter()
            .filter(|item| item.kind == "pull_request" && linked(&item.url))
        {
            if let Some((repo, number)) = self.data.item_of(&item.url, "pulls")
                && let Ok(number) = number.parse::<u64>()
            {
                // One pull request that cannot be read leaves out only itself.
                match self.owner.pulls_get(&repo, number).await {
                    Ok(pull) => candidates.push(pull),
                    Err(e) => tracing::warn!("timeline: cannot read {}: {e}", item.url),
                }
            }
        }
        let mut keys = vec![];
        for pull in candidates {
            if time(&json!({"t":pull.created_at}), "t").is_some_and(|t| t > self.to) {
                continue;
            }
            // A merge in the window is something that happened to it, as is a
            // job a runner ran: a job no runner took (queued, or skipped by
            // its paths) did not run.
            let merged = self.within(
                pull.merged_at
                    .as_ref()
                    .and_then(|m| time(&json!({"t":m}), "t")),
            );
            let ran = || async {
                match self.attempts(&pull.repository, pull.number).await {
                    Ok(attempts) => attempts.iter().any(|a| {
                        let ended = time(a, "finished_at").unwrap_or_else(Utc::now);
                        time(a, "started_at").is_some_and(|t| t <= self.to) && ended >= self.from
                    }),
                    Err(e) => {
                        tracing::warn!("timeline: cannot read the CI of {}: {e}", pull.url);
                        false
                    }
                }
            };
            let upstream = pull
                .upstream
                .as_ref()
                .is_some_and(|upstream| self.upstream_activity(upstream));
            if !merged && !upstream && !ran().await {
                continue;
            }
            for link in &pull.tickets {
                if let Some(ticket) = self.data.item_of(&link.url, "tickets")
                    && tickets.contains(&ticket)
                {
                    keys.push(format!("{}#{}", ticket.0, ticket.1));
                }
            }
        }
        Ok(keys)
    }

    /// What the workspace closed in the window: every ticket and pull
    /// request, including those no bar of the window belongs to.
    async fn closed(&self, workspace: &str) -> AppResult<Value> {
        let query = || branvil::api::tickets::ClosedQuery {
            since: Some(self.from.to_rfc3339()),
            until: Some(self.to.to_rfc3339()),
        };
        let items = self
            .all(&format!("timeline-closed:{workspace}"), |page| {
                self.owner.tickets_closed(workspace, query(), page)
            })
            .await?;
        let count = |kind: &str, merged: bool| {
            items
                .iter()
                .filter(|i| i.kind == kind && (i.merged || !merged))
                .count()
        };
        Ok(
            json!({"closed_tickets":count("ticket", false),"merged_pulls":count("pull_request", true)}),
        )
    }

    /// Every page of one of the owner's collection reads.
    async fn all<T, F, Fut>(&self, binding: &str, read: F) -> AppResult<Vec<T>>
    where
        F: Fn(branvil::api::PageReq) -> Fut,
        Fut: std::future::Future<Output = AppResult<branvil::api::Page<T>>>,
    {
        let mut items = vec![];
        let mut cursor: Option<String> = None;
        loop {
            let page = self
                .owner
                .page(binding.to_owned(), Some(100), cursor.as_deref())?;
            let page = read(page).await?;
            items.extend(page.items);
            match page.next_cursor {
                Some(next) => cursor = Some(next),
                None => return Ok(items),
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Only the pull requests of the tickets whose work went on in the window
    /// are read: an unstarted ticket's, though its CI ran or it merged, is not.
    #[tokio::test]
    async fn ci_tickets_read_only_the_pull_requests_of_started_tickets() {
        let hub = branvil::test_support::Fixture::new("owner").await;
        hub.workspace("acme").await;
        hub.repository("acme/demo").await;
        let main = hub.commit("acme/demo", "main", None, "a.txt", "main");
        let alice = hub.member("alice").await;
        let mut heads = vec![];
        for (n, lane) in [(1, "in_progress"), (2, "ready"), (3, "ready")] {
            let title = format!("Ticket {n}");
            let ticket = hub
                .ticket("acme/demo", json!({"title":title}), None, lane)
                .await;
            let branch = format!("ticket/{n}");
            let head = hub.commit_check_pipeline("acme/demo", &branch, Some(&main));
            hub.pull(
                &alice,
                "acme/demo",
                json!({"head":branch,"title":title,"tickets":[{"url":ticket}]}),
            )
            .await;
            hub.check("acme/demo", &branch, &head, Some("success"))
                .await;
            heads.push(head);
        }
        hub.merge("acme/demo", 3, &heads[2], &main).await;
        let data = hub.data();
        let now = Utc::now();
        let join = Join {
            data: &data,
            owner: data.owner(),
            people: BTreeMap::new(),
            subjects: BTreeMap::new(),
            running: BTreeSet::new(),
            attempts: Default::default(),
            touched: BTreeMap::new(),
            workspace: Some("acme".into()),
            from: now - chrono::Duration::days(1),
            to: now + chrono::Duration::days(1),
        };
        assert_eq!(join.ci_tickets().await.unwrap(), ["acme/demo#1"]);
        let read: Vec<_> = join.attempts.lock().unwrap().keys().cloned().collect();
        assert_eq!(read, [("acme/demo".to_owned(), 1)]);
        hub.stop().await;
    }
}
