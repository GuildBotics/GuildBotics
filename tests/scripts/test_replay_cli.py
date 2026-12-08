"""Replay judgments through the command line, host window and model gateway."""

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

from guildbotics.intelligences.agent_runtime.wire import (
    HOST_TOKEN_ENV,
    HOST_URL_ENV,
    RESOLVED_GUEST_ENV,
)
from guildbotics.intelligences.decisions.chat_policy import QUESTIONS, QUESTION_VERSION
from tests.guildbotics.entry.host_double import Guest, HostDouble
from tests.guildbotics.entry.model_gateway import ModelGateway

SCRIPT = Path(__file__).resolve().parents[2] / "scripts/evaluate-chat-decision.py"


@pytest.fixture
def replay(tmp_path, monkeypatch, request):
    host = HostDouble(tmp_path / "host")
    request.addfinalizer(host.close)
    gateway = ModelGateway()
    request.addfinalizer(gateway.close)
    gateway.answers = [
        json.dumps(
            {
                "answers": {
                    key: {"type": q.type, "value": "unknown"}
                    for key, q in QUESTIONS.items()
                }
            }
        )
    ]
    guest = Guest(tmp_path / "guest", host, monkeypatch, person_id="alice")
    guest.inference_urls["openai"] = gateway.url
    guest.inference_keys["openai"] = "placeholder"
    guest.model(
        "chat_decision",
        {
            "name": "configured-member-model",
            "model_class": "agno.models.openai.OpenAIChat",
            "parameters": {"id": "replay-model"},
        },
    )
    source = tmp_path / "input.json"
    report = tmp_path / "report.json"

    def run(
        payload,
        person="alice",
        workspace=guest.workspace,
        outside_command=False,
        resolved_person=None,
    ):
        env = guest.environ() if not outside_command else os.environ.copy()
        if outside_command:
            env.pop(HOST_URL_ENV, None)
            env.pop(HOST_TOKEN_ENV, None)
        if resolved_person is not None:
            resolved = Path(env[RESOLVED_GUEST_ENV])
            data = json.loads(resolved.read_text(encoding="utf-8"))
            data["member"]["person_id"] = resolved_person
            resolved.write_text(json.dumps(data), encoding="utf-8")
        source.write_text(json.dumps(payload), encoding="utf-8")
        return subprocess.run(
            [
                sys.executable,
                str(SCRIPT),
                str(source),
                "--workspace",
                str(workspace),
                "--person",
                person,
                "--report",
                str(report),
            ],
            env=env,
            capture_output=True,
            encoding="utf-8",
        )

    return run, report, host, gateway


CASE_SET = {
    "state": {"thread_context_complete": True},
    "cases": [{"id": "c1", "state": {}, "expected_routes": ["agent"]}],
}


def test_case_set_writes_the_same_report_to_stdout_and_disk(replay):
    run, report, host, gateway = replay
    result = run(CASE_SET)

    assert result.returncode == 0, result.stderr
    item = json.loads(result.stdout)
    assert json.loads(report.read_text(encoding="utf-8")) == [item]
    assert item["case"] == "c1" and item["matches_expectation"] is True
    assert item["selection"]["route"] == "agent"
    assert "input" not in item
    assert [request.body["model"] for request in gateway.requests] == ["replay-model"]
    records = [args["payload"] for name, args in host.calls if name == "required_io"]
    assert [record.get("phase", "result") for record in records] == [
        "started",
        "resolved",
        "result",
    ]
    assert host.members == []


def test_saved_judgment_uses_saved_questions_and_keeps_its_original_selection(replay):
    run, _, _, gateway = replay
    selection = {"route": "agent", "reason": "saved"}
    result = run(
        {
            "payload": {
                "evaluation_id": "original",
                "question_version": QUESTION_VERSION,
                "input": {
                    "questions": {key: q.model_dump() for key, q in QUESTIONS.items()},
                    "state": {"thread_context_complete": True},
                },
                "selection": selection,
            }
        }
    )

    assert result.returncode == 0, result.stderr
    assert json.loads(result.stdout)["original_selection"] == selection
    assert len(gateway.requests) == 1


def test_obsolete_saved_questions_are_rejected_before_accessing_the_host(replay):
    run, report, host, gateway = replay
    result = run({"payload": {"question_version": -1}}, outside_command=True)

    assert result.returncode == 2
    assert "older schema" in result.stderr
    assert not report.exists() and host.calls == [] and gateway.requests == []


@pytest.mark.parametrize(
    ("options", "error"),
    [
        ({"person": "bob"}, "outside this command"),
        ({"workspace": Path("/")}, "outside this command"),
        ({"resolved_person": "bob"}, "differs from the resolved member"),
        ({"outside_command": True}, "command environment"),
    ],
)
def test_replay_refuses_requests_outside_its_command(replay, options, error):
    run, report, host, gateway = replay
    result = run(CASE_SET, **options)

    assert result.returncode != 0 and error in result.stderr
    assert not report.exists() and host.calls == [] and gateway.requests == []
