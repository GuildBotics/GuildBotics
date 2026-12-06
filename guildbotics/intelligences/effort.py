"""Provider-neutral model effort labels and their resolution.

Effort is the single shared vocabulary for "how hard should the model think":
``low`` / ``default`` / ``high``. Translating a label into concrete provider
settings belongs to the layers that hold provider knowledge (model definition
YAML, AI CLI tool configuration, native adapters); this module only owns the
label vocabulary, its ordering, and the resolution order shared by every brain.

Resolution order (identical for every brain):

1. ``session_state["effort"]`` — the runtime channel. Both a CLI
   ``effort=<level>`` parameter and a workflow's automatic assessment arrive
   here, and the two are mutually exclusive.
2. the command frontmatter ``effort:``
3. unspecified

``default`` is not the same as unspecified: a runtime ``effort=default``
explicitly cancels a frontmatter ``effort: high``. Both request no effort
overlay. A native CLI session may continue, but whether its settings persist
depends on the adapter and provider.
"""

from __future__ import annotations

from dataclasses import dataclass
from logging import Logger
from typing import Any

LOW = "low"
DEFAULT = "default"
HIGH = "high"

#: Every effort label, ordered from least to most effort. These are the values a
#: *request* may carry (frontmatter, a runtime parameter, a workflow decision).
EFFORT_LEVELS: tuple[str, ...] = (LOW, DEFAULT, HIGH)

_EFFORT_RANK = {level: rank for rank, level in enumerate(EFFORT_LEVELS)}

#: The session_state key that carries a runtime effort request.
EFFORT_KEY = "effort"


class EffortError(ValueError):
    """An explicitly supplied effort value is not a known level."""


@dataclass(frozen=True, slots=True)
class ResolvedEffort:
    """The outcome of resolving an effort request.

    Attributes:
        requested: The value as supplied by the winning source, unchanged.
        resolved: The level actually adopted, or ``""`` when unspecified.
        source: Where the winning value came from (``runtime`` / ``frontmatter``
            / ``""`` when nothing was specified).
    """

    requested: str = ""
    resolved: str = ""
    source: str = ""

    @property
    def intervenes(self) -> bool:
        """Whether a provider setting overlay should be applied at all."""
        return self.resolved in {LOW, HIGH}


def normalize_effort(
    value: Any, *, strict: bool = True, logger: Logger | None = None
) -> str:
    """Normalize an effort value to a known level.

    Args:
        value: The raw value (typically from frontmatter, params, or storage).
        strict: When True an unknown non-empty value raises; when False it is
            downgraded to ``""`` with a warning. Persisted values are read with
            ``strict=False`` so a corrupted state file cannot block execution.
        logger: Optional logger used for the non-strict warning.

    Returns:
        One of :data:`EFFORT_LEVELS`, or ``""`` when unspecified.

    Raises:
        EffortError: When ``strict`` and the value is not a known level.
    """
    if value is None:
        return ""
    text = str(value).strip().lower()
    if not text:
        return ""
    if text in _EFFORT_RANK:
        return text
    if strict:
        raise EffortError(
            f"Unknown effort '{value}'. Expected one of: {', '.join(EFFORT_LEVELS)}."
        )
    if logger is not None:
        logger.warning("Ignoring unknown stored effort value: %r", value)
    return ""


def promote_effort(
    current: Any, candidate: Any, *, logger: Logger | None = None
) -> str:
    """Return the higher of two effort levels (never a demotion).

    String comparison must not be used here: lexicographically ``low`` sorts
    above ``high`` and ``default``, which would invert the intended ordering.
    """
    current_level = normalize_effort(current, strict=False, logger=logger)
    candidate_level = normalize_effort(candidate, strict=False, logger=logger)
    if not current_level:
        return candidate_level
    if not candidate_level:
        return current_level
    return max(current_level, candidate_level, key=lambda level: _EFFORT_RANK[level])


def resolve_effort(
    session_state: Any, frontmatter_effort: Any = "", *, logger: Logger | None = None
) -> ResolvedEffort:
    """Resolve the effort for one brain run.

    Args:
        session_state: The brain's ``session_state`` mapping, or anything else
            (ignored) when the caller has none.
        frontmatter_effort: The command frontmatter ``effort:`` value.
        logger: Optional logger for stored-value warnings.

    Returns:
        The resolved effort, distinguishing the requested value from the
        adopted level.
    """
    runtime_value = ""
    if isinstance(session_state, dict):
        runtime_value = str(session_state.get(EFFORT_KEY, "") or "")
    if runtime_value.strip():
        return ResolvedEffort(
            requested=runtime_value,
            resolved=normalize_effort(runtime_value, logger=logger),
            source="runtime",
        )
    frontmatter_value = str(frontmatter_effort or "")
    if frontmatter_value.strip():
        return ResolvedEffort(
            requested=frontmatter_value,
            resolved=normalize_effort(frontmatter_value, logger=logger),
            source="frontmatter",
        )
    return ResolvedEffort()


def effort_settings(
    overlay: dict[str, dict], resolved: ResolvedEffort, *, logger: Logger | None = None
) -> dict:
    """Look up the provider settings for a resolved effort level.

    A level with no mapping is never an error: providers differ in how far their
    mappings are filled in, and stopping a run over a missing overlay would be
    worse than running without it. An explicit request is warned about and
    recorded as ``unsupported`` in diagnostics.
    """
    if not resolved.intervenes:
        return {}
    settings = overlay.get(resolved.resolved)
    if settings:
        return dict(settings)
    if logger is not None:
        logger.warning(
            "No 'effort.%s' mapping is configured; continuing without intervention.",
            resolved.resolved,
        )
    return {}


def effort_diagnostics(
    resolved: ResolvedEffort, settings: dict, *, model: str = ""
) -> dict[str, Any]:
    """Build the safe diagnostics payload for an effort decision.

    Only an allowlist is recorded. Effective provider settings may sit next to
    API keys, headers, and client configuration, so values are never written —
    just the keys that were applied.
    """
    payload: dict[str, Any] = {
        "requested": resolved.requested,
        "resolved": resolved.resolved,
        "source": resolved.source,
        "applied_keys": sorted(str(key) for key in settings),
        "unsupported": bool(resolved.intervenes and not settings),
    }
    if model:
        payload["model"] = model
    return payload
