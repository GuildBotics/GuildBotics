"""Write the copy of the CodeQL results that is uploaded to GitHub.

GitHub keeps only the first 1,000 steps of the data flows of one result, and
may cut a data flow. The copy has whole data flows within that limit instead:
the shortest ones, which are the most that fit, in their original order. When
even the shortest is too long, it is kept alone and GitHub cuts it, so that the
finding is still reported. Nothing else of a result changes.

The generated file stays as it is: the CodeQL paths record is made from it.
Any failure ends the job before the upload. The log is public, so it gets only
numbers.
"""

import json
import sys
from pathlib import Path
from typing import Any

LIMIT = 1000


def steps(flow: dict[str, Any]) -> int:
    return sum(len(thread["locations"]) for thread in flow["threadFlows"])


def fitting(flows: list[dict[str, Any]]) -> list[dict[str, Any]]:
    kept, total = set(), 0
    for at in sorted(range(len(flows)), key=lambda at: steps(flows[at])):
        total += steps(flows[at])
        if kept and total > LIMIT:
            break
        kept.add(at)
    return [flow for at, flow in enumerate(flows) if at in kept]


def main(generated: Path, upload: Path) -> None:
    [report] = generated.glob("*.sarif")
    sarif = json.loads(report.read_bytes())
    [run] = sarif["runs"]
    long = [
        result
        for result in run["results"]
        if sum(map(steps, result.get("codeFlows", []))) > LIMIT
    ]
    before = sum(len(result["codeFlows"]) for result in long)
    for result in long:
        result["codeFlows"] = fitting(result["codeFlows"])
    if long:
        # With the limit of the analysis, a reader without the record, as for a
        # pull request, would take the remaining data flows for all.
        run["properties"].pop("maxPaths")
    after = sum(len(result["codeFlows"]) for result in long)
    upload.mkdir()
    (upload / report.name).write_text(json.dumps(sarif), encoding="utf-8")
    print(
        f"{len(run['results'])} results, {len(long)} of them over {LIMIT} steps: "
        f"{after} of their {before} data flows are uploaded."
    )


if __name__ == "__main__":
    main(Path(sys.argv[1]), Path(sys.argv[2]))
