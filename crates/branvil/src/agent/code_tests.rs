use super::*;
use crate::api::MemberApi;
use crate::test_support::{Running, initialize};
#[tokio::test]
async fn member_identity_scope_and_resource_boundaries() {
    let temp = tempfile::tempdir().unwrap();
    initialize(temp.path(), "owner1").unwrap();
    let running = Running::start(
        temp.path(),
        std::sync::Arc::new(crate::vault::Memory::default()),
    )
    .await
    .unwrap();
    let m = running.data.owner();
    m.repos_create_workspace(decode(json!({"name":"test"})).unwrap())
        .await
        .unwrap();
    m.repos_create(decode(json!({"path":"test/repo","labels":["bug"]})).unwrap())
        .await
        .unwrap();
    let service = CodeAgent::new(
        running.data.clone(),
        "test".into(),
        "agent1".into(),
        "Agent One".into(),
    );
    for limit in [0, MAX_LOG_TAIL_BYTES + 1] {
        for logs in [false, true] {
            assert!(matches!(
                service.readiness("not-a-url", logs, limit).await,
                Err(ServiceError::InvalidParameters)
            ));
        }
    }
    assert_eq!(
        service.commit_url("test/repo", "sha"),
        format!(
            "{}/workspaces/test/repos/repo/commits/sha",
            running.data.base_url()
        )
    );
    assert_eq!(
        service.repository_from_remote(&format!(
            "  {}/git/test/repo.git  ",
            running.data.base_url()
        )),
        Some("test/repo".into())
    );
    assert_eq!(
        service.repository_from_remote(&format!("{}/git/test/repo", running.data.base_url())),
        Some("test/repo".into())
    );
    assert_eq!(
        service.repository_from_remote("https://foreign.invalid/git/test/repo.git"),
        None
    );
    assert_eq!(
        service.clone_url("invalid").await.unwrap_err(),
        diagnostic(
            "integrations.branvil.api.not_path",
            [("path", "invalid".into())]
        )
    );
    let foreign = "https://tracker.invalid/T-1";
    assert_eq!(
        CodeAgent::read(&service, Resource::TicketPullRequests, foreign, None, "")
            .await
            .unwrap_err(),
        diagnostic(
            "integrations.branvil.api.foreign_ticket",
            [("url", foreign.into())]
        )
    );
    let tickets = crate::agent::TicketAgent::new(
        running.data.clone(),
        "test".into(),
        "agent1".into(),
        "Agent One".into(),
    );
    let request = || CreateTicket {
        tracker: "test/repo".into(),
        title: "ticket".into(),
        body: "body".into(),
        labels: vec!["bug".into()],
        interactive: false,
        assignee: None,
        lane: None,
        parent: None,
        blocked_by: vec![],
    };
    let mut undefined = request();
    undefined.labels = vec!["undefined".into()];
    let label_error = tickets.create_ticket(undefined).await.unwrap_err();
    assert_eq!(
        label_error.translation_key(),
        "integrations.branvil.api.label_undefined"
    );
    assert!(label_error.translation_args()["message"].contains("undefined"));
    let t = tickets.create_ticket(request()).await.unwrap();
    assert_eq!(t.target.label, "#1");
    let read = TicketAgent::read(&tickets, Resource::Tickets, &t.target.url, None, "")
        .await
        .unwrap();
    assert_eq!(read.items()[0]["repository"], "test/repo");
    assert!(read.items()[0]["assignee"].is_null());
    let c = TicketAgent::comment(&tickets, &t.target.url, "comment \n", None)
        .await
        .unwrap();
    let read = TicketAgent::read(&tickets, Resource::TicketComments, &t.target.url, None, "")
        .await
        .unwrap();
    assert_eq!(read.items()[0]["body"], "comment");
    assert_eq!(read.items()[0]["author"], "agent1");
    assert_eq!(read.items()[0]["id"], c.view.id);
    TicketAgent::add_reaction(&tickets, &t.target.url, &c.view.id, SemanticReaction::Ack)
        .await
        .unwrap();
    // An archived repository refuses the member's writes with its own
    // guidance and still answers reads.
    let archive = |revision: u64, archived: bool| {
        decode(json!({"revision": revision, "archived": archived})).unwrap()
    };
    let revision = m.repos_get("test/repo").await.unwrap().revision;
    m.repos_update("test/repo", archive(revision, true))
        .await
        .unwrap();
    let refused = TicketAgent::comment(&tickets, &t.target.url, "late", None)
        .await
        .unwrap_err();
    assert_eq!(
        refused.translation_key(),
        "integrations.branvil.api.repo_archived"
    );
    assert!(refused.translation_args()["message"].contains("test/repo"));
    TicketAgent::read(&tickets, Resource::Tickets, &t.target.url, None, "")
        .await
        .unwrap();
    m.repos_update("test/repo", archive(revision + 1, false))
        .await
        .unwrap();
    assert!(
        TicketAgent::read(
            &tickets,
            Resource::Tickets,
            &t.target.url.replace("/tickets/", "/pulls/"),
            None,
            ""
        )
        .await
        .is_err()
    );
    assert!(
        TicketAgent::read(&tickets, Resource::PullRequests, &t.target.url, None, "")
            .await
            .is_err()
    );
    // The owner is not an agent, so a member named like it cannot act.
    let owner_named = crate::agent::TicketAgent::new(
        running.data.clone(),
        "test".into(),
        "owner1".into(),
        "Owner".into(),
    );
    assert_eq!(
        owner_named
            .create_ticket(request())
            .await
            .unwrap_err()
            .translation_key(),
        "integrations.branvil.api.refused"
    );
    let outside = crate::agent::TicketAgent::new(
        running.data.clone(),
        "other".into(),
        "agent1".into(),
        "Agent One".into(),
    );
    assert_eq!(
        outside.create_ticket(request()).await.unwrap_err(),
        ServiceError::OutOfScope
    );
    let outside = crate::agent::TicketAgent::new(
        running.data.clone(),
        "other".into(),
        "agent1".into(),
        "Agent One".into(),
    );
    let outside_read = TicketAgent::read(&outside, Resource::Tickets, &t.target.url, None, "")
        .await
        .unwrap();
    assert_eq!(outside_read.items()[0]["url"], t.target.url);
    assert_eq!(outside_read.items()[0]["lane"], "new");
    tickets.create_ticket(request()).await.unwrap();
    let first = TicketAgent::read(
        &tickets,
        Resource::TrackerTickets,
        "test/repo",
        Some(&json!({"page_size":1})),
        "",
    )
    .await
    .unwrap();
    let cursor = first.continuation().unwrap();
    let second = TicketAgent::read(
        &tickets,
        Resource::TrackerTickets,
        "test/repo",
        Some(&json!({"page_size":1})),
        cursor,
    )
    .await
    .unwrap();
    assert_ne!(first.items()[0]["key"], second.items()[0]["key"]);
    assert!(
        TicketAgent::read(
            &tickets,
            Resource::TrackerTickets,
            "test/repo",
            Some(&json!({"page_size":1,"label":"bug"})),
            cursor
        )
        .await
        .is_err()
    );
    running.stop().await.unwrap();
}

