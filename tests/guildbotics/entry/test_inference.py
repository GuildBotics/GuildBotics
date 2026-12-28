"""A brain's inference, from the entry: what a command's model slot asks the
provider through the gateway the host lent, what the host records of it,
and how the chat judgment decides on what its brain answered."""

from __future__ import annotations

import asyncio
import json
import os
import signal
import threading
from pathlib import Path
from typing import Any

import pytest

import guildbotics.templates.commands.workflows.chat_conversation_workflow as workflow
from guildbotics.guest import interruption
from guildbotics.intelligences.decisions.chat_policy import QUESTIONS
from tests.guildbotics.entry.answers import codex_answering
from tests.guildbotics.entry.fake_tools import received
from tests.guildbotics.entry.host_double import Refused
from tests.guildbotics.entry.model_gateway import GatewayRequest
from tests.guildbotics.entry.test_member_services import SNAPSHOT, chat_turn

ASK = "---\nbrain: default\n---\nHello\n"

# -- a model slot ----------------------------------------------------------

#: What each provider answers "answer" with, and where its SDK asks.
PROVIDERS: dict[str, tuple[str, str, str, Any]] = {
    "openai": (
        "agno.models.openai.OpenAIChat",
        "/v1/chat/completions",
        "authorization",
        "answer",
    ),
    "anthropic": (
        "agno.models.anthropic.Claude",
        "/v1/messages",
        "x-api-key",
        {
            "id": "msg_1",
            "type": "message",
            "role": "assistant",
            "model": "model-test",
            "content": [{"type": "text", "text": "answer"}],
            "stop_reason": "end_turn",
            "stop_sequence": None,
            "usage": {"input_tokens": 3, "output_tokens": 2},
        },
    ),
    "gemini": (
        "agno.models.google.Gemini",
        "/v1beta/models/model-test:generateContent",
        "x-goog-api-key",
        {
            "candidates": [
                {
                    "content": {"parts": [{"text": "answer"}], "role": "model"},
                    "finishReason": "STOP",
                    "index": 0,
                }
            ],
            "usageMetadata": {
                "promptTokenCount": 3,
                "candidatesTokenCount": 2,
                "totalTokenCount": 5,
            },
        },
    ),
}


def lend(guest, gateway, provider: str, slot: str = "default", **parameters) -> None:
    """Resolve ``slot`` to a model of ``provider``, reached through the
    gateway at the URL the host lends that provider."""
    model_class, _, _, _ = PROVIDERS[provider]
    url = gateway.url if provider == "openai" else gateway.url.removesuffix("/v1")
    guest.inference_urls[provider] = url
    guest.inference_keys[provider] = "placeholder"
    guest.model(
        slot,
        {
            "name": f"{provider}/default.yml",
            "model_class": model_class,
            "parameters": {"id": "model-test", **parameters},
        },
    )


