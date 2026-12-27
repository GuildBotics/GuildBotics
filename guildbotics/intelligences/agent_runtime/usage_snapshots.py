"""Account usage snapshots of native AI CLI tools, read from what each tool
reports: rate-limit windows and available resets.

Pure parsing, shared by the usage probes (:mod:`.usage`) on the host and the
Codex adapter's pre-turn rate-limit check inside the command's environment,
so both interpret the provider schema identically.
"""

from __future__ import annotations

import math
from dataclasses import dataclass, field
from datetime import UTC, datetime
from typing import Any, Literal

LIMIT_REACHED_PERCENT = 100.0


@dataclass(frozen=True)
class CliAgentUsageWindow:
    """One rate-limit window (e.g. the 5-hour or weekly budget).

    ``label`` is a human-readable qualifier beyond the window duration (e.g. a
    per-model budget's model name).
    """

    window: str
    used_percent: float
    resets_at: str = ""
    window_minutes: int | None = None
    label: str = ""


@dataclass(frozen=True)
class RateLimitResetCredit:
    """One available reset, with its presentation fields."""

    id: str
    reset_type: Literal["codex_rate_limits", "unknown"]
    title: str | None
    expires_at: str | None


@dataclass(frozen=True)
class RateLimitResetCredits:
    """The provider's total and whichever individual credits it returned."""

    available_count: int
    credits: list[RateLimitResetCredit]


@dataclass(frozen=True)
class CliAgentUsageSnapshot:
    """Current account usage of one AI CLI tool."""

    agent: str
    windows: list[CliAgentUsageWindow] = field(default_factory=list)
    limit_reached: bool = False
    checked_at: str = ""
    reset_credits: RateLimitResetCredits | None = None


_CODEX_MAIN_LIMIT_ID = "codex"


def parse_codex_rate_limits(result: Any) -> CliAgentUsageSnapshot:
    """Build a usage snapshot from an ``account/rateLimits/read`` result."""
    data = result if isinstance(result, dict) else {}
    buckets = data.get("rateLimitsByLimitId", data.get("rate_limits_by_limit_id"))
    candidates: list[tuple[Any, Any]] = (
        list(buckets.items()) if isinstance(buckets, dict) else []
    )
    rate_limits = data.get("rateLimits", data.get("rate_limits"))
    if not candidates and isinstance(rate_limits, dict):
        candidates = [(_CODEX_MAIN_LIMIT_ID, rate_limits)]
    main_windows: list[CliAgentUsageWindow] = []
    extra_windows: list[CliAgentUsageWindow] = []
    limit_reached = False
    for bucket_key, candidate in candidates:
        if not isinstance(candidate, dict):
            continue
        limit_reached = limit_reached or bool(
            candidate.get(
                "rateLimitReachedType", candidate.get("rate_limit_reached_type")
            )
        )
        label = _codex_bucket_label(bucket_key, candidate)
        # Main 5h/1w windows lead; extras may arrive first in the payload.
        bucket_windows = extra_windows if label else main_windows
        for name in ("primary", "secondary"):
            window = _parse_window(name, candidate.get(name), label)
            if window is None:
                continue
            bucket_windows.append(window)
            limit_reached = limit_reached or (
                window.used_percent >= LIMIT_REACHED_PERCENT
            )
    return CliAgentUsageSnapshot(
        agent="codex",
        windows=main_windows + extra_windows,
        limit_reached=limit_reached,
        checked_at=datetime.now(UTC).isoformat(),
        reset_credits=_parse_reset_credits(data.get("rateLimitResetCredits")),
    )


def _parse_reset_credits(raw: Any) -> RateLimitResetCredits | None:
    if not isinstance(raw, dict):
        return None
    count = raw.get("availableCount")
    if type(count) is not int or count <= 0:
        return None
    entries = raw.get("credits")
    credits = []
    if isinstance(entries, list):
        for entry in entries:
            credit = _parse_reset_credit(entry)
            if credit is not None:
                credits.append(credit)
    credits.sort(
        key=lambda credit: (credit.expires_at is None, credit.expires_at or "")
    )
    return RateLimitResetCredits(count, credits)


def _parse_reset_credit(raw: Any) -> RateLimitResetCredit | None:
    if not isinstance(raw, dict) or raw.get("status") != "available":
        return None
    credit_id = raw.get("id")
    if not isinstance(credit_id, str) or not credit_id:
        return None
    expiry = raw.get("expiresAt")
    expires_at = None
    if expiry is not None:
        if type(expiry) is not int:
            return None
        try:
            expires_at = datetime.fromtimestamp(expiry, UTC).isoformat()
        except OverflowError, OSError, ValueError:
            return None
    title = raw.get("title")
    return RateLimitResetCredit(
        id=credit_id,
        reset_type="codex_rate_limits"
        if raw.get("resetType") == "codexRateLimits"
        else "unknown",
        title=(title.strip() or None) if isinstance(title, str) else None,
        expires_at=expires_at,
    )


