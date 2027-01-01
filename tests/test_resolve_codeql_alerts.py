"""The maintenance command of the resolve-codeql-alerts skill, from its calls to
the host: what it asks of GitHub, and what it says to members."""

import asyncio
import importlib.util
import json
import re
import subprocess
import sys
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import SimpleNamespace
from typing import Any

import pytest

from guildbotics.runtime.member_service import HostCallError, MemberCommandResult

Json = dict[str, Any]
SKILL = Path(__file__).resolve().parents[1] / ".agents/skills/resolve-codeql-alerts"
SCRIPT = ".agents/skills/resolve-codeql-alerts/resolve-codeql-alerts.py"


def command(name: str) -> Any:
    spec = importlib.util.spec_from_file_location(name, SKILL / f"{name}.py")
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


upkeep = command("resolve-codeql-alerts")
loader = command("load-codeql-alerts")

STORE = """package store

import "os"

func clean(name string) string { return name }

func read(name string) []byte {
	data, _ := os.ReadFile(clean(name))
	return data
}

func Handle(name string) []byte { return read(name) }
"""
TESTS = """package store

func TestScope(t *testing.T) {}

func TestIdentity(t *testing.T) {}
"""
FILES = {
    ".github/workflows/codeql.yml": "on: push\n",
    "go.mod": "module example.com/app\n",
    "store/store.go": STORE,
    "store/store_test.go": TESTS,
}
CATEGORIES = ["/language:go", "/language:python"]
OLD = "2026-01-01T00:00:00Z"


class Member:
    def __init__(self, call: Callable[..., Any]) -> None:
        self.call = call

    async def registered(self, operation: str, **arguments: Any) -> Any:
        return self.call("registered", operation=operation, arguments=arguments)

    async def run(
        self, *arguments: str, stdin: str | None = None
    ) -> MemberCommandResult:
        assert "--person" not in arguments and "--content-stdin" not in arguments
        result = self.call("member", arguments=list(arguments), stdin=stdin or "")
        return MemberCommandResult.model_validate(result)


class World:
    """One repository on GitHub and on the code host, with its members."""

    def __init__(self, **settings: Any) -> None:
        self.time = datetime(2026, 5, 1, tzinfo=UTC)
        self.settings = {
            "categories": CATEGORIES,
            "assignee": "yuki",
            "reviewers": ["yuki", "aiko"],
            "owner": "boss",
            "report_channel": "dev",
            "daily": True,
        } | settings
        self.revision, self.state = 0, {}
        self.commits: dict[str, Json] = {}
        self.alerts: dict[int, Json] = {}
        self.runs: list[Json] = []
        self.jobs: dict[int, list[Json]] = {}
        self.analyses: list[Json] = []
        self.reports: dict[int, Json] = {}
        self.pulls: dict[int, Json] = {}
        self.branches: dict[str, str] = {}
        self.default_branch = "main"
        self.instances: dict[int, list[str]] = {}
        self.tickets: dict[str, Json] = {}
        self.comments: dict[str, list[Json]] = {}
        self.files: dict[str, Json] = {}
        self.parts: dict[str, bytes] = {}
        self.channel: list[Json] = []
        self.writes: list[tuple[str, Json]] = []
        self.failing_tests: set[str] = set()
        #: Raised instead of an answer, after the operation was done.
        self.lost: set[str] = set()
        #: Fails once before anything is done.
        self.down: set[str] = set()
        self.unconfirmed = False
        #: Tickets whose run ended with a question, and those the host holds for
        #: a run, a pause or a wait for checks. They refuse the command's member.
        self.asking: set[str] = set()
        self.held: set[str] = set()
        self.linked: dict[str, list[Json]] = {}
        self.uploads: list[str] = []
        self.before: dict[str, Callable[[], None]] = {}
        self.commit(FILES)

    @property
    def posts(self) -> list[str]:
        return [message["text"] for message in self.channel]

    def fail(self, operation: str, call: int = 1) -> None:
        """Make one call of the operation from now on fail."""

        def hook() -> None:
            if call > 1:
                self.fail(operation, call - 1)
            else:
                raise HostCallError("unavailable", "not reachable")

        self.before[operation] = hook

    def now(self) -> datetime:
        self.time += timedelta(seconds=1)
        return self.time

    def stamp(self) -> str:
        return self.now().isoformat().replace("+00:00", "Z")

    def commit(self, files: Json, *, branch: str = "main") -> str:
        parent = self.branches.get(branch) or self.branches.get("main", "")
        before = self.commits[parent]["files"] if parent else {}
        sha = f"{len(self.commits) + 1:040x}"
        self.commits[sha] = {"files": before | files, "parents": [parent]}
        self.branches[branch] = sha
        return sha

    # GitHub

    def alert(self, number: int, rule: str = "go/path-injection") -> None:
        self.instances[number] = []
        self.alerts[number] = {
            "number": number,
            "html_url": f"https://github.com/acme/app/security/code-scanning/{number}",
            "state": "open",
            "updated_at": self.stamp(),
            "dismissed_at": None,
            "dismissed_by": None,
            "dismissed_comment": None,
            "dismissed_reason": None,
            "rule": {
                "id": rule,
                "description": "Uncontrolled path",
                "severity": "error",
                "security_severity_level": "high",
            },
            "most_recent_instance": {
                "location": {"path": "store/store.go", "start_line": 8},
                "message": {"text": "This path depends on input."},
            },
        }

    def analyze(self, *results: int, ref: str = "main", **jobs: str) -> int:
        """A run that analyzed a branch and reports the alerts. A job given a
        conclusion ends with it; "no_result" succeeds without one."""
        number = len(self.runs) + 1
        self.runs.append(
            {
                "id": number,
                "run_attempt": 0,
                "event": "workflow_dispatch",
                "html_url": f"https://github.com/acme/app/actions/runs/{number}",
                "head_sha": self.branches[ref],
                "created_at": self.stamp(),
            }
        )
        self.jobs[number] = []
        self.attempt(number, {"go", "python"}, *results, **jobs)
        return number

    def attempt(self, number: int, names: set[str], *results: int, **ends: str) -> None:
        run = self.runs[number - 1]
        run["run_attempt"] += 1
        self.copy_the_others(number, names)
        for name in sorted(names):
            started, end = self.stamp(), ends.get(name, "success")
            if end == "success":
                self.deliver(name, "refs/heads/main", run["head_sha"], *results)
            self.jobs[number].append(
                {
                    "id": number * 100 + len(self.jobs[number]),
                    "name": f"Analyze ({name})",
                    "run_attempt": run["run_attempt"],
                    "status": "completed",
                    "conclusion": "success" if end == "no_result" else end,
                    "started_at": started,
                    "completed_at": self.stamp(),
                }
            )
        good = all(ends.get(n, "success") in ("success", "no_result") for n in names)
        run["status"], run["conclusion"] = "completed", "success" if good else "failure"

    def copy_the_others(self, number: int, names: set[str]) -> None:
        """GitHub lists the jobs that a partial retry leaves out again, under
        its attempt and another ID, with the times and steps of the original."""
        jobs, attempt = self.jobs[number], self.runs[number - 1]["run_attempt"]
        jobs += [
            job | {"id": job["id"] + attempt * 1000, "run_attempt": attempt}
            for job in jobs
            if job["run_attempt"] == attempt - 1 and job["name"][9:-1] not in names
        ]

    def begin(self, number: int, *names: str) -> None:
        """Another attempt, whose jobs have not ended."""
        run = self.runs[number - 1]
        run.update(run_attempt=run["run_attempt"] + 1)
        run.update(status="in_progress", conclusion=None)
        self.copy_the_others(number, set(names))
        self.jobs[number] += [
            {
                "id": number * 100 + len(self.jobs[number]) + i,
                "name": f"Analyze ({name})",
                "run_attempt": run["run_attempt"],
                "status": "in_progress",
                "conclusion": None,
            }
            for i, name in enumerate(names)
        ]

    def end(self, number: int, *results: int, **ends: str) -> None:
        """End the jobs of the attempt that `begin` began."""
        run, jobs = self.runs[number - 1], self.jobs[number]
        names = {job["name"][9:-1] for job in jobs if job["status"] == "in_progress"}
        self.jobs[number] = [j for j in jobs if j["run_attempt"] < run["run_attempt"]]
        run["run_attempt"] -= 1
        self.attempt(number, names, *results, **ends)

    def deliver(self, name: str, ref: str, commit: str, *results: int) -> None:
        number = len(self.analyses) + 1
        self.analyses.append(
            {
                "id": number,
                "ref": ref,
                "category": f"/language:{name}",
                "commit_sha": commit,
                "created_at": self.stamp(),
                "error": "",
                "analysis_key": "codeql.yml:analyze",
                "environment": f'{{"category":"{name}"}}',
                "tool": {"version": "2.20"},
            }
        )
        flow = {"threadFlows": [{"locations": [_step(12), _step(8)]}]}
        self.reports[number] = {
            "runs": [
                {
                    "tool": {},
                    "properties": {"maxPaths": "1000"},
                    "results": [
                        {
                            "ruleId": self.alerts[alert]["rule"]["id"],
                            "properties": {"github/alertNumber": alert},
                            "locations": [_step(8)["location"]],
                            "codeFlows": [flow],
                        }
                        for alert in results
                        if name == "go"
                    ],
                }
            ]
        }
        for alert, refs in self.instances.items():
            if name == "go" and alert in results and ref not in refs:
                refs.append(ref)

    def change(self, number: int, state: str, by: str, **more: Any) -> None:
        at = self.stamp()
        dismissed = state == "dismissed"
        self.alerts[number].update(
            state=state,
            updated_at=at,
            dismissed_at=at if dismissed else None,
            dismissed_by={"login": by} if dismissed else None,
            dismissed_comment=more.get("comment"),
            dismissed_reason=more.get("reason"),
        )

    # The host

    def run(
        self, entry: Any = upkeep, *, call: Callable[..., Any] | None = None
    ) -> str:
        member = Member(call or self.call)
        context = SimpleNamespace(
            person=SimpleNamespace(person_id="robot"), get_member_service=lambda: member
        )
        return asyncio.run(entry.main(context))

    def call(self, name: str, **arguments: Any) -> Any:
        if name == "member":
            return self.member(arguments["arguments"], arguments["stdin"])
        assert name == "registered"
        operation, given = arguments["operation"], arguments["arguments"]
        if hook := self.before.pop(operation, None):
            hook()
        answer = getattr(self, f"op_{operation}")(**given)
        if operation in ("start", "retry", "change_alert"):
            self.writes.append((operation, given))
        if operation in self.lost:
            self.lost.remove(operation)
            raise HostCallError("unavailable", "no answer")
        return json.loads(json.dumps(answer))

    def op_repositories(self) -> list[Json]:
        return [
            {
                "repository": "acme/app",
                "path": "team/app",
                "branch": self.default_branch,
                "settings": self.settings,
            }
        ]

    def op_state(self, **_: Any) -> Json:
        return {"revision": self.revision, "value": self.state}

    def op_save(self, revision: int, value: Json, **_: Any) -> Json:
        if revision != self.revision:
            raise HostCallError("conflict", "changed")
        self.revision, self.state = revision + 1, json.loads(json.dumps(value))
        return {"revision": self.revision}

    def op_branches(self, **_: Any) -> Json:
        return self.branches

    def op_pulls(self, number: int = 0, text: str = "", **_: Any) -> list[Json]:
        return [
            pull | {"head_sha": head, "pushed_sha": head}
            for pull in self.pulls.values()
            if pull["state"] == "open"
            or pull["number"] == number
            or (text and text in pull["body"])
            for head in [self.branches[pull["branch"]]]
        ]

    def op_contains(self, base: str, commit: str, **_: Any) -> bool:
        while commit and commit != base:
            commit = self.commits[commit]["parents"][0]
        return commit == base

    def op_history(self, commit: str, **_: Any) -> list[str]:
        out = []
        while commit:
            out.append(commit)
            commit = self.commits[commit]["parents"][0]
        return out

    def op_merge(self, base: str, commit: str, **_: Any) -> str:
        theirs, forked = self.commits[commit]["files"], commit
        while not self.op_contains(forked, base):
            forked = self.commits[forked]["parents"][0]
        old = self.commits[forked]["files"]
        files = self.commits[base]["files"] | {
            path: text for path, text in theirs.items() if old.get(path) != text
        }
        sha = f"{len(self.commits) + 1:040x}"
        self.commits[sha] = {"files": files, "parents": [base, commit]}
        return sha

    def op_tree(self, commit: str, path: str, **_: Any) -> str:
        files = self.commits[commit]["files"]
        return upkeep.digest(
            json.dumps({p: t for p, t in files.items() if p.startswith(f"{path}/")})
        )

    def op_file(self, commit: str, path: str, **_: Any) -> str | None:
        return self.commits[commit]["files"].get(path)

    def op_search(self, commit: str, text: str, **_: Any) -> list[Json]:
        return [
            {"path": path, "line": number}
            for path, content in sorted(self.commits[commit]["files"].items())
            for number, line in enumerate(content.split("\n"), 1)
            if re.search(rf"\b{text}\b", line)
        ]

    def op_tests(self, commit: str, name: str, **_: Any) -> Json:
        names = re.findall(
            r"func (Test\w+)", self.op_file(commit, "store/store_test.go")
        )
        return {
            "run": True,
            "defined": name == "test",
            "attempt": f"{name}@{commit}",
            "status": "completed",
            "conclusion": "success",
            "skipped": False,
            "results": [
                {
                    "class": "example.com/app/store",
                    "name": test,
                    "failed": test in self.failing_tests,
                    "skipped": False,
                }
                for test in names
            ],
        }

    def op_runs(self, **_: Any) -> Json:
        return {"workflow_runs": list(reversed(self.runs))}

    def op_jobs(self, number: int, **_: Any) -> Json:
        return {"jobs": self.jobs[number]}

    def op_analyses(self, ref: str, **_: Any) -> list[Json]:
        return [item for item in self.analyses if item["ref"] == ref]

    def op_report(self, number: int, **_: Any) -> Json:
        return self.reports[number]

    def op_alert(self, number: int, **_: Any) -> Json:
        if number not in self.alerts:
            raise HostCallError("refused", "Not Found")
        return self.alerts[number]

    def op_alerts(self, ref: str, state: str, **_: Any) -> list[Json]:
        return [
            alert
            for number, alert in self.alerts.items()
            if alert["state"] == state and ref in self.instances[number]
        ]

    def op_instances(self, number: int, **_: Any) -> list[Json]:
        return [{"ref": ref, "state": "open"} for ref in self.instances[number]]

    def op_commit(self, commit: str, **_: Any) -> Json:
        return {"parents": [{"sha": p} for p in self.commits[commit]["parents"]]}

    def op_branch(self, name: str, **_: Any) -> str:
        return self.branches.get(name, "")

    def op_pull(self, number: int, **_: Any) -> Json:
        pull = next(p for p in self.pulls.values() if p["upstream"] == number)
        head = self.branches[pull["branch"]]
        return {"state": pull["state"], "head": {"sha": head}}

    def op_start(self, **_: Any) -> None:
        return None

    def op_retry(self, **_: Any) -> None:
        return None

    def op_change_alert(
        self, number: int, state: str, updated_at: str, **more: Any
    ) -> None:
        if self.alerts[number]["updated_at"] != updated_at:
            raise HostCallError("conflict", "changed")
        self.change(number, state, "machine", **more)

    # Members

    def pull(self, number: int, author: str, branch: str, body: str = "") -> None:
        self.pulls[number] = {
            "number": number,
            "url": f"http://host/pulls/{number}",
            "author": author,
            "state": "open",
            "merged": False,
            "merged_sha": "",
            "branch": branch,
            "upstream": number + 100,
            "body": body,
        }

    def say(self, url: str, author: str, body: str, meta: Json | None = None) -> None:
        self.comments.setdefault(url, []).append(
            {
                "author": author,
                "body": body,
                "meta": meta,
                "mentions": re.findall(r"@(\w+)", body),
                "created_at": self.stamp(),
                "url": url,
            }
        )

    def ask(self, url: str, body: str) -> None:
        """The command's member, who has the ticket, ends a run with a question."""
        self.say(url, "robot", body)
        self.asking.add(url)

    def refuses(self, verb: str, options: Json) -> bool:
        if verb == "pr comment":
            return options["--url"] in self.held
        if verb not in ("ticket comment", "ticket update"):
            return False
        url, delivery = options["--url"], "--delivery-revision" in options
        ticket = self.tickets[url]
        assignee = ticket["assignee"]
        if verb == "ticket update":
            changes = options.keys() - {"--url", "--person", "--human-approved"}
            if changes & {"--assignee", "--lane"} and options.get("--lane") != "ready":
                return True
            # A registered command closes what it created, whoever has it.
            closes = (
                options.get("--state") == "closed"
                and changes <= {"--state", "--state-reason"}
                and ticket.get("author") == "robot"
            )
            if assignee and closes:
                return url in self.held
            if assignee and assignee["name"] != "robot":
                return True
        if delivery and (
            not assignee
            or int(options["--delivery-revision"]) != self.tickets[url]["revision"]
        ):
            return True
        if not assignee or assignee["name"] != "robot":
            return False
        return url in self.held or (url in self.asking and not delivery)

    def judge(self, url: str, author: str, opinion: Json) -> None:
        self.say(
            url,
            author,
            f"判断です。\n\n```codeql-judgement\n{json.dumps(opinion)}\n```\n",
        )

    def opened(self, person: str) -> list[Json]:
        return [
            ticket
            for ticket in self.tickets.values()
            if ticket["assignee"]["name"] == person and ticket["state"] == "open"
        ]

    def request(self, person: str, title: str) -> Json:
        found = [ticket for ticket in self.opened(person) if title in ticket["title"]]
        assert len(found) == 1
        return found[0]

    def material(self, ticket: Json) -> Json:
        name = re.search(r"\[(codeql-[\w-]+\.json)\]", ticket["body"])
        assert name
        return self.files[name[1]]

    def member(self, command: list[str], content: str) -> Json:
        options = {
            name: value
            for name, value in zip(command, command[1:], strict=False)
            if name.startswith("--")
        }
        verb = " ".join(word for word in command[:3] if not word.startswith("--"))
        if verb in self.down:
            self.down.remove(verb)
            return {"exit_code": 1, "stdout": "", "stderr": "not reachable"}
        if self.refuses(verb, options):
            return {"exit_code": 1, "stdout": "", "stderr": "unfinished work"}
        answer: Any = {}
        if verb == "ticket create":
            url = f"http://host/tickets/{len(self.tickets) + 1}"
            answer = self.tickets[url] = {
                "url": url,
                "title": options["--title"],
                "revision": 1,
                "body": content,
                "state": "open",
                "author": "robot",
                "assignee": {
                    "name": options["--assignee"],
                    "assigned_at": self.stamp(),
                },
                "interactive": False,
                "interactive_ancestor": None,
                "blocked_by": [],
                "created_at": self.stamp(),
            }
        elif verb == "ticket update":
            if state := options.get("--state"):
                self.tickets[options["--url"]]["state"] = state
            if person := options.get("--assignee"):
                self.tickets[options["--url"]]["assignee"] = {"name": person}
        elif verb == "ticket attachment upload":
            path = Path(options["--file"])
            self.uploads.append(path.name)
            assert path.stat().st_size <= 10 << 20
            if path.suffix == ".part":
                self.parts[path.name] = path.read_bytes()
            else:
                self.files[path.name] = json.loads(path.read_text("utf-8"))
            answer = {"markdown": f"[{path.name}](/files/{path.name})"}
        elif verb in ("ticket comment", "pr comment"):
            delivery = "--delivery-revision" in options
            if delivery and self.unconfirmed:
                return {"exit_code": 0, "stdout": '{"status":"offered"}', "stderr": ""}
            self.say(
                options["--url"],
                "robot",
                content,
                {"registered_delivery": True} if delivery else None,
            )
            self.asking.discard(options["--url"])
        elif verb == "chat post":
            assert options["--channel-name"] == "dev"
            # Slack links through the next whitespace, including an adjacent （1.
            content = re.sub(r"https?://\S+", r"<\g<0>>", content)
            self.channel.append({"occurred_at": self.stamp(), "text": content})
        elif verb == "chat inspect channel":
            since, until = map(
                datetime.fromisoformat, (options["--since"], options["--until"])
            )
            found = [
                message
                for message in self.channel
                if since <= datetime.fromisoformat(message["occurred_at"]) <= until
            ]
            answer = {"messages": found[: int(options["--limit"])]}
        else:
            answer = {"items": self.read(options), "continuation": None}
        if verb in self.lost:
            self.lost.remove(verb)
            return {"exit_code": 1, "stdout": "", "stderr": "no answer"}
        return {"exit_code": 0, "stdout": json.dumps(answer), "stderr": ""}

    def read(self, options: Json) -> list[Json]:
        subject, params = options["--subject"], json.loads(options["--params"])
        if options["--resource"] == "tickets":
            return [self.tickets[subject]]
        if options["--resource"] == "tracker_tickets":
            return [
                ticket
                for ticket in self.tickets.values()
                if params.get("text", "") in ticket["body"]
                and params["state"] in ("all", ticket["state"])
            ]
        if options["--resource"] == "ticket_pull_requests":
            return self.linked.get(subject, [])
        assert options["--resource"] in ("ticket_comments", "pull_request_comments")
        return self.comments.get(subject, [])