@pytest.mark.asyncio
@pytest.mark.parametrize("provider", PROVIDERS)
async def test_a_model_is_asked_through_the_gateway_the_host_lent(
    guest, gateway, provider
):
    """The provider's own API, at the lent URL with the lent stand-in key;
    the request, the answer and what it ran on are the host's to record."""
    _, path, header, answer = PROVIDERS[provider]
    lend(guest, gateway, provider)
    # A slot the host could not resolve fails only the brain that selects it.
    guest.brains["broken"] = {
        "kind": "invalid",
        "slot": "broken",
        "definition": {"error": "Unknown model slot"},
    }
    gateway.answers = [answer]
    guest.command("ask", ASK, suffix=".md")

    reply = await guest.run("ask")

    assert reply.failure is None and reply.text_output == "answer"
    (request,) = gateway.requests
    assert request.path.split("?")[0] == path
    assert request.headers[header] == (
        "Bearer placeholder" if provider == "openai" else "placeholder"
    )
    host = guest.host
    acquired = [args for name, args in host.calls if name == "acquire_inference"]
    assert acquired == [{"model_name": f"{provider}/default.yml"}]
    (asked,) = host.io("llm.request")
    assert (asked["brain"], asked["slot"], asked["description"]) == (
        "ask",
        "default",
        "Hello",
    )
    (answered,) = host.io("llm.response")
    assert (answered["content"], answered["model"]) == ("answer", "model-test")
    (summary,) = host.summaries()
    assert (summary.status, summary.tool, summary.model, summary.slot) == (
        "finished",
        provider,
        "model-test",
        "default",
    )
    assert summary.usage
    assert {key: summary.usage[key] for key in ("input_tokens", "output_tokens")} == {
        "input_tokens": 3,
        "output_tokens": 2,
    }


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("overlay", "frontmatter", "args", "sent", "effort", "applied", "unsupported"),
    [
        (
            {"high": {"reasoning_effort": "high", "api_key": "synthetic-secret"}},
            "high",
            (),
            {"model": "gpt-test", "reasoning_effort": "high"},
            "high",
            ["api_key", "reasoning_effort"],
            False,
        ),
        (
            {"high": {"id": "stronger"}, "low": {"id": "faster"}},
            "high",
            ("effort=low",),
            {"model": "faster", "reasoning_effort": None},
            "low",
            ["id"],
            False,
        ),
        (
            {"high": {"id": "stronger"}},
            "high",
            ("effort=default",),
            {"model": "gpt-test", "reasoning_effort": None},
            "",
            [],
            False,
        ),
        (
            {},
            "high",
            (),
            {"model": "gpt-test", "reasoning_effort": None},
            "",
            [],
            True,
        ),
        (
            {"high": {"id": "stronger"}},
            "",
            (),
            {"model": "gpt-test", "reasoning_effort": None},
            "",
            [],
            False,
        ),
    ],
    ids=["frontmatter", "runtime-wins", "runtime-default", "unmapped", "none"],
)
async def test_the_effort_asked_for_overlays_the_models_parameters(
    guest, gateway, overlay, frontmatter, args, sent, effort, applied, unsupported
):
    """The runtime ``effort`` over the frontmatter's; only a level the model
    maps changes what is sent, and the host is told the keys it changed,
    never their values -- the lent key stays the one sent."""
    guest.brains["default"]["definition"]["effort"] = overlay
    guest.command(
        "ask", f"---\nbrain: default\neffort: {frontmatter}\n---\nHello\n", suffix=".md"
    )

    reply = await guest.run("ask", *args)

    assert reply.failure is None
    (request,) = gateway.requests
    assert {key: request.body.get(key) for key in sent} == sent
    assert request.headers["authorization"] == "Bearer placeholder"
    (asked,) = guest.host.io("llm.request")
    assert (asked["effort"]["applied_keys"], asked["effort"]["unsupported"]) == (
        applied,
        unsupported,
    )
    (summary,) = guest.host.summaries()
    assert (summary.effort, summary.model) == (effort, sent["model"])
    assert "synthetic-secret" not in repr(guest.host.calls)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("frontmatter", "args"), [("extreme", ()), ("", ("effort=extreme",))]
)
async def test_an_unknown_effort_is_refused_before_the_model_is_asked(
    guest, gateway, frontmatter, args
):
    guest.command(
        "ask", f"---\nbrain: default\neffort: {frontmatter}\n---\nHello\n", suffix=".md"
    )

    reply = await guest.run("ask", *args)

    assert reply.failure is not None
    assert "Unknown effort 'extreme'" in reply.failure.message
    assert gateway.requests == []


@pytest.mark.asyncio
@pytest.mark.parametrize("restricted", [False, True])
async def test_a_response_class_is_asked_for_as_the_model_can_take_it(
    guest, gateway, restricted
):
    """A model takes the class's schema as its structured output; a
    restricted one takes instructions and schema in the message alone."""
    guest.brains["default"]["definition"]["is_restricted_model"] = restricted
    gateway.answers = [
        json.dumps({"content": "hi", "author": "a", "author_type": "AI"})
    ]
    guest.command(
        "ask",
        "---\nbrain: default\n"
        "response_class: guildbotics.intelligences.common.MessageResponse\n"
        "---\nGreet the owner.\n",
        suffix=".md",
    )

    reply = await guest.run("ask", pipe="Hi there")

    assert reply.failure is None
    assert reply.result == {"content": "hi", "author": "a", "author_type": "AI"}
    (request,) = gateway.requests
    roles = {
        message["role"]: message["content"] for message in request.body["messages"]
    }
    if restricted:
        assert set(roles) == {"user"} and "response_format" not in request.body
        assert "Greet the owner." in roles["user"]
        assert "<MessageResponse Schema>" in roles["user"]
        assert "Hi there" in roles["user"]
    else:
        assert roles["developer"] == "Greet the owner."
        schema = request.body["response_format"]["json_schema"]["schema"]
        assert schema["title"] == "MessageResponse"


