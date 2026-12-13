"""Commands of every kind, as the host has the environment run them: the
main command it resolved, the subcommands its table names, their arguments
and input, and what reaches the member's brains."""

from __future__ import annotations

import asyncio
import base64
import builtins
import json
import sys
import textwrap
from pathlib import Path

import pytest

from tests.guildbotics.entry.answers import codex_answering
from tests.guildbotics.entry.fake_tools import received


def _source(text: str) -> str:
    return textwrap.dedent(text).strip() + "\n"


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("source", "args", "expected"),
    [
        (
            "---\nbrain: none\n---\nTranslate from ${source} to ${target}.\n",
            ["source=English", "target=Japanese"],
            "Translate from English to Japanese.",
        ),
        (
            "---\nbrain: none\ntemplate_engine: jinja2\n---\n"
            "{% if target %}Into {{ target }}{% else %}Into English{% endif %}\n",
            [],
            "Into English",
        ),
        (
            "---\nbrain: none\ntemplate_engine: jinja2\n---\n"
            "{% if target %}Into {{ target }}{% else %}Into English{% endif %}\n",
            ["target=Chinese"],
            "Into Chinese",
        ),
        (
            "---\nbrain: none\n---\nMain start for {{1}}\n",
            ["ARG"],
            "Main start for ARG",
        ),
    ],
)
async def test_a_prompt_without_a_brain_renders_its_arguments(
    guest, source, args, expected
):
    guest.command("render", source, suffix=".md")

    reply = await guest.run("render", *args)

    assert reply.failure is None
    assert reply.text_output.strip() == expected


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("language", "name"), [("ja", "日本語"), ("en", "English"), ("fr", "français")]
)
async def test_a_template_reads_the_member_and_the_language_the_host_resolved(
    guest, language, name
):
    guest.language = language
    guest.member = {"name": "Aiko Test"}
    guest.__post_init__()
    guest.command(
        "context-info",
        _source(
            """
            ---
            brain: none
            template_engine: jinja2
            ---
            {{ context.language_code }} {{ context.language_name }}
            {{ context.person.person_id }} {{ context.person.name }}
            {% for member in context.team.members %}- {{ member.person_id }}{% endfor %}
            """
        ),
        suffix=".md",
    )

    reply = await guest.run("context-info")

    assert reply.text_output.split() == [
        language,
        name,
        "aiko",
        "Aiko",
        "Test",
        "-",
        "aiko",
    ]


@pytest.mark.asyncio
async def test_an_agent_prompt_runs_a_turn_where_the_command_works_with_its_args(
    guest, host, tmp_path
):
    log = tmp_path / "codex.log"
    codex_answering(host, log, "summary")
    guest.ai_cli("agent", "codex")
    guest.command(
        "summarize",
        _source(
            """
            ---
            brain: agent
            args:
              file:
                required: true
              language:
                default: Japanese
            ---
            Summarize ${file} in ${language}.
            """
        ),
        suffix=".md",
    )

    reply = await guest.run("summarize", "file=README.md")

    assert reply.text_output == "summary"
    (begin,) = [args for name, args in host.calls if name == "begin_turn"]
    assert begin["cwd"] == guest.workspace.as_posix()
    (turn,) = received(log, "turn/start")
    assert "Summarize README.md in Japanese." in json.dumps(turn["input"])


@pytest.mark.asyncio
async def test_a_pipeline_feeds_scripts_and_a_bundled_function_to_its_template(
    guest, gateway
):
    gateway.answers = [json.dumps({"label": "朝", "reason": "r", "confidence": 0.9})]
    guest.command(
        "greet",
        _source(
            """
            commands:
              - name: current_time
                script: echo "It is 07:00"
              - name: time_of_day
                command: functions/identify_item item_type=時間帯 candidates="朝, 昼, 夜"
              - print: |
                  {% if time_of_day.label == "朝" %}Good morning.{% else %}Hello.{% endif %}
                  {{ current_time }}
            """
        ),
        suffix=".yml",
    )

    reply = await guest.run("greet")

    assert reply.failure is None
    assert reply.text_output.strip() == "Good morning.It is 07:00"
    (request,) = gateway.requests
    assert "It is 07:00" in request.prompt()
    assert "朝, 昼, 夜" in request.prompt()


