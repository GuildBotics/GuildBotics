"""Replay judgments through the command line, host window and model gateway."""

import json
import runpy
import sys
from pathlib import Path

import pytest

import guildbotics.intelligences.brains.inference as inference_runtime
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
        guest.boot(guest.facts())
        if resolved_person is not None:
            resolved = guest.root / "resolved.json"
            data = json.loads(resolved.read_text(encoding="utf-8"))
            data["member"]["person_id"] = resolved_person
            resolved.write_text(json.dumps(data), encoding="utf-8")
        source.write_text(json.dumps(payload), encoding="utf-8")
        with monkeypatch.context() as case:
            if outside_command:
                case.delenv(HOST_URL_ENV)
                case.delenv(HOST_TOKEN_ENV)
                case.delenv(RESOLVED_GUEST_ENV)
            # The CLI installs process-wide inference; restore it after this invocation.
            case.setattr(inference_runtime, "_installed", None)
            case.setattr(
                sys,
                "argv",
                [
                    str(SCRIPT),
                    str(source),
                    "--workspace",
                    str(workspace),
                    "--person",
                    person,
                    "--report",
                    str(report),
                ],
            )
            runpy.run_path(str(SCRIPT), run_name="__main__")

    return run, report, host, gateway


CASE_SET = {
    "state": {"thread_context_complete": True},
    "cases": [{"id": "c1", "state": {}, "expected_routes": ["agent"]}],
}


def test_case_set_writes_the_same_report_to_stdout_and_disk(replay, capsys):
    run, report, host, gateway = replay
    run(CASE_SET)

    item = json.loads(capsys.readouterr().out)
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


@pytest.mark.parametrize(
    ("route", "reason", "matches"),
    [
        ("agent", "context", True),
        ("agent", "request", False),
        ("no-op", "context", False),
    ],
)
def test_case_requires_both_expected_route_and_reason(
    replay, capsys, route, reason, matches
):
    run, _, _, _ = replay
    case = {
        **CASE_SET["cases"][0],
        "expected_routes": [route],
        "expected_reason": reason,
    }
    run({**CASE_SET, "cases": [case]})

    item = json.loads(capsys.readouterr().out)
    assert item["selection"]["route"] == "agent"
    assert item["selection"]["reason"] == "context"
    assert item["matches_expectation"] is matches


def test_saved_judgment_uses_saved_questions_and_keeps_its_original_selection(
    replay, capsys
):
    run, _, _, gateway = replay
    selection = {"route": "agent", "reason": "saved"}
    run(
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

    assert json.loads(capsys.readouterr().out)["original_selection"] == selection
    assert len(gateway.requests) == 1


OLD_STATE = {
    "thread_context_complete": True,
    "participant_labels": {"local-owner": "owner"},
    "previous_outcomes": [
        {
            "type": "work_instruction",
            "payload": [{"author_id": "local-owner", "text": "@local-yuki go"}],
        }
    ],
}


@pytest.mark.parametrize(
    "saved",
    [
        {"payload": {"question_version": "chat-8", "input": {"state": OLD_STATE}}},
        # An export of the Hub, now and before it told the version.
        {
            "state": {},
            "cases": [
                {
                    "id": "c1",
                    "question_version": "chat-8",
                    "state": OLD_STATE,
                    "original_selection": {"route": "agent"},
                }
            ],
        },
        {
            "state": {},
            "cases": [
                {
                    "id": "c1",
                    "state": OLD_STATE,
                    "original_selection": {"route": "agent"},
                }
            ],
        },
    ],
)
def test_a_judgment_saved_by_an_older_version_is_sent_nowhere(replay, capsys, saved):
    run, report, host, gateway = replay
    with pytest.raises(SystemExit) as error:
        run(saved)

    assert error.value.code == 2
    assert "older schema" in capsys.readouterr().err
    assert not report.exists() and host.calls == [] and gateway.requests == []


@pytest.mark.parametrize(
    ("options", "error_type", "error"),
    [
        ({"person": "bob"}, ValueError, "outside this command"),
        ({"workspace": Path("/")}, ValueError, "outside this command"),
        ({"resolved_person": "bob"}, ValueError, "differs from the resolved member"),
        ({"outside_command": True}, RuntimeError, "command environment"),
    ],
)
def test_replay_refuses_requests_outside_its_command(
    replay, options, error_type, error
):
    run, report, host, gateway = replay
    with pytest.raises(error_type, match=error):
        run(CASE_SET, **options)

    assert not report.exists() and host.calls == [] and gateway.requests == []


def test_replay_hub_export(replay, capsys):
    run, _, _, gateway = replay
    source = Path(__file__).with_name("decision-export.json")
    payload = json.loads(source.read_text(encoding="utf-8"))
    payload["cases"][0]["question_version"] = QUESTION_VERSION
    run(payload)
    item = json.loads(capsys.readouterr().out)
    case = payload["cases"][0]
    assert item["case"] == case["id"]
    assert item["original_selection"] == case["original_selection"]
    assert len(gateway.requests) == 1
