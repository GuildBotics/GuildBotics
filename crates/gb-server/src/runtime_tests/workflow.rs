//! Entry contracts of where a member run is placed and how a ticket workflow
//! ends: the codes of a run no runner takes, the runner a run records, a
//! stop while it waits, a runner lost under a run, an asking run that waits
//! only for agents, and the review limit.
use super::*;
use crate::member::native::entry_support;

/// The settings of a service that only patrols.
fn patrol() -> crate::service_settings::Settings {
    crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        ..Default::default()
    }
}

/// The records of the run's trace, as the diagnostics show them.
async fn trace(entry: &Entry, run_id: &str) -> Vec<Value> {
    let (status, detail) = entry
        .call("GET", &format!("/diagnostics/traces/{run_id}"), Value::Null)
        .await;
    assert_eq!(status, StatusCode::OK, "{detail}");
    detail["records"].as_array().unwrap().clone()
}

/// The id of the member's first run, once it has started.
async fn first_run(entry: &Entry) -> String {
    until(|| runs(entry) == 1).await;
    RunStore::open(entry.workspace()).records().unwrap()[0]
        .run_id
        .clone()
}

/// A run no runner can take ends with the code that says why: no runner
/// takes member runs, or none is large enough for it.
#[tokio::test(flavor = "multi_thread")]
async fn a_run_no_runner_can_take_ends_with_the_code_that_says_why() {
    for (config, state, code) in [
        // Only a runner on another machine would take member runs, and none
        // is enrolled.
        (
            "\n[ci.runner_limits.hub-runner]\nmember_runs_enabled = false\n\
             [ci.runner_limits.fixture-runner]\nmember_runs_enabled = true\n",
            RunState::Deferred,
            "member_runners_disabled",
        ),
        // The Hub keeps all of its memory in reserve.
        (
            "\n[ci.executor]\nmemory_reserve_percent = 100\n",
            RunState::Failed,
            "member_runner_capacity",
        ),
    ] {
        let entry = Entry::hosted(patrol(), config);
        entry.member(json!({"is_active":true,"routine_commands":["functions/talk_as hello"]}));
        entry.call("POST", "/scheduler/start", json!({})).await;
        let run_id = first_run(&entry).await;
        assert_eq!(finished(&entry, &run_id).await.status, state, "{code}");
        let ended = trace(&entry, &run_id).await;
        let ended = ended
            .iter()
            .find(|r| r["type"] == "command.deferred" || r["type"] == "command.failed")
            .expect("the command ended");
        assert_eq!(ended["payload"]["code"], code);
        entry
            .call("POST", "/scheduler/stop", json!({"force":true}))
            .await;
    }
}

/// A forced stop cancels a run still waiting for a runner: the run ends
/// cancelled with no runner, and leaves the queue.
#[tokio::test(flavor = "multi_thread")]
async fn a_forced_stop_cancels_a_run_waiting_for_a_runner() {
    let entry = Entry::hosted(patrol(), REMOTE_RUNNERS);
    let runner = StandInRunner::enroll(&entry, "fixture-runner").await;
    ready_ticket(&entry, "Remote work").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    let run_id = first_run(&entry).await;
    let (status, stopped) = entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(stopped["has_active_work"], false);
    let record = finished(&entry, &run_id).await;
    assert_eq!(record.status, RunState::Cancelled);
    assert!(!record.attributes.contains_key("runner"));
    assert_ne!(runner.claim().await["work"], "member");
}