@pytest.mark.asyncio
async def test_a_script_takes_its_args_its_params_as_variables_and_the_pipe(guest):
    guest.command(
        "tools/echo",
        _source(
            """
            #!/usr/bin/env bash
            set -euo pipefail
            echo "args:$*"
            echo "stdin:$(cat)"
            echo "FOO=${foo:-missing}"
            """
        ),
        suffix=".sh",
    )
    (guest.command_dir / "tools/echo.sh").chmod(0o755)
    guest.command(
        "driver",
        _source(
            """
            ---
            brain: none
            commands:
              - name: shell_output
                path: tools/echo
                params:
                  foo: bar
                args:
                  - alpha
                  - beta
            ---
            ${shell_output}
            """
        ),
        suffix=".md",
    )

    reply = await guest.run("driver", pipe="piped")

    assert reply.text_output.split("\n")[:3] == [
        "args:alpha beta",
        "stdin:piped",
        "FOO=bar",
    ]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("source", "args", "expected"),
    [
        ("def main():\n    return 'Hello, world!'\n", [], ["Hello, world!"]),
        (
            "def main(context, arg1, arg2, key1=None, key2=None):\n"
            "    return [arg1, arg2, key1, key2]\n",
            ["a", "b", "key1=c", "key2=d"],
            ["a", "b", "c", "d"],
        ),
        (
            "def main(context, *args, **kwargs):\n"
            "    return [*args, *(f'{k}={v}' for k, v in kwargs.items())]\n",
            ["a", "b", "key1=c"],
            ["a", "b", "key1=c"],
        ),
        (
            "from __future__ import annotations\n"
            "from dataclasses import dataclass\n"
            "@dataclass\nclass Item:\n    name: str\n"
            "def main():\n    return Item('ok').name\n",
            [],
            ["ok"],
        ),
    ],
)
async def test_a_python_command_is_called_with_its_args(guest, source, args, expected):
    guest.command("hello", source)

    reply = await guest.run("hello", *args)

    assert reply.failure is None
    assert reply.result == (expected if len(expected) > 1 else expected[0])


@pytest.mark.asyncio
async def test_a_python_command_invokes_a_subcommand_and_reads_its_output(guest):
    guest.command("invoked", "---\nbrain: none\n---\nPlaceholder {{1}}\n", suffix=".md")
    guest.command(
        "driver",
        _source(
            """
            async def main(context):
                await context.invoke("invoked", "value")
                return {"invoked": context.shared_state["invoked"], "pipe": context.pipe}
            """
        ),
    )

    reply = await guest.run("driver")

    assert reply.result == {
        "invoked": "Placeholder value",
        "pipe": "Placeholder value",
    }


@pytest.mark.asyncio
async def test_a_markdown_pipeline_hands_each_step_the_pipe(guest, gateway):
    gateway.answers = ["first answer"]
    guest.command(
        "pipeline",
        _source(
            """
            ---
            brain: none
            commands:
              - name: first_payload
                path: first.md
              - name: python_payload
                path: tools/python_step.py
                params:
                  foo: bar
            ---
            ${python_payload}
            """
        ),
        suffix=".md",
    )
    guest.command("first", "---\nbrain: default\n---\nFirst step\n", suffix=".md")
    guest.command(
        "tools/python_step",
        "async def main(context, foo):\n    return f'{context.pipe}/{foo}'\n",
    )

    reply = await guest.run("pipeline", pipe="initial")

    assert reply.text_output.strip() == "first answer/bar"
    (request,) = gateway.requests
    assert "First step" in request.prompt()
    assert "initial" in request.prompt()


@pytest.mark.asyncio
async def test_a_schema_declares_the_response_classes_of_its_prompts(guest, gateway):
    gateway.answers = [
        json.dumps({"items": [{"package": "utils", "line_rate": 0.5}]}),
        json.dumps(
            {
                "tasks": [
                    {"title": "Test utils", "priority": 1},
                    {"title": "Fix flakes", "priority": 2},
                ]
            }
        ),
    ]
    guest.command(
        "coverage",
        _source(
            """
            ---
            schema: |
                class Ranking:
                    package: str
                    line_rate: float

                class Rankings:
                    items: list[Ranking]

                class Task:
                    title: str
                    priority: int

                class TaskList:
                    tasks: list[Task]
            commands:
              - script: echo 'utils,0.5'
              - prompt: Rank the packages by lowest coverage.
                response_class: Rankings
              - name: task_list
                prompt: Propose tasks.
                response_class: TaskList
            template_engine: jinja2
            brain: none
            ---
            {% for task in task_list.tasks %}- {{ task.title }} ({{ task.priority }})
            {% endfor %}
            """
        ),
        suffix=".md",
    )

    reply = await guest.run("coverage")

    assert reply.failure is None
    assert reply.text_output.split("\n")[:2] == ["- Test utils (1)", "- Fix flakes (2)"]
    ranking, tasks = gateway.requests
    assert "utils,0.5" in ranking.prompt()
    assert ranking.body["response_format"]["json_schema"]["schema"]["properties"]
    assert "Test utils" not in tasks.prompt()


