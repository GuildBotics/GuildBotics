#!/usr/bin/env python3
"""Keep go/port/rust-tests.tsv in step with the Rust tests under crates/.

The table has one row per Rust test, in the order of its `rust` column:

    rust       <path under crates/>::<test function>, or for a generated case
               ::[<async_cases! module>::]<case>
    go         the Go test that checks the same contract
               (go/internal/<package>.TestName[/subtest]), or empty
    note       why `go` is empty: a reason, or `pending` while not yet ported
    rust_hash  the hash of the Rust test the row was filled from

A filled row (a Go test or a reason) keeps `rust_hash`, so a later change to
that Rust test is carried to Go in the same change. In a file that is partly
ported, a pending row names the ticket that ports it (`pending #643`), so a
test added to a ported file is ported, given a reason, or assigned in the open.

Usage:
  scripts/go-port-table.py check [--root DIR]
      print every mismatch and exit 1 if there is one
  scripts/go-port-table.py update [--root DIR]
      add a pending row for each new Rust test and drop rows of removed ones
  scripts/go-port-table.py rehash RUST... [--root DIR]
      record the current hash of the named rows, after filling them or
      carrying their Rust change to Go
"""

from __future__ import annotations

import argparse
import hashlib
import re
import sys
from pathlib import Path

TABLE = Path("go/port/rust-tests.tsv")
HEADER = ["rust", "go", "note", "rust_hash"]
PENDING = re.compile(r"^pending(?: #(\d+))?$")
TEST_ATTRIBUTE = re.compile(r"#\[(?:tokio::)?test\b[^\]]*\]")
FN = re.compile(r"\b(?:async\s+)?fn\s+([A-Za-z_]\w*)")
MACRO = re.compile(r"\bmacro_rules!\s*\w+\s*")
CASES = re.compile(r"\b(?:async_)?cases!\s*\{")
CASE = re.compile(r"\s*([A-Za-z_]\w*)\s*\(")
GO_REF = re.compile(r"^(go/[\w./-]+)\.(Test\w*)(?:/\S+)?$")


def _literal_end(text: str, i: int) -> int:
    """The index after the string or char literal at i; i + 1 for a lifetime."""
    if text.startswith("b'", i):
        return _literal_end(text, i + 1)
    raw = re.match(r'b?r(#*)"', text[i : i + 300])
    if raw:
        return text.index('"' + raw.group(1), i + raw.end()) + 1 + len(raw.group(1))
    if text[i] == "'":
        if text[i + 1] == "\\":
            return text.index("'", i + 2) + 1
        return i + 3 if text[i + 2 : i + 3] == "'" else i + 1
    j = i + (2 if text[i] == "b" else 1)
    while text[j] != '"':
        j += 2 if text[j] == "\\" else 1
    return j + 1


def _spans(text: str) -> list[tuple[int, int, bool]]:
    """(start, end, is_literal) spans of code, without its comments."""
    spans: list[tuple[int, int, bool]] = []
    i = start = 0
    while i < len(text):
        if text.startswith("//", i):
            spans.append((start, i, False))
            end = text.find("\n", i)
            i = start = len(text) if end < 0 else end
        elif text.startswith("/*", i):
            spans.append((start, i, False))
            depth, i = 1, i + 2
            while depth:
                step = 2 if text.startswith(("/*", "*/"), i) else 1
                depth += {"/*": 1, "*/": -1}.get(text[i : i + 2], 0)
                i += step
            start = i
        elif text[i] in "'\"" or (
            re.match(r'b?r#*"|b[\'"]', text[i : i + 4])
            and not (i and (text[i - 1].isalnum() or text[i - 1] == "_"))
        ):
            end = _literal_end(text, i)
            if end - i > 1:
                spans += [(start, i, False), (i, end, True)]
                start = end
            i = end
        else:
            i += 1
    spans.append((start, len(text), False))
    return [span for span in spans if span[0] < span[1]]


def _masked(text: str) -> str:
    """The text with comments and the inside of literals blanked, offsets kept."""
    out = [" "] * len(text)
    for start, end, literal in _spans(text):
        if literal:
            out[start], out[end - 1] = text[start], text[end - 1]
        else:
            out[start:end] = text[start:end]
    return "".join(out)


def _hash(text: str) -> str:
    """The hash of code without its comments and the whitespace between tokens."""
    code = "".join(
        text[start:end] if literal else re.sub(r"\s+", "", text[start:end])
        for start, end, literal in _spans(text)
    )
    return hashlib.sha256(code.encode()).hexdigest()


def _close(masked: str, opening: int) -> int:
    """The index after the bracket that closes the one at `opening`."""
    pairs = {"{": "}", "(": ")"}
    pair = (masked[opening], pairs[masked[opening]])
    depth = 0
    for i in range(opening, len(masked)):
        depth += (masked[i] == pair[0]) - (masked[i] == pair[1])
        if not depth:
            return i + 1
    raise ValueError("unbalanced brackets")