def _codex_bucket_label(bucket_key: Any, candidate: dict[str, Any]) -> str:
    """Qualify extra Codex buckets so equal-duration windows stay distinct.

    The main ``codex`` bucket keeps an empty label so its 5h/1w meters stay
    unchanged. Extra buckets prefer ``limitName`` (e.g. ``gpt-reserve``) and
    fall back to ``limitId``.
    """
    limit_id = candidate.get("limitId", candidate.get("limit_id"))
    if not isinstance(limit_id, str) or not limit_id:
        limit_id = bucket_key if isinstance(bucket_key, str) else ""
    if limit_id == _CODEX_MAIN_LIMIT_ID:
        return ""
    limit_name = candidate.get("limitName", candidate.get("limit_name"))
    if isinstance(limit_name, str) and limit_name:
        return limit_name
    return limit_id


def _parse_window(name: str, raw: Any, label: str = "") -> CliAgentUsageWindow | None:
    if not isinstance(raw, dict):
        return None
    value = raw.get("usedPercent", raw.get("used_percent"))
    if value is None:
        return None
    try:
        used_percent = float(value)
    except TypeError, ValueError:
        return None
    return CliAgentUsageWindow(
        window=name,
        used_percent=used_percent,
        resets_at=_parse_reset(raw.get("resetsAt", raw.get("resets_at"))),
        window_minutes=_parse_minutes(_first_present(raw, _WINDOW_MINUTES_KEYS)),
        label=label,
    )


# Codex has renamed this field across app-server versions.
_WINDOW_MINUTES_KEYS = (
    "windowDurationMins",
    "window_duration_mins",
    "windowMinutes",
    "window_minutes",
)


def _first_present(raw: dict[str, Any], keys: tuple[str, ...]) -> Any:
    for key in keys:
        if key in raw:
            return raw[key]
    return None


def _parse_reset(raw: Any) -> str:
    """Normalize a reset timestamp to ISO, dropping anything unparseable.

    Only valid epoch seconds or ISO timestamps survive; other values become
    "" so downstream date parsing never sees garbage.
    """
    try:
        epoch = int(raw or 0)
    except TypeError, ValueError:
        if not isinstance(raw, str):
            return ""
        try:
            return datetime.fromisoformat(raw).isoformat()
        except ValueError:
            return ""
    if epoch <= 0:
        return ""
    return datetime.fromtimestamp(epoch, UTC).isoformat()


def _parse_minutes(raw: Any) -> int | None:
    try:
        minutes = int(raw)
    except TypeError, ValueError:
        return None
    return minutes if minutes > 0 else None


def parse_grok_billing(billing: Any, subscription: Any) -> CliAgentUsageSnapshot:
    """Build a usage snapshot from Grok's billing and subscription results.

    Grok reports the subscription quota as ``creditUsagePercent``. Accounts
    with unified weekly billing omit that field while the new period is at 0%.
    That one authenticated, ungated shape becomes an explicit 0%; other absent
    or invalid percentages produce no subscription window. When subscription
    usage is available, a configured on-demand credit budget yields a separate
    percent. An active account gate marks the limit as reached.
    """
    config = _as_dict(_as_dict(billing).get("config"))
    period = _as_dict(config.get("currentPeriod"))
    subscription_data = _as_dict(subscription)
    gate = _as_dict(subscription_data.get("meta")).get("gate")
    windows: list[CliAgentUsageWindow] = []
    subscription_percent = _optional_decimal_val(config.get("creditUsagePercent"))
    resets_at = _parse_reset(period.get("end"))
    period_minutes = _minutes_between(_parse_reset(period.get("start")), resets_at)
    if (
        "creditUsagePercent" not in config
        and subscription_data.get("authenticated") is True
        and not gate
        and config.get("isUnifiedBillingUser") is True
        and period.get("type") == "USAGE_PERIOD_TYPE_WEEKLY"
        and period_minutes is not None
    ):
        subscription_percent = 0.0
    if subscription_percent is not None:
        windows.append(
            CliAgentUsageWindow(
                window="subscription",
                used_percent=subscription_percent,
                resets_at=resets_at,
                window_minutes=period_minutes,
            )
        )
        cap = _decimal_val(config.get("onDemandCap"))
        if cap > 0:
            used = _decimal_val(config.get("onDemandUsed"))
            windows.append(
                CliAgentUsageWindow(
                    window="on_demand", used_percent=round(used / cap * 100.0, 1)
                )
            )
    limit_reached = bool(gate) or any(
        window.used_percent >= LIMIT_REACHED_PERCENT for window in windows
    )
    return CliAgentUsageSnapshot(
        agent="grok",
        windows=windows,
        limit_reached=limit_reached,
        checked_at=datetime.now(UTC).isoformat(),
    )


def _as_dict(raw: Any) -> dict[str, Any]:
    return raw if isinstance(raw, dict) else {}


def _optional_decimal_val(raw: Any) -> float | None:
    if isinstance(raw, dict):
        raw = raw.get("val")
    if isinstance(raw, bool):
        return None
    try:
        value = float(raw)
    except TypeError, ValueError:
        return None
    return value if math.isfinite(value) and value >= 0 else None


def _decimal_val(raw: Any) -> float:
    return _optional_decimal_val(raw) or 0.0


def _minutes_between(start_iso: str, end_iso: str) -> int | None:
    if not start_iso or not end_iso:
        return None
    delta = datetime.fromisoformat(end_iso) - datetime.fromisoformat(start_iso)
    minutes = int(delta.total_seconds() // 60)
    return minutes if minutes > 0 else None