@pytest.mark.asyncio
async def test_python_commands_import_as_modules_of_their_own(guest, monkeypatch):
    # A process started with PYTHONDONTWRITEBYTECODE would hide a regression.
    monkeypatch.setattr(sys, "dont_write_bytecode", False)
    import inspect

    monkeypatch.setitem(sys.modules, "inspect", inspect)
    for name in ("alpha/tool", "beta/tool", "inspect"):
        guest.command(name, "def main():\n    return __name__\n")
    guest.command(
        "driver",
        _source(
            """
            async def main(context):
                return [await context.invoke(n) for n in ("alpha/tool", "beta/tool", "inspect")]
            """
        ),
    )

    reply = await guest.run("driver")

    alpha, beta, named_inspect = reply.result
    assert alpha != beta
    assert named_inspect != "inspect"
    assert sys.modules["inspect"] is inspect
    assert list(guest.command_dir.rglob("*.pyc")) == []


@pytest.mark.asyncio
async def test_ask_hands_the_request_to_a_turn_in_the_run_directory(
    guest, host, tmp_path
):
    log = tmp_path / "codex.log"
    codex_answering(host, log, "Review completed.")
    guest.ai_cli("agent", "codex")
    tree = guest.workspace / "run files"
    tree.mkdir()
    request = "Review https://example.org/team/project/pulls/42. 日本語・`$()`\nDo not publish."

    reply = await guest.run("ask", pipe=request, cwd=tree)

    assert reply.result == reply.text_output == "Review completed."
    (begin,) = [args for name, args in host.calls if name == "begin_turn"]
    assert begin["cwd"] == tree.as_posix()
    (turn,) = received(log, "turn/start")
    prompt = turn["input"][0]["text"]
    assert request in prompt
    assert "guildbotics member context --person aiko" in prompt
    assert "{{" not in prompt


def _converting(guest, step: str) -> None:
    guest.command("convert", f"commands:\n  - {step}\n", suffix=".yml")


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("step", "expected"),
    [
        ("to_html:", ["<h1>Heading</h1>", "--base-size-4"]),
        ("to_html: css=custom.css", ["<h1>Heading</h1>", "color: red"]),
        ("to_html: {input: input.md}", ["<h1>From file</h1>"]),
    ],
)
async def test_to_html_renders_the_pipe_or_an_input_file(guest, step, expected):
    (guest.workspace / "custom.css").write_text(".markdown-body { color: red; }")
    (guest.workspace / "input.md").write_text("# From file")
    _converting(guest, step)

    reply = await guest.run("convert", pipe="# Heading")

    assert reply.failure is None
    assert all(part in reply.text_output for part in expected)


@pytest.mark.asyncio
@pytest.mark.usefixtures("symlinks")
async def test_a_converted_document_is_written_at_the_real_path_of_its_output(
    guest, tmp_path, monkeypatch
):
    # Inside the isolated environment `~/Documents/GuildBotics` is a link from
    # the environment's own home to the host's folder, which the user opens.
    home = tmp_path / "guest-home"
    folder = (tmp_path / "host" / "Documents" / "GuildBotics").resolve()
    folder.mkdir(parents=True)
    (home / "Documents").mkdir(parents=True)
    (home / "Documents" / "GuildBotics").symlink_to(folder)
    monkeypatch.setenv("HOME", str(home))
    for output in ("~/Documents/GuildBotics/report.html", "out/report.html"):
        _converting(guest, f"to_html: {output}")

        reply = await guest.run("convert", pipe="sample")

        written = (
            folder / "report.html"
            if output.startswith("~")
            else guest.workspace / output
        )
        assert reply.text_output == str(written)
        assert "<p>sample</p>" in written.read_text(encoding="utf-8")


@pytest.mark.asyncio
@pytest.mark.usefixtures("weasyprint_libraries")
@pytest.mark.parametrize(
    ("step", "source"),
    [
        ("to_pdf: out/doc.pdf", "# PDF Title"),
        (
            "to_pdf: {output: doc.pdf, css: custom.css}",
            "<!DOCTYPE html><html><head><title>Doc</title></head>"
            "<body><h1>Title</h1></body></html>",
        ),
    ],
)
async def test_to_pdf_writes_a_pdf_of_markdown_or_html(guest, step, source):
    (guest.workspace / "custom.css").write_text(".markdown-body { color: blue; }")
    _converting(guest, step)

    reply = await guest.run("convert", pipe=source, wants_result=False)

    assert reply.failure is None
    assert Path(reply.text_output).read_bytes().startswith(b"%PDF")