/// The run record names the runner that took the run, and says so when the
/// run's checkout was left on a runner that has gone quiet and the run moved.
#[tokio::test(start_paused = true)]
async fn a_run_records_its_runner_and_a_checkout_left_on_a_quiet_one() {
    let entry = Entry::hosted(
        patrol(),
        "\n[ci.runner_limits.other-runner]\nmember_runs_enabled = true\n",
    )
    .paced();
    let remote = StandInRunner::enroll(&entry, "other-runner").await;
    // The runner reports before the run starts: the run waits for it rather
    // than taking the Hub.
    remote.claim().await;
    guest(&entry, ticket_steps);
    ready_ticket(&entry, "Remote work").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    let id = remote.claim_member_run().await["id"]
        .as_str()
        .unwrap()
        .to_owned();
    let attributes = |id: &str| {
        RunStore::open(entry.workspace())
            .read(id)
            .unwrap()
            .unwrap()
            .attributes
    };
    assert_eq!(attributes(&id)["runner"], "other-runner");
    assert!(!attributes(&id).contains_key("runner_lost_checkout"));
    entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
    // The runner that holds the checkout stops taking member runs. The
    // ticket's next run waits for it until it has been quiet long enough,
    // and then moves to the Hub.
    let url = format!(
        "{}/api/v1/admin/ci/runners/other-runner/member-runs",
        entry.branvil().data.base_url()
    );
    let http = reqwest::Client::builder().no_proxy().build().unwrap();
    let off = http.put(url).bearer_auth(&entry.token);
    let off = off.json(&json!({"enabled":false})).send().await.unwrap();
    off.error_for_status().unwrap();
    entry.call("POST", "/scheduler/start", json!({})).await;
    let moved = || {
        let records = RunStore::open(entry.workspace()).records().unwrap();
        records.into_iter().find(|r| r.run_id != id)
    };
    entry
        .until(async || {
            tokio::time::advance(Duration::from_secs(601)).await;
            moved().is_some_and(|r| r.attributes.contains_key("runner"))
        })
        .await;
    let moved = moved().unwrap().attributes;
    assert_eq!(moved["runner"], "hub-runner");
    assert_eq!(moved["runner_lost_checkout"], "true");
    entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
}

/// A run whose runner goes quiet after taking it ends interrupted with the
/// code that says so, and the ticket hears that its runner was lost.
#[tokio::test(start_paused = true)]
async fn a_run_whose_runner_goes_quiet_ends_interrupted_and_tells_the_ticket() {
    let entry = Entry::hosted(patrol(), REMOTE_RUNNERS).paced();
    let runner = StandInRunner::enroll(&entry, "fixture-runner").await;
    let ticket = ready_ticket(&entry, "Remote work").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    // The runner takes the run, then neither opens its stream nor renews
    // its lease.
    let id = runner.claim_member_run().await["id"]
        .as_str()
        .unwrap()
        .to_owned();
    let status = || {
        let record = RunStore::open(entry.workspace()).read(&id).unwrap();
        record.map(|r| r.status)
    };
    entry
        .until(async || {
            tokio::time::advance(Duration::from_secs(61)).await;
            status().is_some_and(|s| s != RunState::Running)
        })
        .await;
    assert_eq!(status(), Some(RunState::Interrupted));
    let ended = trace(&entry, &id).await;
    let codes = ended.iter().map(|r| r["payload"]["code"].clone());
    assert!(
        codes.clone().any(|c| c == "member_runner_interrupted"),
        "{ended:?}"
    );
    let key = ticket.rsplit('/').next().unwrap();
    let owner = &entry.branvil().owner;
    let page = owner.page("comments".into(), None, None);
    let comments = owner.tickets_list_comments("acme/demo", key, page).await;
    let bodies: Vec<_> = comments
        .unwrap()
        .items
        .into_iter()
        .map(|c| c.body)
        .collect();
    let notice = crate::i18n::t("en", "cli.server.member_runner_interrupted", &[]);
    assert_eq!(bodies, [notice]);
    entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
}

/// The member steps of aiko's ticket run, which asks `kenji` on the
/// repository's first ticket (kenji's), or of kenji's, which finishes it.
fn asking_steps(command: &Value) -> MemberSteps {
    let url = command["work_identity"].as_str().unwrap();
    let person = command["person_id"].as_str().unwrap();
    let (target, ending): (_, &[&str]) = if person == "aiko" {
        let kenjis = format!("{}/1", url.rsplit_once('/').unwrap().0);
        (kenjis, &["asking", "--waiting-for", "kenji"])
    } else {
        (url.to_owned(), &["done"])
    };
    let comment = ["ticket", "comment", "--person", person, "--url", &target];
    let complete = ["task", "complete", "--person", person, "--status"];
    let complete = [&complete[..], ending, &["--content-stdin"]].concat();
    steps(&[
        (
            &[&comment[..], &["--content-stdin"]].concat(),
            "Can you check?",
        ),
        (&complete, "Asked."),
    ])
}

