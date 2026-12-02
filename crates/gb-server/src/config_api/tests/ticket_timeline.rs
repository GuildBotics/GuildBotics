//! The ticket timeline joins the shared runs and conversations to the code
//! host's pull requests, reviews and CI attempts.
use super::*;
use branvil::test_support::input;
use gb_observability::{
    interactive::{InteractiveSession, InteractiveSessions, SessionCommand},
    redaction::Redactor,
    runs::{Completion, RunCompletion, RunFinish, RunRecord, RunResult, RunState, RunStore},
};

fn run(id: &str, member: &str, target: &str, kind: &str, started: &str) -> RunRecord {
    serde_json::from_value(
        json!({"run_id":id,"work_kind":"ticket","execution_mode":"autonomous",
        "member_id":member,"device_id":"device","source":"routine","started_at":started,
        "attributes":{"target.url":target,"target.kind":kind,"target.label":id}}),
    )
    .unwrap()
}

#[tokio::test]
async fn a_tickets_runs_reviews_and_attempts_are_bars_and_its_waits_are_left_open() {
    let f = fixture();
    f.init().await;
    for id in ["alice", "bob"] {
        f.add(agent(id)).await;
    }
    let hub = branvil::test_support::Fixture::new("owner").await;
    hub.workspace("acme").await;
    hub.repository("acme/demo").await;
    f.api.branvil.set(hub.data()).ok().unwrap();
    let ticket = hub
        .ticket(
            "acme/demo",
            json!({"title":"Timeline"}),
            None,
            "in_progress",
        )
        .await;
    let other = hub
        .ticket(
            "acme/demo",
            json!({"title":"Talked about"}),
            None,
            "in_progress",
        )
        .await;
    let touched = hub
        .ticket("acme/demo", json!({"title":"Only touched"}), None, "ready")
        .await;
    let main = hub.commit("acme/demo", "main", None, "a.txt", "main");
    let first = hub.commit_check_pipeline("acme/demo", "ticket/1", Some(&main));
    let alice = hub.member("alice").await;
    let pull = hub
        .pull(
            &alice,
            "acme/demo",
            json!({"head":"ticket/1","title":"Timeline","tickets":[{"url":ticket,"closes":true}]}),
        )
        .await;
    hub.check("acme/demo", "ticket/1", &first, Some("failure"))
        .await;
    let second = hub.commit("acme/demo", "ticket/1", Some(&first), "b.txt", "fix");
    hub.git("acme/demo", &["update-ref", "refs/heads/ticket/1", &second]);
    let second = hub.commit_check_pipeline("acme/demo", "ticket/1", Some(&second));
    hub.check("acme/demo", "ticket/1", &second, None).await;
    hub.member("bob")
        .await
        .pulls_review(
            "acme/demo",
            1,
            input(json!({"verdict":"approve","body":"ok","commit":second})),
        )
        .await
        .unwrap();
    // A ticket whose only movement is its CI: no session works on it.
    let ci_only = hub
        .ticket("acme/demo", json!({"title":"CI only"}), None, "in_progress")
        .await;
    let ci_head = hub.commit_check_pipeline("acme/demo", "ticket/4", Some(&main));
    hub.pull(
        &alice,
        "acme/demo",
        json!({"head":"ticket/4","title":"CI only","tickets":[{"url":ci_only,"closes":true}]}),
    )
    .await;
    hub.check("acme/demo", "ticket/4", &ci_head, Some("success"))
        .await;
    // A ticket whose CI only waited in the queue: no runner ran anything.
    let queued = hub
        .ticket(
            "acme/demo",
            json!({"title":"Queued only"}),
            None,
            "in_progress",
        )
        .await;
    let queued_head = hub.commit_check_pipeline("acme/demo", "ticket/5", Some(&main));
    hub.pull(
        &alice,
        "acme/demo",
        json!({"head":"ticket/5","title":"Queued only","tickets":[{"url":queued,"closes":true}]}),
    )
    .await;
    hub.check("acme/demo", "ticket/5", &queued_head, None).await;
    let planning = hub
        .ticket(
            "acme/demo",
            json!({"title":"Planning only","interactive":true}),
            None,
            "ready",
        )
        .await;
    let unstarted_ci = hub
        .ticket("acme/demo", json!({"title":"Unstarted CI"}), None, "ready")
        .await;
    let unstarted_head = hub.commit_check_pipeline("acme/demo", "ticket/7", Some(&main));
    hub.pull(
        &alice,
        "acme/demo",
        json!({"head":"ticket/7","title":"Unstarted CI","tickets":[{"url":unstarted_ci}]}),
    )
    .await;
    hub.check("acme/demo", "ticket/7", &unstarted_head, Some("success"))
        .await;
    let owner = hub.data().owner();
    owner
        .tickets_add_comment("acme/demo", "1", input(json!({"body":"Go ahead"})))
        .await
        .unwrap();
    // The owner closes the ticket only touched: no bar of it, but closed today.
    owner
        .tickets_put_on_board("acme/demo", "3", input(json!({"lane":"done"})))
        .await
        .unwrap();
    owner
        .assign_execution_root("acme".into(), f.workspace())
        .await
        .unwrap();

    // Whole seconds: the shared records keep microseconds.
    let now = chrono::DateTime::from_timestamp(chrono::Utc::now().timestamp(), 0).unwrap();
    // After the pull request opened: the ticket's run worked on it.
    let at = |minutes: i64| (now + chrono::Duration::minutes(minutes)).to_rfc3339();
    let (stopped, done) = (at(20), at(55));
    // Two days before, before its work started: planning, not work waited on.
    let (before, before_end) = (at(-2 * 24 * 60), at(-2 * 24 * 60 + 15));
    let started_at = |key: &'static str| {
        let owner = owner.clone();
        async move {
            owner
                .tickets_get_ticket("acme/demo", key)
                .await
                .unwrap()
                .started_at
                .unwrap()
        }
    };
    let started = parse(&json!(started_at("1").await)).to_utc();
    let other_started = parse(&json!(started_at("2").await)).to_utc();
    let paused = other_started + chrono::Duration::microseconds(1);
    let resumed =
        chrono::DateTime::from_timestamp_micros(chrono::Utc::now().timestamp_micros()).unwrap();
    let workspace = f.workspace();
    let writes =
        gb_base::shared_writes::SharedWrites::new(f.root.join("identity"), Some(workspace.clone()));
    let (runs, redactor) = (RunStore::open(&workspace), Redactor::default());
    let mut conversation = String::new();
    writes
        .transaction(|w| {
            let finish = |state, now| RunFinish {
                state,
                summary: "",
                attributes: BTreeMap::new(),
                now,
            };
            runs.start(
                w,
                run("earlier", "alice", &ticket, "ticket", &before),
                &redactor,
            )?;
            runs.finish(
                w,
                "earlier",
                finish(RunState::Succeeded, &before_end),
                &redactor,
            )?;
            runs.start(
                w,
                run("work", "alice", &ticket, "ticket", &at(10)),
                &redactor,
            )?;
            runs.finish(w, "work", finish(RunState::Deferred, &stopped), &redactor)?;
            // Resumed under the same record: the 20 minutes between are a wait.
            runs.start(
                w,
                run("work", "alice", &ticket, "ticket", &at(40)),
                &redactor,
            )?;
            let result = |subject: &str, status| RunResult {
                subject_type: "ticket".into(),
                subject_id: subject.into(),
                subject_url: String::new(),
                status,
                waiting_for: vec![],
            };
            runs.record_completion(
                w,
                "work",
                RunCompletion {
                    result: result("1", Completion::Asking),
                    member_id: "alice",
                    summary: "asked",
                    now: &at(50),
                },
                &redactor,
            )?;
            runs.start(
                w,
                run("review", "bob", &pull, "pull_request", &at(52)),
                &redactor,
            )?;
            runs.finish(w, "review", finish(RunState::Succeeded, &done), &redactor)?;
            // The ticket's run commented on another ticket on the way.
            gb_observability::activity::ActivityEvents::open(&workspace).record(
                w,
                &json!({"type":"ticket.comment","trace_id":"work","person_id":"alice",
                    "timestamp":at(15),"attributes":{"target.url":touched,"target.kind":"ticket"}}),
                &redactor,
            )?;
            // Began before the ticket moved into progress, paused, and is now
            // on its second stretch with nothing recorded since it resumed.
            runs.start(
                w,
                run("running", "alice", &other, "ticket", &at(-2 * 24 * 60 - 5)),
                &redactor,
            )?;
            runs.finish(
                w,
                "running",
                finish(RunState::Deferred, &paused.to_rfc3339()),
                &redactor,
            )?;
            runs.start(
                w,
                run("running", "alice", &other, "ticket", &resumed.to_rfc3339()),
                &redactor,
            )?;
            // One conversation that worked on both tickets.
            let session = InteractiveSessions::open(&workspace).start_or_touch(
                w,
                "bob",
                "host",
                "thread",
                now + chrono::Duration::minutes(56),
                chrono::Duration::minutes(30),
            )?;
            conversation = session.trace_id.clone();
            let interactive = InteractiveSessions::open(&workspace);
            let record = |w: &mut _,
                          session: &InteractiveSession,
                          command: &str,
                          target: &str,
                          when: &str| {
                interactive.record(
                    w,
                    session,
                    SessionCommand {
                        command,
                        status: "succeeded",
                        attributes: [
                            ("target.url".into(), target.into()),
                            ("target.kind".into(), "ticket".into()),
                        ]
                        .into(),
                        now: when,
                    },
                    &redactor,
                )
            };
            // From the ticket on to the other one.
            for (target, minute) in [(&ticket, 57), (&other, 58), (&other, 59)] {
                record(w, &session, "member ticket comment", target, &at(minute))?;
            }
            for command in ["create", "comment", "update", "assign"] {
                record(
                    w,
                    &session,
                    &format!("member ticket {command}"),
                    &planning,
                    &at(60),
                )?;
            }
            for (thread, first, last) in [("before", -10, -5), ("across", -2, 2)] {
                let session = interactive.start_or_touch(
                    w,
                    "bob",
                    "host",
                    thread,
                    started + chrono::Duration::minutes(first),
                    chrono::Duration::minutes(30),
                )?;
                record(
                    w,
                    &session,
                    "member ticket comment",
                    &ticket,
                    &(started + chrono::Duration::minutes(last)).to_rfc3339(),
                )?;
            }
            Ok(())
        })
        .unwrap();
    // The conversation wrote a memory document, whose title the Activity
    // screen gives a conversation that has no title of its own.
    let memory = json!({"kind":"memory","type":"memory.record","timestamp":at(57),
        "trace_id":conversation,"person_id":"bob","message":"memory record: Notes",
        "attributes":{"memory.action":"record","memory.doc_id":"d1"},
        "payload":{"title":"Notes on the timeline","doc_id":"d1"}});
    let journal = workspace.join(".guildbotics/state/documents/memory_events/device.jsonl");
    std::fs::create_dir_all(journal.parent().unwrap()).unwrap();
    std::fs::write(&journal, format!("{memory}\n")).unwrap();

    let day = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("start", &(now - chrono::Duration::days(1)).to_rfc3339())
        .append_pair("end", &(now + chrono::Duration::days(1)).to_rfc3339())
        .finish();
    let timeline = f.get(&format!("/ticket-timeline?{day}")).await;
    let tickets = timeline["tickets"].as_array().unwrap();
    assert_eq!(
        timeline["summary"],
        json!({"closed_tickets":1,"merged_pulls":0}),
        "{timeline}"
    );
    assert_eq!(
        tickets.iter().map(|t| &t["url"]).collect::<Vec<_>>(),
        // In the order their work began: the running run began first. The
        // ticket whose CI only queued did not move.
        [&json!(other), &json!(ticket), &json!(ci_only)],
        "{timeline}"
    );
    let by_url = |url: &str| tickets.iter().find(|t| t["url"] == url).unwrap();
    let ci_ticket = by_url(&ci_only);
    let ci_pull = &ci_ticket["pulls"][0];
    assert_eq!(ci_pull["jobs"][0]["attempts"][0]["sha"], ci_head);
    assert!(ci_ticket["work"].as_array().unwrap().is_empty());
    let first_ticket = by_url(&ticket);
    assert_eq!(first_ticket["label"], "#1");
    // Its work started when it moved into progress. What ran before the
    // window is not read for its first wait: the focus view shows it.
    assert!(first_ticket["started_at"].is_string(), "{first_ticket}");
    assert!(first_ticket.get("previous").is_none(), "{first_ticket}");
    let work = first_ticket["work"].as_array().unwrap();
    let talk: Vec<_> = work.iter().filter(|b| b["mode"] == "interactive").collect();
    assert_eq!(talk.len(), 2, "{first_ticket}");
    assert!(talk.iter().any(|b| parse(&b["started_at"]) == started
        && parse(&b["ended_at"]) == started + chrono::Duration::minutes(2)));
    let pr = &first_ticket["pulls"][0];
    assert_eq!(pr["url"], pull);
    assert_eq!(pr["person_id"], "alice");
    // The resumed run is two bars: the wait between them is open.
    let work = pr["work"].as_array().unwrap();
    assert_eq!(work.len(), 2, "{pr}");
    assert_eq!(
        (
            parse(&work[0]["ended_at"]),
            parse(&work[1]["started_at"]),
            &work[0]["outcome"],
            &work[1]["outcome"]
        ),
        (
            parse(&json!(at(20))),
            parse(&json!(at(40))),
            &json!("deferred"),
            &json!("asking")
        )
    );
    let reviews = pr["reviews"].as_array().unwrap();
    assert_eq!(reviews.len(), 1);
    assert_eq!(reviews[0]["person_id"], "bob");
    // Every head's attempt, each with the time it began to wait.
    let jobs = pr["jobs"].as_array().unwrap();
    assert_eq!(jobs.len(), 1, "{pr}");
    let attempts = jobs[0]["attempts"].as_array().unwrap();
    assert_eq!(
        attempts.iter().map(|a| &a["sha"]).collect::<Vec<_>>(),
        [&json!(first), &json!(second)]
    );
    assert!(attempts.iter().all(|a| a["created_at"].is_string()));
    assert!(attempts[1]["started_at"].is_null());
    let kinds: Vec<_> = first_ticket["events"]
        .as_array()
        .unwrap()
        .iter()
        .map(|e| {
            (
                e["kind"].as_str().unwrap(),
                e["person_id"].as_str().unwrap(),
            )
        })
        .collect();
    for expected in [
        ("comment", "owner"),
        ("review", "bob"),
        ("pull_created", "alice"),
    ] {
        assert!(kinds.contains(&expected), "{kinds:?}");
    }
    // The reviewer's conversation is on both tickets, outside the pull request,
    // each for its part: the ticket from the start, the other one after it.
    for (t, (first, last)) in [(by_url(&ticket), (56, 57)), (by_url(&other), (57, 59))] {
        let work = t["work"].as_array().unwrap();
        let talk: Vec<_> = work
            .iter()
            .filter(|b| {
                b["mode"] == "interactive" && parse(&b["ended_at"]) == parse(&json!(at(last)))
            })
            .collect();
        assert_eq!(talk.len(), 1, "{t}");
        assert_eq!(
            (parse(&talk[0]["started_at"]), parse(&talk[0]["ended_at"])),
            (parse(&json!(at(first))), parse(&json!(at(last))))
        );
        // The timeline does not read the memory audit: the conversation is
        // titled by its own first command.
        assert_eq!(talk[0]["title"], "member ticket comment", "{t}");
    }
    let history = f.get(&format!("/activity/history?{day}")).await;
    let titled = history["sessions"].as_array().unwrap().iter();
    let titled: Vec<_> = titled.filter(|s| s["trace_id"] == conversation).collect();
    assert_eq!(titled[0]["title"], "Notes on the timeline", "{history}");
    // A run still going on runs until now, not until the last thing it
    // recorded; only its last stretch does.
    let runs_on = |timeline: &Value| -> Vec<Value> {
        let mut tickets = timeline["tickets"].as_array().unwrap().iter();
        let on = tickets.find(|t| t["url"] == other).unwrap();
        let work = on["work"].as_array().unwrap().iter();
        work.filter(|b| b["mode"] == "workflow").cloned().collect()
    };
    let stretches = |bars: &[Value]| -> Vec<_> {
        bars.iter()
            .map(|b| (parse(&b["started_at"]), b["running"] == true))
            .collect()
    };
    let running = runs_on(&timeline);
    assert_eq!(
        stretches(&running),
        [
            (other_started.into(), false),
            (resumed.fixed_offset(), true)
        ],
        "{running:?}"
    );
    assert!(parse(&running[1]["ended_at"]) >= parse(&json!(at(-1))));
    // Seen in a window that ended before it resumed, its wait stays open.
    let query = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("start", &(now - chrono::Duration::days(3)).to_rfc3339())
        .append_pair(
            "end",
            &(paused + chrono::Duration::microseconds(1)).to_rfc3339(),
        )
        .finish();
    let past = runs_on(&f.get(&format!("/ticket-timeline?{query}")).await);
    assert_eq!(stretches(&past), stretches(&running), "{past:?}");
    assert_eq!(parse(&past[0]["ended_at"]), paused);
    // A historical window ending before the ticket started has no ticket row,
    // even though it contains the planning conversation.
    let before_start = url::form_urlencoded::Serializer::new(String::new())
        .append_pair(
            "start",
            &(started - chrono::Duration::hours(1)).to_rfc3339(),
        )
        .append_pair(
            "end",
            &(started - chrono::Duration::minutes(1)).to_rfc3339(),
        )
        .finish();
    let historical = f.get(&format!("/ticket-timeline?{before_start}")).await;
    assert_eq!(historical["tickets"], json!([]), "{historical}");

    // Once the CI-only ticket starts, a later attempt counts, while an
    // attempt that finished before it started stays out of the chart.
    owner
        .tickets_put_on_board("acme/demo", "7", input(json!({"lane":"in_progress"})))
        .await
        .unwrap();
    hub.check("acme/demo", "ticket/7", &unstarted_head, Some("success"))
        .await;
    let after_start = f.get(&format!("/ticket-timeline?{day}")).await;
    let current = after_start["tickets"]
        .as_array()
        .unwrap()
        .iter()
        .find(|t| t["url"] == unstarted_ci)
        .unwrap();
    let attempts = current["pulls"][0]["jobs"][0]["attempts"]
        .as_array()
        .unwrap();
    assert_eq!(attempts.len(), 1, "{current}");
    assert_eq!(attempts[0]["attempt"], 2);
    // Later, a window with only the merge of the CI-only ticket's pull request.
    let late = chrono::Utc::now();
    hub.merge("acme/demo", 2, &ci_head, &main).await;
    let query = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("start", &late.to_rfc3339())
        .append_pair("end", &(late + chrono::Duration::days(1)).to_rfc3339())
        .finish();
    let later = f.get(&format!("/ticket-timeline?{query}")).await;
    assert_eq!(later["summary"]["merged_pulls"], 1, "{later}");
    assert!(
        later["tickets"]
            .as_array()
            .unwrap()
            .iter()
            .any(|t| t["url"] == ci_only && t["pulls"][0]["merged_at"].is_string()),
        "{later}"
    );
    hub.stop().await;
}