@pytest.mark.asyncio
async def test_an_answer_not_of_the_response_class_is_converted_by_the_model(
    guest, gateway
):
    """What does not read as the class goes back to the model once, to be
    converted into it."""
    gateway.answers = [
        "Hi, says aiko.",
        json.dumps({"content": "Hi", "author": "aiko", "author_type": "AI"}),
    ]
    guest.command(
        "ask",
        "---\nbrain: default\n"
        "response_class: guildbotics.intelligences.common.MessageResponse\n"
        "---\nGreet the owner.\n",
        suffix=".md",
    )

    reply = await guest.run("ask")

    assert reply.failure is None
    assert reply.result == {"content": "Hi", "author": "aiko", "author_type": "AI"}
    _, conversion = gateway.requests
    assert "Hi, says aiko." in conversion.prompt()
    assert (
        conversion.body["response_format"]["json_schema"]["schema"]["title"]
        == "MessageResponse"
    )


@pytest.mark.asyncio
@pytest.mark.parametrize("tool", ["openai", "jev"])
async def test_an_inference_the_host_interrupts_is_recorded_as_failed(
    guest, host, gateway, tmp_path, monkeypatch, tool
):
    """The host's ``SIGTERM`` cancels the call to the model or Jev: the call
    is recorded as failed, with no refusal of the provider's, and the command
    as interrupted."""
    asked = threading.Event()
    release = threading.Event()

    def hold(_: GatewayRequest) -> str:
        asked.set()
        release.wait(10)
        return "too late"

    gateway.answers = hold
    name, options = "ask", {}
    if tool == "jev":
        judging(guest, host, gateway, tmp_path)
        name = "workflows/chat_conversation_workflow"
        options = {
            "invocation": chat_turn(),
            "work_kind": "chat",
            "work_identity": "local:C1:T1",
        }
    else:
        guest.command("ask", ASK, suffix=".md")
    # The entry's process is this one: what the request sets is undone.
    monkeypatch.setattr(interruption, "_requested", False)
    handler = signal.getsignal(signal.SIGTERM)
    try:
        run = asyncio.create_task(guest.run(name, serve=True, **options))
        while not asked.is_set():
            assert not run.done(), run.result()
            await asyncio.sleep(0.01)
        os.kill(os.getpid(), signal.SIGTERM)
        reply = await run
    finally:
        signal.signal(signal.SIGTERM, handler)
        release.set()

    assert reply.failure is not None and reply.failure.type == "InterruptedForStop"
    (summary,) = [s for s in host.summaries() if s.tool == tool]
    assert (summary.status, summary.error_category, summary.error_response) == (
        "failed",
        None,
        "",
    )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("source", "suffix", "message"),
    [
        (
            "---\nbrain: missing\n---\nHello\n",
            ".md",
            "Unknown resolved brain slot 'missing'.",
        ),
        (
            "---\nbrain: broken\n---\nHello\n",
            ".md",
            "Invalid brain slot 'broken': Unknown model slot",
        ),
        (
            "from guildbotics.intelligences.functions import get_content\n"
            "async def main(context):\n"
            "    return await get_content(context, 'functions/missing', 'hi')\n",
            ".py",
            "Command 'functions/missing' was not resolved by the host.",
        ),
        (
            "async def main(context):\n"
            "    context.brain_factory.create_brain(\n"
            "        'someone', 'ask', 'en', context.logger, config={'body': 'hi'}\n"
            "    )\n",
            ".py",
            "The guest may only construct its active member's brain.",
        ),
    ],
    ids=["unknown-slot", "invalid-slot", "unresolved-command", "other-member"],
)
async def test_a_brain_the_host_did_not_resolve_is_never_asked(
    guest, gateway, source, suffix, message
):
    guest.brains["broken"] = {
        "kind": "invalid",
        "slot": "broken",
        "definition": {"error": "Unknown model slot"},
    }
    guest.command("ask", source, suffix=suffix)

    reply = await guest.run("ask")

    assert reply.failure is not None and message in reply.failure.message
    assert gateway.requests == []


# -- the chat judgment ---------------------------------------------------------