def _step(line: int) -> Json:
    return {
        "location": {
            "physicalLocation": {
                "artifactLocation": {"uri": "store/store.go"},
                "region": {"startLine": line},
            }
        }
    }


@pytest.fixture
def world(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> World:
    monkeypatch.chdir(tmp_path)
    world = World()
    monkeypatch.setattr(upkeep, "now", world.now)
    return world


def test_loader_follows_the_registered_default_branch(world: World) -> None:
    assert loader.COMMAND_METADATA == upkeep.COMMAND_METADATA
    world.default_branch = "stable"
    first = world.commit(
        {SCRIPT: "async def main(context): return 'first'"}, branch="stable"
    )
    result = world.run(loader)
    assert first in result and result.endswith("first")
    second = world.commit(
        {SCRIPT: "async def main(context): return context.person.person_id"},
        branch="stable",
    )
    result = world.run(loader)
    assert second in result and result.endswith("robot")


@pytest.mark.parametrize("failure", ["absent", "unreadable", "syntax"])
def test_loader_fails_without_a_usable_script(world: World, failure: str) -> None:
    if failure == "unreadable":
        world.fail("file")
    if failure == "syntax":
        world.commit({SCRIPT: "async def"})
    with pytest.raises(RuntimeError, match=world.branches["main"]):
        world.run(loader)
    assert not world.writes and not world.tickets


# The analysis of the default branch


def test_only_what_the_newest_run_did_not_deliver_is_retried(world: World) -> None:
    world.run()
    assert world.writes == [("start", {"repository": "acme/app"})]
    # GitHub does not show the run yet.
    world.run()
    assert len(world.writes) == 1

    number = world.analyze(go="failure")
    assert "未完了: /language:go = failed" in world.run()
    assert world.writes[1:] == [
        ("retry", {"repository": "acme/app", "number": number, "state": "failed"})
    ]
    # It succeeds without a result, so only this job runs again; the other
    # configuration keeps the result of its first attempt.
    world.attempt(number, {"go"}, go="no_result")
    world.time += timedelta(minutes=15)
    assert "未完了: /language:go = missing_result" in world.run()
    job = world.jobs[number][-1]["id"]
    assert world.writes[2:] == [
        ("retry", {"repository": "acme/app", "number": number, "job": job})
    ]
    assert world.posts == []

    world.attempt(number, {"go"})
    assert "未解消の指摘はありません。" in world.run()
    world.run()
    assert len(world.writes) == 3
    assert len(world.posts) == 1


def test_an_incomplete_analysis_is_never_no_findings_and_waits_for_the_next_day(
    world: World,
) -> None:
    number = world.analyze(go="cancelled")
    for _ in range(3):
        world.run()
        world.attempt(number, {"go"}, go="cancelled")
    writes = len(world.writes)
    text = world.run()
    assert "上限に達しました" in text
    assert "指摘がないとは言えません" in text
    assert len(world.writes) == writes
    assert len(world.posts) == 1

    world.time += timedelta(hours=26)
    world.run()
    assert world.writes[-1][0] == "start"


def test_an_unreadable_analysis_does_not_stop_the_watch(world: World) -> None:
    dismissed(world)
    world.commit({"store/store.go": STORE.replace("clean(name))", "name)")})

    world.fail("runs")
    assert "not reachable" in world.run()
    assert world.writes[-1][1]["state"] == "open"


@pytest.mark.parametrize("next_day", [False, True])
@pytest.mark.parametrize("failure", ["lost", "down"])
def test_a_report_that_failed_is_posted_once(
    world: World, failure: str, next_day: bool
) -> None:
    number = world.analyze(go="cancelled")
    # More messages than one page has.
    world.channel = [{"occurred_at": world.stamp(), "text": "-"} for _ in range(200)]
    world.time += timedelta(hours=1)
    for _ in range(3):
        world.attempt(number, {"go"}, go="cancelled")
    getattr(world, failure).add("chat post")
    assert "上限に達しました" in world.run()
    if next_day:
        # The next analysis has a report of its own.
        world.time += timedelta(hours=24)
        world.analyze()
    for _ in range(2):
        world.run()
    first, *others = world.posts[200:]
    assert "上限に達しました" in first
    assert ["未解消の指摘はありません" in post for post in others] == [True] * next_day


def test_delayed_report_keeps_the_time_alerts_were_read(world: World) -> None:
    at(world, "14:30")
    world.analyze()
    at(world, "14:45")
    world.down.add("chat post")
    first = world.run()
    assert not world.posts

    at(world, "09:30", 1)
    world.alert(7)
    world.analyze(7)
    at(world, "10:00", 1)
    second = world.run()
    checks(world, "10:15", "10:30", 1)
    previous, current = world.posts
    for text in (first, previous):
        assert "2026-12-27 14:45 JST 時点で未解消の指摘はありません。" in text
    for text in (second, current):
        assert "2026-12-28 10:00 JST 時点で未解消の指摘: high 1 件" in text


def test_slack_links_only_the_run_and_keeps_each_attempt(world: World) -> None:
    world.alert(7)
    number = world.analyze(7)
    world.lost.add("chat post")
    world.run()
    world.run()
    [first] = world.posts
    url = world.runs[0]["html_url"]
    assert f"<{url}> (1 回目)" in first
    assert "high 1 件" in first
    [ticket] = world.opened("yuki")
    assert f"<{ticket['url']}>" in first

    for _ in range(10):
        world.attempt(number, {"go"}, 7)
    world.lost.add("chat post")
    world.run()
    world.run()
    _, latest = world.posts
    assert f"<{url}> (11 回目)" in latest


@pytest.mark.parametrize("run, attempt", [(10, 1), (1, 11)])
def test_another_report_does_not_hide_a_failed_post(
    world: World, run: int, attempt: int
) -> None:
    world.analyze()
    world.channel.append(
        {
            "occurred_at": world.stamp(),
            "text": f"<https://github.com/acme/app/actions/runs/{run}> ({attempt} 回目)",
        }
    )
    world.down.add("chat post")
    world.run()
    world.down.clear()
    world.run()
    _, sent = world.posts
    assert f"<{world.runs[0]['html_url']}> (1 回目)" in sent


def at(world: World, clock: str, day: int = 0) -> None:
    """Go on to a time in Japan, days after December 27."""
    world.time = datetime.fromisoformat(f"2026-12-27T{clock}+09:00").astimezone(
        UTC
    ) + timedelta(days=day)


def checks(world: World, first: str, last: str, day: int = 0) -> None:
    """The passes of the schedule in the skill, `*/15 10-14 * * *`."""
    for minutes in range(10 * 60, 15 * 60, 15):
        clock = f"{minutes // 60:02}:{minutes % 60:02}"
        if first <= clock <= last:
            at(world, clock, day)
            world.run()


def test_a_retry_that_ends_after_the_check_is_handed_over_the_same_day(
    world: World,
) -> None:
    world.alert(7)
    at(world, "09:28")
    number = world.analyze(7, python="cancelled")
    checks(world, "10:00", "10:00")
    assert [write[0] for write in world.writes] == ["retry"]
    world.begin(number, "python")
    at(world, "10:04")
    world.end(number, 7)
    checks(world, "10:15", "10:15")
    [post], [ticket] = world.posts, world.opened("yuki")
    assert "(2 回目)" in post and ticket["url"] in post
    # What the later checks of the day read again changes nothing.
    comments = len(world.comments.get(ticket["url"], []))
    checks(world, "10:30", "14:45")
    assert world.posts == [post] and world.opened("yuki") == [ticket]
    assert len(world.comments.get(ticket["url"], [])) == comments
    assert len(world.writes) == 1
    # Nor does the analysis of the next day tell it again.
    at(world, "06:00", 1)
    world.analyze(7)
    checks(world, "10:00", "10:15", 1)
    assert len(world.posts) == 2 and "runs/2> (1 回目)" in world.posts[1]


def test_an_analysis_that_runs_is_awaited_without_another(world: World) -> None:
    at(world, "09:50")
    number = world.analyze()
    world.begin(number, "go")
    checks(world, "10:00", "10:30")
    assert not world.writes and not world.posts
    world.end(number)
    checks(world, "10:45", "11:00")
    assert not world.writes and len(world.posts) == 1


@pytest.mark.parametrize("first", ["03:17", "10:00"])
def test_each_japan_date_gets_one_analysis(world: World, first: str) -> None:
    at(world, "14:00:13", 1)  # stamp() advances one second to 14:00:14.
    world.analyze()
    at(world, first, 2)
    world.run()
    assert [write[0] for write in world.writes] == ["start"]
    world.run()  # The request is not visible yet.
    world.analyze()
    checks(world, "10:15", "14:45", 2)
    assert len(world.writes) == 1 and len(world.posts) == 2


def test_a_manual_analysis_after_midnight_counts_for_the_day(world: World) -> None:
    at(world, "00:01")
    world.analyze()
    checks(world, "10:00", "10:15")
    assert not world.writes and len(world.posts) == 1


def test_an_unreadable_history_does_not_trigger_an_analysis(world: World) -> None:
    world.fail("runs")
    assert "not reachable" in world.run()
    assert not world.writes


def test_daily_start_and_previous_result_are_distinct(world: World) -> None:
    at(world, "18:11", -1)
    previous = world.analyze()
    world.attempt(previous, {"go"})
    at(world, "10:00")
    first = world.run()
    [yesterday] = world.posts
    at(world, "10:02")
    pending = world.run()
    assert "2026-12-27 JST の要求はまだ実行履歴に反映されていません。" in pending
    assert "解析の完了を待っています" not in pending

    at(world, "10:04")
    head = "a" * 40
    world.commits[head] = world.commits[world.commit({})]
    world.branches["main"] = head
    world.analyze()
    at(world, "10:15")
    second = world.run()
    checks(world, "10:30", "14:45")
    assert [op for op, _ in world.writes] == ["start"]
    previous_post, today = world.posts
    assert previous_post == yesterday
    for run, date, attempt, clock, output, post in (
        (world.runs[0], "2026-12-26", 2, "10:00", first, yesterday),
        (world.runs[1], "2026-12-27", 1, "10:15", second, today),
    ):
        label = f"{date} JST {run['head_sha'][:12]} の解析"
        url = run["html_url"]
        assert f"{label}: {url} ({attempt} 回目)" in output
        assert f"{label}: <{url}> ({attempt} 回目)" in post
        for text in (output, post):
            assert text.count("/actions/runs/") == 1
            assert f"2026-12-27 {clock} JST 時点で未解消の指摘はありません。" in text
    assert "2026-12-27 JST の解析を開始しました。結果待ちです。" in first.splitlines()
    assert all("解析を開始" not in text for text in (yesterday, second, today))


def test_yesterdays_analysis_finishes_before_today_starts(world: World) -> None:
    at(world, "23:59", -1)
    number = world.analyze()
    world.begin(number, "go")
    at(world, "03:17")
    world.run()
    assert not world.writes
    world.end(number)
    checks(world, "10:00", "10:00")
    assert [write[0] for write in world.writes] == ["start"]


def test_a_result_on_its_way_is_not_retried(world: World) -> None:
    at(world, "10:13")
    number = world.analyze(go="no_result")
    checks(world, "10:15", "10:15")
    assert not world.writes and not world.posts
    world.deliver("go", "refs/heads/main", world.runs[number - 1]["head_sha"])
    checks(world, "10:30", "10:30")
    assert not world.writes and len(world.posts) == 1


@pytest.mark.parametrize("end", ["success", "cancelled"])
def test_the_run_of_the_day_before_is_reported_when_the_next_is_there(
    world: World, end: str
) -> None:
    at(world, "09:28")
    number = world.analyze(go="cancelled")
    checks(world, "14:45", "14:45")
    world.begin(number, "go")
    at(world, "06:00", 1)
    # The next one waits for it to end.
    world.begin(world.analyze(), "go")
    checks(world, "10:00", "10:00", 1)
    [late] = world.posts
    assert "runs/1> (2 回目、結果待ち)" in late
    world.end(number, go=end)
    checks(world, "10:15", "10:15", 1)
    _, before = world.posts
    assert "runs/1> (2 回目)" in before
    assert ("再試行しません" in before) == (end == "cancelled")
    world.end(2)
    checks(world, "10:30", "11:00", 1)
    assert len(world.posts) == 3 and "runs/2> (2 回目)" in world.posts[2]
    assert len(world.writes) == 1


@pytest.mark.parametrize(
    ("why", "down"),
    [
        ("running", []),
        ("unread", ["runs"]),
        ("unread alerts", ["alerts"]),
        ("refused", ["retry", "start"]),
    ],
)
def test_an_analysis_that_does_not_end_is_told_once_a_day(
    world: World, monkeypatch: pytest.MonkeyPatch, why: str, down: list[str]
) -> None:
    def refuse(**_: Any) -> None:
        raise HostCallError("refused", "no permission")

    at(world, "09:28")
    number = world.analyze(go="success" if why == "unread alerts" else "cancelled")
    if why == "running":
        world.begin(number, "go")
    with monkeypatch.context() as patch:
        for operation in down:
            patch.setattr(world, f"op_{operation}", refuse, raising=False)
        checks(world, "10:00", "12:45")
        assert not world.posts
        world.lost.add("chat post")
        checks(world, "13:00", "14:45")
        [late] = world.posts
        assert "結果待ち" in late and "3 時間" in late
        assert "指摘はありません" not in late
        assert ("no permission" in late) == bool(down)
        checks(world, "10:00", "10:15", 1)
        assert len(world.posts) == 1
        checks(world, "10:30", "14:45", 1)
        assert sum("結果待ち" in post for post in world.posts) == 2
    if why == "running":
        world.end(number)
        world.run()
        assert "結果待ち" not in world.posts[-1]


def test_a_late_dispatch_identifies_the_previous_run(world: World) -> None:
    at(world, "18:00", -1)
    world.analyze()
    checks(world, "10:00", "13:15")
    previous, late = world.posts
    assert "runs/1> (1 回目)" in previous
    assert "新しい実行は未確認です。直前の実行を示します。" in late
    assert "runs/1> (1 回目、結果待ち)" in late


def test_a_refused_start_does_not_hold_the_last_result(
    world: World, monkeypatch: pytest.MonkeyPatch
) -> None:
    def refuse(**_: Any) -> None:
        raise HostCallError("refused", "no permission")

    monkeypatch.setattr(world, "op_start", refuse, raising=False)
    at(world, "08:00", -1)
    world.analyze()
    checks(world, "10:00", "14:45")
    result, late = world.posts
    assert "(1 回目)" in result and "未解消の指摘はありません" in result
    assert "結果待ち" in late and "no permission" in late


def test_every_run_is_told_though_no_check_saw_it_last(world: World) -> None:
    at(world, "09:50")
    world.analyze()
    checks(world, "10:00", "10:00")
    # After the checks of the day.
    at(world, "15:05")
    world.analyze(go="failure")
    at(world, "06:00", 1)
    stuck = world.analyze()
    world.begin(stuck, "go")
    at(world, "09:00", 1)
    world.begin(world.analyze(), "go")
    checks(world, "10:00", "14:45", 1)
    first, second, late = world.posts
    assert "runs/2> (1 回目)" in second and "go = failure" not in first
    # The run that holds up the others is the one to look at.
    assert f"runs/{stuck}> (2 回目、結果待ち)" in late
    world.end(stuck)
    world.end(stuck + 1)
    checks(world, "14:45", "14:45", 1)
    assert [p.split("runs/")[1][:8] for p in world.posts[3:]] == [
        "3> (2 回目",
        "4> (2 回目",
    ]


@pytest.mark.parametrize("why", ["alerts", "jobs", "none"])
def test_the_first_run_is_told_though_the_first_check_did_not_get_it(
    world: World, monkeypatch: pytest.MonkeyPatch, why: str
) -> None:
    def fail(**_: Any) -> None:
        raise HostCallError("unavailable", "not reachable")

    at(world, "14:44")
    if why != "none":
        world.analyze()
    with monkeypatch.context() as patch:
        if why != "none":
            patch.setattr(world, f"op_{why}", fail)
        checks(world, "14:45", "14:45")
    if why == "none":
        # The one that the check started.
        assert len(world.writes) == 1
        world.analyze()
    assert not world.posts
    at(world, "06:00", 1)
    world.analyze()
    checks(world, "10:00", "14:45", 1)
    first, second = world.posts
    assert "runs/1>" in first and "runs/2>" in second


def test_a_new_run_is_not_late_for_the_one_before(world: World) -> None:
    at(world, "09:28")
    number = world.analyze(go="cancelled")
    checks(world, "14:45", "14:45")
    world.begin(number, "go")
    world.end(number)
    at(world, "09:50", 1)
    world.begin(world.analyze(), "go")
    checks(world, "10:00", "10:15", 1)
    [before] = world.posts
    assert "runs/1> (2 回目)" in before


def test_without_daily_runs_only_the_newest_is_told(world: World) -> None:
    world.settings["daily"] = False
    world.run()
    assert not world.writes
    world.analyze()
    world.run()
    world.analyze()
    world.analyze()
    world.run()
    assert ["runs/3>" in post for post in world.posts] == [False, True]


def test_an_older_run_that_cannot_be_read_holds_the_order(world: World) -> None:
    at(world, "09:50")
    world.analyze()
    checks(world, "10:00", "10:00")
    world.analyze()
    at(world, "06:00", 1)
    world.analyze()
    checks(world, "10:00", "10:00", 1)
    assert len(world.posts) == 3
    at(world, "15:00", 1)
    world.analyze()
    world.analyze()
    # The jobs of the newest are read first.
    world.fail("jobs", 2)
    assert "以前の解析を読み取れません" in world.run()
    assert len(world.posts) == 3
    world.run()
    assert ["runs/4>" in world.posts[3], "runs/5>" in world.posts[4]] == [True, True]


def test_a_late_result_is_posted_though_its_delay_was(world: World) -> None:
    at(world, "09:50")
    number = world.analyze()
    world.begin(number, "go")
    checks(world, "10:00", "13:15")
    world.end(number)
    # By hand, right after the notice, and the channel fails once.
    world.down.add("chat post")
    world.run()
    world.down.clear()
    world.run()
    late, result = world.posts
    assert "(2 回目、結果待ち)" in late and "(2 回目)" in result


def test_a_lost_answer_does_not_start_the_analysis_twice(world: World) -> None:
    world.lost.add("start")
    assert "no answer" in world.run()
    world.run()
    assert [write[0] for write in world.writes] == ["start"]


# Findings


@pytest.mark.parametrize(
    "failure", ["write", "ticket attachment upload", "ticket create"]
)
def test_failed_ticket_creation_saves_other_findings_before_failing(
    world: World, monkeypatch: pytest.MonkeyPatch, failure: str
) -> None:
    class Clock(datetime):
        @classmethod
        def now(cls, tz=None):
            return world.now().astimezone(tz)

    monkeypatch.setattr("datetime.datetime", Clock)
    commit = world.commit(
        {SCRIPT: (SKILL / "resolve-codeql-alerts.py").read_text("utf-8")}
    )
    world.alert(7)
    world.alert(8, "go/command-injection")
    world.analyze(7, 8)
    if failure == "write":
        write = Path.write_bytes

        def fail_once(path: Path, data: bytes) -> int:
            monkeypatch.setattr(Path, "write_bytes", write)
            raise OSError("disk full")

        monkeypatch.setattr(Path, "write_bytes", fail_once)
        reason = "disk full"
    else:
        world.down.add(failure)
        reason = " ".join(failure.split()[:2]) + ".*not reachable"
    with pytest.raises(RuntimeError, match=reason) as error:
        world.run(loader)
    assert commit in str(error.value) and not world.posts
    [other] = world.opened("yuki")
    assert world.state["findings"] == {"8": other["url"]}
    if failure != "ticket create":
        assert "7" not in world.state["materials"]
    world.run(loader)
    world.run(loader)
    assert set(world.tickets) == set(world.state["findings"].values())
    assert world.state["findings"] == {
        "7": world.request("yuki", "path-injection")["url"],
        "8": other["url"],
    }
    [report] = world.posts
    assert all(url in report for url in world.tickets)


def test_a_finding_is_followed_until_a_repair_resolves_it(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    world.lost.add("ticket create")
    with pytest.raises(RuntimeError, match="no answer"):
        world.run()
    # The ticket is there although its answer was lost, also a day later.
    world.commit({"note": "0"})
    world.analyze(7)
    world.run()
    world.run()
    [ticket] = world.opened("yuki")
    assert "code-scanning/7" in ticket["body"]
    assert world.material(ticket)["7"]["evidence"]["sink"] == {
        "path": "store/store.go",
        "symbol": "read",
    }

    # A merged repair that did not help comes back, the second time to the owner.
    for number, person in ((1, "yuki"), (2, "boss")):
        for opened in world.tickets.values():
            opened["state"] = "closed"
        world.commit({"note": str(number)})
        world.pull(number, "yuki", "main", world.alerts[7]["html_url"])
        world.pulls[number].update(
            state="closed", merged=True, merged_sha=world.branches["main"]
        )
        world.run()
        assert world.opened(person) == []
        world.analyze(7)
        world.run()
        [ticket] = world.opened(person)
        assert f"http://host/pulls/{number}" in ticket["body"]

    world.change(7, "fixed", "")
    world.analyze()
    world.run()
    assert world.opened("boss") == []


def test_a_ticket_with_a_lost_answer_keeps_its_findings(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    world.lost.add("ticket create")
    with pytest.raises(RuntimeError, match="no answer"):
        world.run()
    # Another finding of the same rule would be grouped with it.
    world.alert(8)
    world.analyze(7, 8)
    world.run()
    first, second = world.opened("yuki")
    assert "code-scanning/7" in first["body"]
    assert "code-scanning/7" not in second["body"]


def merge_repair(world: World) -> None:
    """The assignee closes the ticket with a merged repair."""
    for ticket in world.tickets.values():
        ticket["state"] = "closed"
    world.commit({"note": "repair"})
    world.pull(1, "yuki", "main", world.alerts[7]["html_url"])
    world.pulls[1].update(
        state="closed", merged=True, merged_sha=world.branches["main"]
    )


def test_a_repair_is_not_judged_without_its_own_analysis(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    world.run()
    merge_repair(world)
    # The earlier analysis is too old to count, and there is no other.
    world.time += timedelta(days=15)
    world.run()
    assert world.opened("yuki") == []
    world.analyze(7)
    world.run()
    assert "解消していません" in world.opened("yuki")[0]["body"]


@pytest.mark.parametrize("failure", ["lost", "down"])
def test_a_repair_that_did_not_help_is_handed_back_once(
    world: World, failure: str
) -> None:
    world.alert(7)
    world.analyze(7)
    world.run()
    merge_repair(world)
    world.analyze(7)
    getattr(world, failure).add("ticket create")
    with pytest.raises(RuntimeError, match="ticket create"):
        world.run()
    world.run()
    [ticket] = world.opened("yuki")
    assert "解消していません" in ticket["body"]
    # Closed without another repair, it does not come back.
    ticket["state"] = "closed"
    world.run()
    assert world.opened("yuki") == []


def test_a_lost_ticket_is_closed_when_nothing_needs_it(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    world.lost.add("ticket create")
    with pytest.raises(RuntimeError, match="no answer"):
        world.run()
    world.change(7, "fixed", "")
    world.analyze()
    world.run()
    assert world.opened("yuki") == []


def test_an_answer_of_the_owner_reaches_a_lost_ticket(world: World) -> None:
    world.settings["reviewers"] = ["yuki"]
    claim(world)
    question = world.request("boss", "オーナー")
    merge_repair(world)
    question["state"] = "open"
    world.analyze(7)
    world.lost.add("ticket create")
    with pytest.raises(RuntimeError, match="no answer"):
        world.run()
    world.say(question["url"], "boss", "直してください。")
    world.run()
    world.run()
    [ticket] = world.opened("yuki")
    assert question["url"] in world.comments[ticket["url"]][-1]["body"]


def test_a_pull_request_is_told_once_per_head_of_its_own_findings(
    world: World,
) -> None:
    world.settings["pull_requests"] = True
    world.alert(7)
    world.alert(8)
    world.analyze(7)
    head = world.commit({"store/new.go": STORE}, branch="topic")
    world.pull(1, "aiko", "topic")
    world.deliver("go", "refs/pull/101/merge", head, 7, 8)
    world.run()
    assert "http://host/pulls/1" not in world.comments

    world.deliver("python", "refs/pull/101/merge", head)
    world.run()
    world.run()
    [comment] = world.comments["http://host/pulls/1"]
    assert "code-scanning/8" in comment["body"]
    assert "code-scanning/7" not in comment["body"]


# False positives


def opinion(world: World, ticket: Json, **more: Any) -> Json:
    """What a member who checked everything would answer."""
    material = world.material(ticket)
    tests = {"scope": "TestScope", "identity": "TestIdentity"}
    return {
        "verdict": "false_positive",
        "reason": "clean() confines the name.",
        "entries": {
            entry["id"]: {"disposition": "guarded", "reason": "Through clean()."}
            for entry in material["evidence"]["entries"]
        },
        "protections": [{"path": "store/store.go", "symbol": "clean"}],
        "checks": {
            name: {
                "reason": "Checked.",
                "tests": [
                    {
                        "path": "store/store_test.go",
                        "name": tests.get(name, "TestScope"),
                        "job": "test",
                    }
                ]
                if asked["needs_test"]
                else [],
            }
            for name, asked in material["checks"].items()
        },
        "counterexamples": {
            name: {"condition": "Another path.", "result": "Refused."}
            for name in material["checks"]
        },
    } | more


def claim(world: World) -> None:
    """An alert on the default branch that its assignee calls a false positive."""
    world.alert(7)
    world.analyze(7)
    world.run()
    [ticket] = world.opened("yuki")
    world.judge(
        ticket["url"],
        "yuki",
        {"alert": 7, "verdict": "false_positive", "reason": "SECRET GROUNDS"},
    )
    world.run()


def agree(world: World) -> None:
    """Both members give all grounds; the next run acts on them."""
    for person, title in (("aiko", "独立"), ("yuki", "根拠"), ("aiko", "反例")):
        ticket = world.request(person, title)
        world.judge(ticket["url"], person, opinion(world, ticket))
        if title != "反例":
            world.run()


def agree_on_pull(world: World) -> str:
    """The same for an alert that only a pull request has. Return its head."""
    world.settings["pull_requests"] = True
    world.alert(7)
    world.analyze()
    head = world.commit({"store/new.go": "package store\n"}, branch="topic")
    world.pull(1, "yuki", "topic")
    for name in ("go", "python"):
        world.deliver(name, "refs/pull/101/merge", head, 7)
    world.run()
    world.judge(
        world.pulls[1]["url"], "yuki", {"alert": 7, "verdict": "false_positive"}
    )
    world.run()
    agree(world)
    return head


def dismissed(world: World) -> None:
    claim(world)
    agree(world)
    world.run()
    assert world.alerts[7]["state"] == "dismissed"


def test_an_alert_is_dismissed_only_on_the_grounds_of_two_members(
    world: World,
) -> None:
    claim(world)
    blind = world.request("aiko", "独立")
    assert "SECRET GROUNDS" not in json.dumps([blind, world.material(blind)])
    assert "judgements" not in world.material(blind)
    entries = world.material(blind)["evidence"]["entries"]
    assert {entry["kind"] for entry in entries} == {"source", "reference"}

    agree(world)
    assert world.writes == []
    world.run()
    [(operation, write)] = world.writes
    assert operation == "change_alert"
    assert (write["state"], write["reason"]) == ("dismissed", "false positive")
    assert world.opened("yuki") == world.opened("aiko") == []
    world.run()
    assert len(world.writes) == 1

    # A change elsewhere leaves it; one of the safeguard opens it again.
    world.commit({"other.go": "package app\n"})
    world.run()
    assert len(world.writes) == 1
    world.commit({"store/store.go": STORE.replace("{ return name }", '{ return "" }')})
    world.run()
    assert world.writes[1][1]["state"] == "open"
    [ticket] = world.opened("yuki")
    assert "store/store.go#clean" in ticket["body"]


def test_a_new_caller_opens_the_alert_again(world: World) -> None:
    dismissed(world)
    world.commit({"store/other.go": "package store\n\nvar _ = read(input)\n"})
    world.run()
    assert world.writes[1][1]["state"] == "open"


def test_a_data_flow_nobody_judged_opens_the_alert_again(world: World) -> None:
    dismissed(world)
    world.time += timedelta(hours=25)
    world.analyze(7)
    flows = world.reports[len(world.analyses) - 1]["runs"][0]["results"][0]
    flows["codeFlows"].append({"threadFlows": [{"locations": [_step(8)]}]})
    world.run()
    assert world.writes[-1][1]["state"] == "open"


@pytest.mark.parametrize(
    ("change", "said"),
    [
        ({"verdict": "defect", "reason": "It is reachable."}, "It is reachable."),
        ({"entries": {}}, "entries: source:store/store.go#Handle"),
        ({"protections": [{"path": "store/store.go", "symbol": "gone"}]}, "#gone"),
        ({"checks": {}}, "checks.scope.reason"),
        ({"entries": ["store.Handle"]}, "entries の形式"),
        ({"checks": {"scope": {"tests": ["TestScope"]}}}, "checks.scope.tests の形式"),
    ],
)
def test_an_incomplete_or_other_judgement_dismisses_nothing(
    world: World, change: Json, said: str
) -> None:
    claim(world)
    ticket = world.request("aiko", "独立")
    world.judge(ticket["url"], "aiko", opinion(world, ticket) | change)
    world.run()
    assert world.writes == []
    texts = [open_["body"] for open_ in world.tickets.values()]
    texts += [c["body"] for comments in world.comments.values() for c in comments]
    assert any(said in text for text in texts if "```codeql-judgement" not in text)


def test_a_claim_about_an_unknown_alert_stops_no_other(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    world.run()
    [ticket] = world.opened("yuki")
    for number in (99, 7):
        world.judge(
            ticket["url"],
            "yuki",
            {"alert": number, "verdict": "false_positive", "reason": "Safe."},
        )
    world.run()
    world.run()
    assert world.request("aiko", "独立")
    told = [c for c in world.comments[ticket["url"]] if c["author"] == "robot"]
    assert len(told) == 1
    assert "Not Found" in told[0]["body"]


@pytest.mark.parametrize("failure", ["lost", "down"])
def test_a_failed_notice_is_given_once_by_the_next_run(
    world: World, failure: str
) -> None:
    claim(world)
    ticket = world.request("aiko", "独立")
    world.judge(
        ticket["url"], "aiko", {"verdict": "defect", "reason": "It is reachable."}
    )
    getattr(world, failure).add("ticket comment")
    world.run()
    world.run()
    world.run()
    comments = world.comments[world.opened("yuki")[0]["url"]]
    assert [c["author"] for c in comments].count("robot") == 1
    assert "It is reachable." in comments[-1]["body"]


def test_an_analysis_that_may_be_cut_is_not_judged(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    for report in world.reports.values():
        report["runs"][0]["properties"]["maxPaths"] = "1"
    world.run()
    [ticket] = world.opened("yuki")
    world.judge(ticket["url"], "yuki", {"alert": 7, "verdict": "false_positive"})
    world.run()
    assert world.opened("aiko") == []
    assert "上限の 1 件" in world.comments[ticket["url"]][-1]["body"]


def test_a_request_without_an_answer_goes_to_the_next_member(world: World) -> None:
    world.settings["reviewers"] = ["yuki", "aiko", "mira"]
    claim(world)
    first = world.request("aiko", "独立")
    world.run()
    assert first["state"] == "open"
    world.time += timedelta(hours=25)
    world.run()
    assert first["state"] == "closed"
    assert world.request("mira", "独立")


def test_judgements_outlive_a_commit_they_are_not_about(world: World) -> None:
    claim(world)
    ticket = world.request("aiko", "独立")
    world.judge(ticket["url"], "aiko", opinion(world, ticket))
    world.run()
    world.commit({"other.go": "package app\n"})
    world.analyze(7)
    world.run()
    assert world.request("yuki", "根拠")
    assert world.opened("aiko") == []
    # Nor does a result that could not be read count against them.
    world.commit({"other.go": "package app\n\n"})
    world.analyze(7)
    world.fail("report")
    world.run()
    world.run()
    assert world.request("yuki", "根拠")
    assert world.opened("aiko") == []


@pytest.mark.parametrize(
    "failure", ["ticket attachment upload", "ticket create", "ticket update"]
)
def test_an_incomplete_answer_is_asked_again_once(world: World, failure: str) -> None:
    claim(world)
    ticket = world.request("aiko", "独立")
    world.judge(ticket["url"], "aiko", opinion(world, ticket) | {"checks": {}})
    for _ in range(3):
        world.down.add(failure)
        if failure != "ticket update":
            with pytest.raises(RuntimeError, match="not reachable"):
                world.run()
            assert world.opened("aiko") == [ticket]
        else:
            world.run()
    world.down.clear()
    world.run()
    assert "checks.scope" in world.request("aiko", "独立")["body"]
    assert world.opened("boss") == []


def test_a_lost_judgement_ticket_is_found_before_uploading_again(world: World) -> None:
    claim(world)
    ticket = world.request("aiko", "独立")
    world.judge(ticket["url"], "aiko", opinion(world, ticket))
    world.lost.add("ticket create")
    with pytest.raises(RuntimeError, match="no answer"):
        world.run()
    request = world.request("yuki", "根拠")
    uploads = world.uploads.copy()
    world.run()
    assert world.uploads == uploads
    assert world.request("yuki", "根拠") == request
    assert not world.state["pending"]


def test_a_request_about_changed_code_is_closed_later(world: World) -> None:
    claim(world)
    old = world.request("aiko", "独立")
    world.commit({"store/store.go": STORE.replace("clean(name))", "name)")})
    world.analyze(7)
    world.down.add("ticket update")
    world.run()
    world.run()
    assert old["state"] == "closed"
    assert world.request("aiko", "独立")


def test_only_the_asked_member_can_answer(world: World) -> None:
    claim(world)
    ticket = world.request("aiko", "独立")
    world.judge(ticket["url"], "yuki", opinion(world, ticket) | {"by": "aiko"})
    world.run()
    assert world.request("aiko", "独立") == ticket


def test_a_ticket_that_cannot_be_closed_holds_back_no_other(world: World) -> None:
    """Such as one with a running turn; only this one is tried again."""
    claim(world)
    world.alert(8, "go/zipslip")
    world.analyze(7, 8)
    world.run()
    held, other = (world.request("yuki", rule) for rule in ("path", "zipslip"))
    question = world.request("aiko", "独立")
    world.held.add(held["url"])
    for number in (7, 8):
        world.alerts[number]["state"] = "fixed"
    world.analyze()
    text = world.run()
    assert [t["state"] for t in (held, other, question)] == ["open", "closed", "closed"]
    [line] = [line for line in text.splitlines() if "閉じられません" in line]
    assert held["url"] in line
    world.held.clear()
    assert "閉じられません" not in world.run()
    assert held["state"] == "closed"


def test_a_pull_request_that_is_worked_on_holds_back_no_other(world: World) -> None:
    world.settings["pull_requests"] = True
    world.alert(7)
    world.analyze(7)
    for number, author in ((1, "robot"), (2, "aiko")):
        head = world.commit({f"store/new{number}.go": STORE}, branch=f"topic{number}")
        world.alert(7 + number)
        world.pull(number, author, f"topic{number}")
        for name in ("go", "python"):
            world.deliver(name, f"refs/pull/{number + 100}/merge", head, 7 + number)
    world.held.add("http://host/pulls/1")
    assert "http://host/pulls/1: " in world.run()
    assert world.opened("yuki")
    assert list(world.comments) == ["http://host/pulls/2"]
    world.held.clear()
    world.run()
    world.run()
    assert [len(told) for told in world.comments.values()] == [1, 1]


def test_without_another_member_the_owner_decides(world: World) -> None:
    world.settings["reviewers"] = ["yuki"]
    claim(world)
    question = world.request("boss", "オーナー")
    world.say(question["url"], "yuki", "進めてください。")
    world.run()
    assert question["state"] == "open"
    world.say(question["url"], "boss", "直してください。")
    world.run()
    assert question["state"] == "closed"
    assert question["url"] in world.comments[world.opened("yuki")[0]["url"]][-1]["body"]


def test_a_failing_cited_test_dismisses_nothing(world: World) -> None:
    claim(world)
    world.failing_tests.add("TestIdentity")
    agree_until = world.request("aiko", "独立")
    world.judge(agree_until["url"], "aiko", opinion(world, agree_until))
    world.run()
    assert world.writes == []
    assert "TestIdentity" in world.comments[world.opened("yuki")[0]["url"]][-1]["body"]


def test_a_branch_without_the_grounds_holds_the_dismissal(world: World) -> None:
    claim(world)
    unsafe = STORE.replace("clean(name))", "name)")
    world.commit({"store/store.go": unsafe}, branch="release")
    world.instances[7].append("refs/heads/release")
    agree(world)
    world.run()
    assert world.writes == []
    assert "refs/heads/release" in world.request("boss", "オーナー")["body"]


def whole_life(world: World, failing: int, *, done: bool) -> tuple[list, Json]:
    """An alert from its finding to its repair, dismissed and opened again in
    between. The numbered call that may change something fails, before or after
    it is done. Return those calls, and what came of it all."""
    calls: list[str] = []
    reads = ("ticket read", "pr read", "chat inspect")

    def call(name: str, **given: Any) -> Any:
        operation = given.get("operation") or " ".join(given["arguments"][:2])
        if operation in ("save", "change_alert") or (
            name == "member" and operation not in reads
        ):
            calls.append(operation)
            if len(calls) == failing:
                if done:
                    world.call(name, **given)
                raise HostCallError("unavailable", "not reachable")
        return world.call(name, **given)

    def passes(count: int) -> None:
        for _ in range(count):
            try:
                world.run(call=call)
            except RuntimeError as error:
                assert len(calls) >= failing > 0 and calls[failing - 1] in (
                    "ticket attachment",
                    "ticket create",
                )
                assert "not reachable" in str(error)
            for ticket in list(world.tickets.values()):
                url, person = ticket["url"], ticket["assignee"]["name"]
                if ticket["state"] != "open" or url in answered:
                    continue
                answered.add(url)
                if "の判定" in ticket["title"]:
                    world.judge(url, person, opinion(world, ticket))
                elif not world.writes:
                    world.judge(url, person, {"alert": 7, "verdict": "false_positive"})

    answered: set[str] = set()
    world.alert(7)
    world.analyze(7)
    passes(7)
    world.commit({"store/store.go": STORE.replace("clean(name))", "name)")})
    world.analyze(7)
    passes(3)
    world.change(7, "fixed", "")
    world.analyze()
    passes(3)
    tickets = world.tickets.values()
    said = [ticket["body"] for ticket in tickets]
    said += [c["body"] for comments in world.comments.values() for c in comments]
    return calls, {
        "writes": [write[1]["state"] for write in world.writes],
        "tickets": sorted((t["title"], t["state"]) for t in tickets),
        "reopened": any("根拠が変わったため" in text for text in said),
        "posts": len(world.posts),
        "waiting": [world.state["pending"], world.state["closing"]],
    }


@pytest.mark.parametrize("done", [False, True])
def test_no_single_failure_changes_what_comes_of_an_alert(
    world: World, monkeypatch: pytest.MonkeyPatch, done: bool
) -> None:
    calls, expected = whole_life(world, 0, done=done)
    assert expected["writes"] == ["dismissed", "open"]
    assert {state for _, state in expected["tickets"]} == {"closed"}
    assert expected["reopened"]
    for failing, name in enumerate(calls, 1):
        again = World()
        monkeypatch.setattr(upkeep, "now", again.now)
        assert whole_life(again, failing, done=done)[1] == expected, (failing, name)


def test_a_decision_of_a_person_stays(world: World) -> None:
    claim(world)
    agree(world)
    # Between the last check and the change.
    world.before["change_alert"] = lambda: world.change(7, "dismissed", "boss")
    world.run()
    world.run()
    assert world.writes == []
    assert world.alerts[7]["dismissed_by"] == {"login": "boss"}


def test_a_change_whose_answer_was_lost_is_not_repeated(world: World) -> None:
    claim(world)
    agree(world)
    world.lost.add("change_alert")
    world.run()
    world.run()
    world.run()
    assert len(world.writes) == 1
    # It is known as its own, so it is opened again once the grounds change.
    world.commit({"store/store.go": STORE.replace("clean(name))", "name)")})
    world.run()
    assert world.writes[1][1]["state"] == "open"


@pytest.mark.parametrize("unread", [0, 1, 2, 3])
def test_a_code_change_during_the_dismissal_takes_it_back(
    world: World, unread: int
) -> None:
    agree_on_pull(world)

    def change() -> None:
        world.alerts[7]["rule"].update(full_description="Another rule")
        if unread:
            world.fail("alert", unread)

    world.before["change_alert"] = change
    world.run()
    world.run()
    assert [write[1]["state"] for write in world.writes] == ["dismissed", "open"]


def test_grounds_do_not_outlive_a_later_rejection(world: World) -> None:
    dismissed(world)
    # The safeguard changes and comes back: the accepted grounds hold again.
    changed = {"store/store.go": STORE.replace("clean(name))", "name)")}
    world.commit(changed)
    world.run()
    world.commit({"store/store.go": STORE})
    world.analyze(7)
    world.run()
    assert [write[1]["state"] for write in world.writes] == [
        *("dismissed", "open", "dismissed"),
    ]

    # Once a member finds a defect, they do not close it any more.
    world.commit(changed)
    world.analyze(7)
    world.run()
    [ticket] = world.opened("yuki")
    world.judge(ticket["url"], "yuki", {"alert": 7, "verdict": "false_positive"})
    world.run()
    blind = world.request("aiko", "独立")
    world.judge(
        blind["url"], "aiko", {"verdict": "defect", "reason": "It is reachable."}
    )
    world.run()
    world.commit({"store/store.go": STORE})
    world.analyze(7)
    world.run()
    world.run()
    assert len(world.writes) == 4
    assert world.alerts[7]["state"] == "open"


def test_a_merge_during_the_dismissal_keeps_it(world: World) -> None:
    head = agree_on_pull(world)

    def merge() -> None:
        world.branches["main"] = head
        world.pulls[1].update(state="closed", merged=True, merged_sha=head)

    world.before["change_alert"] = merge
    world.run()
    world.run()
    assert [write[1]["state"] for write in world.writes] == ["dismissed"]


def test_an_unknown_rule_is_left_to_people(world: World) -> None:
    world.alert(7, "go/new-rule")
    world.analyze(7)
    world.run()
    [ticket] = world.opened("yuki")
    world.judge(
        ticket["url"],
        "yuki",
        {"alert": 7, "verdict": "false_positive", "reason": "Safe."},
    )
    world.run()
    world.run()
    assert world.opened("aiko") == []
    told = [c for c in world.comments[ticket["url"]] if c["author"] == "robot"]
    assert len(told) == 1
    assert "go/new-rule" in told[0]["body"]


def test_records_from_before_go_on_without_a_second_notice(world: World) -> None:
    dismissed(world)
    record = world.state["alerts"]["7"]
    # As GuildBotics kept it while it judged alerts itself.
    old = record | {
        "alert": record["alert"] | {"security_severity": "high", "severity": "error"},
        "judgements": [],
        "asked_at": None,
        "ticket": 0,
    }
    question = {
        "url": "http://host/tickets/50",
        "title": "Question",
        "body": "",
        "state": "open",
        "assignee": {"name": "yuki"},
        "created_at": OLD,
    }
    world.tickets[question["url"]] = question
    world.alert(9)
    world.instances[9].append("refs/heads/main")
    asked = old | {
        "alert": old["alert"] | {"number": 9, "url": world.alerts[9]["html_url"]},
        "state": "open",
        "bases": [],
        "asked_at": world.stamp(),
        "ticket": 50,
    }
    # This one was asked on a pull request.
    world.alert(10)
    there = asked | {"alert": asked["alert"] | {"number": 10}, "ticket": 0}
    world.state = {"legacy": [old, asked, there]}
    world.run()
    assert len(world.writes) == 1
    assert "legacy" not in world.state
    for number, place in ((9, question["url"]), (10, "PR")):
        again = world.request("boss", f"#{number} の判定: オーナー")
        assert f"以前に {place} でオーナーへ確認" in again["body"]
        assert f"オーナーの判断を待っています: #{number} {again['url']}" in world.run()
        world.say(again["url"], "boss", "直してください。")
        world.run()
        assert again["state"] == "closed"

    world.commit({"store/store.go": STORE.replace("clean(name))", "name)")})
    world.run()
    assert world.writes[1][1]["state"] == "open"


# Go source


def test_go_declarations_are_told_apart() -> None:
    text = (
        "package a\n\n"
        'import (\n\t"os"\n)\n\n'
        "// Doc { is not code.\n"
        "func (s *Store[K, V]) Get(k K) V {\n\tx := `}\n`\n\treturn read('}', x)\n}\n\n"
        "const (\n\tone = 1 // }\n\ttwo = 2\n)\n\n"
        "var a, b = func() int { return 1 }(),\n\t2\n"
    )
    file = upkeep.SourceFile("a.go", text)
    assert [(text[a:b][:5], name) for a, b, name in file.declarations] == [
        ("impor", ""),
        ("func ", "Store.Get"),
        ("const", "one"),
        ("var a", "a"),
    ]
    assert file.symbol("a") == "var a, b = func() int { return 1 }(),\n\t2"
    assert file.symbol_at(11) == "Store.Get"
    assert file.uses("read", 11)
    assert not file.uses("two", 16)


@pytest.mark.parametrize("target", [False, True])
def test_only_the_reporting_run_needs_a_path_limit(world: World, target: bool) -> None:
    world.alert(7)
    world.analyze(7)
    for report in world.reports.values():
        run = report["runs"][0]
        if bool(run["results"]) == target:
            del run["properties"]
    world.run()
    [ticket] = world.opened("yuki")
    evidence = world.material(ticket)["7"]["evidence"]
    assert evidence["entries"] and evidence["flows"] and evidence["steps"]
    assert ("unready" in evidence) == target
    if target:
        world.judge(ticket["url"], "yuki", {"alert": 7, "verdict": "false_positive"})
        world.run()
        assert not world.opened("aiko")
        assert "maxPaths" in world.comments[ticket["url"]][-1]["body"]
        assert world.alerts[7]["state"] == "open"


def test_missing_material_reaches_the_existing_ticket_once(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    run = next(r["runs"][0] for r in world.reports.values() if r["runs"][0]["results"])
    results = run.pop("results")
    world.run()
    [ticket] = world.opened("yuki")
    assert "unready" in world.material(ticket)["7"]["evidence"]
    world.run()
    run["results"] = results
    world.lost.add("ticket comment")
    world.run()
    world.run()
    world.run()
    assert list(world.tickets.values()) == [ticket]
    [comment] = world.comments[ticket["url"]]
    assert world.material(comment)["7"]["evidence"]["flows"]
    assert len(world.posts) == 1


def test_old_ticket_gets_partial_then_complete_paths(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    for report in world.reports.values():
        report["runs"][0].pop("properties")
    world.run()
    [ticket] = world.opened("yuki")
    # An installation that did not record what it attached.
    del world.state["materials"]
    world.run()
    world.run()
    [partial] = world.comments[ticket["url"]]
    evidence = world.material(partial)["7"]["evidence"]
    assert evidence["flows"] and "/language:go" in evidence["unready"]
    for report in world.reports.values():
        report["runs"][0]["properties"] = {"maxPaths": 50}
    world.run()
    world.run()
    _, complete = world.comments[ticket["url"]]
    assert "unready" not in world.material(complete)["7"]["evidence"]
    assert len(world.posts) == 1


@pytest.mark.parametrize("missing", ["sha", "job", "result"])
def test_unavailable_analysis_does_not_supply_paths(world: World, missing: str) -> None:
    world.alert(7)
    number = world.analyze(7)
    if missing == "sha":
        world.analyses[0]["commit_sha"] = world.commit({"note": "new"})
    elif missing == "job":
        world.runs[number - 1].update(status="in_progress", conclusion=None)
    else:
        for report in world.reports.values():
            report["runs"][0]["results"] = []
    world.run()
    [ticket] = world.opened("yuki")
    evidence = world.material(ticket)["7"]["evidence"]
    assert "unready" in evidence and not evidence.get("flows")
    assert world.alerts[7]["state"] == "open"


@pytest.mark.parametrize("target", [False, True])
def test_dismissal_checks_limits_again_after_review(world: World, target: bool) -> None:
    claim(world)
    agree(world)
    for report in world.reports.values():
        run = report["runs"][0]
        if bool(run["results"]) == target:
            del run["properties"]
    world.run()
    assert world.alerts[7]["state"] == ("open" if target else "dismissed")


@pytest.mark.parametrize(
    "kind", ["entries", "size", "references", "combined", "empty", "mixed"]
)
def test_investigation_keeps_paths_and_all_limits(world: World, kind: str) -> None:
    calls = "".join(
        f'func Caller{i}() {{ read("x") }}\n'
        for i in range(199 if kind == "combined" else 201)
    )
    if kind in ("entries", "references", "combined"):
        world.commit({"store/store.go": STORE + calls})
    world.alert(7)
    world.analyze(7)
    run = next(r["runs"][0] for r in world.reports.values() if r["runs"][0]["results"])
    flows = run["results"][0]["codeFlows"]
    if kind == "entries":
        flows[:] = [
            {"threadFlows": [{"locations": [_step(i), _step(8)]}]}
            for i in range(13, 214)
        ]
    elif kind == "size":
        flows[0]["threadFlows"][0]["locations"][0]["location"]["message"] = {
            "text": "a" * 500001
        }
    elif kind == "mixed":
        run["results"].insert(0, run["results"][0] | {"codeFlows": []})
    elif kind == "empty":
        flows.clear()
    run["properties"] = {"maxPaths": len(flows)} if flows else {}
    world.run()
    [ticket] = world.opened("yuki")
    evidence = world.material(ticket)["7"]["evidence"]
    reason = evidence["unready"]
    if not flows:
        assert "maxPaths" in reason and "経路のない" in reason
        return
    assert len(evidence["flows"]) == len(flows)
    assert evidence["entries"] and evidence["steps"]
    assert "再解析" in reason
    assert {"size": "長すぎ", "mixed": "経路のない"}.get(kind, "200") in reason
    run["properties"]["maxPaths"] = 1000
    world.judge(ticket["url"], "yuki", {"alert": 7, "verdict": "false_positive"})
    world.run()
    assert not world.opened("aiko")
    assert world.alerts[7]["state"] == "open"


@pytest.mark.parametrize("reopen", [True, False])
def test_lost_partial_notice_survives_ticket_reopening(
    world: World, reopen: bool
) -> None:
    world.alert(7)
    world.analyze(7)
    run = next(r["runs"][0] for r in world.reports.values() if r["runs"][0]["results"])
    results = run.pop("results")
    world.run()
    [ticket] = world.opened("yuki")
    run["results"] = results
    run.pop("properties")
    world.lost.add("ticket comment")
    world.run()
    if reopen:
        ticket["state"] = "closed"
        world.run()
        ticket["state"] = "open"
    else:
        run["properties"] = {"maxPaths": 1000}
    world.run()
    world.run()
    world.run()
    if reopen:
        assert len(world.comments[ticket["url"]]) == 1
        return
    partial, complete = world.comments[ticket["url"]]
    assert "unready" in world.material(partial)["7"]["evidence"]
    assert "unready" not in world.material(complete)["7"]["evidence"]


def test_large_investigation_can_be_reassembled(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    run = next(r["runs"][0] for r in world.reports.values() if r["runs"][0]["results"])
    run.pop("properties")
    locations = run["results"][0]["codeFlows"][0]["threadFlows"][0]["locations"]
    locations[0]["location"]["message"] = {"text": "経路" * 1800000}
    world.run()
    [ticket] = world.opened("yuki")
    names = re.findall(r"\[(codeql-[\w-]+\.part)\]", ticket["body"])
    evidence = json.loads(b"".join(world.parts[n] for n in names))["7"]["evidence"]
    assert "maxPaths" in evidence["unready"]
    assert evidence["flows"] and evidence["steps"][0]["message"] == "経路" * 1800000


@pytest.mark.parametrize(
    ("initial", "limit", "later", "raised"),
    [
        (5, 5, 10, 10),
        (201, 201, 250, 5000),
        (201, None, 250, 5000),
        (201, 201, 201, 5000),
    ],
)
def test_new_paths_or_fewer_gaps_reach_a_partial_ticket_once(
    world: World, initial: int, limit: int | None, later: int, raised: int
) -> None:
    calls = "".join(f'func Caller{i}() {{ read("x") }}\n' for i in range(later))
    world.commit({"store/store.go": STORE + calls})
    world.alert(7)

    def analyze(count: int, bound: int | None) -> None:
        world.commit({"note": world.stamp()})
        world.analyze(7)
        run = world.reports[len(world.analyses) - 1]["runs"][0]
        run["properties"] = {"maxPaths": bound} if bound else {}
        run["results"][0]["codeFlows"] = [
            {"threadFlows": [{"locations": [_step(i), _step(8)]}]}
            for i in range(13, 13 + count)
        ]
        world.run()

    analyze(initial, limit)
    [ticket] = world.opened("yuki")
    analyze(initial, limit)
    assert not world.comments.get(ticket["url"])
    world.lost.add("ticket comment")
    analyze(later, raised)
    world.run()
    analyze(later, raised)
    analyze(initial, limit)
    analyze(later, raised)
    [comment] = world.comments[ticket["url"]]
    evidence = world.material(comment)["7"]["evidence"]
    assert len(evidence["flows"]) == later
    assert "unready" in evidence
    assert ("再解析" in evidence["unready"]) == (later == raised)
    assert list(world.tickets.values()) == [ticket]


def test_partial_path_replacement_does_not_hide_recovered_limits(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    run = next(r["runs"][0] for r in world.reports.values() if r["runs"][0]["results"])
    result = run["results"][0]
    run["results"].append(result | {"codeFlows": []})
    run.pop("properties")
    world.run()
    [ticket] = world.opened("yuki")
    locations = result["codeFlows"][0]["threadFlows"][0]["locations"]
    locations[0] = _step(8)
    world.run()
    run["properties"] = {"maxPaths": 1000}
    world.run()
    run.pop("properties")
    locations[0] = _step(12)
    world.run()
    locations[0] = _step(8)
    world.run()
    changed, recovered = world.comments[ticket["url"]]
    assert "maxPaths" in world.material(changed)["7"]["evidence"]["unready"]
    assert "maxPaths" not in world.material(recovered)["7"]["evidence"]["unready"]


# A finding: its rule, its line, and the lines each data flow goes through.
Finding = tuple[str, int, list[list[int]]]
FINDING: Finding = ("go/path-injection", 8, [[12, 8]])
#: 26 data flows of 41 steps, of which GitHub returns 1,000 steps at most.
LONG: Finding = (
    "go/path-injection",
    11,
    [[12, *range(20, 59), 11 - n % 2] for n in range(26)],
)


def generated(*findings: Finding, limit: int | None = 1000) -> Json:
    """The file CodeQL writes, before it is uploaded."""

    def place(line: int, **more: Any) -> Json:
        uri = {"uri": "store/store.go", "uriBaseId": "%SRCROOT%", "index": 0}
        region = {"startLine": line, "startColumn": 2, "endColumn": 9}
        return {"physicalLocation": {"artifactLocation": uri, "region": region}} | more

    def flow(lines: list[int]) -> Json:
        steps = [place(line, message={"text": f"value {line}"}) for line in lines]
        return {"threadFlows": [{"locations": [{"location": step} for step in steps]}]}

    results = [
        {
            "ruleId": rule,
            "rule": {"id": rule, "index": 0},
            "message": {"text": "This path depends on input."},
            "locations": [place(line)],
            "codeFlows": [flow(lines) for lines in flows],
            "partialFingerprints": {"primaryLocationLineHash": "ab12:1"},
        }
        for rule, line, flows in findings
    ]
    run = {"tool": {"driver": {"name": "CodeQL"}}, "results": results}
    properties = {"maxPaths": str(limit)} if limit else {}
    return {"version": "2.1.0", "runs": [run | {"properties": properties}]}


def returned(*findings: tuple[int, Finding], whole_flows: bool = False) -> Json:
    """What GitHub returns of it: another order, no properties of the run, the
    number of the alert, and at most 1,000 steps of a result."""

    def place(line: int) -> Json:
        at = {"artifactLocation": {"uri": "store/store.go"}}
        return {"physicalLocation": at | {"region": {"startLine": line}}}

    results = []
    for alert, (rule, line, flows) in reversed(findings):
        kept, left = [], 1000
        for lines in reversed(flows):
            part = [] if whole_flows and len(lines) > left else lines[:left]
            left -= len(part)
            steps = [
                {"location": place(at) | {"message": {"text": f"value {at}"}}}
                for at in part
            ]
            kept += [{"threadFlows": [{"locations": steps}]}] if steps else []
        results.append(
            {
                "guid": f"guid-{alert}",
                "ruleId": rule,
                "message": {"text": "This path depends on input."},
                "locations": [place(line)],
                "codeFlows": kept,
                "properties": {"github/alertNumber": alert},
            }
        )
    return {"runs": [{"tool": {"driver": {"name": "CodeQL"}}, "results": results}]}


def record_paths(
    world: World,
    tmp_path: Path,
    *findings: tuple[int, Finding],
    name: str = "go",
    limit: int | None = 1000,
) -> str:
    """Run the workflow writer for the newest result of a configuration, and
    let GitHub return that result."""
    findings = findings or ((7, FINDING),)
    run = world.runs[-1]
    run.update(
        path=".github/workflows/codeql.yml",
        head_branch="main",
        repository={"full_name": "acme/app"},
        head_repository={"full_name": "acme/app"},
    )
    jobs = [j for j in world.jobs[run["id"]] if j["name"] == f"Analyze ({name})"]
    ran = next(j for j in jobs if j["conclusion"] == "success")
    analysis = next(
        a for a in reversed(world.analyses) if a["category"] == f"/language:{name}"
    )
    analysis["sarif_id"] = f"upload-{analysis['id']}"
    world.reports[analysis["id"]] = returned(*findings)
    directory = tmp_path / f"sarif-{analysis['id']}"
    directory.mkdir(exist_ok=True)
    (directory / f"{name}.sarif").write_text(
        json.dumps(generated(*(finding for _, finding in findings), limit=limit))
    )
    output = directory / "output"
    output.write_text("")
    subprocess.run(
        [sys.executable, str(SKILL / "resolve-codeql-alerts.py"), str(directory)],
        env={
            "GITHUB_OUTPUT": str(output),
            "GITHUB_REPOSITORY": "acme/app",
            "GITHUB_REF": "refs/heads/main",
            "GITHUB_WORKFLOW_REF": "acme/app/.github/workflows/codeql.yml@refs/heads/main",
            "MAX_PATHS": str(limit or 1000),
            "GITHUB_SHA": run["head_sha"],
            "GITHUB_RUN_ID": str(run["id"]),
            "GITHUB_RUN_ATTEMPT": str(ran["run_attempt"]),
            "CATEGORY": analysis["category"],
            "SARIF_ID": analysis["sarif_id"],
        },
        check=True,
    )
    value = output.read_text().strip().removeprefix("proof=")
    assert "store" not in value and "injection" not in value and len(value) < 187
    for job in jobs:
        if job["started_at"] == ran["started_at"]:
            job["steps"] = [{"name": "CodeQL paths " + value, "conclusion": "success"}]
    return value


@pytest.mark.parametrize("again", ["python", "go"])
def test_recover_generated_limit_once(world: World, tmp_path: Path, again: str) -> None:
    """A retry of the other job copies this one, and its own retry is new."""
    world.alert(7)
    number = world.analyze(7, **{again: "failure"})
    world.attempt(number, {again}, 7)
    record_paths(world, tmp_path)
    world.runs[0]["path"] += "@refs/heads/main"
    rows = [job for job in world.jobs[number] if job.get("steps")]
    steps = [job.pop("steps") for job in rows]
    assert len(rows) == (2 if again == "python" else 1)
    world.run()
    [ticket] = world.opened("yuki")
    assert "unready" in world.material(ticket)["7"]["evidence"]
    for job, had in zip(rows, steps, strict=True):
        job["steps"] = had
    world.run()
    world.run()
    [comment] = world.comments[ticket["url"]]
    evidence = world.material(comment)["7"]["evidence"]
    assert "unready" not in evidence
    source = next(a for a in evidence["analyses"] if a["category"] == "/language:go")
    assert source["attempt"] == (1 if again == "python" else 2)
    assert source["path_limits"] == [1000]
    assert list(world.tickets.values()) == [ticket]


@pytest.mark.parametrize("whole_flows", [False, True])
def test_a_finding_too_long_to_return_holds_no_other(
    world: World, tmp_path: Path, whole_flows: bool
) -> None:
    """Whether GitHub cuts a data flow, or leaves out those that do not fit."""
    world.commit({"store/store.go": STORE + "// more\n" * 60})
    world.alert(7)
    world.alert(8)
    world.analyze(7, 8)
    record_paths(world, tmp_path, (7, FINDING), (8, LONG))
    world.reports[1] = returned((7, FINDING), (8, LONG), whole_flows=whole_flows)
    text = world.run()
    [ticket] = world.opened("yuki")
    whole, partial = (world.material(ticket)[n]["evidence"] for n in ("7", "8"))
    assert "unready" not in whole
    assert partial["flows"] and "1000 ステップ" in partial["unready"]
    # A finding that stays open says so on its ticket, not in every report.
    assert "ステップ" not in text


def uploaded(tmp_path: Path, report: Json) -> Json:
    """Run the workflow's writer of the copy that is uploaded."""
    directory, upload = tmp_path / "generated", tmp_path / "upload"
    directory.mkdir()
    source = directory / "go.sarif"
    source.write_text(json.dumps(report))
    script = SKILL / "limit-sarif-paths.py"
    done = subprocess.run(
        [sys.executable, "-I", str(script), str(directory), str(upload)],
        capture_output=True,
        text=True,
    )
    assert "store" not in done.stdout + done.stderr
    assert json.loads(source.read_text()) == report
    if done.returncode:
        assert not upload.exists()
        raise ValueError(done.stderr)
    [copy] = upload.iterdir()
    return json.loads(copy.read_text())


@pytest.mark.parametrize(
    ("lengths", "kept"),
    [
        ((400, 599), [0, 1]),
        ((400, 600), [0, 1]),
        ((600, 2, 399), [1, 2]),
        ((500, 400, 500, 100), [0, 1, 3]),
        ((999,), [0]),
        ((1000,), [0]),
        # No data flow fits: the shortest stays whole here, for GitHub to cut.
        ((1001,), [0]),
        ((1200, 1001, 1001), [1]),
    ],
)
def test_the_upload_has_every_finding_and_only_whole_paths(
    tmp_path: Path, lengths: tuple[int, ...], kept: list[int]
) -> None:
    # The first step tells the data flows apart.
    flows = [[100 + n, *[12] * (size - 2), 9] for n, size in enumerate(lengths)]
    findings = FINDING, ("go/path-injection", 9, flows), ("go/zipslip", 7, [[12, 7]])
    report = generated(*findings)
    _, long, plain = report["runs"][0]["results"]
    del plain["codeFlows"]  # as of a rule without paths
    copy = uploaded(tmp_path, report)
    long["codeFlows"] = [long["codeFlows"][n] for n in kept]
    if sum(lengths) > upkeep.RETURNED:
        report["runs"][0]["properties"] = {}
    assert copy == report


def test_results_that_cannot_be_limited_are_not_uploaded(tmp_path: Path) -> None:
    report = generated(FINDING)
    [thread] = report["runs"][0]["results"][0]["codeFlows"][0]["threadFlows"]
    del thread["locations"]
    with pytest.raises(ValueError, match="KeyError"):
        uploaded(tmp_path, report)


@pytest.mark.parametrize("recorded", [True, False])
def test_paths_left_out_of_the_upload_are_never_whole(
    world: World, tmp_path: Path, recorded: bool
) -> None:
    """Though fewer steps than GitHub returns are left. Without the record, as
    for a pull request, the upload itself must not claim a limit."""
    world.commit({"store/store.go": STORE + "// more\n" * 60})
    world.alert(7)
    world.alert(8)
    world.analyze(7, 8)
    [run] = uploaded(tmp_path, generated(FINDING, LONG))["runs"]
    rule, line, flows = LONG
    count = len(run["results"][1]["codeFlows"])
    assert count == 1000 // 41
    record_paths(world, tmp_path, (7, FINDING), (8, LONG))
    # Of equally long data flows the first ones are uploaded.
    world.reports[1] = returned((7, FINDING), (8, (rule, line, flows[:count])))
    if not recorded:
        del world.jobs[1][0]["steps"]
        world.reports[1]["runs"][0]["properties"] = run["properties"]
    world.run()
    [ticket] = world.opened("yuki")
    whole, partial = (world.material(ticket)[n]["evidence"] for n in ("7", "8"))
    assert ("unready" not in whole) is recorded
    assert partial["flows"] and partial["unready"]
    world.judge(ticket["url"], "yuki", {"alert": 8, "verdict": "false_positive"})
    world.run()
    assert not world.opened("aiko")
    assert world.alerts[8]["state"] == "open"


def test_paths_as_long_as_github_returns_are_never_whole(world: World) -> None:
    """Without a record, as for a pull request."""
    world.commit({"store/store.go": STORE + "// more\n" * 60})
    world.alert(7)
    world.analyze(7)
    world.reports[1] = returned((7, LONG))
    world.reports[1]["runs"][0]["properties"] = {"maxPaths": 1000}
    world.run()
    [ticket] = world.opened("yuki")
    assert "1000 ステップ" in world.material(ticket)["7"]["evidence"]["unready"]


def test_another_reason_does_not_repeat_what_a_judge_was_told(
    world: World, tmp_path: Path
) -> None:
    world.alert(7)
    world.analyze(7)
    record_paths(world, tmp_path)
    job = world.jobs[1][0]
    [step] = job.pop("steps")
    world.run()
    [ticket] = world.opened("yuki")
    world.judge(ticket["url"], "yuki", {"alert": 7, "verdict": "false_positive"})
    for steps in ([], [step | {"name": "CodeQL paths unknown"}], []):
        job["steps"] = steps
        world.run()
    [_, told] = world.comments[ticket["url"]]
    assert "maxPaths" in told["body"] and "理由" not in told["body"]


def test_a_pull_request_adds_no_gap_to_the_report_of_the_branch(world: World) -> None:
    world.settings["pull_requests"] = True
    world.alert(7)
    world.analyze(7)
    world.commit({"store/other.go": "package store\n"}, branch="topic")
    world.alert(8)
    world.pull(1, "aiko", "topic")
    head = world.branches["topic"]
    for name in ("go", "python"):
        world.deliver(name, "refs/pull/101/merge", head, 8)
        world.reports[len(world.analyses)]["runs"][0].pop("properties")
    text = world.run()
    [comment] = world.comments["http://host/pulls/1"]
    evidence = world.material(comment)["8"]["evidence"]
    assert "上限の記録がありません" in evidence["unready"]
    assert "maxPaths" not in text


@pytest.mark.parametrize("recovered", [[], ["go"], ["go", "python"]])
def test_each_configuration_that_reports_a_finding_needs_its_record(
    world: World, tmp_path: Path, recovered: list[str]
) -> None:
    world.alert(7)
    world.analyze(7)
    for name in ("go", "python"):
        record_paths(world, tmp_path, name=name)
    jobs = {job["name"][9:-1]: job for job in world.jobs[1]}
    steps = {name: job.pop("steps") for name, job in jobs.items()}
    world.run()
    [ticket] = world.opened("yuki")
    for name in recovered:
        jobs[name]["steps"] = steps[name]
    world.run()
    text = world.run()
    comments = world.comments.get(ticket["url"], [])
    assert len(comments) == bool(recovered)
    for name in jobs:
        held = f"/language:{name}: 経路の上限"
        assert (held in text) == (name not in recovered)
        if comments:
            evidence = world.material(comments[0])["7"]["evidence"]
            assert (held in evidence.get("unready", "")) == (name not in recovered)


CASES = {
    "unrecorded": "上限の記録がありません",
    "unknown": "生成時の記録が不完全です",
    "duplicate": "生成時の記録が不完全です",
    "malformed": "生成時の記録が不完全です",
    "reached": "上限の 1 件に達しました",
    "conflict": "取得した上限が生成時の記録と違います",
    "row": "ジョブを特定できません",
    "row_of_another_time": "ジョブを特定できません",
    "attempt": "実行・試行・送信 IDが生成時",
    "upload": "実行・試行・送信 IDが生成時",
    "other_ref": "既定ブランチの解析ワークフローの記録ではありません",
    "workflow": "既定ブランチの解析ワークフローの記録ではありません",
    "repository": "既定ブランチの解析ワークフローの記録ではありません",
    "result": "指摘の件数または場所が生成時",
    "lost": "/language:python: 経路の上限（maxPaths）を確認できません",
    "place_text": "指摘の件数または場所が生成時",
    "flow": "経路またはステップの件数が生成時",
    "line": "経路が通る行が生成時",
    "text": "経路の説明文が生成時",
    "proof": "取得した結果が生成時",
    "expired": "再確認してください",
    "pull": "再確認してください",
}


@pytest.mark.parametrize("case", CASES)
def test_path_proof_fails_closed(world: World, tmp_path: Path, case: str) -> None:
    world.alert(7)
    number = world.analyze(7)
    limit = {"unknown": None, "reached": 1}.get(case, 1000)
    two = ("go/path-injection", 8, [[12, 8], [12, 10, 8]])
    record_paths(world, tmp_path, (7, FINDING if limit == 1 else two), limit=limit)
    workflow, job = world.runs[0], world.jobs[number][0]
    run = world.reports[1]["runs"][0]
    flows = run["results"][0]["codeFlows"]
    step = flows[0]["threadFlows"][0]["locations"][1]["location"]
    if case == "unrecorded":
        del job["steps"]
    elif case == "duplicate":
        job["steps"] *= 2
    elif case == "malformed":
        job["steps"][0]["name"] += "0"
    elif case == "proof":
        name = job["steps"][0]["name"]
        job["steps"][0]["name"] = name[:-1] + ("1" if name[-1] == "0" else "0")
    elif case == "conflict":
        run["properties"] = {"maxPaths": 2000}
    elif case == "row":
        world.jobs[number].append(job | {"id": 999})
    elif case == "row_of_another_time":
        world.jobs[number].append(job | {"id": 999, "completed_at": world.stamp()})
    elif case == "attempt":
        world.attempt(number, {"go"}, 7)
        world.jobs[number][-1]["steps"] = job["steps"]
        world.analyses[-1]["sarif_id"] = "upload-1"
        world.reports[3] = world.reports[1]
    elif case == "upload":
        world.analyses[0]["sarif_id"] = "other"
    elif case == "other_ref":
        workflow["path"] += "@refs/heads/topic"
    elif case == "workflow":
        workflow["path"] = ".github/workflows/other.yml"
    elif case == "repository":
        workflow["head_repository"]["full_name"] = "fork/app"
    elif case == "result":
        run["results"].append(run["results"][0] | {"ruleId": "go/zipslip"})
        run["results"][1]["properties"] = {"github/alertNumber": 9}
    elif case == "lost":
        record_paths(world, tmp_path, name="python")
        world.reports[2]["runs"][0]["results"] = []
    elif case == "place_text":
        run["results"][0]["locations"][0]["message"] = {"text": "another"}
    elif case == "flow":
        flows.pop()
    elif case == "line":
        step["physicalLocation"]["region"]["startLine"] = 13
    elif case == "text":
        step["message"]["text"] = "another"
    elif case == "expired":
        world.time += timedelta(days=15)
    elif case == "pull":
        workflow["event"] = "pull_request"
    world.run()
    [ticket] = world.opened("yuki")
    evidence = world.material(ticket)["7"]["evidence"]
    assert CASES[case] in evidence["unready"]
    if case not in {"expired", "pull"}:
        assert evidence["flows"]
    world.judge(ticket["url"], "yuki", {"alert": 7, "verdict": "false_positive"})
    world.run()
    assert not world.opened("aiko")
    assert world.alerts[7]["state"] == "open"


@pytest.mark.parametrize("case", ["whole", "elsewhere", "unknown", "upload", "lost"])
def test_recheck_records_before_dismissal(
    world: World, tmp_path: Path, case: str
) -> None:
    for result in world.reports.values():
        result["runs"][0].pop("properties", None)
    claim(world)
    agree(world)
    record_paths(world, tmp_path)
    # The other configuration reports the finding too, or only another one.
    other = (8, LONG) if case in {"elsewhere", "unknown"} else (7, FINDING)
    limit = None if case == "unknown" else 1000
    record_paths(world, tmp_path, other, name="python", limit=limit)
    if case == "upload":
        world.analyses[0]["sarif_id"] = "another-upload"
    elif case == "lost":
        world.reports[2]["runs"][0]["results"] = []
    world.run()
    dismissed = case in {"whole", "elsewhere", "unknown"}
    assert world.alerts[7]["state"] == ("dismissed" if dismissed else "open")


def test_too_many_findings_for_the_record_leave_it_unknown(
    world: World, tmp_path: Path
) -> None:
    world.alert(7)
    world.analyze(7)
    many = [(n, ("go/zipslip", 100 + n, [[12, 8]])) for n in range(500)]
    last = (7, ("go/zipslip", 999, LONG[2]))
    assert record_paths(world, tmp_path, *many[:300], last) != "unknown"
    assert record_paths(world, tmp_path, *many, last) == "unknown"


def test_refused_delivery_does_not_block_other_findings(world: World) -> None:
    world.settings["assignee"] = "robot"
    world.alert(7)
    world.analyze(7)
    world.run()
    [ticket] = world.opened("robot")
    url = ticket["url"]
    world.state["materials"].clear()
    world.alert(8)
    world.analyze(7, 8)
    for _ in range(2):
        world.down.add("ticket comment")
        assert "配布保留" in world.run()
        assert len(world.opened("robot")) == len(world.posts) == len(world.runs)
        assert url in world.state["supplements"]
        assert "7" not in world.state["materials"]
        assert "codeql-update" not in world.posts[-1]
    ticket["assignee"] = None
    world.run()
    assert not world.comments.get(url)
    ticket["assignee"] = {"name": "robot"}
    world.lost.add("ticket comment")
    world.run()
    world.run()
    assert len(world.comments[url]) == 1
    assert world.state["materials"]["7"]["complete"]
    assert len(world.posts) == len(world.runs)
    assert (
        len([name for name in world.uploads if name.startswith("codeql-update")]) == 1
    )


@pytest.mark.parametrize("posted", [False, True])
def test_prior_delivery_and_later_analysis_are_both_accounted_for(
    world: World, posted: bool
) -> None:
    world.alert(7)
    world.analyze(7)
    world.run()
    [ticket] = world.opened("yuki")
    url = ticket["url"]
    world.state["materials"].clear()
    for report in world.reports.values():
        report["runs"][0].pop("properties")
    (world.lost if posted else world.down).add("ticket comment")
    world.run()
    # A saved single batch and its pending marker from the previous release.
    [batch] = world.state["supplements"][url]
    world.state["pending"][f"materials:{url}"] = batch.pop("at")
    del batch["recipient"]
    world.state["supplements"][url] = batch
    world.unconfirmed = True
    world.commit({"note": "next"})
    world.analyze(7)
    assert "配布保留" in world.run()
    assert not world.state["materials"].get("7", {}).get("complete")
    assert len(world.comments.get(url, [])) == int(posted)
    uploads = world.uploads.copy()
    world.unconfirmed = False
    world.run()
    world.run()
    partial, complete = world.comments[url]
    assert "unready" in world.material(partial)["7"]["evidence"]
    assert "unready" not in world.material(complete)["7"]["evidence"]
    assert world.state["materials"]["7"]["complete"]
    assert world.uploads == uploads
    assert len(world.posts) == len(world.runs)


def test_delivery_to_a_subset_does_not_send_a_retired_finding(world: World) -> None:
    world.alert(7)
    world.alert(8)
    world.analyze(7, 8)
    world.run()
    [ticket] = world.opened("yuki")
    world.state["materials"].clear()
    world.down.add("ticket comment")
    world.run()
    world.alerts[8]["state"] = "fixed"
    world.run()
    world.run()
    [comment] = world.comments[ticket["url"]]
    assert list(world.material(comment)) == ["7"]
    assert "8" not in world.state["materials"]


@pytest.mark.parametrize("pending", [False, True])
def test_reassigned_ticket_receives_fresh_evidence_once(
    world: World, pending: bool
) -> None:
    world.alert(7)
    world.analyze(7)
    world.reports[1]["runs"][0].pop("properties")
    world.run()
    [ticket] = world.opened("yuki")
    if pending:
        world.commit({"note": "old"})
        world.analyze(7)
        world.down.add("ticket comment")
        world.run()
    ticket["assignee"] = {"name": "aiko"}
    world.commit({"note": "current"})
    world.analyze(7)
    world.run()
    world.run()
    [comment] = world.comments[ticket["url"]]
    assert world.branches["main"] in comment["body"]
    assert "unready" not in world.material(comment)["7"]["evidence"]


def test_unsent_paths_of_a_mixed_batch_can_be_recovered(world: World) -> None:
    world.commit(
        {
            "store/store.go": STORE
            + "".join(f'func Caller{i}() {{ read("x") }}\n' for i in range(5))
        }
    )
    world.alert(7)
    world.alert(8)

    def analyze(first: list[int], second: list[int]) -> None:
        world.commit({"note": world.stamp()})
        world.analyze(7, 8)
        run = world.reports[len(world.analyses) - 1]["runs"][0]
        run.pop("properties")
        for result, lines in zip(run["results"], [first, second], strict=True):
            result["codeFlows"] = [
                {"threadFlows": [{"locations": [_step(i), _step(8)]}]} for i in lines
            ]
        world.run()

    analyze([13], [13])
    [ticket] = world.opened("yuki")
    world.down.add("ticket comment")
    analyze([14, 15], [14, 15])
    world.down.add("ticket comment")
    analyze([16], [14, 15])
    world.alerts[8]["state"] = "fixed"
    analyze([16], [14, 15])
    analyze([14, 15], [14, 15])
    world.run()
    assert [
        len(world.material(c)["7"]["evidence"]["flows"])
        for c in world.comments[ticket["url"]]
    ] == [1, 2]


def test_recovered_partial_batch_is_retired_after_reassignment(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    run = world.reports[1]["runs"][0]
    results = run.pop("results")
    world.run()
    [ticket] = world.opened("yuki")
    run["results"] = results
    run.pop("properties")
    world.down.add("ticket comment")
    world.run()
    ticket["assignee"] = {"name": "aiko"}
    world.run()
    assert len(world.comments[ticket["url"]]) == 1
    ticket["assignee"] = {"name": "yuki"}
    world.run()
    assert len(world.comments[ticket["url"]]) == 1


def test_legacy_delivery_checks_assignment_time_before_reusing_material(
    world: World,
) -> None:
    world.alert(7)
    world.analyze(7)
    world.run()
    [ticket] = world.opened("yuki")
    url = ticket["url"]
    world.state["materials"].clear()
    world.down.add("ticket comment")
    world.run()
    [batch] = world.state["supplements"][url]
    world.state["pending"][f"materials:{url}"] = batch.pop("at")
    del batch["recipient"]
    world.state["supplements"][url] = batch
    world.settings["assignee"] = "aiko"
    ticket["assignee"] = {"name": "aiko", "assigned_at": world.stamp()}
    world.commit({"note": "fresh"})
    world.analyze(7)
    world.run()
    [comment] = world.comments[url]
    assert world.branches["main"] in comment["body"]


# Work that stopped


def stopped(world: World, *alerts: int) -> str:
    """The command's own member has a ticket whose paths may be cut, and ended
    the run with a question."""
    world.settings["assignee"] = "robot"
    for alert in alerts or (7,):
        world.alert(alert)
    reanalyze(world, *(alerts or (7,)))
    [ticket] = world.opened("robot")
    world.ask(ticket["url"], "@boss 資料が届くまで保留します。")
    return ticket["url"]


def reanalyze(world: World, *alerts: int, complete: bool = False) -> str:
    world.time += timedelta(hours=4)
    world.commit({"note": world.stamp()})
    world.analyze(*(alerts or (7,)))
    if not complete:
        for report in world.reports.values():
            report["runs"][0].pop("properties", None)
    return world.run()


def deliveries(world: World, url: str) -> list[str]:
    return [c["body"] for c in world.comments[url] if c["meta"]]


def test_work_that_waits_for_material_goes_on_once(world: World) -> None:
    url = stopped(world)
    assert "調査中" in reanalyze(world)
    [resumed] = deliveries(world, url)
    assert "code-scanning/7" in resumed and "codeql-update" not in resumed
    assert url not in world.asking

    # The same input again, the next days, and another stop repeat nothing.
    world.run()
    world.ask(url, "調べました。")
    reanalyze(world)
    for _ in range(2):
        world.time += timedelta(days=1)
        assert "停止中" in reanalyze(world)
    assert deliveries(world, url) == [resumed]
    assert len(world.opened("robot")) == 1

    # Better material still arrives. Until then nothing may be judged.
    world.judge(url, "robot", {"alert": 7, "verdict": "false_positive"})
    world.asking.add(url)
    world.run()
    assert not world.opened("yuki") and not world.opened("aiko")
    assert world.alerts[7]["state"] == "open"
    world.ask(url, "続けます。")
    reanalyze(world, complete=True)
    assert "codeql-update" in deliveries(world, url)[-1]


@pytest.mark.parametrize("failure", ["lost", "held"])
def test_a_refused_or_lost_resumption_is_made_up_for_once(
    world: World, failure: str
) -> None:
    url = stopped(world)
    if failure == "lost":
        world.lost.add("ticket comment")
    else:
        world.held.add(url)
    assert "状態を確認できません" in reanalyze(world)
    world.held.clear()
    world.run()
    world.run()
    assert len(deliveries(world, url)) == 1


@pytest.mark.parametrize(
    ("case", "shown"),
    [
        ("declared", "停止中（aiko の対応待ち）"),
        ("answered", "調査中"),
        ("failed", "調査中"),
        ("blocked", "停止中（前提のチケット待ち）"),
        ("interactive", "調査中"),
        ("review", "PR で対応中"),
        ("merged", "修正後の解析待ち"),
        ("repaired", "修正後の解析待ち"),
        ("reassigned", "調査中"),
        ("returned", "調査中"),
        ("unassigned", "停止中（担当者なし）"),
        ("closed", "停止中（チケットが閉じています）"),
        ("complete", "調査中"),
        ("resolved", "未解消の指摘はありません"),
        ("unknown", "調査中"),
    ],
)
def test_other_reasons_to_stop_are_respected(
    world: World, case: str, shown: str
) -> None:
    url = stopped(world)
    ticket = world.tickets[url]
    link = world.alerts[7]["html_url"]
    if case == "declared":
        world.judge(url, "robot", {"waiting_for": "aiko", "reason": "Which OS?"})
        world.ask(url, "補足です。")
    elif case == "answered":
        world.say(url, "boss", "続けてください。")
    elif case == "failed":
        failed = {"kind": "workflow_error", "reason": "failed"}
        world.say(url, "robot", "失敗しました。", failed)
    elif case == "blocked":
        ticket["blocked_by"] = [{"state": "open"}]
    elif case == "interactive":
        ticket["interactive"] = True
    elif case == "review":
        world.linked[url] = [{"state": "open", "url": "http://host/pulls/9"}]
    elif case == "reassigned":
        ticket["assignee"] = {"name": "aiko", "assigned_at": world.stamp()}
    elif case == "returned":
        ticket["assignee"] = {"name": "robot", "assigned_at": world.stamp()}
    elif case == "unassigned":
        ticket["assignee"] = None
    elif case == "closed":
        ticket["state"] = "closed"
    elif case == "complete":
        reanalyze(world, complete=True)
        world.comments[url].pop()
        world.ask(url, "質問です。")
    before = deliveries(world, url)
    if case in ("merged", "repaired"):
        ticket["state"] = "open" if case == "merged" else "closed"
        world.commit({"note": "repair"})
        world.pull(1, "robot", "main", link)
        world.pulls[1].update(
            state="closed", merged=True, merged_sha=world.branches["main"]
        )
        text = world.run()
    elif case == "unknown":
        # No run analyzed everything, so the finding may be resolved.
        world.time += timedelta(days=15)
        world.say(url, "robot", "調べています。")
        text = world.run()
    elif case == "resolved":
        world.asking.clear()
        world.change(7, "fixed", "")
        text = reanalyze(world)
    else:
        text = reanalyze(world)
    assert shown in text
    assert deliveries(world, url) == before


def test_a_repair_of_one_finding_does_not_hold_the_other(world: World) -> None:
    url = stopped(world, 7, 8)
    world.branches["repair"] = world.branches["main"]
    world.pull(1, "robot", "repair", world.alerts[7]["html_url"])
    world.linked[url] = [{"state": "open", "url": world.pulls[1]["url"]}]
    reanalyze(world, 7, 8)
    [resumed] = deliveries(world, url)
    assert "code-scanning/8" in resumed and "code-scanning/7" not in resumed


@pytest.mark.parametrize("lost", [False, True])
def test_a_later_assignee_is_resumed_too(world: World, lost: bool) -> None:
    url = stopped(world)
    if lost:
        world.lost.add("ticket comment")
    reanalyze(world)
    world.tickets[url]["assignee"] = {"name": "aiko", "assigned_at": world.stamp()}
    world.say(url, "aiko", "資料を待ちます。")
    # The host lets a comment through while another member works.
    world.run()
    assert len(deliveries(world, url)) == 1
    reanalyze(world)
    world.say(url, "aiko", "調べました。")
    reanalyze(world)
    assert len(deliveries(world, url)) == 2


def test_a_change_while_it_is_judged_holds_the_resumption(
    world: World, monkeypatch: pytest.MonkeyPatch
) -> None:
    url = stopped(world)
    read, ticket = world.read, world.tickets[url]

    def reassigned(options: Json) -> list[Json]:
        if options["--resource"] == "ticket_comments" and judging:
            aiko = {"name": "aiko", "assigned_at": world.stamp()}
            ticket.update(assignee=aiko, revision=2)
        judging.extend([1] * (options["--resource"] == "ticket_pull_requests"))
        return read(options)

    judging: list[int] = []
    with monkeypatch.context() as patch:
        patch.setattr(world, "read", reassigned)
        assert "状態を確認できません" in reanalyze(world)
    # The later assignee has said nothing yet.
    assert "調査中" in reanalyze(world)
    assert not deliveries(world, url)
    world.say(url, "aiko", "資料を待ちます。")
    reanalyze(world)
    assert len(deliveries(world, url)) == 1


@pytest.mark.parametrize(
    ("author", "body", "meta"),
    [
        (
            "robot",
            "作業場所を移しました。",
            {"kind": "workflow_error", "reason": "notice"},
        ),
        ("boss", "@aiko 参考まで。", None),
    ],
)
def test_words_for_nobody_do_not_answer_the_assignee(
    world: World, author: str, body: str, meta: Json | None
) -> None:
    url = stopped(world)
    world.say(url, author, body, meta)
    assert "再開を依頼しました" in reanalyze(world)


def test_the_last_declaration_names_who_is_awaited(world: World) -> None:
    url = stopped(world)
    for person in ("aiko", "yuki"):
        world.judge(url, "robot", {"waiting_for": person, "reason": "Which OS?"})
    assert "停止中（yuki の対応待ち）" in reanalyze(world)


@pytest.mark.parametrize("repaired", [7, 8])
def test_a_closed_ticket_shows_each_finding(world: World, repaired: int) -> None:
    url = stopped(world, 7, 8)
    world.tickets[url]["state"] = "closed"
    world.branches["repair"] = world.branches["main"]
    world.pull(1, "robot", "repair", world.alerts[repaired]["html_url"])
    text = reanalyze(world, 7, 8)
    assert "PR で対応中" in text and "停止中（チケットが閉じています）" in text


def test_the_report_tells_stopped_work_without_the_details(world: World) -> None:
    url = stopped(world)
    world.judge(
        url, "robot", {"waiting_for": "aiko: store.go:8 で漏れる", "reason": "x"}
    )
    reanalyze(world)
    assert "調査中" in world.posts[-1]
    # Told to go on, the work shows no sign of it.
    world.time += timedelta(days=1)
    reanalyze(world)
    assert "停止中（1 日以上記録がありません）" in world.posts[-1]
    assert not any("store.go" in post for post in world.posts)


def test_an_undecidable_finding_goes_to_the_owner_and_back(world: World) -> None:
    url = stopped(world)
    world.judge(url, "robot", {"alert": 7, "verdict": "false_positive"})
    world.asking.add(url)
    for _ in range(3):
        reanalyze(world)
    # Told once that it cannot be judged, whatever the later analyses are.
    [told] = deliveries(world, url)
    assert "maxPaths" in told and "owner_decision" in told
    reason = "3 経路を確認。上限が不明。受け入れるかの判断が必要。"
    world.judge(url, "robot", {"alert": 7, "owner_decision": True, "reason": reason})
    world.asking.add(url)
    world.run()
    [request] = world.opened("boss")
    assert reason in request["body"]
    assert "判定・判断待ち" in reanalyze(world)
    assert deliveries(world, url) == [told]
    world.say(request["url"], "boss", "直してください。")
    world.run()
    reanalyze(world)
    _, answer = deliveries(world, url)
    assert request["url"] in answer
    assert url not in world.asking


def test_a_new_ticket_names_the_earlier_one(world: World) -> None:
    world.alert(7)
    world.analyze(7)
    world.run()
    [earlier] = world.opened("yuki")
    merge_repair(world)
    world.analyze(7)
    world.run()
    assert earlier["url"] in world.opened("yuki")[0]["body"]
