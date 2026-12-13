import json
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

import pytest

from guildbotics.intelligences.agent_runtime import usage_snapshots
from guildbotics.intelligences.agent_runtime.usage_snapshots import (
    parse_claude_usage,
    parse_codex_rate_limits,
    parse_grok_billing,
)

_CLAUDE_NOW = datetime(2026, 8, 7, 22, 0, 0, tzinfo=UTC)

_GROK_BILLING = {
    "config": {
        "currentPeriod": {
            "type": "USAGE_PERIOD_TYPE_WEEKLY",
            "start": "2026-08-07T07:37:18.756767+00:00",
            "end": "2026-08-14T07:37:18.756767+00:00",
        },
        "creditUsagePercent": 37.5,
        "onDemandCap": {"val": 0},
        "onDemandUsed": {"val": 0},
        "prepaidBalance": {"val": 0},
        "isUnifiedBillingUser": True,
        "billingPeriodStart": "2026-08-07T07:37:18.756767+00:00",
        "billingPeriodEnd": "2026-08-14T07:37:18.756767+00:00",
    },
    "subscription_tier": "SuperGrok Lite",
}

_GROK_ZERO_USAGE_FIXTURE = json.loads(
    (
        Path(__file__).parent
        / "fixtures"
        / "grok_billing_unified_weekly_zero_1_0_34.json"
    ).read_text(encoding="utf-8")
)


def test_parse_codex_rate_limits_reads_snake_case_flat_shape() -> None:
    snapshot = parse_codex_rate_limits(
        {"rate_limits": {"primary": {"used_percent": 100, "resets_at": 2_000_000_000}}}
    )

    assert snapshot.limit_reached
    assert snapshot.windows[0].used_percent == 100
    assert snapshot.windows[0].window_minutes is None


def test_parse_codex_rate_limits_orders_only_available_reset_credits() -> None:
    def credit(credit_id: str, expiry: int | None, **fields: str) -> dict[str, Any]:
        return {
            "id": credit_id,
            "resetType": "codexRateLimits",
            "status": "available",
            "expiresAt": expiry,
            **fields,
        }

    snapshot = parse_codex_rate_limits(
        {
            "rateLimits": {"primary": {"usedPercent": 99}},
            "rateLimitResetCredits": {
                "availableCount": 4,
                "credits": [
                    credit("no-expiry", None, resetType="unknown"),
                    credit("later", 2_000_500_000),
                    credit("early", 2_000_000_000, title="Plan credit"),
                    credit("redeeming", 1, status="redeeming"),
                    credit("redeemed", 2, status="redeemed"),
                    credit("invalid", 10**30),
                ],
            },
        }
    )

    assert not snapshot.limit_reached
    assert snapshot.windows[0].used_percent == 99
    resets = snapshot.reset_credits
    assert resets is not None
    assert resets.available_count == 4
    assert [entry.id for entry in resets.credits] == ["early", "later", "no-expiry"]
    early, later, no_expiry = resets.credits
    assert early.reset_type == "codex_rate_limits"
    assert early.title == "Plan credit"
    assert early.expires_at == "2033-05-18T03:33:20+00:00"
    assert later.title is None
    assert no_expiry.reset_type == "unknown"
    assert no_expiry.expires_at is None


def test_parse_codex_rate_limits_keeps_reset_count_without_credit_details() -> None:
    snapshot = parse_codex_rate_limits(
        {"rateLimitResetCredits": {"availableCount": 2, "credits": None}}
    )
    assert snapshot.reset_credits == usage_snapshots.RateLimitResetCredits(2, [])
    assert not snapshot.limit_reached


@pytest.mark.parametrize(
    "result",
    [
        {},
        {"rateLimitResetCredits": None},
        {"rateLimitResetCredits": {"availableCount": 0, "credits": []}},
    ],
)
def test_parse_codex_rate_limits_omits_unavailable_reset_credits(result: dict) -> None:
    assert parse_codex_rate_limits(result).reset_credits is None


def test_parse_codex_rate_limits_uses_limit_id_when_name_missing() -> None:
    snapshot = parse_codex_rate_limits(
        {
            "rateLimitsByLimitId": {
                "codex": {
                    "primary": {"usedPercent": 10, "windowDurationMins": 300},
                },
                "base_model_inference": {
                    "limitName": None,
                    "primary": {"usedPercent": 20, "windowDurationMins": 10_080},
                },
            }
        }
    )

    assert [window.label for window in snapshot.windows] == [
        "",
        "base_model_inference",
    ]


def test_parse_codex_rate_limits_honors_reached_type_flag() -> None:
    snapshot = parse_codex_rate_limits(
        {
            "rateLimitsByLimitId": {
                "codex": {
                    "rateLimitReachedType": "primary",
                    "primary": {"usedPercent": 55},
                }
            }
        }
    )

    assert snapshot.limit_reached