NOULS = [key for key, question in QUESTIONS.items() if question.type == "noul"]
#: What Jev says of a noul it holds true, false, or cannot tell.
_NOUL = {"true": 0.9, "false": 0.1, "unknown": 0.5}


def distributions(reaction: str = "ack", **truths: str) -> dict[str, Any]:
    """Jev's answers: each question false and the context sufficient, then
    ``truths``; and ``reaction``."""
    values = dict.fromkeys(NOULS, "false") | {"context_sufficient": "true"}
    answers: dict[str, Any] = {
        key: {"type": "noul", "noul": _NOUL[value]}
        for key, value in {**values, **truths}.items()
    }
    criteria = QUESTIONS["reaction"].criteria
    answers["reaction"] = {
        "type": "choice",
        "probabilities": {c: 0.6 if c == reaction else 0.1 for c in criteria},
        "choice": reaction,
        "confidence": 0.6,
    }
    return {"answers": answers, "model": "jev-1", "usage": {"input_tokens": 7}}


def assertions(reaction: str = "ack", **truths: str) -> str:
    """A model's answers, as the judgment's instructions ask for them."""
    values = dict.fromkeys(NOULS, "false") | {"context_sufficient": "true"}
    answers = {
        key: {"type": "noul", "value": value}
        for key, value in {**values, **truths}.items()
    }
    answers["reaction"] = {"type": "choice", "value": reaction}
    return json.dumps({"answers": answers})


def judging(guest, host, gateway, tmp_path: Path, brain: str = "jev") -> Path:
    """The member's chat workflow, judging on ``brain`` (Jev at the gateway,
    unless named otherwise) and responding on Codex; the thread as the
    snapshot left it. Returns Codex's log."""
    log = tmp_path / "codex.log"
    codex_answering(host, log, '{"status": "done"}')
    if brain == "jev":
        guest.brains["chat_decision"] = {"kind": "jev", "slot": "jev-latest"}
        guest.inference_urls["jev"] = gateway.url.removesuffix("/v1")
        guest.inference_keys["jev"] = "jev-key"
    guest.ai_cli("agent", "codex", effort={"high": {"effort": "high"}})
    guest.command(
        "workflows/chat_conversation_workflow",
        Path(workflow.__file__).read_text(encoding="utf-8"),
    )
    guest.command(
        "functions/handle_chat_event",
        "---\nbrain: agent\n---\nAnswer the thread.\n",
        suffix=".md",
    )
    guest.clone_paths = {"aiko": str(guest.workspace)}
    host.answer_member(("chat",), {})
    host.answer_member(("chat", "updates"), {"status": "up_to_date"})
    host.answer_member(("chat", "inspect"), {"messages": SNAPSHOT, "next_cursor": ""})
    host.completed = True
    return log


async def judge(guest, effort: str = "default", **prompt: Any):
    """Run the workflow for the chat event the host selected, the turn at
    ``effort`` and its prompt overridden by ``prompt``."""
    invocation = chat_turn(**prompt)
    invocation.payload["effort"] = effort
    return await guest.run(
        "workflows/chat_conversation_workflow",
        invocation=invocation,
        work_kind="chat",
        work_identity="local:C1:T1",
    )


def evaluated(host) -> dict[str, Any]:
    (payload,) = [
        a["payload"] for name, a in host.calls if name == "decision_evaluated"
    ]
    return payload


