"""Tests for the outdated dependency digest parsers and rendering.

The parser fixtures are verbatim output captured from uv 0.9.28 and npm 11.16.0
against this repository.
"""

from __future__ import annotations

import json

import outdated_dependency_digest as digest


UV_TREE_OUTPUT = """\
Resolved 126 packages in 22ms
guildbotics
├── agno v2.8.7
├── langcodes[data] v3.5.1
├── websockets v16.1.1 (latest: v17.0.1)
├── mypy v2.3.0 (extra: dev)
├── ruff v0.16.2 (extra: dev) (latest: v0.17.0)
└── pytest v9.1.1 (extra: test)
"""

NPM_OUTPUT = json.dumps(
    {
        "typescript": {
            "current": "5.9.3",
            "wanted": "5.9.3",
            "latest": "7.0.2",
            "dependent": "desktop",
        },
        "vite": {"current": "8.1.0", "wanted": "8.1.0", "latest": "8.1.0"},
        "react": {"wanted": "19.2.0", "latest": "19.3.0"},
    }
)


def test_parse_uv_tree_keeps_only_lines_annotated_with_a_latest_version() -> None:
    found = digest.parse_uv_tree(UV_TREE_OUTPUT)

    assert found == [
        digest.Outdated("pip", "websockets", "16.1.1", "17.0.1"),
        digest.Outdated("pip", "ruff", "0.16.2", "0.17.0"),
    ]


def test_parse_npm_outdated_skips_current_and_uninstalled_packages() -> None:
    found = digest.parse_npm_outdated(NPM_OUTPUT)

    assert found == [digest.Outdated("npm", "typescript", "5.9.3", "7.0.2")]


def test_parse_npm_outdated_accepts_the_empty_output_of_an_up_to_date_tree() -> None:
    assert digest.parse_npm_outdated("") == []
    assert digest.parse_npm_outdated("{}") == []