#[tokio::test]
async fn interactive_links_are_read_only_after_pull_patrol_selects_work() {
    let fixture = crate::test_support::Fixture::new("owner1").await;
    let running = &fixture.running;
    let service = CodeAgent::new(
        running.data.clone(),
        "test".into(),
        "aiko".into(),
        "Aiko".into(),
    );
    // The patrol reads the repository's review limit, so it exists; its pull
    // request 1 does not.
    let owner = running.data.owner();
    owner
        .repos_create_workspace(decode(json!({"name":"test"})).unwrap())
        .await
        .unwrap();
    owner
        .repos_create(decode(json!({"path":"test/repo"})).unwrap())
        .await
        .unwrap();
    let mut pull = json!({"url":format!("{}/workspaces/test/repos/repo/pulls/1", running.data.base_url()),"repository":"test/repo","author":"aiko","head_sha":"head","state":"open","tickets":[{"url":format!("{}/workspaces/test/repos/repo/tickets/999",running.data.base_url())}]});
    for patch in [
        json!({}),
        json!({"draft":true}),
        json!({"state":"closed"}),
        json!({"head_sha":""}),
        json!({"repository":"outside/repo"}),
    ] {
        let mut inactive = pull.clone();
        inactive
            .as_object_mut()
            .unwrap()
            .extend(patch.as_object().unwrap().clone());
        assert!(
            service
                .pull_work(&inactive, &json!({}), &RunHistory::default())
                .await
                .unwrap()
                .is_none()
        );
    }
    pull["unanswered"] = json!([{"kind":"comment","id":"c"}]);
    let activity = json!({"comments":[{"author":"human","created_at":"2026-01-01T00:00:00Z"}]});
    assert!(matches!(
        service.pull_work(&pull, &activity, &RunHistory::default()).await,
        Err(ref error) if error.is_not_found()
    ));
    pull["author"] = json!("human");
    pull["reviewers"] = json!(["aiko"]);
    assert!(
        service
            .pull_work(&pull, &json!({}), &RunHistory::default())
            .await
            .unwrap()
            .is_some()
    );
    pull["author"] = json!("aiko");
    let ticket = owner
        .tickets_create_ticket(
            "test/repo",
            decode(json!({"title":"interactive","body":"","interactive":true})).unwrap(),
        )
        .await
        .unwrap();
    let base = fixture.commit("test/repo", "main", None, "a", "base");
    fixture.commit("test/repo", "feature", Some(&base), "a", "head");
    let url = fixture.pull(&owner, "test/repo", json!({"head":"feature","base":"main","title":"Work","body":"","tickets":[{"url":ticket.url,"closes":false}]})).await;
    pull["url"] = json!(url);
    assert!(
        service
            .pull_work(&pull, &activity, &RunHistory::default())
            .await
            .unwrap()
            .is_none()
    );
    fixture.stop().await;
}

