#!/usr/bin/env python3
"""Report dependencies that have a newer release into a single tracking issue.

Dependencies with a known vulnerability are raised to a fixed release by the
scheduled dependency update (.agents/skills/update-dependencies), which reads
the open Dependabot alerts on every run. That update touches only the AI CLI
tools, Node.js and the alerted packages, so this script covers the rest:
packages that are merely behind, across the two lockfiles in this repository.
It deliberately reports instead of opening update PRs, because a bare version
bump without the accompanying test and behaviour fixes is not a reviewable
change.

Issue lifecycle and marker handling live in tracking_issue.py.
"""

from __future__ import annotations

import json
import re
import subprocess
import sys
from collections.abc import Sequence
from datetime import UTC, datetime
from pathlib import Path
from typing import NamedTuple

import tracking_issue

MARKER_PREFIX = "<!-- outdated-dependency-digest"
ISSUE_TITLE = "更新可能な依存の一覧"
WORKFLOW_PATH = ".github/workflows/outdated-dependency-digest.yml"
CLOSE_COMMENT = "更新可能な依存が無くなったため、この issue をクローズします。"

# Display label and lockfile for each ecosystem, in the order they are reported.
ECOSYSTEMS = (
    ("pip", "Python", "uv.lock"),
    ("npm", "frontend", "package-lock.json"),
)

# A tree line names the package first; the annotations that follow it (`latest`,
# `extra`, ...) are matched separately so their order does not matter.
UV_LINE = re.compile(
    r"^[\s│├└─]*(?P<name>[A-Za-z0-9._-]+)(?:\[[^\]]*\])? v(?P<current>[^\s(]+)"
)
UV_LATEST = re.compile(r"\(latest: v(?P<latest>[^)]+)\)")


class Outdated(NamedTuple):
    """One dependency that has a newer release available."""

    ecosystem: str
    name: str
    current: str
    latest: str

    @property
    def item_id(self) -> str:
        """Return the stable id used to detect newly outdated dependencies."""
        return f"{self.ecosystem}:{self.name}"


def parse_uv_tree(text: str) -> list[Outdated]:
    """Parse `uv tree --outdated` output into the packages behind their latest."""
    found = []
    for line in text.splitlines():
        latest = UV_LATEST.search(line)
        package = UV_LINE.match(line)
        if latest is not None and package is not None:
            found.append(
                Outdated(
                    "pip",
                    package["name"],
                    package["current"],
                    latest["latest"],
                )
            )
    return found


def parse_npm_outdated(payload: str) -> list[Outdated]:
    """Parse `npm outdated --workspaces --json` output, skipping entries with no installed version.

    An entry without ``current`` means the package is not installed, which makes
    the comparison meaningless; the workflow runs `npm ci` first so that the
    installed versions are real.
    """
    entries = json.loads(payload) if payload.strip() else {}
    found = set()
    for name, value in entries.items():
        # npm emits an array when multiple workspaces declare the package.
        for info in value if isinstance(value, list) else [value]:
            current, latest = info.get("current"), info.get("latest")
            if current and latest and current != latest:
                found.add(Outdated("npm", name, current, latest))
    return sorted(found)


def render_body(items: Sequence[Outdated], generated_at: datetime) -> str:
    """Render the tracking issue body for the given outdated dependencies."""
    by_ecosystem = {
        ecosystem: sorted(
            (item for item in items if item.ecosystem == ecosystem),
            key=lambda item: item.name.lower(),
        )
        for ecosystem, _, _ in ECOSYSTEMS
    }
    counts = " / ".join(
        f"{label} {len(by_ecosystem[ecosystem])}" for ecosystem, label, _ in ECOSYSTEMS
    )

    lines = [
        "更新可能な依存の一覧です。脆弱性を伴うものは、依存の定期更新が修正版まで",
        "上げます。ここでは更新 PR は作らず、対応するかどうかの判断材料だけを並べます。",
        "",
        f"**更新可能 {len(items)} 件** — {counts}",
    ]

    for ecosystem, label, lockfile in ECOSYSTEMS:
        found = by_ecosystem[ecosystem]
        if not found:
            continue
        lines += [
            "",
            f"### {label} (`{lockfile}`)",
            "",
            "| Package | 現在 | 最新 |",
            "| --- | --- | --- |",
        ]
        lines += [
            f"| `{item.name}` | `{item.current}` | `{item.latest}` |" for item in found
        ]

    lines += [
        "",
        "<details><summary>検出方法と既知の制限</summary>",
        "",
        "- Python: `uv tree --outdated --depth 1` — 直接依存のみ。推移的依存は対象外",
        "- frontend: `npm outdated --workspaces --json` — `npm ci` 後に実行",
        "",
        "</details>",
        "",
        "---",
        f"最終更新: {generated_at.strftime('%Y-%m-%d %H:%M:%S UTC')} ・ "
        f"生成元: `{WORKFLOW_PATH}`",
        "更新可能な依存が無くなると、この issue は次回実行時に自動でクローズされます。",
    ]
    return "\n".join(lines) + "\n"


def render_new_outdated_comment(items: Sequence[Outdated], new_ids: set[str]) -> str:
    """Render the comment posted when dependencies fall behind for the first time."""
    added = sorted(
        (item for item in items if item.item_id in new_ids),
        key=lambda item: (item.ecosystem, item.name.lower()),
    )
    lines = [f"新たに更新可能となった依存が {len(added)} 件あります。", ""]
    lines += [
        f"- `{item.ecosystem}` / `{item.name}` — `{item.current}` → `{item.latest}`"
        for item in added
    ]
    lines += ["", "詳細は issue 本文の一覧を参照してください。"]
    return "\n".join(lines) + "\n"


def _run(args: Sequence[str], cwd: Path, check: bool = True) -> str:
    """Run a dependency tool and return its report on stdout.

    Args:
        args: Command and arguments to run.
        cwd: Directory to run the command in.
        check: Fail on a non-zero exit status.
    """
    result = subprocess.run(
        list(args), cwd=cwd, capture_output=True, text=True, check=check
    )
    return result.stdout


def collect(repo_root: Path) -> list[Outdated]:
    """Collect outdated dependencies from every lockfile in the repository."""
    return [
        *parse_uv_tree(_run(["uv", "tree", "--outdated", "--depth", "1"], repo_root)),
        # npm outdated exits non-zero precisely when it finds outdated packages.
        *parse_npm_outdated(
            _run(["npm", "outdated", "--workspaces", "--json"], repo_root, check=False)
        ),
    ]


def main() -> int:
    """Reconcile the tracking issue with the currently outdated dependencies."""
    parser = tracking_issue.common_parser(__doc__ or "")
    parser.add_argument(
        "--repo-root",
        type=Path,
        default=Path(__file__).resolve().parent.parent,
        help="Repository root holding the lockfiles (default: this checkout).",
    )
    args = parser.parse_args()
    if not args.repo:
        parser.error("--repo is required when $GITHUB_REPOSITORY is unset.")

    items = collect(args.repo_root)
    return tracking_issue.reconcile(
        args.repo,
        prefix=MARKER_PREFIX,
        title=ISSUE_TITLE,
        body=render_body(items, datetime.now(UTC)),
        item_ids=[item.item_id for item in items],
        close_comment=CLOSE_COMMENT,
        on_new_items=lambda new_ids: render_new_outdated_comment(items, new_ids),
        dry_run=args.dry_run,
    )


if __name__ == "__main__":
    sys.exit(main())
