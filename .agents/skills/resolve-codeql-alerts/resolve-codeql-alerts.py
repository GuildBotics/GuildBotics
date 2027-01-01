"""Maintain the CodeQL findings of a GitHub repository.

Installed as the workspace command ``tools/resolve-codeql-alerts`` and
registered by the owner (``[[upstream.registered]]``), this decides what the
analysis, its findings and the judgements of members mean. The host performs
the few operations the registration allows, and members do the rest through
tickets: they repair defects, and judge what may be a false positive. No text
that a member or the analysis wrote decides anything here before it was checked
against the code, the tests and GitHub.

Every run starts from the saved state and the latest external state, so it may
be started at any time, again, or twice at once.
"""

from __future__ import annotations

import asyncio
import hashlib
import json
import re
from collections import Counter
from collections.abc import Callable, Iterable, Iterator, Mapping
from contextlib import contextmanager
from datetime import UTC, datetime, timedelta, timezone
from functools import partial
from pathlib import Path, PurePosixPath
from typing import Any
from urllib.parse import unquote

if __name__ != "__main__":
    from guildbotics.runtime.member_service import HostCallError

COMMAND_METADATA = {
    "description": {
        "en": "Complete the CodeQL analysis, hand its findings to members, and dismiss or reopen alerts on verified grounds.",
        "ja": "CodeQL の解析を完了させ、指摘をメンバーへ渡し、確かめた根拠に基づいて Dismiss と Reopen を行います。",
    },
    "routine": True,
}

Json = dict[str, Any]
Place = tuple[str, str]

TOOL = "CodeQL"
ATTEMPTS = 4  # tries of one run of the workflow
PAGE = 100  # what GitHub returns at most at once
PAGES = 3  # how far back runs and analyses are read
MAX_ATTACHMENT = 10 << 20  # bytes per ticket attachment
MAX_ENTRIES = 200  # a cut list would hide one, so more are left to people
MAX_TEXT, MAX_PLACES, MAX_EVIDENCE = 2000, 30, 500_000
# The state is saved as a whole, so that alerts wait their turn beyond this.
ROOM = 5_000_000
ROUNDS = 3  # how often members try to agree before the owner is asked
BASES = 5
JST = timezone(timedelta(hours=9))
REQUESTED = timedelta(minutes=10)  # until GitHub shows a run or result it has
LATE = timedelta(hours=3)  # how long an analysis is awaited before it is told
WAIT = timedelta(hours=2)  # how long evidence may take to appear
DAY = timedelta(hours=24)
RUN = timedelta(hours=3)  # the longest a member works in one run
STALE = timedelta(days=14)
BLOCK = re.compile(r"```codeql-judgement[ \t]*\r?\n(.*?)\r?\n```", re.DOTALL)
GO_TOKENS = re.compile(
    r"//[^\n]*|/\*.*?\*/|\"(?:\\.|[^\"\\\n])*\"|`[^`]*`|'(?:\\.|[^'\\\n])*'", re.DOTALL
)

# The questions a judgement of a kind of rule has to answer: whether each needs
# a regression test, and whether that test has to be one no other check cites.
# A rule without criteria is always left to people.
_PATHS = {
    "scope": (True, False),
    "links": (True, False),
    "identity": (True, True),
    "other_entries": (False, False),
    "os": (True, False),
    "failure": (True, False),
}


def _asks(name: str, *, os: bool = True) -> dict[str, tuple[bool, bool]]:
    asked = {name: (True, False), "other_entries": (False, False)}
    if os:
        asked["os"] = (False, False)
    return asked | {"failure": (True, False)}


CRITERIA = (
    dict.fromkeys(
        ("path-injection", "zipslip", "tarslip", "unsafe-unzip-symlink"), _PATHS
    )
    | dict.fromkeys(
        (
            "incorrect-integer-conversion",
            "allocation-size-overflow",
            "uncontrolled-allocation-size",
        ),
        _asks("range"),
    )
    | dict.fromkeys(
        (
            "command-injection",
            "command-line-injection",
            "shell-command-constructed-from-input",
            "indirect-command-line-injection",
        ),
        _asks("arguments"),
    )
    | dict.fromkeys(
        (
            "reflected-xss",
            "stored-xss",
            "xss",
            "xss-through-dom",
            "unvalidated-url-redirection",
            "url-redirection",
        ),
        _asks("output", os=False),
    )
    | {"unvalidated-dynamic-method-call": _asks("allowed", os=False)}
)


def incomplete(evidence: Json, gap: str, reason: str) -> None:
    """Keep a stable comparison key separate from analysis IDs and prose."""
    gaps = evidence.setdefault("gaps", [])
    if gap not in gaps:
        gaps.append(gap)
    evidence["unready"] = evidence.get("unready", "") + reason


class Problem(Exception):
    """Trying again without a change does not help: people have to look."""


class Delay(Exception):
    """Something has not happened yet, such as an analysis still running."""


class TicketFailure(Delay):
    """Retry creation next time, but fail this run after the other work."""


class Moved(Exception):
    """Another run, or a person, changed it since it was read."""


def now() -> datetime:
    return datetime.now(UTC)


def stamp() -> str:
    return now().isoformat(timespec="milliseconds").replace("+00:00", "Z")


def elapsed(at: str, limit: timedelta) -> bool:
    return not at or now() - datetime.fromisoformat(at) > limit


def digest(text: str) -> str:
    return hashlib.sha256(text.encode()).hexdigest()


WORKFLOW = ".github/workflows/codeql.yml"
MARKER = "CodeQL paths "
AGAIN = (
    "以前に {} でオーナーへ確認し、回答を待っていた指摘です。"
    "すでに回答している場合は、その内容をここにも書いてください。"
)
STEP_NAME = 199  # as long as GitHub is known to return the name of a step
# GitHub returns only the first steps of the data flows of one result
# (docs.github.com, "SARIF support for code scanning").
RETURNED = 1000
LAYERS = (
    "解析の実行・試行・送信 ID",
    "指摘の件数または場所",
    "経路またはステップの件数",
    "経路が通る行",
    "経路の説明文",
)
RECORD = re.compile(
    rf"([1-9]\d{{0,8}}) ([0-9a-f]+) ([0-9a-f]{{{len(LAYERS)}}}) [0-9a-f]{{64}}"
)


def path_limit(value: Any) -> int:
    return int(value) if re.fullmatch(r"[1-9][0-9]{0,8}", str(value)) else 0


def step_of(item: Json) -> tuple[str, int, str]:
    at = item["physicalLocation"]
    return (
        unquote(at["artifactLocation"]["uri"]),
        (at.get("region") or {}).get("startLine", 0),
        (item.get("message") or {}).get("text", ""),
    )


def threads_of(result: Json) -> list[list[list[tuple[str, int, str]]]]:
    return [
        [
            [step_of(step["location"]) for step in thread.get("locations") or []]
            for thread in flow.get("threadFlows") or []
        ]
        for flow in result.get("codeFlows") or []
    ]


def size_of(result: Json) -> int:
    return sum(len(thread) for flow in threads_of(result) for thread in flow)


def place_key(result: Json) -> str:
    """Names a result in the mask."""
    places = [step_of(item)[:2] for item in result["locations"]]
    return json.dumps([result["ruleId"], places])


def shortened(results: list[Json], mask: int) -> set[str]:
    """The places that the mask names by their position in the sorted list."""
    places = sorted({place_key(result) for result in results})
    return {place for at, place in enumerate(places) if mask >> at & 1}


def path_record(results: list[Json], limit: int, mask: int, source: list[str]) -> str:
    """What binds the paths of the results to the job and the upload they came
    from, before GitHub assigns alert numbers. The order of results and of the
    data flows of one says nothing. The paths of the shortened places are left
    out, as GitHub returns them in part. The proof alone decides. The checks,
    one digit for each layer, only tell what differs: the name is public, and
    a longer one would confirm a guess of the place of a finding."""
    left_out = shortened(results, mask)
    places, counts, lines, texts = [], [], [], []
    for result in results:
        place = place_key(result)
        places.append([place, [step_of(item) for item in result["locations"]]])
        if place in left_out:
            continue
        flows = threads_of(result)
        counts.append([place, len(flows), size_of(result)])
        lines.append(
            [place, sorted([[s[:2] for s in thread] for thread in f] for f in flows)]
        )
        texts.append([places[-1], sorted(flows)])
    layers = [source, *(sorted(layer) for layer in (places, counts, lines, texts))]
    checks = "".join(digest(json.dumps([source, layer]))[0] for layer in layers)
    proof = digest(json.dumps([WORKFLOW, limit, mask, layers]))
    return f"{limit} {mask:x} {checks} {proof}"


