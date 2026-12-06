from guildbotics.intelligences.brains.inference import (
    FailureCategory,
    InferenceFailure,
)

#: The error ``type`` a provider reports for an account out of credit, confirmed
#: against a real response. A provider without one reports its credit shortage
#: as ``other`` until such a response is seen.
_CREDIT_ERROR_TYPES = {"openai": "insufficient_quota"}
#: Providers whose 429 does not tell a rate limit from an exhausted quota
#: (Gemini's ``RESOURCE_EXHAUSTED``).
_UNTOLD_429 = frozenset({"gemini"})
_HTTP_UNAUTHORIZED = 401
_HTTP_FORBIDDEN = 403
_HTTP_TOO_MANY_REQUESTS = 429


def classify_failure(provider: str, failure: InferenceFailure) -> FailureCategory:
    """Why ``provider`` refused a call, from the status and the error type it
    reported: nothing else it said decides."""
    if failure.status_code in (_HTTP_UNAUTHORIZED, _HTTP_FORBIDDEN):
        return "authentication"
    if failure.status_code != _HTTP_TOO_MANY_REQUESTS or provider in _UNTOLD_429:
        return "other"
    credit = _CREDIT_ERROR_TYPES.get(provider)
    if credit and failure.reported_type == credit:
        return "credit"
    return "rate_limit"