/// A ticket run that ends asking only other agents does not tell the owner:
/// its trace records the stop it kept back, with whom it waits for.
#[tokio::test(start_paused = true)]
async fn a_ticket_run_asking_only_agents_does_not_notify_the_owner() {
    // With one ticket in progress, kenji's ready ticket waits: only aiko runs.
    let entry = Entry::new(crate::service_settings::Settings {
        max_in_progress_tickets: 1,
        ..patrol()
    })
    .paced();
    entry_support::teammate(&entry.native, "kenji");
    guest(&entry, asking_steps);
    let owner = &entry.branvil().owner;
    for (title, assignee, lane) in [
        ("Review", "kenji", "ready"),
        ("Fix login", "aiko", "in_progress"),
    ] {
        let ticket = json!({"title":title,"assignee":assignee,"lane":lane});
        let ticket = branvil::test_support::input(ticket);
        owner
            .tickets_create_ticket("acme/demo", ticket)
            .await
            .unwrap();
    }
    entry.call("POST", "/scheduler/start", json!({})).await;
    let asked = || {
        let records = RunStore::open(entry.workspace()).records().unwrap();
        let mut asked = records.into_iter();
        asked.find(|r| r.member_id == "aiko" && r.result.is_some())
    };
    entry.until(async || asked().is_some()).await;
    let asked = asked().unwrap();
    assert_eq!(asked.result.unwrap().waiting_for, ["kenji"]);
    // The run's trace ends after the run has settled its stop.
    let ended = async || {
        let records = trace(&entry, &asked.run_id).await;
        records.iter().any(|r| r["type"] == "command.finished")
    };
    entry.until(ended).await;
    let stops: Vec<_> = trace(&entry, &asked.run_id)
        .await
        .into_iter()
        .filter(|r| r["type"].as_str().unwrap().starts_with("work_stop."))
        .collect();
    assert_eq!(stops.len(), 1, "{stops:?}");
    assert_eq!(stops[0]["type"], "work_stop.suppressed");
    assert_eq!(stops[0]["payload"]["waiting_for"], json!(["kenji"]));
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A pull request the member has reviewed as many times as the repository
/// allows is drafted with a notice instead of being reviewed again.
#[tokio::test(start_paused = true)]
async fn a_pull_request_past_the_review_limit_is_drafted_instead_of_reviewed() {
    let entry = Entry::new(patrol()).paced();
    let owner = &entry.branvil().owner;
    let revision = owner.repos_get("acme/demo").await.unwrap().revision;
    let rounds = json!({"revision":revision,"review_rounds":1});
    owner
        .repos_update("acme/demo", branvil::test_support::input(rounds))
        .await
        .unwrap();
    entry_support::main_branch(&entry.native, false);
    let url = entry_support::pull(&entry.native, "fix", "yuki", &[]).await;
    let head = entry_support::repository_git(&entry.native, &["rev-parse", "refs/heads/fix"]);
    entry_support::code(&entry.native, "aiko")
        .review(
            &url,
            "Please fix",
            branvil::agent::port::ReviewVerdict::RequestChanges,
            &head,
        )
        .await
        .unwrap();
    entry_support::commit(&entry.native, "fix", Some(&head), "readme", "fixed");
    entry.call("POST", "/scheduler/start", json!({})).await;
    let number: u64 = url.rsplit('/').next().unwrap().parse().unwrap();
    // The notice comment on the pull request, once there is one.
    let notice = async || {
        let page = owner.page("comments".into(), None, None);
        let comments = owner.pulls_list_comments("acme/demo", number, page);
        let comments = serde_json::to_value(comments.await.unwrap()).unwrap();
        comments["items"][0].clone()
    };
    entry.until(async || !notice().await.is_null()).await;
    assert_eq!(notice().await["meta"]["reason"], "review_limit");
    assert!(owner.pulls_get("acme/demo", number).await.unwrap().draft);
    assert_eq!(runs(&entry), 0);
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}
