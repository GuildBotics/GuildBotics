"""Read the official CLI panel inside a running Claude Code microVM."""

import contextlib
import json
import re
import subprocess
from datetime import UTC, datetime, timedelta
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

from guildbotics.guest.claude_login import READY, _check

# Only known budget names may cross the VM boundary.
_FULL = 100
_WINDOWS = {
    "Current session": "session",
    "Current week (all models)": "week",
    **{f"Current week ({name})": name for name in ("Sonnet", "Opus", "Haiku", "Fable")},
}
_RESET = re.compile(
    r"resets ([A-Za-z]+) (\d{1,2})(?:, (\d{4}))?(?:,| at) (\d{1,2})(?::(\d{2}))?(am|pm) \(([^)]+)\)"
)


def _reset(field: str, now: datetime) -> str:
    match = _RESET.fullmatch(field)
    if not match:
        raise ValueError
    month, day, explicit_year, hour, minute, half, zone = match.groups()
    tz = UTC if zone == "UTC" else ZoneInfo(zone)
    years = (
        (int(explicit_year),) if explicit_year else range(now.year - 1, now.year + 2)
    )
    for year in years:
        try:
            reset = datetime.strptime(
                f"{year} {month[:3]} {day} {hour}:{minute or '00'}{half}",
                "%Y %b %d %I:%M%p",
            ).replace(tzinfo=tz)
        except ValueError:
            continue
        if now < reset <= now + timedelta(days=8):
            return reset.astimezone(UTC).isoformat()
    raise ValueError


def _read(contract: str) -> dict[str, object] | None:
    if _check(contract) != READY:
        return None
    result = subprocess.run(
        [
            "claude",
            "--setting-sources",
            "user",
            "-p",
            "/usage",
            "--output-format",
            "json",
            "--no-session-persistence",
        ],
        stdin=subprocess.DEVNULL,
        capture_output=True,
        timeout=30,
        check=True,
    )
    panel = json.loads(result.stdout)
    if (
        not isinstance(panel, dict)
        or panel.get("is_error") is not False
        or not isinstance(panel.get("result"), str)
    ):
        return None
    now = datetime.now(UTC)
    windows: dict[str, dict[str, object]] = {}
    for line in panel["result"].splitlines():
        header, *fields = line.split("·")
        name, _, value = header.strip().partition(": ")
        if name not in _WINDOWS:
            continue
        percent = re.fullmatch(r"(\d+(?:\.\d+)?)% used", value)
        if not percent or float(percent[1]) > _FULL:
            continue
        window = _WINDOWS[name]
        row: dict[str, object] = {"window": window, "used_percent": float(percent[1])}
        for field in fields:
            if field.strip().startswith("resets "):
                with contextlib.suppress(
                    ValueError, ZoneInfoNotFoundError, OSError, OverflowError
                ):
                    row["resets_at"] = _reset(field.strip(), now)
                break
        windows[window] = row
    return (
        {"windows": list(windows.values()), "checked_at": now.isoformat()}
        if windows
        else None
    )


def main(contract: str) -> None:
    """Never emit the command output or exception, even on a failed probe."""
    try:
        reading = _read(contract)
    except (
        OSError,
        subprocess.SubprocessError,
        ValueError,
        ZoneInfoNotFoundError,
        RecursionError,
        OverflowError,
    ):
        reading = None
    print(json.dumps(reading))


if __name__ == "__main__":
    import sys

    main(sys.argv[1])
