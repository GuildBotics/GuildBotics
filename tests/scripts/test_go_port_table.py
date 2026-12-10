"""The Rust-to-Go test table: what `check` refuses and what `update` writes."""

from __future__ import annotations

import subprocess
import sys
from pathlib import Path

import pytest

pytestmark = pytest.mark.repo_policy

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts/go-port-table.py"
HEADER = "rust\tgo\tnote\trust_hash\n"

LIB = r"""
// #[test] fn commented_out() {}
const TEXT: &str = "#[test] fn in_a_string() {";
const RAW: &str = r#"}"# ;
fn brace() -> char { '{' }
fn lifetime<'a>(value: &'a str) -> &'a str { value }

#[test]
fn first() {
    assert_eq!(1, 1); // a note
}

#[cfg(test)]
mod tests {
    macro_rules! cases {
        ($helper:ident; $($case:ident($($arg:expr),*);)*) => {
            $(#[tokio::test]
            async fn $case() { super::$helper($($arg),*).await; })*
        };
    }
    macro_rules! async_cases {
        ($module:ident, $helper:ident; $($case:ident($($arg:expr),*);)*) => {
            mod $module { $(#[tokio::test] async fn $case() {})* }
        };
    }
    #[tokio::test(flavor = "multi_thread")]
    async fn second() {}
    cases! { helper; plain("a;b"); other(f(1, 2)); }
    async_cases! { grouped, helper; plain(); }
}
"""


def run(root: Path, *args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(SCRIPT), *args, "--root", str(root)],
        capture_output=True,
        text=True,
        check=False,
    )


def table(root: Path) -> list[list[str]]:
    lines = (root / "go/port/rust-tests.tsv").read_text().splitlines()
    return [line.split("\t") for line in lines[1:]]


def write(root: Path, rows: list[list[str]]) -> None:
    text = HEADER + "".join("\t".join(row) + "\n" for row in rows)
    (root / "go/port/rust-tests.tsv").write_text(text)


@pytest.fixture
def repo(tmp_path: Path) -> Path:
    (tmp_path / "crates/demo/src").mkdir(parents=True)
    (tmp_path / "crates/demo/src/lib.rs").write_text(LIB)
    (tmp_path / "go/port").mkdir(parents=True)
    (tmp_path / "go/internal/demo").mkdir(parents=True)
    (tmp_path / "go/internal/demo/demo_test.go").write_text(
        "package demo\n\nfunc TestFirst(t *testing.T) {}\n"
    )
    assert run(tmp_path, "update").returncode == 0
    return tmp_path


def assign_pending(root: Path) -> None:
    """Name a ticket in every pending row, as a partly ported file needs."""
    rows = table(root)
    for row in rows:
        row[2] = row[2].replace("pending", "pending #643")
    write(root, rows)


def fill(root: Path, rust: str, go: str = "", note: str = "") -> None:
    rows = table(root)
    for row in rows:
        if row[0] == rust:
            row[1], row[2] = go, note
    write(root, rows)
    assert run(root, "rehash", rust).returncode == 0


def test_the_repository_table_lists_every_rust_test() -> None:
    result = run(ROOT, "check")
    assert result.returncode == 0, result.stdout


def test_update_lists_tests_and_generated_cases_but_not_text_or_macros(
    repo: Path,
) -> None:
    assert table(repo) == [
        ["demo/src/lib.rs::first", "", "pending", ""],
        ["demo/src/lib.rs::grouped::plain", "", "pending", ""],
        ["demo/src/lib.rs::other", "", "pending", ""],
        ["demo/src/lib.rs::plain", "", "pending", ""],
        ["demo/src/lib.rs::second", "", "pending", ""],
    ]
    assert run(repo, "check").returncode == 0


def test_a_new_rust_test_needs_a_row_and_a_removed_one_loses_it(repo: Path) -> None:
    source = repo / "crates/demo/src/lib.rs"
    source.write_text(
        source.read_text().replace("fn first()", "fn renamed()"),
    )
    result = run(repo, "check")
    assert result.returncode == 1
    assert result.stdout.splitlines() == [
        "demo/src/lib.rs::first: no such Rust test (run `update`)",
        "demo/src/lib.rs::renamed: no row (run `update`)",
    ]
    assert run(repo, "update").returncode == 0
    assert run(repo, "check").returncode == 0


def test_a_ported_rust_test_that_changes_fails_until_it_is_rehashed(repo: Path) -> None:
    assign_pending(repo)
    fill(repo, "demo/src/lib.rs::first", go="go/internal/demo.TestFirst")
    source = repo / "crates/demo/src/lib.rs"
    reformatted = source.read_text().replace(
        "assert_eq!(1, 1); // a note", "assert_eq!( 1,\n 1 ); // reworded"
    )
    source.write_text(reformatted)
    assert run(repo, "check").returncode == 0

    source.write_text(reformatted.replace("assert_eq!( 1,", "assert_eq!( 2,"))
    result = run(repo, "check")
    assert result.returncode == 1
    assert result.stdout == (
        "demo/src/lib.rs::first: the Rust test changed since it was ported; "
        "carry the change to Go, then run `rehash`\n"
    )
    assert run(repo, "rehash", "demo/src/lib.rs::first").returncode == 0
    assert run(repo, "check").returncode == 0


def test_a_go_reference_names_an_existing_test_function(repo: Path) -> None:
    assign_pending(repo)
    fill(repo, "demo/src/lib.rs::first", go="go/internal/demo.TestMissing/sub")
    result = run(repo, "check")
    assert (
        result.stdout
        == "demo/src/lib.rs::first: go/internal/demo has no func TestMissing\n"
    )

    fill(repo, "demo/src/lib.rs::first", go="go/internal/demo.TestFirst/sub")
    assert run(repo, "check").returncode == 0


def test_a_row_without_a_go_test_keeps_a_reason(repo: Path) -> None:
    fill(repo, "demo/src/lib.rs::second", note="")
    assert run(repo, "check").stdout.startswith(
        "demo/src/lib.rs::second: a row without a Go test needs a note\n"
    )
    fill(repo, "demo/src/lib.rs::second", note="covered by the entry test of first")
    assert "second" not in run(repo, "check").stdout


def test_a_pending_row_in_a_ported_file_names_its_ticket(repo: Path) -> None:
    fill(repo, "demo/src/lib.rs::first", go="go/internal/demo.TestFirst")
    result = run(repo, "check")
    assert result.returncode == 1
    assert result.stdout.splitlines() == [
        f"demo/src/lib.rs::{name}: a pending row in a ported file names its "
        "ticket (pending #N), or the test is ported"
        for name in ["grouped::plain", "other", "plain", "second"]
    ]
    assign_pending(repo)
    assert run(repo, "check").returncode == 0