@pytest.mark.asyncio
@pytest.mark.parametrize("error", [ModuleNotFoundError, OSError])
async def test_to_pdf_without_weasyprint_says_what_it_needs(guest, monkeypatch, error):
    """Packaged sidecars exclude WeasyPrint; the command says so."""
    real_import = builtins.__import__

    def fake_import(name, *args, **kwargs):
        if name == "weasyprint":
            raise error("weasyprint unavailable")
        return real_import(name, *args, **kwargs)

    monkeypatch.setattr(builtins, "__import__", fake_import)
    _converting(guest, "to_pdf:")

    reply = await guest.run("convert", pipe="# PDF")

    assert reply.failure is not None
    assert reply.failure.command
    assert "WeasyPrint native dependencies" in reply.failure.message


_ARGS = "---\nbrain: none\nargs:\n{}\n---\nHello ${{who}}\n"


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("name", "suffix", "source", "args", "message"),
    [
        ("p", ".py", "value = 1\n", [], "must define a callable 'main'"),
        ("p", ".py", "def main(context, one):\n    return one\n", [], "one"),
        ("s", ".sh", "#!/bin/sh\necho no >&2\nexit 3\n", [], "exit code 3. no"),
        ("s", ".sh", "#!/no/such/interpreter\n", [], "could not be executed"),
        ("m", ".md", _ARGS.format("  'bad name': {}"), [], "argument name"),
        ("m", ".md", _ARGS.format("  who: text"), [], "must be a mapping"),
        ("m", ".md", _ARGS.format("  who: {kind: x}"), [], "unsupported fields"),
        ("m", ".md", _ARGS.format("  who: {default: [1]}"), [], "scalar value"),
        ("m", ".md", _ARGS.format("  who: {required: maybe}"), [], "true or false"),
        (
            "m",
            ".md",
            _ARGS.format("  who: {required: true, default: x}"),
            [],
            "required",
        ),
        ("m", ".md", _ARGS.format("  who: {required: true}"), [], "who"),
        ("m", ".md", "---\nargs: [who]\n---\nHello\n", [], "must be a mapping"),
        ("y", ".yml", "commands:\n  - params: [1]\n    print: x\n", [], "mapping"),
        ("y", ".yml", "commands:\n  - args: [1]\n", [], "'path', 'name' or 'script'"),
        ("y", ".yml", "commands:\n  - prompt:\n", [], "missing a path or prompt"),
        ("y", ".yml", "commands:\n  - script:\n", [], "missing a script"),
        (
            "p",
            ".py",
            "async def main(context):\n    await context.invoke('p')\n",
            [],
            "Cyclic command invocation",
        ),
    ],
)
async def test_a_command_the_guest_cannot_run_says_why(
    guest, name, suffix, source, args, message
):
    path = guest.command(name, source, suffix=suffix)
    path.chmod(0o755)

    reply = await guest.run(name, *args)

    assert reply.failure is not None
    assert reply.failure.command
    assert message in reply.failure.message


@pytest.mark.asyncio
async def test_arguments_and_shared_results_fill_a_steps_placeholders(guest):
    guest.command(
        "echo", "def main(context, *args, **kwargs):\n    return [*args, kwargs]\n"
    )
    guest.command("info", "def main():\n    return {'name': 'Ren'}\n")
    guest.command(
        "steps",
        _source(
            """
            commands:
              - name: first
                script: printf one
              - name: info
                command: info
              - name: echoed
                command: echo
                args: [$first, "${who}", $missing, $info.name, $info.missing]
                params:
                  nested: $first
              - name: single
                command: echo
                args: alone
              - print: "{{ echoed }} {{ single }}"
            """
        ),
        suffix=".yml",
    )

    reply = await guest.run("steps", "who=Aiko")

    assert reply.failure is None
    echoed, single = reply.text_output.split("] [")
    assert echoed.startswith("['one', 'Aiko', 'missing', 'Ren', 'info.missing', {")
    assert "'nested': 'one'" in echoed
    assert single.startswith("'alone'")


