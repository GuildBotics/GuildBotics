use super::*;

#[test]
fn a_process_whose_input_is_known_leaves_it_to_the_sdk() {
    use microsandbox::sandbox::exec::StdinMode;
    for bytes in [vec![], vec![7; 5 * 1024 * 1024 + 73]] {
        let options = batch(
            Default::default(),
            &["-c".to_owned(), "true".to_owned()],
            "/work",
            [("KEY".to_owned(), "value".to_owned())],
            bytes.as_slice(),
        )
        .build()
        .unwrap();
        assert_eq!(options.args, ["-c", "true"]);
        assert_eq!(options.cwd.as_deref(), Some("/work"));
        assert_eq!(options.env[0].key, "KEY");
        assert_eq!(options.env[0].value, "value");
        assert!(matches!(options.stdin, StdinMode::Bytes(sent) if sent == bytes));
    }
}

struct Events(std::collections::VecDeque<ExecEvent>);
impl CommandEvents for Events {
    async fn next(&mut self) -> Option<ExecEvent> {
        self.0.pop_front()
    }
}

#[tokio::test]
async fn guest_output_keeps_exit_status_and_failure_categories() {
    let mut events = Events(
        [
            ExecEvent::Stdout(b"abc".to_vec().into()),
            ExecEvent::Stderr(b"cause".to_vec().into()),
            ExecEvent::Exited { code: 7 },
        ]
        .into(),
    );
    let output = read_guest_output(&mut events, 3).await.unwrap();
    assert_eq!(output.code, 7);
    assert_eq!(output.stdout, b"abc");
    assert_eq!(output.stderr, b"cause");
    for (event, limit, key) in [
        (
            Some(ExecEvent::Stdout(vec![0; 4].into())),
            3,
            "capabilities.member_git.guest_stdout_limit",
        ),
        (
            Some(ExecEvent::Stderr(vec![0; (1 << 24) + 1].into())),
            3,
            "capabilities.member_git.guest_stderr_limit",
        ),
        (None, 3, "capabilities.member_git.guest_stream_closed"),
    ] {
        let mut events = Events(event.into_iter().collect());
        assert!(
            matches!(read_guest_output(&mut events, limit).await, Err(Failure::Command(Sentence::Key(actual, _))) if actual == key)
        );
    }
}