def stored(host, phase: str) -> dict[str, Any]:
    (payload,) = [
        a["payload"]
        for name, a in host.calls
        if name == "required_io" and a["payload"].get("phase", "result") == phase
    ]
    return payload


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("engine", "parameters", "model"),
    [
        (
            "model",
            {"id": "model-test", "max_tokens": 1024, "thinking": {"type": "enabled"}},
            "model-test",
        ),
        ("ai_cli", {"model": "gpt-cli", "effort": "low"}, "gpt-cli"),
        ("jev", None, "jev-1"),
    ],
)
async def test_the_judgment_records_the_brain_it_resolved_and_what_it_answered(
    guest, host, gateway, tmp_path, engine, parameters, model
):
    """Before it is asked, the brain the judgment runs on is recorded with
    its public settings alone; its answers then decide the route."""
    log = judging(guest, host, gateway, tmp_path, brain=engine)
    if engine == "model":
        lend(
            guest,
            gateway,
            "anthropic",
            slot="chat_decision",
            max_tokens=1024,
            thinking={"type": "enabled", "token": "private-inline-key"},
            api_key="private-inline-key",
        )
        gateway.answers = [
            PROVIDERS["anthropic"][3]
            | {"content": [{"type": "text", "text": assertions()}]}
        ]
    elif engine == "ai_cli":
        guest.ai_cli(
            "chat_decision",
            "codex",
            parameters={**parameters, "env": {"KEY": "private-inline-key"}},
        )
    else:
        gateway.answers = [distributions()]

    reply = await judge(guest)

    assert reply.failure is None
    resolved = stored(host, "resolved")["configuration"]
    if parameters:
        assert resolved["parameters"] == parameters
    else:
        assert resolved["provider"] == "jev"
        (request,) = gateway.requests
        assert request.path == "/systemone"
        assert request.headers["authorization"] == "Bearer jev-key"
        assert set(request.body["questions"]) == set(QUESTIONS)
    assert "private-inline-key" not in repr(host.calls)
    if engine == "ai_cli":
        # An AI CLI tool cannot judge yet: the judgment runs its brain with
        # no working directory, which a turn needs (reported separately).
        return
    assert received(log, "turn/start") == []
    decision = evaluated(host)
    # The input, the brain, then the decision on that very input.
    records = [a for name, a in host.calls if name == "required_io"]
    assert [a["record_id"] for a in records] == [
        decision["evaluation_id"] + suffix for suffix in ("0", "1", "")
    ]
    assert records[-1]["payload"]["input"] == records[0]["payload"]["input"]
    assert (decision["route"], decision["reason"], decision["error"]) == (
        "reaction-only",
        "reaction",
        "",
    )
    assert decision["model"] == model


@pytest.mark.asyncio
@pytest.mark.parametrize("engine", ["jev", *PROVIDERS])
async def test_a_judgment_is_told_people_by_name_and_nothing_that_routes_the_run(
    guest, host, gateway, tmp_path, engine
):
    """What leaves for the judgment, also when no reply follows: who wrote
    and who is mentioned by name, and what the run has already done, without
    accounts and without the IDs that only route or record the run."""
    log = judging(guest, host, gateway, tmp_path)
    answer: Any = distributions("none")
    if engine != "jev":
        lend(guest, gateway, engine, slot="chat_decision")
        said = assertions("none")
        answer = {
            "openai": said,
            "anthropic": PROVIDERS["anthropic"][3]
            | {"content": [{"type": "text", "text": said}]},
            "gemini": {
                "candidates": [
                    {
                        "content": {"parts": [{"text": said}], "role": "model"},
                        "finishReason": "STOP",
                        "index": 0,
                    }
                ]
            },
        }[engine]
    gateway.answers = [answer]
    host.evidence = [
        {"type": "chat_batch", "payload": {"event_ids": ["E-batch"]}},
        {
            "type": "work_instruction",
            "payload": [
                {
                    "kind": "ticket",
                    "url": "https://code.example/tickets/7",
                    "channel_id": "C-instruction",
                    "event_id": "E-instruction",
                    "text": "@aiko please",
                }
            ],
        },
        {
            "type": "chat_reply",
            "payload": {
                "service": "local",
                "channel_id": "C-reply",
                "thread_id": "T-reply",
                "message_id": "M0",
                "text": "@yuki can you help?",
            },
        },
    ]

    reply = await judge(
        guest,
        unprocessed_messages=[{"content": "Thanks, @yuki", "author": "owner"}],
        event_ids=["E-unprocessed"],
    )

    assert reply.failure is None and received(log, "turn/start") == []
    (request,) = gateway.requests
    sent = json.dumps(request.body)
    for account_or_id in ("local-", "C-", "T-", "E-", "run-1", "source_snapshot"):
        assert account_or_id not in sent
    assert "Thanks, @yuki" in sent and "owner" in sent
    state = stored(host, "started")["input"]["state"]
    assert set(state) == {
        "unprocessed_messages",
        "thread_context",
        "thread_context_complete",
        "previous_thread_context",
        "chat_participation",
        "member",
        "reaction_target",
        "previous_outcomes",
    }
    assert state["previous_outcomes"] == [
        {
            "type": "work_instruction",
            "payload": [
                {
                    "kind": "ticket",
                    "url": "https://code.example/tickets/7",
                    "text": "@aiko please",
                }
            ],
        },
        {
            "type": "chat_reply",
            "payload": {"message_id": "M0", "text": "@yuki can you help?"},
        },
    ]