def test_parse_codex_rate_limits_drops_unparseable_reset_values() -> None:
    # Anything that is neither epoch seconds nor an ISO timestamp must not
    # leak to the UI as a bogus date string.
    bad = parse_codex_rate_limits(
        {"rate_limits": {"primary": {"used_percent": 10, "resets_at": "bad"}}}
    )
    assert bad.windows[0].resets_at == ""

    iso = parse_codex_rate_limits(
        {
            "rate_limits": {
                "primary": {
                    "used_percent": 10,
                    "resets_at": "2026-07-18T05:00:00+00:00",
                }
            }
        }
    )
    assert iso.windows[0].resets_at == "2026-07-18T05:00:00+00:00"


def test_parse_codex_rate_limits_tolerates_empty_and_malformed_input() -> None:
    for raw in ({}, {"rate_limits": {}}, {"rateLimitsByLimitId": {"x": "bad"}}, None):
        snapshot = parse_codex_rate_limits(raw)
        assert snapshot.windows == []
        assert not snapshot.limit_reached


@pytest.mark.parametrize(
    ("bucket", "windows"),
    [
        ({"primary": {"usedPercent": None}}, []),
        ({"primary": {"usedPercent": "high"}}, []),
        ({"primary": {"usedPercent": 5, "resetsAt": {"at": 1}}}, [("other", "")]),
        # A bucket that names itself the main one is unlabeled under any key.
        ({"limitId": "codex", "primary": {"usedPercent": 5}}, [("", "")]),
    ],
)
def test_parse_codex_rate_limits_reads_only_usable_windows(
    bucket: dict[str, Any], windows: list[tuple[str, str]]
) -> None:
    snapshot = parse_codex_rate_limits({"rateLimitsByLimitId": {"other": bucket}})
    assert [(w.label, w.resets_at) for w in snapshot.windows] == windows


def test_parse_codex_rate_limits_drops_reset_credits_without_id_or_epoch() -> None:
    snapshot = parse_codex_rate_limits(
        {
            "rateLimitResetCredits": {
                "availableCount": 2,
                "credits": [
                    {"status": "available", "expiresAt": 1},
                    {"id": "soon", "status": "available", "expiresAt": "soon"},
                ],
            }
        }
    )
    assert snapshot.reset_credits == usage_snapshots.RateLimitResetCredits(2, [])


def test_parse_grok_billing_reads_subscription_window() -> None:
    snapshot = parse_grok_billing(
        _GROK_BILLING, {"authenticated": True, "meta": {"gate": None}}
    )

    assert snapshot.agent == "grok"
    assert not snapshot.limit_reached
    assert len(snapshot.windows) == 1
    window = snapshot.windows[0]
    assert window.window == "subscription"
    assert window.used_percent == 37.5
    assert window.resets_at == "2026-08-14T07:37:18.756767+00:00"
    assert window.window_minutes == 10_080
    assert snapshot.checked_at


@pytest.mark.parametrize("gate", [None, "", {}])
def test_parse_grok_billing_normalizes_omitted_unified_weekly_zero(gate: Any) -> None:
    subscription = {
        **_GROK_ZERO_USAGE_FIXTURE["subscription"],
        "meta": {"gate": gate},
    }
    snapshot = parse_grok_billing(
        _GROK_ZERO_USAGE_FIXTURE["billing"],
        subscription,
    )

    assert not snapshot.limit_reached
    assert len(snapshot.windows) == 1
    window = snapshot.windows[0]
    assert window.window == "subscription"
    assert window.used_percent == 0
    assert window.resets_at == "2026-09-25T07:37:18.756767+00:00"
    assert window.window_minutes == 10_080


@pytest.mark.parametrize(
    ("section", "key", "value"),
    [
        ("subscription", "authenticated", False),
        ("subscription", "authenticated", None),
        ("subscription_meta", "gate", {"reason": "usage_limit"}),
        ("config", "isUnifiedBillingUser", False),
        ("config", "isUnifiedBillingUser", None),
        ("period", "type", "USAGE_PERIOD_TYPE_MONTHLY"),
        ("period", "start", None),
        ("period", "start", "bad"),
        ("period", "end", None),
        ("period", "end", "bad"),
        ("period", "end", "2026-09-18T07:37:18.756767+00:00"),
    ],
)
def test_parse_grok_billing_does_not_infer_zero_without_all_evidence(
    section: str, key: str, value: Any
) -> None:
    billing = json.loads(json.dumps(_GROK_ZERO_USAGE_FIXTURE["billing"]))
    subscription = json.loads(json.dumps(_GROK_ZERO_USAGE_FIXTURE["subscription"]))
    target = {
        "subscription": subscription,
        "subscription_meta": subscription["meta"],
        "config": billing["config"],
        "period": billing["config"]["currentPeriod"],
    }[section]
    if value is None:
        target.pop(key)
    else:
        target[key] = value

    snapshot = parse_grok_billing(billing, subscription)

    assert snapshot.windows == []
    assert snapshot.limit_reached is (section == "subscription_meta")


@pytest.mark.parametrize(
    ("used_percent", "limit_reached"),
    [(0, False), (100, True), (125.5, True)],
)
def test_parse_grok_billing_accepts_subscription_percent_boundaries(
    used_percent: float, limit_reached: bool
) -> None:
    billing = {
        "config": {
            **_GROK_BILLING["config"],
            "creditUsagePercent": used_percent,
        }
    }

    snapshot = parse_grok_billing(billing, {})

    assert snapshot.windows[0].used_percent == used_percent
    assert snapshot.limit_reached is limit_reached