def write_proof(directory: Path, env: Mapping[str, str]) -> str:
    try:
        [report] = directory.glob("*.sarif")
        [run] = json.loads(report.read_bytes())["runs"]
        limit = path_limit(run["properties"]["maxPaths"])
        if (
            limit
            and limit == path_limit(env["MAX_PATHS"])
            and env["SARIF_ID"]
            and env["GITHUB_WORKFLOW_REF"]
            == f"{env['GITHUB_REPOSITORY']}/{WORKFLOW}@{env['GITHUB_REF']}"
        ):
            results = run["results"]
            long = {place_key(r) for r in results if size_of(r) > RETURNED}
            places = sorted({place_key(result) for result in results})
            mask = sum(1 << at for at, place in enumerate(places) if place in long)
            names = (
                *("GITHUB_REPOSITORY", "GITHUB_SHA", "CATEGORY"),
                *("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "SARIF_ID"),
            )
            record = path_record(results, limit, mask, [env[name] for name in names])
            if len(MARKER + record) <= STEP_NAME:
                return record
    except OSError, ValueError, KeyError, TypeError, AttributeError:
        pass
    return "unknown"


def verified_limit(
    analysis: Json, runs: list[Json], run: Json
) -> tuple[int | None, set[str], str]:
    """The limit that the paths of the run's results were made with, the places
    whose paths GitHub returned in part, and why there is no such limit: None
    when nothing tells it, 0 when the results are not those of the record."""
    properties = run.get("properties") or {}
    limit = path_limit(properties.get("maxPaths"))
    unrecorded = limit or None, set[str](), "" if limit else "上限の記録がありません"
    if "path_job" not in analysis:
        return unrecorded
    workflow, job, repository, branch = analysis["path_job"]
    if job is None:
        return 0, set(), "解析を生成したジョブを特定できません"
    steps = [step for step in job.get("steps") or [] if step["name"].startswith(MARKER)]
    if not steps:
        return unrecorded
    if (
        job["name"] != f"Analyze ({analysis['category'].removeprefix('/language:')})"
        or workflow.get("path") not in (WORKFLOW, f"{WORKFLOW}@refs/heads/{branch}")
        or workflow.get("head_branch") != branch
        or analysis.get("ref") != f"refs/heads/{branch}"
        or any(
            (workflow.get(key) or {}).get("full_name") != repository
            for key in ("repository", "head_repository")
        )
    ):
        return 0, set(), "既定ブランチの解析ワークフローの記録ではありません"
    recorded = steps[0]["name"].removeprefix(MARKER)
    parts = RECORD.fullmatch(recorded)
    if len(steps) != 1 or steps[0].get("conclusion") != "success" or not parts:
        # The writer could not tell: there is nothing that the results differ from.
        wrong = None if recorded == "unknown" else 0
        return wrong, set(), "生成時の記録が不完全です"
    generated, mask = path_limit(parts[1]), int(parts[2], 16)
    if "maxPaths" in properties and generated != limit:
        return 0, set(), "取得した上限が生成時の記録と違います"
    source = [
        *(repository, analysis["commit_sha"], analysis["category"]),
        *(str(workflow["id"]), str(job["run_attempt"]), analysis.get("sarif_id") or ""),
    ]
    try:
        [results] = [run["results"] for run in runs]
        found = path_record(results, generated, mask, source)
        left_out = shortened(results, mask)
    except ValueError, KeyError, TypeError, AttributeError:
        return 0, set(), "取得した SARIF の形式が想定と違います"
    if found == recorded:
        return generated, left_out, ""
    for what, one, other in zip(LAYERS, found.split()[2], parts[3], strict=True):
        if one != other:
            return 0, set(), f"{what}が生成時の記録と違います"
    return 0, set(), "取得した結果が生成時の記録と違います"


def same(one: str, other: str) -> bool:
    return one.casefold() == other.casefold()


def place_of(item: Json) -> Place:
    return item["path"], item.get("symbol", "")


def named(place: Place) -> str:
    return "#".join(place)


def described(place: Place) -> Json:
    return {"path": place[0]} | ({"symbol": place[1]} if place[1] else {})


def bullets(items: Iterable[str]) -> str:
    return "\n".join(f"- {item}" for item in items)


class Host:
    """The operations of the registration, and the member's own commands."""

    def __init__(self, context: Any) -> None:
        self.person = context.person.person_id
        self.service = context.get_member_service()
        self.loop = asyncio.get_running_loop()
        self.ticket_errors: list[str] = []

    def wait(self, call: Any) -> Any:
        """The synchronous pass runs in a worker. Use the command loop for I/O."""
        return asyncio.run_coroutine_threadsafe(call, self.loop).result()

    def op(self, operation: str, **arguments: Any) -> Any:
        try:
            return self.wait(self.service.registered(operation, **arguments))
        except HostCallError as error:
            known = {"refused": Problem, "conflict": Moved}
            raise known.get(error.category, Delay)(str(error)) from error

    def member(self, *arguments: str, content: str | None = None) -> Any:
        try:
            result = self.wait(self.service.run(*arguments, stdin=content))
        except HostCallError as error:
            raise Delay(str(error)) from error
        if result.exit_code:
            raise Delay(f"{' '.join(arguments[:2])}: {result.stderr.strip()}")
        return json.loads(result.stdout)

    def pages(self, group: str, resource: str, subject: str, **params: Any) -> list:
        items: list[Json] = []
        continuation = ""
        while True:
            page = self.member(
                *(group, "read", "--resource", resource, "--subject", subject),
                *("--params", json.dumps(params), "--continuation", continuation),
            )
            items += page["items"]
            continuation = page.get("continuation") or ""
            if not continuation:
                return items


class SourceFile:
    """A file, with the top-level declarations when it is Go."""

    def __init__(self, path: str, text: str) -> None:
        self.path, self.text, self.lines = path, text, text.split("\n")
        self.golang = path.endswith(".go")
        self.declarations: list[tuple[int, int, str]] = []
        self._declared: set[int] = set()
        self._starts = [0, *(at.end() for at in re.finditer("\n", text))]
        self._code = ""
        self._symbols = [""] * (len(self.lines) + 1)
        if self.golang:
            self._parse()

    def _parse(self) -> None:
        # The text without comments and strings, at the same offsets. A newline
        # inside a raw string ends nothing.
        def blank(token: re.Match[str]) -> str:
            text = token[0]
            return re.sub(r"[^\n]", " ", text) if text[0] == "/" else '"' * len(text)

        code = self._code = GO_TOKENS.sub(blank, self.text)
        depth, start, kind, group = 0, -1, "", False
        for token in re.finditer(
            r"[(\[{]|[)\]}]|[\n;]|\b(?:func|type|var|const|import)\b|\Z", code
        ):
            at, text = token.start(), token[0]
            if text in ("(", "[", "{"):
                depth += 1
                if (
                    depth == 1
                    and text == "("
                    and kind != "func"
                    and code[start:at].strip() == kind
                ):
                    group = True
                    self._declares(at + 1, start)
            elif text in (")", "]", "}"):
                depth -= 1
            elif text in ("\n", ";", ""):
                if start < 0 or depth > group:
                    continue
                before = code[start:at].rstrip(" \t\r\n")
                if text == "\n" and not re.search(r"[\w\"')\]}]$|\+\+$|--$", before):
                    continue
                if depth == 0:
                    self._declare(start, start + len(before), kind)
                    start, kind, group = -1, "", False
                else:
                    self._declares(at + 1, start)
            elif depth == 0 and start < 0:
                start, kind = at, text
                if kind == "func":
                    if name := re.compile(r"\s*(?:\([^()]*\)\s*)?(\w+)").match(
                        code, token.end()
                    ):
                        self._declared.add(name.start(1))
                else:
                    self._declares(token.end(), start)

    def _declares(self, at: int, start: int) -> None:
        if self._code.startswith("import", start):
            return
        if names := re.compile(r"\s*\w+(?:\s*,\s*\w+)*").match(self._code, at):
            self._declared.update(
                name.start()
                for name in re.compile(r"\w+").finditer(self._code, at, names.end())
            )

    def _declare(self, start: int, end: int, kind: str) -> None:
        code = self._code[start:end]
        name = ""
        if kind == "func":
            if found := re.match(r"func\s*(?:\(([^()]*)\)\s*)?(\w+)", code):
                name = found[2]
                receiver = re.search(r"(\w+)\s*(?:\[[^\]]*\])?\s*$", found[1] or "")
                if receiver:
                    name = f"{receiver[1]}.{name}"
        elif kind != "import" and (found := re.match(r"\w+\s*(?:\(\s*)?(\w+)", code)):
            name = found[1]
        self.declarations.append((start, end, name))
        first = self.text.count("\n", 0, start) + 1
        for line in range(first, first + self.text.count("\n", start, end) + 1):
            self._symbols[line] = self._symbols[line] or name

    def line(self, number: int) -> str:
        return self.lines[number - 1].strip() if 0 < number <= len(self.lines) else ""

    def symbol_at(self, number: int) -> str:
        return self._symbols[number] if 0 < number < len(self._symbols) else ""

    def identify(self, number: int) -> str:
        """Name a line within its declaration by its text, and by a count where
        the text repeats: one of two equal calls may be guarded, the other not."""
        text, symbol = self.line(number), self.symbol_at(number)
        before = sum(
            self.line(i) == text and self.symbol_at(i) == symbol
            for i in range(1, number)
        )
        return f"{text}\x00{before}" if before else text

    def symbol(self, name: str) -> str | None:
        """The text of the declarations of the name; None when there is none."""
        if not name:
            return self.text
        texts = [self.text[a:b] for a, b, found in self.declarations if found == name]
        return "\n".join(texts) if texts else None

    def uses(self, name: str, number: int) -> bool:
        """Whether the line refers to the name other than to declare it."""
        if not self.golang:
            return True
        start = self._starts[number - 1]
        return any(
            use.start() not in self._declared
            for use in re.compile(rf"\b{re.escape(name)}\b").finditer(
                self._code, start, start + len(self.lines[number - 1])
            )
        )


class Code:
    """The code of a commit, or of the tree a merge would have, as the host's
    own repository has it."""

    def __init__(self, op: Callable[..., Any], commit: str) -> None:
        self._op, self.commit = op, commit
        self._files: dict[str, SourceFile | None] = {}

    def file(self, path: str) -> SourceFile | None:
        if path not in self._files:
            inside = path and not path.startswith(("/", "../")) and ":" not in path
            text = self._op("file", commit=self.commit, path=path) if inside else None
            self._files[path] = None if text is None else SourceFile(path, text)
        return self._files[path]

    def fingerprint(self, place: Place) -> str:
        file = self.file(place[0])
        text = file.symbol(place[1]) if file else None
        return "" if text is None else digest(text)

    def entry(self, kind: str, path: str, line: int) -> Json | None:
        file = self.file(path)
        if file is None or not 0 < line <= len(file.lines):
            return None
        place = (path, file.symbol_at(line))
        return {
            "id": f"{kind}:{named(place)}:{digest(file.identify(line))[:12]}",
            "kind": kind,
            "place": described(place),
            "line": line,
            "text": file.line(line),
        }

    def references(self, place: Place) -> list[Json]:
        """The places outside tests that name a function, read from the code, so
        that a caller no data flow showed is among them. A Go method is matched
        by its name alone, since an interface may call it; a file in another
        language by the name other files refer to it with."""
        path = PurePosixPath(place[0])
        golang, name = path.suffix == ".go", place[1].rpartition(".")[2]
        if golang and not name:
            raise Problem(
                f"{place[0]} の操作は関数の外にあり、呼び出し元をたどれません。"
            )
        name = name if golang else path.stem
        found: dict[str, Json] = {}
        for hit in self._op("search", commit=self.commit, text=name):
            other = PurePosixPath(hit["path"])
            if golang:
                if other.suffix != ".go" or other.name.endswith("_test.go"):
                    continue
                if not name[0].isupper() and other.parent != path.parent:
                    continue
            elif other == path:
                continue
            file = self.file(hit["path"])
            if file is None or not file.uses(name, hit["line"]):
                continue
            entry = self.entry("reference", hit["path"], hit["line"])
            assert entry is not None
            found.setdefault(entry["id"], entry)
            if len(found) > MAX_ENTRIES:
                raise Problem(
                    f"呼び出し元が {MAX_ENTRIES} 件を超えています。コードで呼び出し元を確認してください。"
                )
        return list(found.values())

    def package(self, directory: PurePosixPath) -> str:
        """The import path of the Go package; empty outside a module."""
        for root in (directory, *directory.parents):
            if module := self.file((root / "go.mod").as_posix()):
                name = re.search(r"^module\s+\"?([^\s\"]+)", module.text, re.MULTILINE)
                inside = directory.relative_to(root)
                return (PurePosixPath(name[1]) / inside).as_posix() if name else ""
        return ""


def unknown(basis: Json, entries: list[Json]) -> list[str]:
    return [entry["id"] for entry in entries if entry["id"] not in basis["entries"]]


def outdated(basis: Json, evidence: Json) -> list[str]:
    """What a later analysis has that nobody judged: entries, data flows, or
    another definition of the rule or of the analysis."""
    changed = unknown(basis, evidence["entries"])
    changed += [
        f"{flow['entry']} (data flow {flow['id']})"
        for flow in evidence["flows"]
        if flow["entry"] in basis["entries"] and flow["id"] not in basis["flows"]
    ]
    if basis["rule"] != evidence["rule"]:
        changed.append(evidence["rule"])
    return changed + sorted(
        set(basis["configuration"]) ^ set(evidence["configuration"])
    )


def broken(basis: Json, code: Code) -> list[str]:
    """What of the grounds the code no longer has as it was judged."""
    changed = {
        named(place)
        for place in map(place_of, basis["places"])
        if code.fingerprint(place) != basis["watched"][named(place)]
    }
    for place in map(place_of, basis["followed"]):
        try:
            changed.update(unknown(basis, code.references(place)))
        except Problem:
            changed.add(named(place))
    return sorted(changed)


def declares(file: SourceFile | None, test: Json) -> bool:
    if file is None or not test["name"].strip():
        return False
    if file.golang:
        named_so = test["name"].startswith("Test") and file.path.endswith("_test.go")
        return named_so and file.symbol(test["name"]) is not None
    return "test" in file.path.lower() and test["name"] in file.text


def results_of(test: Json, report: list[Json], package: str) -> list[Json]:
    """The results of the test. A report names a Go test by its package, a
    Python test by its module and class, and others by their file; the results
    of its subtests and parameters count."""
    path = PurePosixPath(test["path"])
    module = path.with_suffix("").as_posix().replace("/", ".")
    found = []
    for case in report:
        where, name = case["class"], case["name"]
        if path.suffix == ".go":
            here, name = bool(package) and where == package, name.partition("/")[0]
        elif path.suffix == ".py":
            here = where == module or where.startswith(f"{module}.")
            name = name.partition("[")[0]
        else:
            here = bool(where) and f"/{path}".endswith(f"/{where}")
            name = name.rpartition(" > ")[2]
        if here and name == test["name"]:
            found.append(case)
    return found


def definition(alert: Json) -> str:
    """Identify what a rule looks for: a changed rule asks for a new judgement."""
    rule = alert["rule"]
    parts = ("description", "full_description", "severity", "security_severity_level")
    return f"{rule['id']}:{digest(chr(0).join(rule.get(p) or '' for p in parts))[:12]}"


def severity(alert: Json) -> str:
    rule = alert["rule"]
    return rule.get("security_severity_level") or rule.get("severity") or "none"


def view(alert: Json) -> Json:
    at = alert.get("most_recent_instance") or {}
    where = at.get("location") or {}
    return {
        "number": alert["number"],
        "url": alert["html_url"],
        "rule_id": alert["rule"]["id"],
        "description": alert["rule"].get("description") or "",
        "severity": severity(alert),
        "path": where.get("path") or "",
        "start_line": where.get("start_line") or 0,
        "message": (at.get("message") or {}).get("text") or "",
    }


def row(alert: Json) -> str:
    return (
        f"[#{alert['number']}]({alert['url']}) `{alert['rule_id']}`"
        f" ({alert['severity']}) `{alert['path']}:{alert['start_line']}`"
    )


def opinions_in(comments: list[Json], account: str, since: str) -> list[Json]:
    """The judgements in the account's comments. The host names the author of a
    comment; what its text claims about that does not count."""
    found = []
    for comment in comments:
        if not same(comment["author"], account) or comment["created_at"] <= since:
            continue
        for text in BLOCK.findall(comment["body"]):
            try:
                opinion = json.loads(text)
            except ValueError:
                opinion = None
            found.append(
                {
                    "at": comment["created_at"],
                    "opinion": opinion if isinstance(opinion, dict) else {},
                }
            )
    return found


def misshapen(opinion: Json) -> list[str]:
    """The parts that are not in the form of the skill's example."""
    wrong = []
    for name in ("entries", "checks", "counterexamples"):
        parts = opinion.get(name) or {}
        if not isinstance(parts, dict) or not all(
            isinstance(part, dict) for part in parts.values()
        ):
            wrong.append(f"{name} の形式（名前ごとのオブジェクト）")
    if wrong:
        return wrong
    lists: list[tuple[str, Any, tuple[str, ...]]] = [
        ("protections", opinion.get("protections"), ("path",))
    ]
    for name, answer in (opinion.get("checks") or {}).items():
        lists.append(
            (f"checks.{name}.tests", answer.get("tests"), ("path", "name", "job"))
        )
    for name, items, needed in lists:
        if not isinstance(items or [], list) or not all(
            isinstance(item, dict)
            and all(isinstance(item.get(key), str) and item[key] for key in needed)
            and isinstance(item.get("symbol", ""), str)
            for item in items or []
        ):
            wrong.append(
                f"{name} の形式（{'・'.join(needed)} を持つオブジェクトの配列）"
            )
    return wrong


SETTLED = ("none", "exhausted")
ACTIONS = {
    "running": "解析の完了を待っています。次の確認で続けます。",
    "retried": "不足分の再試行を依頼しました。次の確認で続けます。",
    "exhausted": "今日の再試行は上限に達しました。次の日の解析で続けます。",
    "replaced": "新しい解析があるため、この解析は再試行しません。",
    "late": "3 時間以上、新しい結果を確認できていません。確認は続けています。"
    "実行のページで止まっているジョブと、読み取り・開始・再試行の権限を確認してください。",
}
UNREAD = "状態を確認できません（作業中または一時停止中の可能性があります）"
ROLES = {
    "blind": "独立した判断",
    "author": "根拠の提出",
    "final": "反例の確認",
    "owner": "オーナーの判断",
}
TASKS = {
    "blind": "ほかの人の判断を見ずに、この指摘が誤検知かどうかを自分で確かめてください。",
    "author": "この指摘を誤検知とする根拠を提出してください。別のメンバーは、独立して誤検知と判断しました。",
    "final": "提出された根拠が崩れる条件（反例）を項目ごとに探し、試した結果を示したうえで、最終の判断をしてください。",
}


class Upkeep:
    """One pass over the findings of one repository.

    Any call may fail, or be done without an answer. So nothing outside is
    changed but from the saved state: a step that fails goes back to that state,
    and the next pass takes it again. Only `once` does what must not be repeated,
    and what is to be said, asked or closed waits in the state until it is done."""

    def __init__(self, host: Host, repository: Json) -> None:
        self.host, self.name = host, repository["repository"]
        self.path, self.branch = repository["path"], repository["branch"]
        settings = repository["settings"] or {}
        self.categories: list[str] = settings["categories"]
        self.assignee: str = settings["assignee"]
        self.owner: str = settings["owner"]
        self.reviewers: list[str] = settings.get("reviewers", [])
        self.channel: str = settings.get("report_channel", "")
        self.daily: bool = settings.get("daily", False)
        self.watches_pulls: bool = settings.get("pull_requests", False)
        self.notes: list[str] = []
        self.progress: dict[str, str] = {}
        saved = self.op("state")
        self.revision, self.state = saved["revision"], saved["value"]
        self.saved = json.dumps(self.state)
        for key in ("alerts", "findings", "tried", "told", "pending", "handled"):
            self.state.setdefault(key, {})
        for key in ("closing", "reports"):
            self.state.setdefault(key, [])
        self.adopt()
        self.save()
        self.tips = self.op("branches")
        self.main = self.tips[self.branch]
        self.page = f"/{self.name}/security/code-scanning/"
        self.pulls = {pull["number"]: pull for pull in self.op("pulls", text=self.page)}
        self._codes: dict[str, Code] = {}
        self._reports: dict[int, Json] = {}
        self._parents: dict[str, tuple[str, str]] = {}
        self.refresh()

    def op(self, operation: str, **arguments: Any) -> Any:
        return self.host.op(operation, repository=self.name, **arguments)

    def refresh(self) -> None:
        """Forget what the host said of the runs and their results."""
        self._runs: list[Json] | None = None
        self._analyses: dict[str, list[Json]] = {}
        self._delivered: dict[int, list[Json]] = {}

    def save(self) -> None:
        state = json.dumps(self.state)
        if state != self.saved:
            self.revision = self.op("save", revision=self.revision, value=self.state)[
                "revision"
            ]
            self.saved = state

    def go_back(self) -> None:
        """Forget the changes of a step that failed."""
        self.state = json.loads(self.saved)

    def adopt(self) -> None:
        """Take over the records that GuildBotics kept while it judged alerts
        itself. What was being judged goes on with the judgements given."""
        legacy = self.state.pop("legacy", [])
        tickets = {}
        if any(old["ticket"] for old in legacy):
            tickets = {
                int(ticket["url"].rpartition("/")[2]): ticket
                for ticket in self.host.pages(
                    "ticket", "tracker_tickets", self.path, state="open"
                )
            }
        for old in legacy:
            judged = dict(
                zip(("author", "blind", "final"), old["judgements"], strict=False)
            )
            record = self.record(old["alert"], old["pull"]) | {
                key: old[key]
                for key in (
                    *("state", "head_sha", "since", "problem", "rounds", "intent"),
                    *("bases", "dismissed_by", "dismissed_at", "landed", "changed"),
                    *("gone", "checked_tip", "checked_at", "evidence"),
                )
            }
            record["alert"]["severity"] = (
                old["alert"].get("security_severity") or old["alert"]["severity"]
            )
            record["judgements"], record["claimed"] = judged, bool(judged)
            if judged:
                record["author"] = judged["author"]["by"]
            ticket = tickets.get(old["ticket"])
            if old["asked_at"]:
                record["claimed"] = False
                if ticket:
                    record["request"] = {
                        "role": "owner",
                        "account": "",
                        "ticket": ticket["url"],
                        "since": old["asked_at"],
                    }
                else:
                    record["ask"] = AGAIN.format("PR")
            elif ticket and old["state"] == "open":
                self.state["findings"][str(old["alert"]["number"])] = ticket["url"]
            self.state["alerts"][str(old["alert"]["number"])] = record

    def code(self, commit: str) -> Code:
        return self._codes.setdefault(commit, Code(self.op, commit))

    def everything(self, operation: str, key: str = "", **arguments: Any) -> list[Json]:
        items: list[Json] = []
        page = 1
        while True:
            answer = self.op(operation, page=page, **arguments)
            part = answer[key] if key else answer
            items += part
            if len(part) < PAGE:
                return items
            page += 1

    # Talking to members

    def once(
        self,
        key: str,
        find: Callable[[str], Any],
        act: Callable[[str], Any],
        prepare: Callable[[], None] | None = None,
    ) -> Any:
        """Do what must not be done twice. When an earlier run may have done it
        without learning so, what is there decides."""
        done = find(self.marker(key)) if key in self.state["pending"] else None
        if done is None:
            if prepare:
                prepare()
            self.state["pending"][key] = stamp()
            self.save()
            done = act(self.marker(key))
        del self.state["pending"][key]
        return done

    def marker(self, key: str, at: str = "") -> str:
        """What tells one pending step from every other, the same one at
        another time included."""
        at = at or self.state["pending"][key]
        return f"upkeep-{digest(self.name + key + at)[:16]}"

    def marked(self, marker: str) -> Json | None:
        """The ticket with the marker."""
        found = self.host.pages(
            "ticket", "tracker_tickets", self.path, text=marker, state="all"
        )
        return found[0] if found else None

    @contextmanager
    def ticket_step(self, title: str) -> Iterator[None]:
        try:
            yield
        except (Delay, OSError) as error:
            self.host.ticket_errors.append(f"{self.name}: {title}: {error}")
            raise TicketFailure(f"{title}: {error}") from error

    def open_ticket(
        self,
        key: str,
        title: str,
        person: str,
        body: str,
        attachment: Callable[[], str] | None = None,
    ) -> Json:
        def prepare() -> None:
            nonlocal body
            if attachment:
                with self.ticket_step(title):
                    body += f"\n\n資料: {attachment()}"

        def act(marker: str) -> Json:
            with self.ticket_step(title):
                return self.host.member(
                    *("ticket", "create", "--tracker", self.path, "--title", title),
                    *("--assignee", person, "--lane", "ready", "--human-approved"),
                    content=f"{body}\n\n<!-- {marker} -->",
                )

        return self.once(key, self.marked, act, prepare)

    def comment(
        self, key: str, group: str, url: str, body: str, revision: int = 0
    ) -> None:
        """Comment once. With the revision a ticket was judged by, a change since
        then refuses the comment."""
        resource = {"pr": "pull_request_comments", "ticket": "ticket_comments"}[group]

        def find(marker: str) -> Json | None:
            comments = self.host.pages(group, resource, url)
            return next((c for c in comments if marker in c["body"]), None)

        def act(marker: str) -> Json:
            command = [group, "comment", "--url", url]
            if group == "ticket":
                # Only a delivery reaches an assignee who waits for an answer
                # and is the member that runs this.
                judged = revision or self.ticket(url)["revision"]
                command += ["--delivery-revision", str(judged)]
            return self.host.member(*command, content=f"{body}\n\n<!-- {marker} -->")

        self.once(key, find, act)

    def post(self, report: Json) -> None:
        """Post the report of a run, which its address and attempt identify. A
        lost one is in the channel around the time of the attempt."""
        key = f"report:{report['run']}:{report['attempt']}"
        channel = ("--channel-name", self.channel)

        def find(_: str) -> Json | None:
            at = _moment(self.state["pending"][key])
            page = self.host.member(
                *("chat", "inspect", "channel", *channel, "--limit", "200"),
                *("--since", (at - REQUESTED).isoformat()),
                *("--until", (at + REQUESTED).isoformat()),
            )
            url = report["run"]
            references = [f"{link} ({report['attempt']})" for link in (url, f"<{url}>")]
            return next(
                (
                    message
                    for message in page["messages"]
                    if any(ref in message["text"] for ref in references)
                ),
                None,
            )

        self.once(
            key,
            find,
            lambda _: self.host.member(
                "chat", "post", *channel, content=report["text"]
            ),
        )

    def ticket(self, url: str) -> Json:
        return self.host.pages("ticket", "tickets", url)[0]

    def close(self) -> None:
        """Close the tickets that are done with, and keep those that cannot be
        closed yet. One whose creation had no answer is known by its marker, if
        it is there at all. The next save records it: closing twice is no harm."""
        left = []
        for item in self.state["closing"]:
            try:
                url = item
                if item.startswith("upkeep-"):
                    url = (self.marked(item) or {}).get("url")
                if url and self.ticket(url)["state"] == "open":
                    self.host.member(
                        *("ticket", "update", "--url", url, "--state", "closed"),
                        *("--state-reason", "completed", "--human-approved"),
                    )
            except Delay as delay:
                left.append(item)
                self.notes.append(f"チケットを閉じられません: {item} {delay}")
        self.state["closing"] = left

    def attach_file(self, name: str, value: Any) -> str:
        def upload(filename: str, data: bytes) -> str:
            path = Path.cwd() / filename
            path.write_bytes(data)
            return self.host.member(
                *("ticket", "attachment", "upload", "--repo", self.path),
                *("--file", str(path)),
            )["markdown"]

        data = json.dumps(value, ensure_ascii=False, indent=1).encode()
        if len(data) <= MAX_ATTACHMENT:
            return upload(f"{name}.json", data)
        parts = [
            upload(f"{name}-{i:04d}.part", data[start : start + MAX_ATTACHMENT])
            for i, start in enumerate(range(0, len(data), MAX_ATTACHMENT), 1)
        ]
        return "番号順にバイト列を連結して JSON として読んでください。\n" + bullets(
            parts
        )

    def tell(self, rec: Json, text: str) -> None:
        """Tell who works on the alert. The record keeps it until it is said."""
        rec["say"].append(text)

    def ask_owner(self, rec: Json, why: str) -> None:
        given = [
            f"{judgement['by']}: {judgement['opinion']['verdict']} — {judgement['opinion']['reason']}"
            for judgement in rec["judgements"].values()
        ]
        rec["ask"] = f"{why}\n\n{bullets(given)}".strip()

    def deliver(self, rec: Json) -> None:
        """Say what the record keeps: on the pull request, or on the ticket of
        the finding, which then waits for its assignee again; and ask the owner."""
        number = rec["alert"]["number"]
        while rec["say"]:
            key, body = f"tell:{number}", f"{row(rec['alert'])}\n\n{rec['say'][0]}"
            url = self.state["findings"].get(str(number))
            if rec["pull"]:
                self.comment(key, "pr", self.pull(rec["pull"])["url"], body)
            elif url and self.ticket(url)["state"] == "open":
                self.comment(key, "ticket", url, body)
            else:
                # The pass over the findings opens a new ticket with this.
                self.state["findings"].pop(str(number), None)
                rec["again"] = f"{rec['again']}\n\n{rec['say'][0]}".strip()
            rec["say"].pop(0)
            self.save()
        if rec["ask"]:
            if self.alert(number)["state"] != "open":
                rec["ask"] = ""
                return
            self.send(rec, "owner", self.owner, rec["ask"], rec["rounds"])

    # The analysis of the default branch

    def runs(self) -> list[Json]:
        """The recent runs that analyzed the default branch, newest first."""
        if self._runs is None:
            found: list[Json] = []
            for page in range(1, PAGES + 1):
                part = self.op("runs", page=page)["workflow_runs"]
                # A fork's pull request may come from a branch of the same name,
                # and the runs that the workflow skipped analyzed nothing.
                found += [
                    run
                    for run in part
                    if run["event"] in ("schedule", "workflow_dispatch", "push")
                    and run["conclusion"] != "skipped"
                ]
                if len(part) < PAGE:
                    break
            self._runs = sorted(found, key=lambda run: -run["id"])
        return self._runs

    def analyses(self, ref: str) -> list[Json]:
        if ref not in self._analyses:
            found: list[Json] = []
            for page in range(1, PAGES + 1):
                part = self.op("analyses", tool=TOOL, ref=ref, page=page)
                found += part
                if len(part) < PAGE:
                    break
            self._analyses[ref] = sorted(found, key=lambda item: -item["id"])
        return self._analyses[ref]

    def delivered(self, run: Json) -> list[Json]:
        """What became of every category in the run.

        GitHub names neither the run nor the attempt of an analysis, so it is
        the one that arrived for the run's commit since the job started that ran
        last for the category, and, when other runs analyzed the commit too,
        before that job ended. A job that a retry left out keeps the result of
        its own attempt. A category that is not configured counts when the run
        has it."""
        if run["id"] in self._delivered:
            return self._delivered[run["id"]]
        jobs = self.everything("jobs", "jobs", number=run["id"])
        head = run["head_sha"]
        analyses = [
            analysis
            for analysis in self.analyses(f"refs/heads/{self.branch}")
            if analysis["commit_sha"] == head
        ]
        shared = sum(other["head_sha"] == head for other in self.runs()) > 1
        more = [a["category"] for a in analyses if a["category"] not in self.categories]
        out = self._delivered[run["id"]] = []
        for category in [*self.categories, *dict.fromkeys(more)]:
            # The job is named "... (go/macos-hub)" for "/language:go/macos-hub".
            suffix = f"({category.partition(':')[2]})"
            mine = [job for job in jobs if job["name"].endswith(suffix)]
            job = max(mine, key=lambda job: job["run_attempt"], default=None)
            item: Json = {"category": category, "state": "not_run", "job": 0}
            if job is None:
                if category in self.categories:
                    if run["status"] != "completed":
                        item["state"] = "running"
                    out.append(item)
                continue
            out.append(item)
            item["job"], item["url"] = job["id"], job.get("html_url") or ""
            if job["status"] != "completed":
                item["state"] = "running"
                continue
            # A partial retry lists the jobs it leaves out again, as jobs of its
            # own attempt. The row of the first attempt is the job that ran.
            rows = [
                row
                for row in mine
                if all(
                    row.get(at) == job.get(at) for at in ("started_at", "completed_at")
                )
            ]
            alike = all(row.get("steps") == job.get("steps") for row in rows)
            if not alike or len({row["run_attempt"] for row in mine}) != len(mine):
                rows = []
            ran = min(rows, key=lambda row: row["run_attempt"], default=None)
            item["succeeded"] = succeeded = job["conclusion"] == "success"
            started, ended = job.get("started_at") or "", job.get("completed_at") or ""
            result = next(
                (
                    analysis
                    for analysis in analyses
                    if analysis["category"] == category
                    and started
                    and _moment(analysis["created_at"]) >= _moment(started)
                    and not (
                        shared
                        and (
                            not ended
                            or _moment(analysis["created_at"]) > _moment(ended)
                        )
                    )
                ),
                None,
            )
            if result and result.get("error"):
                item["state"], item["error"] = "failed", result["error"]
            elif result and succeeded:
                item["state"], item["analysis"] = (
                    "reported",
                    result | {"path_job": (run, ran, self.name, self.branch)},
                )
            elif succeeded:
                item["state"] = (
                    "missing_result" if elapsed(ended, REQUESTED) else "awaiting_result"
                )
            elif job["conclusion"] == "cancelled":
                item["state"] = "cancelled"
            elif job["conclusion"] != "skipped":
                item["state"] = "failed"
        return out

    def analyzed(self, commit: str = "") -> tuple[str, list[Json]]:
        """The newest commit of the default branch that one run analyzed as a
        whole, with the analyses of that run. With a commit, only its runs count."""
        for run in self.runs():
            if (
                run["conclusion"] != "success"
                or commit not in ("", run["head_sha"])
                or elapsed(run["created_at"], STALE)
            ):
                continue
            found = self.delivered(run)
            if all(item["state"] == "reported" for item in found):
                if self.op("contains", base=run["head_sha"], commit=self.main):
                    return run["head_sha"], [item["analysis"] for item in found]
                break
        return "", []

    def waiting_for(self, run: Json | None, found: list[Json]) -> str:
        """Distinguish a pending request from a visible run still in progress."""
        asked = self.state.get("asked")
        shown = [run["id"], run["run_attempt"]] if run else [0, 0]
        if asked and asked["run"] == shown and not elapsed(asked["at"], REQUESTED):
            return "pending"
        if (run and run["status"] != "completed") or any(
            item["state"] == "awaiting_result" for item in found
        ):
            return "running"
        return ""

    def results(self, status: Json) -> tuple[list[Json], Json | None]:
        """What became certain since the last report, oldest first, and an older
        run that is still to end. In daily mode every run counts: a newer one
        waits for it, and then takes its place."""
        run, out = status["run"], []
        if not run:
            return out, None
        told = tuple(map(int, self.state["reported"].split(":")))
        for old in reversed(self.runs()) if self.daily else []:
            if told < (old["id"], old["run_attempt"]) and old["id"] != run["id"]:
                found = self.delivered(old)
                missing = [item for item in found if item["state"] != "reported"]
                result = {"run": old, "missing": missing, "action": "replaced"}
                if self.waiting_for(old, found):
                    return out, result
                out.append(result)
                self.state["reported"] = f"{old['id']}:{old['run_attempt']}"
        if status["final"] and told < (run["id"], run["run_attempt"]):
            out.append(status)
            self.state["reported"] = f"{run['id']}:{run['run_attempt']}"
        return out, None

    def late(self, waiting: Json | None) -> bool:
        """Whether to tell, once a day, that nothing certain came for too long."""
        if not waiting:
            self.state.pop("awaited", None)
            return False
        run, awaited = waiting["run"], self.state.get("awaited")
        if not awaited or run and awaited["run"] != run["id"]:
            awaited = {"run": run["id"] if run else 0, "since": stamp(), "told": ""}
            self.state["awaited"] = awaited
        if not elapsed(awaited["since"], LATE) or not elapsed(awaited["told"], DAY):
            return False
        awaited["told"] = stamp()
        return True

    def named(self, status: Json) -> tuple[str, str]:
        """What tells the report of a result from every other in the channel."""
        late = ["結果待ち"] if status.get("late") else []
        if not (run := status["run"]):
            return self.name, "".join(late)
        return run["html_url"], "、".join([f"{run['run_attempt']} 回目", *late])

    def analyze(self) -> Json:
        """Start the analysis of the default branch when it is due, and retry
        only what the newest run did not deliver."""
        run = next(iter(self.runs()), None)
        if "reported" not in self.state:
            # Every run from this one on is told, whatever fails next.
            self.state["reported"] = f"{run['id'] if run else 0}:0"
            self.save()
        found = (
            self.delivered(run)
            if run
            else [
                {"category": category, "state": "not_run", "job": 0}
                for category in self.categories
            ]
        )
        missing = [item for item in found if item["state"] != "reported"]
        status: Json = {"run": run, "configurations": found, "missing": missing}
        status |= {"action": "none", "final": False}
        if waiting := self.waiting_for(run, found):
            status["action"] = waiting
            return status
        due = self.daily and (
            run is None
            or datetime.fromisoformat(run["created_at"]).astimezone(JST).date()
            < now().astimezone(JST).date()
        )
        tried = run["run_attempt"] if run else 0
        status["final"] = not missing or tried >= ATTEMPTS
        operation, target = "start", {}
        if due:
            status["action"] = "started"
        elif run is None or not missing:
            return status
        elif tried >= ATTEMPTS:
            status["action"] = "exhausted"
            return status
        else:
            # GitHub reruns the failed jobs together, but one that succeeded
            # without a usable result only alone, and one that is not there only
            # with the whole run.
            status["action"], operation = "retried", "retry"
            target = {"number": run["id"]}
            there = [item for item in missing if item["job"]]
            if any(not item.get("succeeded") for item in there):
                target["state"] = "failed"
            elif there:
                target["job"] = there[-1]["job"]
        # Written first: a lost answer must not start it twice.
        shown = [run["id"], run["run_attempt"]] if run else [0, 0]
        self.state["asked"] = {"at": stamp(), "run": shown}
        self.save()
        try:
            self.op(operation, **target)
        except (Delay, Problem) as error:
            status["action"] = "refused"
            self.notes.append(f"解析の開始または再試行ができません: {error}")
        return status

    # Evidence

    def alert(self, number: int) -> Json:
        return self.op("alert", number=number)

    def report_of(self, analysis: Json) -> Json:
        number = analysis["id"]
        if number not in self._reports:
            self._reports[number] = self.op("report", number=number)
        return self._reports[number]

    def pull_analyses(self, upstream: int, head: str) -> list[Json]:
        """The newest analysis of every category for the head's test merge."""
        found: dict[str, Json] = {}
        for analysis in self.analyses(f"refs/pull/{upstream}/merge"):
            commit = analysis["commit_sha"]
            if analysis["category"] not in found and (
                commit == head or self.merge_parents(commit)[1] == head
            ):
                found[analysis["category"]] = analysis
        for analysis in found.values():
            if analysis.get("error"):
                raise Problem(
                    f"{analysis['category']} の解析が失敗しました: {analysis['error']}"
                )
        if missing := [c for c in self.categories if c not in found]:
            raise Delay(f"{head} の解析結果がそろっていません: {', '.join(missing)}")
        return list(found.values())

    def merge_parents(self, commit: str) -> tuple[str, str]:
        if commit not in self._parents:
            try:
                parents = self.op("commit", commit=commit)["parents"]
            except Problem:
                parents = []
            self._parents[commit] = (
                (parents[0]["sha"], parents[1]["sha"])
                if len(parents) == 2
                else ("", "")
            )
        return self._parents[commit]

    def analyzed_code(self, analyses: list[Json], head: str) -> str:
        """The code the analyses read. GitHub's test merge is made again from
        its parents, which the host has."""
        commits = {analysis["commit_sha"] for analysis in analyses}
        if len(commits) != 1:
            raise Delay("構成ごとに解析したコミットが違います。")
        commit = commits.pop()
        if commit == head:
            return head
        base = self.merge_parents(commit)[0]
        tree = base and self.op("merge", base=base, commit=head)
        if not tree:
            raise Problem("GitHub のテスト用マージを手元で再現できません。")
        return tree

    def gather(
        self, number: int, pull: int, head: str, *, investigation: Json | None = None
    ) -> Json:
        """What the complete analyses of one commit and the code of that commit
        say about an alert. Nothing is judged from results that are missing or
        may be cut."""
        workflows = self.op("tree", commit=head, path=".github")
        if not workflows:
            raise Problem("解析したコミットに .github がありません。")
        if pull:
            if workflows != self.op("tree", commit=self.main, path=".github"):
                raise Problem(
                    f"この PR の .github は {self.branch} と異なるため、設定どおりの解析ではありません。"
                )
            analyses = self.pull_analyses(self.pulls[pull]["upstream"], head)
        else:
            analyses = self.analyzed(head)[1]
            if not analyses:
                raise Delay(f"{head} の全体を解析した実行がありません。")
        alert = self.alert(number)
        evidence = {} if investigation is None else investigation
        evidence.update(
            {
                "head_sha": head,
                "updated": alert["updated_at"],
                "reported": False,
                "rule": definition(alert),
                "sink": {"path": ""},
                "line": 0,
                "code": "",
                "entries": [],
                "steps": [],
                "flows": [],
                "analyses": [
                    {key: a[key] for key in ("id", "category", "commit_sha")}
                    for a in analyses
                ],
                "configuration": [f".github {workflows[:12]}"],
                "tree": "",
            }
        )
        results = []
        for analysis, source in zip(analyses, evidence["analyses"], strict=True):
            name = analysis["category"]
            version = (analysis.get("tool") or {}).get("version")
            runs = self.report_of(analysis).get("runs")
            if not version or not runs:
                raise Problem(
                    f"{name} の結果に、CodeQL の版または実行の記録がありません。"
                )
            for run in runs:
                if run.get("results") is None:
                    raise Problem(f"{name} の結果に、指摘の一覧がありません。")
                for pack in run["tool"].get("extensions") or []:
                    version += f" {pack['name']}@{pack.get('semanticVersion', '')}"
                found = [
                    result
                    for result in run["results"]
                    if (result.get("properties") or {}).get("github/alertNumber")
                    == number
                ]
                # A limit applies only to the paths of this run's results.
                limit, partial, gap = verified_limit(analysis, runs, run)
                source.setdefault("path_limits", []).append(limit or None)
                whys = []
                if "path_job" in analysis:
                    workflow, job, _, _ = analysis["path_job"]
                    source.update(
                        run=workflow["id"], attempt=job and job["run_attempt"]
                    )
                # Results that differ from their record may lack the finding.
                if limit == 0 or (found and not limit):
                    whys.append(
                        "経路の上限（maxPaths）を確認できません。再取得または再解析してください。"
                    )
                for result in found:
                    if result.get("ruleId", alert["rule"]["id"]) != alert["rule"]["id"]:
                        raise Problem(
                            f"{name} は、この指摘を別のルールで報告しています。"
                        )
                    if limit and (
                        size_of(result) >= RETURNED
                        or (partial and place_key(result) in partial)
                    ):
                        whys.append(
                            f"GitHub は 1 件の指摘につき {RETURNED} ステップまでしか返さないため、経路の一部が欠けています。"
                        )
                    elif limit and len(result.get("codeFlows") or []) >= limit:
                        whys.append(
                            f"経路が上限の {limit} 件に達しました。上限を増やして再解析してください。"
                        )
                for why in whys:
                    message = f"{name}: {why}"
                    if investigation is None:
                        raise Problem(message)
                    # The reason may change with every analysis, so only the
                    # investigation has it: a judge is told of the same once.
                    if not limit:
                        message += f"理由: {gap}。"
                        if not pull and message not in self.notes:
                            self.notes.append(message)
                    incomplete(evidence, f"limit:{name}", message)
                results += found
            settings = digest(
                f"{analysis.get('analysis_key', '')}\x00{analysis.get('environment', '')}"
            )[:12]
            evidence["configuration"].append(
                f"{name}: CodeQL {version}, settings {settings}"
            )
        evidence["configuration"].sort()
        if results:
            evidence["reported"] = True
            evidence["tree"] = self.analyzed_code(analyses, head)
            self.enter(evidence, results, investigation is not None)
        return evidence

    def enter(self, evidence: Json, results: list[Json], investigation: bool) -> None:
        """List the ways into the operation: where the data flows start, and the
        references to its function, which data flows may omit."""
        code = self.code(evidence["tree"])
        entries: dict[str, Json] = {}
        steps: dict[tuple[str, int, str], int] = {}
        texts: list[str] = []
        flows: dict[str, Json] = {}

        def enter_at(kind: str, step: tuple[str, int, str]) -> Json:
            entry = code.entry(kind, step[0], step[1])
            if entry is None:
                raise Problem(
                    f"解析が示す {step[0]}:{step[1]} が、解析したコードにありません。"
                )
            return entry

        for result in results:
            threads = [
                [item["location"] for item in thread.get("locations") or []]
                for flow in result.get("codeFlows") or []
                for thread in flow.get("threadFlows") or [{}]
            ]
            # Without data flows the ways in are unknown, not absent.
            if not result.get("locations") or not threads or not all(threads):
                reason = "解析は、場所または経路のない指摘を報告しています。該当の SARIF を再確認してください。"
                if not investigation:
                    raise Problem(reason)
                incomplete(evidence, "missing_flow", reason)
                if not result.get("locations"):
                    continue
                threads = [thread for thread in threads if thread]
                if not threads:
                    continue
            sink = enter_at("", step_of(result["locations"][0]))
            if evidence["line"] and sink["place"] != evidence["sink"]:
                raise Problem("解析は、この指摘を別々の関数で報告しています。")
            evidence["sink"], evidence["line"] = sink["place"], sink["line"]
            evidence["code"] = sink["text"]
            for locations in threads:
                source = enter_at("source", step_of(locations[0]))
                entry = entries.setdefault(source["id"], source | {"flows": 0})
                entry["flows"] += 1
                path = []
                for location in locations:
                    step = step_of(location)
                    if step not in steps:
                        steps[step] = len(steps)
                        # A step outside the repository, as in a library, has no
                        # code here: its line stands for it.
                        file = code.file(step[0])
                        texts.append(
                            f"{step[0]}#{file.symbol_at(step[1])}:{file.identify(step[1])}"
                            if file
                            else f"{step[0]}:{step[1]}"
                        )
                    path.append(steps[step])
                flow_id = digest("".join(f"{texts[n]}\x00" for n in path))[:12]
                flows.setdefault(
                    flow_id, {"id": flow_id, "entry": entry["id"], "steps": path}
                )
        evidence["entries"] = list(entries.values())
        evidence["steps"] = [
            {"path": path, "line": line, "message": message}
            for path, line, message in steps
        ]
        evidence["flows"] = list(flows.values())
        if not flows:
            return
        if len(entries) <= MAX_ENTRIES:
            evidence["entries"].extend(code.references(place_of(evidence["sink"])))
        if len(evidence["entries"]) > MAX_ENTRIES:
            raise Problem(
                f"操作へ至る入口が {MAX_ENTRIES} 件を超えています。呼び出し元を手動で確認してください。"
            )
        if len(json.dumps(evidence)) > MAX_EVIDENCE:
            raise Problem(
                "経路が長すぎて自動判定できません。添付の経路を手動で確認してください。"
            )

    # Judgements

    def cover(self, evidence: Json, opinion: Json, missing: list[str]) -> list[Place]:
        """Require a judgement of every way in, including the callers of a
        function that only forwards its input. Return the functions whose
        callers the opinion covers."""
        followed = [place_of(evidence["sink"])]
        queue, seen = list(evidence["entries"]), set()
        answers = opinion.get("entries") or {}
        while queue:
            entry = queue.pop(0)
            if entry["id"] in seen:
                continue
            seen.add(entry["id"])
            if len(seen) > MAX_ENTRIES:
                raise Problem(f"操作へ至る入口が {MAX_ENTRIES} 件を超えています。")
            answer = answers.get(entry["id"]) or {}
            how = answer.get("disposition")
            if not str(answer.get("reason") or "").strip() or how not in (
                *("guarded", "constant", "unrelated", "forwards"),
            ):
                missing.append(
                    f"entries: {entry['id']}（{entry['line']} 行目: {entry['text']}）"
                )
            elif entry["kind"] == "source" and how == "unrelated":
                missing.append(f"entries: {entry['id']} は経路の始点です")
            elif how == "forwards" and place_of(entry["place"]) not in followed:
                followed.append(place_of(entry["place"]))
                queue += self.code(evidence["tree"]).references(followed[-1])
        return followed

    def check(self, rec: Json, opinion: Json, final: bool) -> tuple[list[str], list]:
        """What the opinion lacks to answer everything the evidence asks, and
        the functions whose callers it covers."""

        def said(text: Any) -> bool:
            return isinstance(text, str) and 0 < len(text.strip()) <= MAX_TEXT

        verdict = opinion.get("verdict")
        if verdict not in ("false_positive", "defect", "undecided") or not said(
            opinion.get("reason")
        ):
            return ["verdict（false_positive, defect, undecided）と reason"], []
        if verdict != "false_positive" or opinion.get("owner_decision"):
            return [], []
        if wrong := misshapen(opinion):
            return wrong, []
        evidence = rec["evidence"]
        missing: list[str] = []
        code = self.code(evidence["tree"])
        followed = self.cover(evidence, opinion, missing)
        protections = opinion.get("protections") or []
        if not 0 < len(protections) <= MAX_PLACES:
            missing.append(f"protections（1〜{MAX_PLACES} 件）")
        missing += [
            f"protections: {named(place_of(place))} が解析したコードにありません"
            for place in protections
            if not code.fingerprint(place_of(place))
        ]
        cited: dict[str, set[str]] = {}
        criteria = CRITERIA[rec["alert"]["rule_id"].rpartition("/")[2]]
        checks = opinion.get("checks") or {}
        for name, (tested, _) in criteria.items():
            answer = checks.get(name) or {}
            tests = answer.get("tests") or []
            if not said(answer.get("reason")):
                missing.append(f"checks.{name}.reason")
            if (tested and not tests) or len(tests) > MAX_PLACES:
                missing.append(f"checks.{name}.tests（1〜{MAX_PLACES} 件）")
            for test in tests:
                if not test.get("job") or not declares(code.file(test["path"]), test):
                    missing.append(
                        f"checks.{name}.tests: {test['path']} にテスト {test['name']} がありません"
                    )
                cited.setdefault(f"{test['path']}#{test['name']}", set()).add(name)
            tried = (opinion.get("counterexamples") or {}).get(name) or {}
            if final and not (
                said(tried.get("condition")) and said(tried.get("result"))
            ):
                missing.append(f"counterexamples.{name}（condition と result）")
        missing += [
            f"checks.{name}.tests: ほかの項目が挙げていないテスト"
            for name, (_, alone) in criteria.items()
            if alone and {name} not in cited.values()
        ]
        return missing, [described(place) for place in followed]

    def basis(self, rec: Json) -> Json:
        """What the judgements rest on, in the analyzed code."""
        evidence = rec["evidence"]
        code = self.code(evidence["tree"])
        judgements = [
            rec["judgements"][role]
            for role in ("author", "blind", "final")
            if role in rec["judgements"]
        ]
        places, followed = {place_of(evidence["sink"])}, set()
        entries = {entry["id"] for entry in evidence["entries"]}
        for judgement in judgements:
            opinion = judgement["opinion"]
            places.update(map(place_of, opinion.get("protections") or []))
            for answer in (opinion.get("checks") or {}).values():
                for test in answer.get("tests") or []:
                    golang = test["path"].endswith(".go")
                    places.add((test["path"], test["name"] if golang else ""))
            known = list(evidence["entries"])
            for place in map(place_of, judgement["followed"]):
                followed.add(place)
                known += code.references(place)
            for entry in known:
                entries.add(entry["id"])
                answer = (opinion.get("entries") or {}).get(entry["id"]) or {}
                if answer.get("disposition") != "unrelated":
                    places.add(place_of(entry["place"]))
        return {
            "rule": evidence["rule"],
            "sink": evidence["sink"],
            "watched": {named(place): code.fingerprint(place) for place in places},
            "places": [described(place) for place in sorted(places)],
            "followed": [described(place) for place in sorted(followed)],
            "entries": sorted(entries),
            "flows": [flow["id"] for flow in evidence["flows"]],
            "configuration": evidence["configuration"],
            "head_sha": rec["head_sha"],
            "pull": rec["pull"],
            "at": stamp(),
            "analyses": evidence["analyses"],
            "judgements": judgements,
            "jobs": [],
        }

    def tested_at(self, commit: str, tests: list[Json]) -> list[str] | None:
        """The attempts in which the cited tests passed on the commit; None when
        CI does not know it. That a job succeeded does not say that it ran them."""
        attempts = []
        for job in sorted({test["job"] for test in tests}):
            result = self.op("tests", commit=commit, name=job)
            if not result["run"]:
                return None
            if not result["attempt"]:
                if result["defined"]:
                    raise Delay(f"CI のジョブ {job} は順番待ちです。")
                raise Problem(
                    f"{commit[:12]} には CI のジョブ {job} の結果がありません。"
                )
            if result["status"] != "completed":
                raise Delay(f"CI のジョブ {job} が終わっていません。")
            if result["skipped"] or result["conclusion"] != "success":
                raise Problem(
                    f"{commit[:12]} で CI のジョブ {job} が成功していません。"
                )
            if result["results"] is None:
                raise Problem(
                    f"CI のジョブ {job} に、実行したテストの記録がありません。"
                )
            for test in tests:
                if test["job"] != job:
                    continue
                package = ""
                if test["path"].endswith(".go"):
                    package = self.code(commit).package(
                        PurePosixPath(test["path"]).parent
                    )
                cases = results_of(test, result["results"], package)
                if not cases or any(c["failed"] or c["skipped"] for c in cases):
                    raise Problem(
                        f"{commit[:12]} の {job} で、{test['path']}#{test['name']} の成功を確認できません。"
                    )
            attempts.append(result["attempt"])
        return attempts

    def tested(self, rec: Json, judgements: Iterable[Json]) -> list[str]:
        """The attempts in which the cited tests passed. CI does not run on every
        commit of the default branch, so there the newest commit since the head
        that it ran on counts; the grounds are compared with the code itself."""
        tests = [
            test
            for judgement in judgements
            for answer in (judgement["opinion"].get("checks") or {}).values()
            for test in answer.get("tests") or []
        ]
        commits = [rec["head_sha"]]
        if not rec["pull"]:
            history = self.op("history", commit=self.main)
            if rec["head_sha"] in history:
                commits = history[: history.index(rec["head_sha"]) + 1]
        failed: Problem | None = None
        pending = Delay("CI が、解析したコミット以降でまだ実行されていません。")
        for commit in commits:
            try:
                attempts = self.tested_at(commit, tests)
            except Problem as problem:
                failed = failed or problem
            except Delay as delay:
                pending = delay
            else:
                if attempts is None:
                    continue
                if failed:
                    # They passed before: the branch has to be repaired first.
                    raise Delay(str(failed))
                return attempts
        raise failed or pending

    def supported(self, rec: Json, basis: Json) -> list[str]:
        """Check what a dismissal needs besides the judgements, whether they are
        new or were accepted before: the cited tests passed, and the code that
        would land has the grounds."""
        attempts = self.tested(rec, basis["judgements"])
        tree = self.op("merge", base=self.main, commit=rec["head_sha"])
        if not tree:
            raise Problem(f"判定したコミットが {self.branch} と競合しています。")
        if changed := broken(basis, self.code(tree)):
            raise Problem(
                f"{self.branch} の変更で、判定した内容が変わりました:\n{bullets(changed)}"
            )
        return attempts

    # The life of an alert

    def record(self, alert: Json, pull: int) -> Json:
        return {
            "alert": dict(alert),
            "state": "open",
            "pull": pull,
            "head_sha": "",
            "since": "",
            "evidence": None,
            "problem": None,
            "claimed": False,
            "author": "",
            "judgements": {},
            "rounds": 0,
            "request": None,
            "say": [],
            "ask": "",
            "intent": None,
            "bases": [],
            "dismissed_by": "",
            "dismissed_at": "",
            "landed": not pull,
            "changed": [],
            "gone": {},
            "checked_tip": "",
            "checked_at": "",
            "again": "",
            "stuck": "",
        }

    def attach(self, rec: Json, pull: int, head: str) -> None:
        """Start over on another commit."""
        self.withdraw(rec)
        if rec["pull"] != pull:
            rec["rounds"] = 0
        rec.update(pull=pull, head_sha=head, since=stamp(), evidence=None)
        rec.update(problem=None, judgements={})

    def withdraw(self, rec: Json) -> None:
        """Close what was asked, also when its ticket is not known yet."""
        pending, closing = self.state["pending"], self.state["closing"]
        asked = f"request:{rec['alert']['number']}:"
        for key in [key for key in pending if key.startswith(asked)]:
            closing.append(self.marker(key))
            del pending[key]
        if rec["request"]:
            closing.append(rec["request"]["ticket"])
            rec["request"] = None

    def drop(self, rec: Json) -> None:
        self.withdraw(rec)
        self.state["pending"].pop(f"tell:{rec['alert']['number']}", None)
        self.state["alerts"].pop(str(rec["alert"]["number"]), None)

    def examine(self, rec: Json) -> bool:
        """Gather the evidence, or why it cannot be had. False while it may
        still come."""
        if len(json.dumps(self.state)) > ROOM:
            self.notes.append(
                f"判定中の資料が多いため、順番を待っています: {row(rec['alert'])}"
            )
            return False
        try:
            if rec["alert"]["rule_id"].rpartition("/")[2] not in CRITERIA:
                raise Problem(
                    f"ルール {rec['alert']['rule_id']} の判定基準がありません。"
                )
            rec["evidence"] = self.gather(
                rec["alert"]["number"], rec["pull"], rec["head_sha"]
            )
        except (Delay, Problem) as error:
            if isinstance(error, Delay) and not (
                rec["claimed"] and elapsed(rec["since"], WAIT)
            ):
                return False
            rec["evidence"], rec["problem"] = None, str(error)
        return True

    def head_of(self, rec: Json) -> str:
        """The commit to judge the alert on now; empty while there is none."""
        if rec["pull"]:
            pull = self.pull(rec["pull"])
            if pull["state"] == "open":
                published = pull["pushed_sha"] == pull["head_sha"]
                return pull["pushed_sha"] if published else ""
            rec["landed"] = rec["landed"] or pull["merged"]
            self.attach(rec, 0, "")
        head = self.analyzed()[0]
        if head not in ("", rec["head_sha"]) and (
            rec["head_sha"] and self.op("contains", base=head, commit=rec["head_sha"])
        ):
            # Its own run is tried again: an earlier one does not replace it.
            return ""
        return head

    def pull(self, number: int) -> Json:
        if number not in self.pulls:
            for pull in self.op("pulls", number=number):
                self.pulls.setdefault(pull["number"], pull)
        return self.pulls[number]

    def move(self, rec: Json, head: str) -> bool:
        """Go on to another commit. On the default branch, judgements given
        meanwhile stay when it has nothing that they are not about."""
        kept, before = None, dict(rec)
        if (
            not rec["pull"]
            and rec["evidence"]
            and (rec["judgements"] or rec["request"])
        ):
            try:
                kept = (self.basis(rec), rec["judgements"], rec["request"])
                rec["request"] = None
            except Problem:
                kept = None
        self.attach(rec, rec["pull"], head)
        ready = self.examine(rec)
        if kept and not ready:
            # Nothing is known yet that speaks against them.
            rec.update(before)
        elif kept:
            evidence = rec["evidence"]
            if (
                evidence
                and evidence["reported"]
                and not outdated(kept[0], evidence)
                and not broken(kept[0], self.code(evidence["tree"]))
            ):
                rec["judgements"], rec["request"] = kept[1], kept[2]
            elif kept[2]:
                self.state["closing"].append(kept[2]["ticket"])
        return ready

    def advance(self, rec: Json) -> None:
        """Take an alert one step further."""
        if rec["intent"]:
            self.conclude(rec, accepted=False)
            if rec["intent"] and rec["intent"]["state"] == "open":
                self.change(rec, rec["intent"])
            return
        if rec["state"] == "external":
            self.withdraw(rec)
            return
        if rec["state"] == "dismissed":
            self.follow(rec)
            return
        alert = self.alert(rec["alert"]["number"])
        if alert["state"] != "open":
            if alert["state"] == "fixed":
                self.drop(rec)
            else:
                # This did not change it: someone decided.
                rec["state"] = "external"
                self.withdraw(rec)
            return
        if rec["request"] and rec["request"]["role"] == "owner":
            self.owner_answered(rec)
            return
        head = self.head_of(rec)
        if not rec["pull"] and not rec["landed"]:
            # Its pull request was closed without the alert's code landing.
            self.drop(rec)
            return
        if not head:
            return
        if rec["head_sha"] != head:
            if not self.move(rec, head):
                return
        elif not rec["evidence"] and not rec["problem"] and not self.examine(rec):
            return
        self.save()
        if rec["evidence"] and not rec["evidence"]["reported"]:
            if rec["pull"] and rec["landed"]:
                rec["gone"][str(rec["pull"])] = head
                self.attach(rec, 0, "")
            else:
                self.drop(rec)
            return
        if rec["claimed"] and rec["problem"]:
            self.stuck(rec, f"自動では判定できません: {rec['problem']}")
        elif rec["claimed"]:
            self.settle(rec)
        elif not rec["problem"]:
            self.restore(rec)

    def stuck(self, rec: Json, why: str) -> None:
        """Tell once what only a person can resolve."""
        if rec["stuck"] != why:
            rec["stuck"] = why
            self.tell(
                rec,
                f"{why}\n\n調査と修正は続けてください。調べ尽くしても判断できないときは、確認した内容、"
                "不足しているもの、誰の判断や操作が必要かを `reason` に書き、`owner_decision` で申し出てください。",
            )

    def restore(self, rec: Json) -> None:
        """Dismiss a reopened alert again when its grounds hold after all: the
        change was taken back. Earlier judgements need the same support as new
        ones; without it the alert is judged again."""
        code = self.code(rec["evidence"]["tree"])
        for basis in rec["bases"]:
            if outdated(basis, rec["evidence"]) or broken(basis, code):
                continue
            try:
                jobs = self.supported(rec, basis)
            except Delay, Problem:
                continue
            self.dismiss(rec, basis | {"jobs": jobs})
            return

    def settle(self, rec: Json) -> None:
        """Take the judgement one step further: another member's, given without
        the grounds of the one who claims a false positive; then those grounds;
        then the attempt of the other member to refute them."""
        judged = rec["judgements"]
        for judgement in judged.values():
            opinion = judgement["opinion"]
            if opinion.get("owner_decision"):
                self.ask_owner(rec, opinion["reason"])
                return
            if opinion["verdict"] != "false_positive":
                self.dispute(
                    rec,
                    f"{judgement['by']}（{opinion['verdict']}）: {opinion['reason']}",
                )
                return
        role = next((r for r in ("blind", "author", "final") if r not in judged), "")
        try:
            if role:
                if judged:
                    self.tested(rec, judged.values())
                self.request(rec, role)
                return
            basis = self.basis(rec)
            basis["jobs"] = self.supported(rec, basis)
        except Problem as problem:
            self.dispute(rec, str(problem))
            return
        self.dismiss(rec, basis)

    def dispute(self, rec: Json, why: str) -> None:
        """Give the alert back, and to the owner when members did not agree
        after several rounds. Earlier grounds do not outlive this decision."""
        self.withdraw(rec)
        rec["bases"] = []
        rec["rounds"] += 1
        if rec["rounds"] >= ROUNDS:
            self.ask_owner(rec, why)
            return
        rec["judgements"], rec["claimed"] = {}, False
        self.tell(
            rec,
            f"誤検知とは認められませんでした。\n\n{why}\n\n直すか、根拠を見直してもう一度申し出てください。",
        )

    def request(self, rec: Json, role: str) -> None:
        """Ask a member for a judgement on a ticket of its own, and take the
        answer. Without one for a day, the next member is asked."""
        asked, note, rounds = rec["request"], "", rec["rounds"]
        if asked and asked["role"] == role:
            comments = self.host.pages("ticket", "ticket_comments", asked["ticket"])
            answers = opinions_in(comments, asked["account"], asked["since"])
            if answers:
                opinion = answers[-1]["opinion"]
                missing, followed = self.check(rec, opinion, role == "final")
                if not missing:
                    rec["judgements"][role] = {
                        "by": asked["account"],
                        "at": answers[-1]["at"],
                        "opinion": opinion,
                        "followed": followed,
                    }
                    self.withdraw(rec)
                    self.save()
                    self.settle(rec)
                    return
                note = f"前回の回答は受け付けていません。不足している項目:\n{bullets(missing)}"
            elif not elapsed(asked["since"], DAY):
                return
            else:
                note = "前回の依頼には、1 日以内に回答がありませんでした。"
            rounds += 1
            if rounds >= ROUNDS:
                self.ask_owner(rec, note)
                return
        judged = rec["judgements"]
        if role == "author":
            person = rec["author"]
        elif role == "final":
            person = judged["blind"]["by"]
        else:
            able = [name for name in self.reviewers if not same(name, rec["author"])]
            if not able:
                self.ask_owner(rec, "独立して判断できる別のメンバーがいません。")
                return
            person = able[rounds % len(able)]
        self.send(rec, role, person, note, rounds)

    def send(self, rec: Json, role: str, person: str, note: str, rounds: int) -> None:
        """Ask on a new ticket. What was asked before stays until that is there."""
        number = rec["alert"]["number"]
        parts = [row(rec["alert"]), rec["alert"]["message"]]
        attachment = None
        if role == "owner":
            parts += [
                f"メンバーだけでは決められませんでした。\n\n{note}",
                "このチケットへのコメントで判断を伝えてください。内容は担当のメンバーへ伝わります。",
            ]
        else:
            material = {
                "alert": rec["alert"],
                "head_sha": rec["head_sha"],
                "evidence": rec["evidence"],
                "checks": {
                    name: {"needs_test": tested, "needs_test_of_its_own": alone}
                    for name, (tested, alone) in CRITERIA[
                        rec["alert"]["rule_id"].rpartition("/")[2]
                    ].items()
                },
                "accepted": rec["bases"],
            }
            if role == "final":
                material["judgements"] = rec["judgements"]

            attachment = partial(self.attach_file, f"codeql-{number}-{role}", material)
            parts += [
                TASKS[role],
                note,
                f"判定するコミット: `{rec['head_sha']}`",
                "コードは変えず、resolve-codeql-alerts スキルの「Answering a judgement request」に従って、このチケットへのコメントで回答してください。チケットは仕組みが閉じます。",
            ]
        ticket = self.open_ticket(
            f"request:{number}:{role}",
            f"CodeQL の指摘 #{number} の判定: {ROLES[role]}",
            person,
            "\n\n".join(part for part in parts if part),
            attachment,
        )
        account = (ticket["assignee"] or {}).get("name", "")
        self.withdraw(rec)
        rec["rounds"] = rounds
        rec["request"] = {
            "role": role,
            "account": account,
            "ticket": ticket["url"],
            "since": ticket["created_at"],
        }
        if role == "owner":
            rec["ask"] = ""
        self.save()
        if role in ("blind", "final") and same(account, rec["author"]):
            raise Problem("判断を頼む相手が、誤検知を申し出た本人です。")

    def owner_answered(self, rec: Json) -> None:
        asked = rec["request"]
        if not asked["account"]:
            # GuildBotics asked it on a ticket of a member, where the owner's
            # answer is not known as one.
            rec["request"] = None
            self.ask_owner(rec, AGAIN.format(asked["ticket"]))
            return
        comments = self.host.pages("ticket", "ticket_comments", asked["ticket"])
        answer = next(
            (
                c
                for c in comments
                if same(c["author"], asked["account"])
                and c["created_at"] > asked["since"]
            ),
            None,
        )
        if answer is None:
            return
        self.withdraw(rec)
        rec.update(rounds=0, judgements={}, claimed=False, bases=[])
        self.tell(
            rec,
            f"オーナーが回答しました: {answer['url']}\n\nこの判断に従ってください。",
        )

    def claims(self) -> None:
        """Take what members say about the findings: that one is a false
        positive, or that only the owner can decide."""
        venues = [
            ("ticket", "ticket_comments", url, 0)
            for url in dict.fromkeys(self.state["findings"].values())
        ]
        if self.watches_pulls:
            venues += [
                ("pr", "pull_request_comments", pull["url"], pull["number"])
                for pull in self.pulls.values()
                if str(pull["number"]) in self.state["told"] and pull["state"] == "open"
            ]
        for group, resource, url, number in venues:
            try:
                if group == "ticket":
                    assigned = self.ticket(url)["assignee"]
                    account = assigned["name"] if assigned else ""
                else:
                    account = self.pulls[number]["author"]
                since = self.state["handled"].get(url, "")
                for claim in opinions_in(
                    self.host.pages(group, resource, url), account, since
                ):
                    try:
                        self.claim(claim["opinion"], account, number)
                    except Problem as problem:
                        self.go_back()
                        self.comment(
                            f"claim:{url}:{claim['at']}",
                            group,
                            url,
                            f"申し出を受け付けられませんでした: {problem}",
                        )
                    self.state["handled"][url] = claim["at"]
                    self.save()
            except Delay as delay:
                self.go_back()
                self.notes.append(f"{url}: {delay}")

    def claim(self, opinion: Json, account: str, pull: int) -> None:
        number, undecided = opinion.get("alert"), opinion.get("owner_decision")
        if not isinstance(number, int) or not (
            undecided or opinion.get("verdict") == "false_positive"
        ):
            return
        rec = self.state["alerts"].get(str(number))
        if rec is None:
            alert = self.alert(number)
            if alert["state"] != "open":
                return
            rec = self.state["alerts"][str(number)] = self.record(view(alert), pull)
        if rec["state"] == "external":
            self.tell(
                rec,
                "人が GitHub で判断した指摘なので、自動では閉じません。オーナーに相談してください。",
            )
            return
        if rec["state"] != "open" or rec["request"] or rec["ask"]:
            return
        if rec["claimed"] and not (rec["stuck"] and undecided):
            return
        if rec["pull"] != pull:
            self.attach(rec, pull, "")
        rec["author"], rec["stuck"] = account, ""
        if undecided:
            self.ask_owner(rec, str(opinion.get("reason") or "")[:MAX_TEXT])
        else:
            rec.update(claimed=True, since=stamp())

    # Changing alerts

    def ours(self, rec: Json, alert: Json) -> bool:
        """Whether the alert is still as this command dismissed it."""
        return (
            alert["state"] == "dismissed"
            and alert["dismissed_at"] == rec["dismissed_at"]
            and (alert["dismissed_by"] or {}).get("login") == rec["dismissed_by"]
        )

    def dismiss(self, rec: Json, basis: Json) -> None:
        """Close the alert as a false positive, on grounds checked once more."""
        number = rec["alert"]["number"]
        try:
            # The same commit may have been analyzed again since it was judged.
            self.refresh()
            fresh = self.gather(number, rec["pull"], rec["head_sha"])
            alert = self.alert(number)
            if alert["state"] == "fixed":
                return
            if alert["state"] != "open":
                rec["state"] = "external"
                return
            if alert["updated_at"] != rec["evidence"]["updated"]:
                # Someone may have dismissed it and opened it again meanwhile.
                # Only the owner can tell the members to go on.
                rec["evidence"] = fresh
                self.ask_owner(
                    rec, "判定している間に、GitHub 上で指摘が変更されました。"
                )
                return
            changed = outdated(basis, fresh)
            if not fresh["reported"] or changed:
                self.attach(rec, rec["pull"], rec["head_sha"])
                self.dispute(
                    rec, f"解析の結果が判定の後で変わりました:\n{bullets(changed)}"
                )
                return
            if rec["pull"] and not self.current(rec):
                return
            self.elsewhere(rec, basis)
        except Problem as problem:
            self.ask_owner(rec, str(problem))
            return
        except Delay as delay:
            judged = [judgement["at"] for judgement in rec["judgements"].values()]
            if not elapsed(max([rec["since"], *judged]), WAIT):
                raise
            self.ask_owner(rec, str(delay))
            return
        try:
            self.change(
                rec,
                {
                    "state": "dismissed",
                    "updated": alert["updated_at"],
                    "basis": basis,
                    "comment": f"Verified as a false positive at {rec['head_sha'][:12]}"
                    f" (record {number}-{self.revision}).",
                },
            )
        except Problem as problem:
            self.ask_owner(rec, str(problem))

    def current(self, rec: Json) -> bool:
        """Whether GitHub still has the judged head on the pull request."""
        host = self.op("pull", number=self.pull(rec["pull"])["upstream"])
        return host["state"] == "open" and host["head"]["sha"] == rec["head_sha"]

    def elsewhere(self, rec: Json, basis: Json) -> None:
        """Check the other branches and pull requests that have the alert:
        GitHub dismisses it for all of them."""
        instances = self.everything("instances", number=rec["alert"]["number"])
        refs = {at["ref"] for at in instances if at["state"] != "fixed"}
        for ref in sorted(refs):
            tree = self.tree_of(rec, ref)
            if tree and all(
                broken(known, self.code(tree)) for known in [*rec["bases"], basis]
            ):
                raise Problem(
                    f"{ref} にも同じ指摘がありますが、そこでは根拠が成り立ちません:\n"
                    + bullets(broken(basis, self.code(tree)))
                )

    def tree_of(self, rec: Json, ref: str) -> str:
        """The code of a ref that has the alert; empty when the ref does not
        matter: it is the judged one, closed, or deleted."""
        strange = Problem(
            f"{ref} にも同じ指摘がありますが、そのコードが手元にありません。"
        )
        if ref.startswith("refs/heads/"):
            branch = ref.removeprefix("refs/heads/")
            if rec["pull"] and self.pull(rec["pull"])["branch"] == branch:
                return ""
            theirs = self.op("branch", name=branch)
            if theirs and theirs != self.tips.get(branch):
                # The default branch moved since this pass began.
                raise Moved(ref) if branch == self.branch else strange
            return theirs
        number = re.fullmatch(r"refs/pull/(\d+)/(?:merge|head)", ref)
        if not number:
            raise strange
        for pull in self.pulls.values():
            if pull["upstream"] != int(number[1]):
                continue
            if (
                pull["number"] == rec["pull"]
                or pull["state"] != "open"
                or rec["gone"].get(str(pull["number"])) == pull["head_sha"]
            ):
                return ""
            return self.op("merge", base=self.main, commit=pull["head_sha"]) or ""
        if self.op("pull", number=int(number[1]))["state"] == "open":
            raise strange
        return ""

    def change(self, rec: Json, intent: Json) -> None:
        """Write the intent before asking GitHub, so that a lost answer is
        resolved from what GitHub shows, and check the result afterwards."""
        rec["intent"] = intent
        self.save()
        more = {}
        if intent["state"] == "dismissed":
            more = {"reason": "false positive", "comment": intent["comment"]}
        try:
            self.op(
                "change_alert",
                number=rec["alert"]["number"],
                state=intent["state"],
                updated_at=intent["updated"],
                **more,
            )
        except (Moved, Problem) as error:
            if intent["state"] == "open":
                if isinstance(error, Moved):
                    self.conclude(rec, accepted=False)
                    return
                raise
            # Nothing changed.
            rec["intent"] = None
            if isinstance(error, Problem):
                raise
            rec["evidence"] = None
            return
        self.conclude(rec, accepted=True)

    def conclude(self, rec: Json, *, accepted: bool) -> None:
        """Compare the intended change with what GitHub shows. Whatever this
        command did not do itself is someone else's decision, and stays."""
        alert, intent = self.alert(rec["alert"]["number"]), rec["intent"]
        unchanged = alert["updated_at"] == intent["updated"]
        if accepted and alert["state"] != intent["state"] and unchanged:
            # GitHub took the change but still shows the state before it.
            return
        if intent["state"] == "open":
            if self.ours(rec, alert):
                intent["updated"] = alert["updated_at"]
                return
            rec["intent"] = None
            if alert["state"] == "fixed":
                self.drop(rec)
            elif alert["state"] == "open":
                rec.update(state="open", checked_at="", claimed=False)
                self.tell(
                    rec,
                    "誤検知とした根拠が変わったため、GitHub で指摘を再び開きました。\n\n"
                    f"{bullets(rec['changed'])}\n\n直すか、改めて誤検知と申し出てください。",
                )
            else:
                rec["state"] = "external"
        elif (
            alert["state"] == "dismissed"
            and alert["dismissed_comment"] == intent["comment"]
            and alert["dismissed_reason"] == "false positive"
        ):
            basis = intent["basis"]
            changed = self.overtaken(rec, alert, basis)
            rec.update(
                state="dismissed",
                dismissed_by=alert["dismissed_by"]["login"],
                dismissed_at=alert["dismissed_at"],
                intent=None,
                claimed=False,
            )
            if all(known["at"] != basis["at"] for known in rec["bases"]):
                rec["bases"] = [*rec["bases"], basis][-BASES:]
            if changed:
                self.reopen(rec, rec["pull"], changed)
                return
            self.attach(rec, rec["pull"], "")
            rec.update(rounds=0, changed=[], checked_tip="", checked_at=stamp())
            self.notes.append(f"誤検知として閉じました: {row(rec['alert'])}")
        else:
            rec["intent"] = None
            if alert["state"] != "open" or not unchanged:
                rec["state"] = "external"

    def overtaken(self, rec: Json, alert: Json, basis: Json) -> list[str]:
        """What changed while GitHub dismissed the alert, for which it has no
        conditional update: the rule, the head, or where else the alert is."""
        changed = []
        if definition(alert) != basis["rule"]:
            changed.append(definition(alert))
        host = (
            self.op("pull", number=self.pull(rec["pull"])["upstream"])
            if rec["pull"]
            else {}
        )
        # What was merged meanwhile is followed on the default branch.
        if host and host["state"] == "open" and host["head"]["sha"] != rec["head_sha"]:
            changed.append(f"PR の head が {rec['head_sha'][:12]} から変わりました")
        try:
            self.elsewhere(rec, basis)
        except Problem as problem:
            changed.append(str(problem))
        return changed

    def reopen(self, rec: Json, pull: int, changed: list[str]) -> None:
        alert = self.alert(rec["alert"]["number"])
        if alert["state"] == "fixed":
            return
        if not self.ours(rec, alert):
            rec["state"] = "external"
            return
        self.attach(rec, pull, "")
        rec["changed"] = changed
        self.change(rec, {"state": "open", "updated": alert["updated_at"]})

    def follow(self, rec: Json) -> None:
        """Keep the grounds of a dismissed alert under watch, in the code and in
        the analysis."""

        def changes(tree: str) -> list[str]:
            # It stays dismissed while any of its accepted grounds hold as a whole.
            found: list[str] = []
            for basis in rec["bases"]:
                found = broken(basis, self.code(tree))
                if not found:
                    break
            return found

        alert = self.alert(rec["alert"]["number"])
        if alert["state"] == "fixed":
            self.drop(rec)
            return
        if not self.ours(rec, alert):
            # Someone decided otherwise.
            rec["state"] = "external"
            return
        judged = [self.pull(n) for n in {b["pull"] for b in rec["bases"]} if n]
        rec["landed"] = rec["landed"] or any(pull["merged"] for pull in judged)
        watched = [pull for pull in judged if pull["state"] == "open"]
        if rec["landed"]:
            if rec["checked_tip"] != self.main and (changed := changes(self.main)):
                self.reopen(rec, 0, changed)
                return
            rec["checked_tip"] = self.main
            if self.watches_pulls:
                watched = [p for p in self.pulls.values() if p["state"] == "open"]
        elif not watched:
            # The judged code never landed. The same code may come back in
            # another pull request, which has to be judged by itself.
            self.reopen(rec, 0, ["判定した PR が閉じられました"])
            return
        for pull in watched:
            if (
                not pull["head_sha"]
                or pull["pushed_sha"] != pull["head_sha"]
                or rec["gone"].get(str(pull["number"])) == pull["head_sha"]
            ):
                continue
            tree = self.op("merge", base=self.main, commit=pull["head_sha"])
            if tree and (changed := changes(tree)):
                self.reopen(rec, pull["number"], changed)
                return
        if not rec["landed"]:
            return
        if elapsed(rec["checked_at"], STALE):
            self.reopen(rec, 0, ["14 日間、解析の結果と比べられませんでした"])
            return
        if not elapsed(rec["checked_at"], DAY) or not (head := self.analyzed()[0]):
            return
        try:
            evidence = self.gather(rec["alert"]["number"], 0, head)
        except (Delay, Problem) as error:
            # Nothing was compared: that is no sign that the grounds hold.
            self.notes.append(f"根拠を比べられません（{row(rec['alert'])}）: {error}")
            return
        if evidence["reported"]:
            lists = [outdated(basis, evidence) for basis in rec["bases"]]
            if all(lists):
                self.reopen(rec, 0, lists[-1])
            else:
                rec["checked_at"] = stamp()

    # Handing findings to members

    def linking(self, alert: Json) -> list[Json]:
        """The pull requests whose body has the alert's URL."""
        url = re.compile(re.escape(alert["url"]) + r"(?!\d)")
        return [pull for pull in self.pulls.values() if url.search(pull["body"])]

    def material(self, alert: Json, pull: int, head: str) -> Json:
        """An open finding needs a matching result even when no paths are available."""
        found: Json = {}
        try:
            self.gather(alert["number"], pull, head, investigation=found)
            if not found["reported"]:
                raise Problem("この指摘に対応する結果がありません。")
        except (Delay, Problem) as error:
            reason = str(error)
            if not found.get("flows"):
                reason += f" {head} の全構成の解析と SARIF を再確認してください。"
            incomplete(found, "inspection", reason)
        return {"alert": alert, "evidence": found}

    def details(self, alerts: list[Json], pull: int, head: str) -> str:
        evidence = {str(a["number"]): self.material(a, pull, head) for a in alerts}
        link = self.attach_file(f"codeql-findings-{pull}-{head[:12]}", evidence)
        if not pull:
            self.state["materials"].update(
                {n: self.coverage(item) for n, item in evidence.items()}
            )
        return link

    @staticmethod
    def coverage(item: Json) -> Json:
        """Describe only the paths included in this attachment."""
        evidence = item["evidence"]
        if not evidence.get("flows"):
            return {}
        if "unready" not in evidence:
            return {"complete": True}
        paths = sorted({flow["id"] for flow in evidence["flows"]})
        return {
            "flows": paths,
            "samples": {digest(json.dumps(paths)): sorted(evidence["gaps"])},
        }

    @staticmethod
    def improves(update: Json, known: Json) -> bool:
        """Compare gaps only between samples with the same paths."""
        if known.get("complete"):
            return False
        return bool(
            update.get("complete")
            or set(update.get("flows", [])) - set(known.get("flows", []))
            or any(
                set(gaps) < set(known.get("samples", {}).get(sample, []))
                for sample, gaps in update.get("samples", {}).items()
            )
        )

    @staticmethod
    def include_coverage(target: Json, additions: Json) -> None:
        """Combine actual attachment contents within one delivery state."""
        for n, update in additions.items():
            old = target.get(n, {})
            if old.get("complete"):
                continue
            if update.get("complete"):
                target[n] = update
            else:
                target[n] = {
                    "flows": sorted(set(old.get("flows", [])) | set(update["flows"])),
                    "samples": old.get("samples", {}) | update["samples"],
                }

    def new_material(
        self, url: str, alerts: list[Json], head: str, previous: Json
    ) -> Json | None:
        materials = {
            str(a["number"]): self.material(a, 0, head)
            for a in alerts
            if not previous.get(str(a["number"]), {}).get("complete")
        }
        updates = {
            n: coverage
            for n, item in materials.items()
            if self.improves(coverage := self.coverage(item), previous.get(n, {}))
        }
        improved = {n: materials[n] for n in updates}
        if not improved:
            if any(not item["evidence"].get("flows") for item in materials.values()):
                self.notes.append(
                    f"{url} の調査資料が不足しています。{head} の解析結果と SARIF を再確認してください。"
                )

            return None
        batch_id = digest(url + json.dumps(improved))[:12]
        link = self.attach_file(f"codeql-update-{head[:12]}-{batch_id}", improved)
        return {
            "coverage": updates,
            "body": f"`{head}` の調査資料を補いました。{link}\n\n`unready` がある場合は経路の完全性を確認できないため、自動判定できません。調査と修正は続けてください。",
        }

    def supplement(self, ticket: Json, alerts: list[Json], head: str) -> None:
        url = ticket["url"]
        key = f"materials:{url}"
        pending = self.state["pending"]
        sent = self.state["materials"]
        batches = self.state.setdefault("supplements", {})
        # The first batch may already have a marker from a lost reply.
        queue = batches.get(url, [])
        numbers = {str(a["number"]) for a in alerts}
        assignment = ticket.get("assignee") or {}
        assignee = assignment.get("name", "")
        if isinstance(queue, dict):
            # A single legacy batch has no recipient. Only an assignment
            # predating its marker can establish who held the ticket.
            at = pending.pop(key, None)
            since = assignment.get("assigned_at")
            unchanged = at and since and _moment(since) <= _moment(at)
            queue["recipient"] = assignee if unchanged else ""
            queue["at"] = at or stamp()
            queue = batches[url] = [queue]
            self.save()

        def eligible(batch: Json) -> bool:
            return (
                bool(assignee)
                and same(assignee, batch["recipient"])
                and batch["coverage"].keys() <= numbers
            )

        def content(batch: Json) -> str:
            return f"{batch['body']}\n\n<!-- {self.marker(key, batch['at'])} -->"

        def received(body: str) -> bool:
            return any(
                same(c["author"], self.host.person) and c["body"] == body
                for c in self.host.pages("ticket", "ticket_comments", url)
            )

        def confirm(batch: Json) -> None:
            self.include_coverage(
                sent, {n: c for n, c in batch["coverage"].items() if n in numbers}
            )
            queue.remove(batch)
            self.save()
            self.notes.append(f"資料の配布を確認しました。{url}")

        # Reconcile before gathering. A reply may have been lost before the
        # latest analysis retired some of the findings on this ticket.
        for batch in queue.copy():
            if received(content(batch)):
                confirm(batch)

        def needed(batch: Json) -> bool:
            return any(
                self.state["findings"].get(n) == url
                and self.improves(update, sent.get(n, {}))
                for n, update in batch["coverage"].items()
            )

        queue[:] = [batch for batch in queue if needed(batch)]
        if not assignee:
            self.notes.append(f"配布保留 {url} 担当者を確認し、再実行してください。")
            return
        previous = sent.copy()
        for batch in queue:
            if eligible(batch):
                self.include_coverage(previous, batch["coverage"])
        if head and (addition := self.new_material(url, alerts, head, previous)):
            queue.append(addition | {"recipient": assignee, "at": stamp()})
            batches[url] = queue
            self.save()

        for batch in queue.copy():
            if not eligible(batch):
                continue
            body = content(batch)
            self.host.member(
                "ticket",
                "comment",
                "--url",
                url,
                "--delivery-revision",
                str(ticket["revision"]),
                content=body,
            )
            if not received(body):
                self.notes.append(
                    f"配布保留 {url} 受領未確認です。添付コメントを確認し、再実行してください。"
                )
                break
            confirm(batch)
        queue[:] = [batch for batch in queue if needed(batch)]
        if not queue:
            batches.pop(url, None)
        elif any(not eligible(batch) for batch in queue):
            self.notes.append(
                f"配布保留 {url} 担当または対象が変わった資料は転送せず、次の解析で再取得します。"
            )

    def landed(self, pull: Json, analyzed: str) -> bool:
        """Whether the analyzed commit has the merged pull request."""
        return bool(
            pull["merged"]
            and analyzed
            and self.op("contains", base=pull["merged_sha"], commit=analyzed)
        )

    def waits(self, alert: Json, analyzed: str) -> str:
        """What else than its assignee an open finding waits for."""
        rec = self.state["alerts"].get(str(alert["number"])) or {}
        claimed = rec.get("claimed") and not rec["stuck"]
        if claimed or rec.get("request") or rec.get("ask") or rec.get("say"):
            return "判定・判断待ち"
        repairs = self.linking(alert)
        if any(pull["state"] == "open" for pull in repairs):
            return "PR で対応中"
        if any(p["merged"] and not self.landed(p, analyzed) for p in repairs):
            return "修正後の解析待ち"
        return ""

    def follow_up(self, ticket: Json, alerts: list[Json], analyzed: str) -> str:
        """What became of the work on an open ticket, for the report. Work that
        stopped while its material was incomplete goes on, once for each
        assignment, since better material may never come. What the assignee
        waits for is not read out of the text: an answer of someone else is
        declared, and other waits show in the records."""
        url, assignee = ticket["url"], ticket["assignee"]
        if not assignee:
            return "停止中（担当者なし）"
        if any(other["state"] == "open" for other in ticket["blocked_by"]):
            return "停止中（前提のチケット待ち）"
        named = {pull["url"] for alert in alerts for pull in self.linking(alert)}
        if any(
            pull["state"] == "open" and pull["url"] not in named
            for pull in self.host.pages("ticket", "ticket_pull_requests", url)
        ):
            return "PR で対応中"
        waits = {alert["number"]: self.waits(alert, analyzed) for alert in alerts}
        if all(waits.values()):
            return "、".join(dict.fromkeys(waits.values()))
        comments = self.host.pages("ticket", "ticket_comments", url)
        since = assignee.get("assigned_at") or ticket["created_at"]
        said: list[Json] = []  # the assignee's last words, unanswered, latest first
        for comment in reversed(comments):
            if _moment(comment["created_at"]) <= _moment(since):
                break
            if (comment["meta"] or {}).get("reason") == "notice":
                continue
            if not comment["meta"] and same(comment["author"], assignee["name"]):
                said.append(comment)
            elif not comment["mentions"] or any(
                same(name, assignee["name"]) for name in comment["mentions"]
            ):
                break
        for answer in opinions_in(said, assignee["name"], ""):
            person = str(answer["opinion"].get("waiting_for") or "")
            # The report is public to the channel: a name, and no more.
            if re.fullmatch(r"[A-Za-z0-9_-]{1,64}", person):
                return f"停止中（{person} の対応待ち）"
        resumed = self.state.setdefault("resumed", {})
        lacking = [
            row(alert)
            for alert in alerts
            if not waits[alert["number"]]
            and not self.state["materials"]
            .get(str(alert["number"]), {})
            .get("complete")
        ]
        # The host keeps this from a run only when the assignee is the member of
        # the command. Words older than a run can take are the last of theirs.
        if (
            said
            and elapsed(said[0]["created_at"], RUN)
            and lacking
            and analyzed
            and resumed.get(url) != assignee
            and not (ticket["interactive"] or ticket["interactive_ancestor"])
        ):
            self.comment(
                f"resume:{since}:{url}",
                "ticket",
                url,
                f"`{analyzed[:12]}` の解析でも、次の指摘は未解消です。\n\n{bullets(lacking)}\n\n"
                "資料が不完全でも、これまでの調査、PR、未確認の項目を引き継ぎ、入手済みの資料、対象のコード、"
                "テストから調査と修正を続けてください。手順は resolve-codeql-alerts スキルの"
                "「When the paths are incomplete」にあります。\n\n"
                "ほかの人の回答を待っている場合は、質問を繰り返さず、同じスキルの形式で待ち先を記録してください。",
                ticket["revision"],
            )
            resumed[url] = assignee
            self.save()
            return "調査中（再開を依頼しました）"
        if elapsed(comments[-1]["created_at"] if comments else since, DAY):
            return "停止中（1 日以上記録がありません）"
        return "調査中"

    def findings(self) -> tuple[datetime, Counter[str]]:
        """Give every open finding of the default branch to a member, one ticket
        for the new findings of a rule. What was merged and did not help comes
        back, in the end to the owner."""
        sent = self.state.setdefault("materials", {})
        known = self.state["findings"]
        alerts = [
            view(alert)
            for alert in self.everything(
                "alerts", tool=TOOL, ref=f"refs/heads/{self.branch}", state="open"
            )
        ]
        checked = now()
        current = {str(alert["number"]) for alert in alerts}
        analyzed = self.analyzed()[0]
        for number in [number for number in known if number not in current]:
            sent.pop(number, None)
            url = known.pop(number)
            self.state["tried"].pop(number, None)
            if url not in known.values():
                self.state["closing"].append(url)
        # Tickets of which an earlier run did not learn, whatever it asked for.
        for key in [k for k in self.state["pending"] if k.startswith("finding:")]:
            if ticket := self.marked(self.marker(key)):
                for part in key.split(":")[1].split("-"):
                    number, tried = part.split(".")
                    if number in current:
                        known[number] = ticket["url"]
                        self.state["tried"][number] = int(tried)
                    # The ticket may be older than what waits to be said.
                    rec = self.state["alerts"].get(number)
                    if rec and rec["again"]:
                        rec["say"].append(rec["again"])
                        rec["again"] = ""
                if ticket["url"] not in known.values():
                    self.state["closing"].append(ticket["url"])
            del self.state["pending"][key]
        tickets: dict[str, Json] = {}
        working: dict[str, list[Json]] = {}
        closed: dict[str, dict[str, None]] = {}
        groups: dict[tuple[str, str], list[Json]] = {}
        for alert in alerts:
            number = str(alert["number"])
            rec = self.state["alerts"].get(number) or {}
            if rec.get("intent") or rec.get("pull"):
                continue
            why, person = rec.get("again") or "", self.assignee
            if number in known:
                url = known[number]
                if url not in tickets:
                    try:
                        tickets[url] = self.ticket(url)
                    except Delay, Problem:
                        self.notes.append(
                            f"配布保留 {url} チケットを読み取れるか確認してください。"
                        )
                        tickets[url] = {}
                if not tickets[url]:
                    self.progress[url] = UNREAD
                    continue
                if tickets[url]["state"] == "open":
                    working.setdefault(url, []).append(alert)
                    continue
                merged = [p for p in self.linking(alert) if self.landed(p, analyzed)]
                if len(merged) <= self.state["tried"].get(number, 0):
                    # Closed without a repair, or not analyzed since.
                    label = (
                        self.waits(alert, analyzed)
                        or "停止中（チケットが閉じています）"
                    )
                    closed.setdefault(url, {})[label] = None
                    continue
                alert["tried"] = len(merged)
                links = " ".join(pull["url"] for pull in merged)
                why = f"マージ済みの修正では解消していません: {links}\n  以前の対応: {url}"
                if len(merged) > 1:
                    person = self.owner
                    why += "\n\n修正を 2 回試しても残っているため、進め方を決めてください。"
            alert["why"] = why
            groups.setdefault((alert["rule_id"], person), []).append(alert)
        self.progress |= {url: "、".join(labels) for url, labels in closed.items()}
        for kept in ("supplements", "resumed"):
            for url in list(self.state.get(kept, {})):
                if url not in known.values():
                    del self.state[kept][url]
        for key in list(self.state["pending"]):
            if key.startswith(("materials:", "resume:")) and not key.endswith(
                tuple(f":{url}" for url in known.values())
            ):
                del self.state["pending"][key]
        for url, batch in working.items():
            lacking = [
                alert
                for alert in batch
                if not sent.get(str(alert["number"]), {}).get("complete")
            ]
            try:
                if lacking:
                    self.supplement(tickets[url], lacking, analyzed)
            except Delay, Problem:
                self.notes.append(
                    f"配布保留 {url} 担当者・対象の指摘・作業の停止状態と添付コメントを確認し、再実行してください。"
                )
            try:
                self.progress[url] = self.follow_up(tickets[url], batch, analyzed)
            except Delay, Problem:
                self.progress[url] = UNREAD
        failed = []
        for (rule, person), found in groups.items():
            rows = [
                row(alert) + (f"\n  {alert['why']}" if alert["why"] else "")
                for alert in found
            ]
            repairs = {
                pull["url"]
                for alert in found
                for pull in self.linking(alert)
                if pull["state"] == "open"
            }
            # The key has all that a run without the answer needs to know.
            tried = {
                str(alert["number"]): alert.pop(
                    "tried", self.state["tried"].get(str(alert["number"]), 0)
                )
                for alert in found
            }
            try:
                ticket = self.open_ticket(
                    f"finding:{'-'.join(f'{number}.{n}' for number, n in tried.items())}",
                    f"CodeQL の指摘に対応する: {rule}（{len(found)} 件）",
                    person,
                    f"`{self.branch}` の {analyzed[:12] or '以前の解析'} で見つかった指摘です。\n\n{bullets(rows)}\n\n"
                    + (
                        f"対応中の PR（続きはここで進める）:\n{bullets(sorted(repairs))}\n\n"
                        if repairs
                        else ""
                    )
                    + "resolve-codeql-alerts スキルの「Handling a finding」に従ってください。原因ごとに 1 つの PR で直し、"
                    "依存更新など別の変更を混ぜないでください。",
                    partial(self.details, found, 0, analyzed or self.main),
                )
            except TicketFailure as error:
                failed.append(str(error))
                continue
            self.notes.append(f"新しく割り当てました（{person}）: {ticket['url']}")
            for number, n in tried.items():
                known[number], self.state["tried"][number] = ticket["url"], n
                self.progress[ticket["url"]] = "調査中"
                if rec := self.state["alerts"].get(number):
                    rec["again"] = ""
            self.save()
        self.save()
        if failed:
            # Keep the final channel report for the pass that knows all tickets.
            raise Delay("\n".join(failed))
        return checked, Counter(alert["severity"] for alert in alerts)

    def pull_findings(self) -> None:
        """Tell the author of a pull request once per head what its analysis
        found that the default branch does not have."""
        main: set[int] | None = None
        for pull in self.pulls.values():
            number, head = str(pull["number"]), pull["head_sha"]
            if (
                pull["state"] != "open"
                or not pull["upstream"]
                or pull["pushed_sha"] != head
                or self.state["told"].get(number) == head
            ):
                continue
            try:
                self.pull_analyses(pull["upstream"], head)
            except Delay:
                continue
            except Problem as problem:
                self.notes.append(f"{pull['url']}: {problem}")
                continue
            if main is None:
                refs = f"refs/heads/{self.branch}"
                main = {
                    alert["number"]
                    for alert in self.everything(
                        "alerts", tool=TOOL, ref=refs, state="open"
                    )
                }
            ref = f"refs/pull/{pull['upstream']}/merge"
            found = [
                view(alert)
                for alert in self.everything("alerts", tool=TOOL, ref=ref, state="open")
                if alert["number"] not in main
            ]
            try:
                if found:
                    self.comment(
                        f"pull:{number}:{head}",
                        "pr",
                        pull["url"],
                        f"`{head[:12]}` の解析で、この PR に指摘が見つかりました。\n\n"
                        f"{bullets(map(row, found))}\n\n"
                        f"資料: {self.details(found, pull['number'], head)}\n\n"
                        "resolve-codeql-alerts スキルの「Handling a finding」に従い、この PR の中で直してください。",
                    )
            except Delay as delay:
                # Such as while its author works on it.
                self.notes.append(f"{pull['url']}: {delay}")
                continue
            self.state["told"][number] = head
            self.save()
        still = {str(p["number"]) for p in self.pulls.values() if p["state"] == "open"}
        self.state["told"] = {
            number: head
            for number, head in self.state["told"].items()
            if number in still
        }

    # The pass

    def report(self, status: Json, alerts: tuple[datetime, Counter[str]] | None) -> str:
        run = status["run"]
        lines = [f"CodeQL の解析（{self.name}）"]
        name, attempt = self.named(status)
        if run:
            if status.get("late") and status["action"] in ("started", "pending"):
                lines.append("新しい実行は未確認です。直前の実行を示します。")
            day = _moment(run["created_at"]).astimezone(JST).date()
            lines.append(f"{day} JST {run['head_sha'][:12]} の解析: {name} ({attempt})")
        elif status.get("late"):
            lines.append(f"{name} ({attempt})")
        for item in status["missing"]:
            lines.append(
                f"未完了: {item['category']} = {item['state']} {item.get('error', '')}".rstrip()
            )
        action = "late" if status.get("late") else status["action"]
        if action in ACTIONS and (action != "replaced" or status["missing"]):
            lines.append(ACTIONS[action])
        if alerts is None:
            lines.append("未解消の指摘を読み取れません。")
        else:
            checked, levels = alerts
            at = f"{checked.astimezone(JST):%Y-%m-%d %H:%M} JST 時点"
            if levels:
                counts = "、".join(f"{k} {v} 件" for k, v in sorted(levels.items()))
                lines.append(f"{at}で未解消の指摘: {counts}")
            elif not status["missing"]:
                lines.append(f"{at}で未解消の指摘はありません。")
            else:
                lines.append(
                    f"{at}では解析がそろっていないため、指摘がないとは言えません。"
                )
        by_ticket: dict[str, list[str]] = {}
        for number, url in self.state["findings"].items():
            by_ticket.setdefault(url, []).append(f"#{number}")
        lines += [
            f"{self.progress.get(url, '判定・判断待ち')}: {' '.join(n)} {url}"
            for url, n in by_ticket.items()
        ]
        for rec in self.state["alerts"].values():
            if rec["request"]:
                asked = rec["request"]
                lines.append(
                    f"{ROLES[asked['role']]}を待っています: #{rec['alert']['number']} {asked['ticket']}"
                )
        return "\n".join([*lines, *self.notes])

    def run(self) -> str:
        try:
            status = self.analyze()
        except (Delay, Problem) as error:
            self.notes.append(f"解析の状態を読み取れません: {error}")
            self.go_back()
            unread = [{"category": c, "state": "unread"} for c in self.categories]
            status = {"run": None, "missing": unread, "action": "refused"}
            status["final"] = False
        self.claims()
        for number in list(self.state["alerts"]):
            for step in (self.deliver, self.advance, self.deliver):
                try:
                    step(self.state["alerts"][number])
                except (Delay, Problem) as error:
                    self.go_back()
                    self.notes.append(f"#{number}: {error}")
                    if isinstance(error, Delay):
                        break
                    self.stuck(self.state["alerts"][number], str(error))
                rec = self.state["alerts"].get(number)
                if rec and not rec["claimed"] and not rec["intent"]:
                    # It is gathered again when it is needed.
                    rec["evidence"] = None
                self.save()
                if rec is None:
                    break
        alerts = None
        try:
            if self.watches_pulls:
                self.pull_findings()
            alerts = self.findings()
        except (Delay, Problem) as error:
            self.go_back()
            self.notes.append(f"続きは次の実行で行います。{error}")
        self.close()
        waiting = None if status["action"] in SETTLED else status
        results: list[Json] = []
        try:
            if alerts is None:
                waiting = status
            else:
                results, older = self.results(status)
                waiting = older or waiting
        except (Delay, Problem) as error:
            self.go_back()
            self.notes.append(f"以前の解析を読み取れません: {error}")
            waiting = status
        if self.late(waiting):
            results.append((waiting or {}) | {"late": True})
        text = self.report(status, alerts)
        if status["action"] in ("started", "pending"):
            # The dispatch has no run ID yet. Keep it out of completed reports.
            day = _moment(self.state["asked"]["at"]).astimezone(JST).date()
            if status["action"] == "started":
                text += f"\n{day} JST の解析を開始しました。結果待ちです。"
            else:
                text += f"\n{day} JST の要求はまだ実行履歴に反映されていません。"
        for result in results if self.channel else []:
            name, attempt = self.named(result)
            self.state["reports"].append(
                {"run": name, "attempt": attempt, "text": self.report(result, alerts)}
            )
        self.save()
        if self.channel:
            try:
                # One that could not be posted waits, whatever came since.
                while self.state["reports"]:
                    self.post(self.state["reports"][0])
                    self.state["reports"].pop(0)
                    self.save()
            except Delay as delay:
                text += f"\n報告を投稿できません: {delay}"
        return text


def _moment(at: str) -> datetime:
    return datetime.fromisoformat(at)


def maintain(host: Host) -> str:
    """Run one pass over every repository the command is registered for."""
    texts = []
    for repository in host.op("repositories"):
        try:
            texts.append(Upkeep(host, repository).run())
        except (Delay, Problem) as error:
            texts.append(
                f"{repository['repository']}: 続きは次の実行で行います。{error}"
            )
        except Moved:
            texts.append(f"{repository['repository']}: 別の実行が先に進めました。")
    if host.ticket_errors:
        raise RuntimeError("\n".join(host.ticket_errors))
    return "\n\n".join(texts)


async def main(context: Any) -> str:
    return await asyncio.to_thread(maintain, Host(context))


if __name__ == "__main__":
    import os
    import sys

    with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as output:
        print("proof=" + write_proof(Path(sys.argv[1]), os.environ), file=output)