def _contradictory() -> dict[str, Any]:
    answer = distributions()
    answer["answers"]["reaction"]["choice"] = "agree"
    return answer


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("case", "error", "category"),
    [
        ("rate limited", "evaluation_failed", "rate_limit"),
        ("refused login", "authentication_error", "authentication"),
        ("another Jev", "invalid_response", None),
        ("contradictory", "invalid_response", None),
        ("model unsure", "invalid_response", None),
    ],
)
async def test_a_judgment_without_valid_answers_leaves_the_event_to_the_agent(
    guest, host, gateway, tmp_path, case, error, category
):
    """Whatever keeps the brain from answering, or makes its answers
    unusable, is recorded by its code alone, and the agent responds."""
    log = judging(guest, host, gateway, tmp_path)
    if case == "rate limited":
        gateway.answers = [(429, {"error": "private-jev-response"})]
    elif case == "refused login":
        gateway.answers = [(401, {"error": "private-jev-response"})]
    elif case == "another Jev":
        guest.brains["chat_decision"]["slot"] = "jev-preview"
    elif case == "contradictory":
        gateway.answers = [_contradictory()]
    else:
        lend(guest, gateway, "openai", slot="chat_decision")
        gateway.answers = [assertions(pending_request="maybe")]

    reply = await judge(guest)

    assert reply.failure is None
    assert len(received(log, "turn/start")) == 1
    decision = evaluated(host)
    assert (decision["route"], decision["reason"], decision["error"]) == (
        "agent",
        "invalid",
        error,
    )
    assert "private-jev-response" not in repr(stored(host, "result"))
    failed = [s for s in host.summaries() if s.tool == "jev"]
    if category:
        (summary,) = failed
        assert (summary.status, summary.error_category) == ("failed", category)
        assert "private-jev-response" in summary.error_response
    elif case == "another Jev":
        assert gateway.requests == []


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("refused", "asked"),
    [("started", 0), ("resolved", 0), ("result", 1), ("incomplete input", 0)],
)
async def test_a_judgment_that_cannot_be_recorded_leaves_the_event_to_the_agent(
    guest, host, gateway, tmp_path, refused, asked
):
    """Only a judgment whose input and decision the host stored may skip
    the agent; a record refused before the brain is asked keeps it unasked,
    as does a batch the host could not complete."""
    log = judging(guest, host, gateway, tmp_path)
    gateway.answers = [distributions()]

    def required_io(arguments: dict[str, Any]) -> None:
        if arguments["payload"].get("phase", "result") == refused:
            raise Refused("Required IO store unavailable")

    host.on("required_io", required_io)

    if refused == "incomplete input":
        reply = await judge(guest, thread_context_complete=False)
    else:
        reply = await judge(guest)

    assert reply.failure is None
    assert len(received(log, "turn/start")) == 1
    assert len(gateway.requests) == asked
    decision = evaluated(host)
    assert (decision["route"], decision["reason"], decision["error"]) == (
        "agent",
        "invalid",
        "incomplete_input" if refused == "incomplete input" else "recording_failed",
    )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("effort", "truths", "responded"),
    [
        ("", {"pending_request": "true", "work_files": "true"}, "high"),
        ("high", {"pending_request": "true"}, "high"),
        ("default", {"pending_request": "true", "work_files": "unknown"}, None),
        ("", {"context_sufficient": "unknown"}, None),
        ("extreme", {"pending_request": "true", "work_files": "true"}, "high"),
    ],
    ids=["work-raises", "never-lowered", "unknown-work-keeps", "no-context", "unknown"],
)
async def test_the_agent_responds_at_the_effort_the_judgment_raised_it_to(
    guest, host, gateway, tmp_path, effort, truths, responded
):
    """The work the judgment found raises the turn's effort, never lowers
    it; work it cannot tell leaves the effort the host asked for, and an
    effort the host stored that is no level is no effort."""
    log = judging(guest, host, gateway, tmp_path)
    gateway.answers = [distributions(**truths)]

    reply = await judge(guest, effort=effort)

    assert reply.failure is None
    (response,) = received(log, "turn/start")
    assert response.get("effort") == responded