@pytest.mark.parametrize(
    "used_percent", [None, "bad", -1, True, float("nan"), float("inf")]
)
def test_parse_grok_billing_drops_explicit_null_or_invalid_subscription_percent(
    used_percent: Any,
) -> None:
    billing = {
        "config": {
            **_GROK_BILLING["config"],
            "creditUsagePercent": used_percent,
            "onDemandCap": {"val": 100},
            "onDemandUsed": {"val": 50},
        }
    }

    snapshot = parse_grok_billing(billing, _GROK_ZERO_USAGE_FIXTURE["subscription"])

    assert snapshot.windows == []
    assert not snapshot.limit_reached


def test_parse_grok_billing_preserves_gate_without_subscription_percent() -> None:
    snapshot = parse_grok_billing(
        {"config": {"currentPeriod": _GROK_BILLING["config"]["currentPeriod"]}},
        {"authenticated": True, "meta": {"gate": {"reason": "usage_limit"}}},
    )

    assert snapshot.windows == []
    assert snapshot.limit_reached


def test_parse_grok_billing_keeps_percent_without_period() -> None:
    snapshot = parse_grok_billing({"config": {"creditUsagePercent": 12.5}}, {})

    assert len(snapshot.windows) == 1
    assert snapshot.windows[0].used_percent == 12.5
    assert snapshot.windows[0].resets_at == ""
    assert snapshot.windows[0].window_minutes is None


def test_parse_grok_billing_reports_on_demand_credit_percent() -> None:
    billing = {
        "config": {
            **_GROK_BILLING["config"],
            "onDemandCap": {"val": 200},
            "onDemandUsed": {"val": 51},
        }
    }
    snapshot = parse_grok_billing(billing, {})

    on_demand = snapshot.windows[1]
    assert on_demand.window == "on_demand"
    assert on_demand.used_percent == 25.5
    assert not snapshot.limit_reached


def test_parse_grok_billing_marks_limit_on_gate_or_exhausted_credits() -> None:
    gated = parse_grok_billing(
        _GROK_BILLING,
        {"authenticated": True, "meta": {"gate": {"reason": "usage_limit"}}},
    )
    assert gated.limit_reached

    exhausted = parse_grok_billing(
        {
            "config": {
                **_GROK_BILLING["config"],
                "onDemandCap": {"val": 100},
                "onDemandUsed": {"val": 100},
            }
        },
        {},
    )
    assert exhausted.limit_reached


def test_parse_grok_billing_tolerates_empty_and_malformed_input() -> None:
    for billing, subscription in ((None, None), ({}, {}), ({"config": "bad"}, "bad")):
        snapshot = parse_grok_billing(billing, subscription)
        assert snapshot.windows == []
        assert not snapshot.limit_reached


@pytest.mark.parametrize(
    ("reset", "resets_at"),
    [
        ("Aug 8, 3pm (UTC)", "2026-08-08T15:00:00+00:00"),
        ("August 8, 11:10am (Asia/Tokyo)", "2026-08-08T11:10:00+09:00"),
        ("Dec 19, 10am (Asia/Tokyo)", "2026-12-19T10:00:00+09:00"),
        ("Dec 19 at 10am (Asia/Tokyo)", "2026-12-19T10:00:00+09:00"),
        ("Dec 13 at 10:50pm (Asia/Tokyo)", "2026-12-13T22:50:00+09:00"),
        # A missing timezone or an unknown one makes the instant ambiguous,
        # and a malformed phrase must not survive as a bogus timestamp.
        ("Aug 8, 11:10am", ""),
        ("Aug 8, 11:10am (Mars/Olympus)", ""),
        ("Foo 8, 10am (UTC)", ""),
        ("Feb 30, 10am (UTC)", ""),
        ("tomorrow", ""),
    ],
)
def test_parse_claude_usage_reads_only_unambiguous_reset_times(
    reset: str, resets_at: str
) -> None:
    snapshot = parse_claude_usage(
        f"Current session: 10% used · resets {reset}", now=_CLAUDE_NOW
    )
    assert snapshot.windows[0].resets_at == resets_at
    assert snapshot.windows[0].used_percent == 10.0


def test_parse_claude_usage_rolls_reset_into_next_year() -> None:
    snapshot = parse_claude_usage(
        "Current week (all models): 12% used · resets Jan 2, 12am (UTC)",
        now=datetime(2026, 12, 30, 12, 0, 0, tzinfo=UTC),
    )
    assert snapshot.windows[0].resets_at == "2027-01-02T00:00:00+00:00"


def test_parse_claude_usage_tolerates_empty_and_malformed_input() -> None:
    for raw in ("", "no usage here", None, {"unexpected": "shape"}):
        snapshot = parse_claude_usage(raw, now=_CLAUDE_NOW)
        assert snapshot.windows == []
        assert not snapshot.limit_reached