fn parse(value: &Value) -> chrono::DateTime<chrono::FixedOffset> {
    chrono::DateTime::parse_from_rfc3339(value.as_str().unwrap()).unwrap()
}

#[tokio::test]
async fn github_only_activity_shows_runs_and_the_actual_merge_wait() {
    let f = fixture();
    f.init().await;
    let hub = branvil::test_support::Fixture::new("owner").await;
    hub.workspace("acme").await;
    hub.repository("acme/demo").await;
    f.api.branvil.set(hub.data()).ok().unwrap();
    hub.owner
        .assign_execution_root("acme".into(), f.workspace())
        .await
        .unwrap();
    let ticket = hub
        .ticket(
            "acme/demo",
            json!({"title":"GitHub timeline"}),
            None,
            "in_progress",
        )
        .await;
    let main = hub.commit("acme/demo", "main", None, "a.txt", "main");
    let head = hub.commit("acme/demo", "feat", Some(&main), "a.txt", "change");
    let alice = hub.member("alice").await;
    hub.pull(
        &alice,
        "acme/demo",
        json!({"head":"feat","title":"GitHub timeline","tickets":[{"url":ticket}]}),
    )
    .await;

    let published =
        chrono::DateTime::from_timestamp(chrono::Utc::now().timestamp() + 60, 0).unwrap();
    let at = |minutes| (published + chrono::Duration::minutes(minutes)).to_rfc3339();
    let check = |id, status, conclusion, start, end: Option<i64>| {
        json!({
            "id":id,"name":"clippy-macos","status":status,"conclusion":conclusion,
            "started_at":at(start),"completed_at":end.map(at),
        })
    };
    let previous = check("1", "completed", "failure", 1, Some(2));
    let cancelled = check("2", "completed", "cancelled", 4, Some(9));
    let success = check("3", "completed", "success", 12, Some(16));
    let mut publication = json!({
        "provider":"github","repository":"octo/demo","account":"alice","number":1,
        "state":"open","pushed":head,"sent_title":"GitHub timeline","sent_body":"","sent_state":"open",
        "checks_settled":true,"published_at":at(0),"auto":false,"checks":[cancelled],
        "check_history":{"previous":{"1":previous}, (head.as_str()):{"2":cancelled}},
    });
    let query = url::form_urlencoded::Serializer::new(String::new())
        .append_pair("start", &at(0))
        .append_pair("end", &at(30))
        .finish();
    let read = format!("/ticket-timeline?{query}");

    hub.seed_publication("acme/demo", 1, publication.clone())
        .await;
    let failed = f.get(&read).await;
    let row = &failed["tickets"][0]["pulls"][0]["upstream"];
    assert_eq!(failed["tickets"][0]["url"], ticket);
    assert_eq!(row["host"], "GitHub");
    assert_eq!(row["checks"].as_array().unwrap().len(), 2);
    assert!(row["merge_wait"].is_null());

    publication["checks"] = json!([success]);
    publication["check_history"][&head]["3"] = success;
    hub.seed_publication("acme/demo", 1, publication.clone())
        .await;
    let passed = f.get(&read).await;
    assert_eq!(
        passed["tickets"][0]["pulls"][0]["upstream"]["merge_wait"],
        json!({"started_at":at(16),"ended_at":null})
    );

    publication["state"] = json!("merged");
    publication["merged_head"] = json!(head);
    publication["merged_at"] = json!(at(21));
    hub.seed_publication("acme/demo", 1, publication).await;
    let merged = f.get(&read).await;
    let pull = &merged["tickets"][0]["pulls"][0];
    let row = &pull["upstream"];
    let ids: std::collections::BTreeSet<_> = row["checks"]
        .as_array()
        .unwrap()
        .iter()
        .map(|check| check["id"].as_str().unwrap())
        .collect();
    assert_eq!(ids, ["1", "2", "3"].into());
    assert!(pull["merged_at"].is_null());
    assert_eq!(
        row["merge_wait"],
        json!({"started_at":at(16),"ended_at":at(21)})
    );
    hub.stop().await;
}