#[test]
fn pull_numbers_have_the_frozen_canonical_decimal_shape() {
    for good in ["1", "9999999999"] {
        assert!(number(good).is_ok());
    }
    for bad in ["", "0", "01", "+1", "10000000000", "-1", "１"] {
        assert!(number(bad).is_err(), "{bad}");
    }
}

async fn token_labels(owner: &MemberApi, name: &str) -> Vec<String> {
    let page = owner.page("labels".into(), Some(100), None).unwrap();
    let tokens = owner.members_list_tokens(name.into(), page).await.unwrap();
    tokens.items.into_iter().map(|t| t.label).collect()
}

#[tokio::test]
async fn git_credential_lends_one_agent_token_until_the_service_is_closed() {
    let temp = tempfile::tempdir().unwrap();
    initialize(temp.path(), "owner1").unwrap();
    let running = Running::start(
        temp.path(),
        std::sync::Arc::new(crate::vault::Memory::default()),
    )
    .await
    .unwrap();
    let data = &running.data;
    let owner = data.owner();
    owner
        .repos_create_workspace(decode(json!({"name":"test"})).unwrap())
        .await
        .unwrap();
    owner
        .repos_create(decode(json!({"path":"test/repo"})).unwrap())
        .await
        .unwrap();
    let service = CodeAgent::new(data.clone(), "test".into(), "aiko".into(), "Aiko".into());
    let lent = service.git_credential().await.unwrap().unwrap();
    let again = service.git_credential().await.unwrap().unwrap();
    assert_eq!(lent.username, "aiko");
    assert_eq!(again.password, lent.password);
    assert_eq!(token_labels(&owner, "aiko").await, ["guildbotics-git"]);
    // The token authenticates the agent over HTTP and over Git.
    let member = || crate::test_support::token_member(data, &lent.password);
    assert_eq!(member().await.as_deref(), Some("aiko"));
    let refs = format!(
        "{}/git/test/repo.git/info/refs?service=git-upload-pack",
        data.base_url()
    );
    let client = reqwest::Client::builder().no_proxy().build().unwrap();
    let git = |password: &str| {
        client
            .get(&refs)
            .basic_auth(&lent.username, Some(password))
            .send()
    };
    assert!(git(&lent.password).await.unwrap().status().is_success());
    assert_eq!(git("wrong").await.unwrap().status().as_u16(), 401);
    CodeAgent::aclose(&service).await.unwrap();
    assert!(token_labels(&owner, "aiko").await.is_empty());
    assert_eq!(member().await, None);
    // A second close, after the token is gone, still succeeds.
    CodeAgent::aclose(&service).await.unwrap();
    // A service used again after its close lends a new token, not the revoked one.
    let renewed = service.git_credential().await.unwrap().unwrap();
    assert_ne!(renewed.password, lent.password);
    assert!(git(&renewed.password).await.unwrap().status().is_success());
    CodeAgent::aclose(&service).await.unwrap();
    assert!(token_labels(&owner, "aiko").await.is_empty());
    // A close that cannot revoke keeps the run's outcome; the token is left
    // to the revocation at the next start.
    service.git_credential().await.unwrap().unwrap();
    assert_eq!(data.revoke_labelled("unrelated").await.unwrap(), 0);
    let left = data.clone();
    running.stop().await.unwrap();
    CodeAgent::aclose(&service).await.unwrap();
    assert!(left.revoke_labelled(super::GIT_TOKEN_LABEL).await.is_err());
}