def rust_tests(root: Path) -> dict[str, str]:
    """The hash of each Rust test under crates/, by its `rust` name."""
    tests: dict[str, str] = {}
    for path in sorted((root / "crates").rglob("*.rs")):
        relative = path.relative_to(root / "crates").as_posix()
        if "/target/" in f"/{relative}":
            continue
        text = path.read_text(encoding="utf-8")
        masked = _masked(text)
        found: list[tuple[str, int, int]] = []
        macros = [
            (m.start(), _close(masked, masked.index("{", m.end())))
            for m in MACRO.finditer(masked)
        ]
        for attribute in TEST_ATTRIBUTE.finditer(masked):
            if any(start <= attribute.start() < end for start, end in macros):
                continue
            function = FN.search(masked, attribute.end())
            if function is None:
                raise ValueError(f"{relative}: a test attribute without a function")
            end = _close(masked, masked.index("{", function.end()))
            found.append((function.group(1), function.start(), end))
        for invocation in CASES.finditer(masked):
            end = _close(masked, invocation.end() - 1) - 1
            head = masked[invocation.end() : masked.index(";", invocation.end())]
            # async_cases! puts its cases in the module it names first.
            module = head.split(",")[0].strip() + "::" if "," in head else ""
            i = invocation.end() + len(head) + 1
            while (case := CASE.match(masked, i, end)) is not None:
                close = _close(masked, case.end() - 1)
                found.append((module + case.group(1), case.start(1), close))
                i = masked.index(";", close) + 1
        for name, start, end in found:
            key = f"{relative}::{name}"
            if key in tests:
                raise ValueError(f"{key}: two Rust tests have this name")
            tests[key] = _hash(text[start:end])
    return tests


def read_table(root: Path) -> list[list[str]]:
    lines = (root / TABLE).read_text(encoding="utf-8").splitlines()
    if not lines or lines[0].split("\t") != HEADER:
        raise ValueError(f"{TABLE}: the first line must be {'\t'.join(HEADER)}")
    return [line.split("\t") for line in lines[1:]]


def write_table(root: Path, rows: list[list[str]]) -> None:
    rows = sorted(rows, key=lambda row: row[0])
    text = "".join("\t".join(row) + "\n" for row in [HEADER, *rows])
    (root / TABLE).write_text(text, encoding="utf-8")


def _go_tests(root: Path, package: str) -> set[str]:
    names: set[str] = set()
    for path in (root / package).glob("*_test.go"):
        names |= set(re.findall(r"(?m)^func (Test\w*)\(", path.read_text("utf-8")))
    return names


def problems(root: Path) -> list[str]:
    tests = rust_tests(root)
    rows = read_table(root)
    found: list[str] = []
    names = [row[0] for row in rows]
    if names != sorted(names):
        found.append(f"{TABLE}: rows are not in the order of their rust column")
    seen: set[str] = set()
    filled_files: set[str] = set()
    for row in rows:
        if len(row) != len(HEADER):
            found.append(f"{row[0]}: a row has {len(HEADER)} tab-separated columns")
            continue
        rust, go, note, digest = row
        if rust in seen:
            found.append(f"{rust}: listed twice")
        seen.add(rust)
        if rust not in tests:
            found.append(f"{rust}: no such Rust test (run `update`)")
            continue
        pending = PENDING.match(note)
        if pending and not go:
            if digest:
                found.append(f"{rust}: a pending row keeps no rust_hash")
            continue
        filled_files.add(rust.split("::")[0])
        if go:
            reference = GO_REF.match(go)
            if reference is None:
                found.append(f"{rust}: go is not go/<package>.TestName: {go}")
            elif reference.group(2) not in _go_tests(root, reference.group(1)):
                found.append(
                    f"{rust}: {reference.group(1)} has no func {reference.group(2)}"
                )
        elif not note:
            found.append(f"{rust}: a row without a Go test needs a note")
        if digest != tests[rust]:
            found.append(
                f"{rust}: the Rust test changed since it was ported; carry the "
                "change to Go, then run `rehash`"
            )
    for row in rows:
        if len(row) == len(HEADER) and row[0].split("::")[0] in filled_files:
            pending = PENDING.match(row[2])
            if pending and not row[1] and pending.group(1) is None:
                found.append(
                    f"{row[0]}: a pending row in a ported file names its ticket "
                    "(pending #N), or the test is ported"
                )
    for missing in sorted(set(tests) - seen):
        found.append(f"{missing}: no row (run `update`)")
    return found


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("command", choices=["check", "update", "rehash"])
    parser.add_argument("rust", nargs="*")
    parser.add_argument(
        "--root", type=Path, default=Path(__file__).resolve().parents[1]
    )
    args = parser.parse_args(argv)
    if args.command == "check":
        found = problems(args.root)
        for problem in found:
            print(problem)
        return 1 if found else 0
    tests = rust_tests(args.root)
    rows = read_table(args.root) if (args.root / TABLE).exists() else []
    if args.command == "update":
        listed = {row[0] for row in rows}
        rows = [row for row in rows if row[0] in tests]
        rows += [[name, "", "pending", ""] for name in tests if name not in listed]
    else:
        unknown = set(args.rust) - {row[0] for row in rows}
        if unknown:
            print(f"not in {TABLE}: {', '.join(sorted(unknown))}", file=sys.stderr)
            return 1
        for row in rows:
            if row[0] in args.rust:
                row[3] = tests[row[0]]
    write_table(args.root, rows)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