@pytest.mark.asyncio
async def test_a_subcommand_cannot_work_outside_the_commands_mounts(guest):
    guest.command("child", "def main():\n    return 'ran'\n")
    guest.command(
        "driver",
        "async def main(context):\n    return await context.invoke('child', cwd='/')\n",
    )

    reply = await guest.run("driver")

    assert reply.failure is not None
    assert reply.failure.command
    assert "ran" not in reply.text_output


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("step", "message"),
    [
        ("to_html: 3", "must be a string or mapping"),
        ("to_html: {css: missing.css}", "CSS file 'missing.css' could not be found"),
        ("to_html: {input: missing.md}", "Input file 'missing.md' could not be found"),
    ],
)
async def test_a_conversion_it_cannot_make_says_why(guest, step, message):
    _converting(guest, step)

    reply = await guest.run("convert", pipe="# Heading")

    assert reply.failure is not None
    assert message in reply.failure.message


@pytest.mark.asyncio
@pytest.mark.usefixtures("weasyprint_libraries")
async def test_a_pdf_without_an_output_file_is_its_text(guest):
    _converting(guest, "to_pdf:")

    reply = await guest.run("convert", pipe="<html><body>x</body></html>")

    assert base64.b64decode(reply.text_output).startswith(b"%PDF")


_MODELS = (
    "from pydantic import BaseModel\n"
    "class Item(BaseModel):\n    name: str\n"
    "def main():\n    return {}\n"
)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("returned", "text"),
    [
        ("[]", ""),
        ("42", "42"),
        ("['a', 'b']", "a\nb"),
        ("[{'name': 'a'}]", "- name: a"),
        ("[Item(name='a')]", "- name: a"),
        ("Item(name='a')", "name: a"),
    ],
)
async def test_what_a_python_command_returns_is_its_text(guest, returned, text):
    guest.command("returns", _MODELS.replace("{}", returned))
    guest.command(
        "driver",
        "async def main(context):\n"
        "    await context.invoke('returns')\n"
        "    return context.pipe\n",
    )

    reply = await guest.run("driver")

    assert reply.failure is None
    assert reply.result.strip() == text


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "response_class", ["no_such_module.Answer", "guildbotics.intelligences.Nothing"]
)
async def test_a_response_class_that_does_not_exist_fails_the_command(
    guest, response_class
):
    guest.command(
        "ask", f"---\nresponse_class: {response_class}\n---\nHello\n", suffix=".md"
    )

    reply = await guest.run("ask")

    assert reply.failure is not None
    assert response_class.rsplit(".", 1)[0] in reply.failure.message


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("source", "expected"),
    [
        # The member is one person, whichever copy of it a command holds.
        ("def main(context):\n    return len({context.person, context.person})\n", 1),
        (
            "def main(context):\n    return str(context.person)\n",
            "Person(person_id=aiko, name=Aiko)",
        ),
        (
            "from guildbotics.intelligences.functions import to_text\n"
            "def main():\n    return to_text(' text ')\n",
            "text",
        ),
    ],
)
async def test_a_python_command_uses_what_the_context_gives_it(guest, source, expected):
    guest.command("probe", source)

    reply = await guest.run("probe")

    assert reply.failure is None
    assert reply.result == expected


@pytest.mark.asyncio
async def test_a_subcommand_a_commands_own_task_invokes_after_it_returned_runs(
    guest,
):
    marker = guest.workspace / "notified"
    guest.command(
        "notify",
        f"from pathlib import Path\ndef main():\n    Path({str(marker)!r}).touch()\n",
    )
    guest.command(
        "fire",
        "import asyncio\n"
        "TASKS = []\n"
        "def main(context):\n"
        "    TASKS.append(asyncio.ensure_future(context.invoke('notify')))\n"
        "    return 'fired'\n",
    )

    reply = await guest.run("fire")
    for _ in range(100):
        if marker.exists():
            break
        await asyncio.sleep(0.01)

    assert reply.result == "fired"
    assert marker.exists()


@pytest.mark.asyncio
async def test_talk_as_without_a_place_or_history_leaves_them_out(guest, gateway):
    gateway.answers = [
        json.dumps({"content": "hi", "author": "aiko", "author_type": "AI"})
    ]
    guest.command(
        "greet",
        "from guildbotics.intelligences.functions import talk_as\n"
        "async def main(context):\n"
        "    return await talk_as(context, 'Say hi.', '', [])\n",
    )

    reply = await guest.run("greet")

    assert reply.result == "hi"
    (request,) = gateway.requests
    assert "Say hi." in request.prompt()
    assert "[]" not in request.prompt()
