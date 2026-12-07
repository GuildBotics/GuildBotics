"""Why a provider refused an inference call, told by provider, status and
the error type it reported: a table of every combination, which the entry
tests drive only a few of."""

import pytest

from guildbotics.intelligences.brains.inference import InferenceFailure
from guildbotics.intelligences.llm_providers import (
    classify_failure,
)


def _provider_error(provider: str, status: int, error_type: str = "") -> Exception:
    """A provider SDK's error as agno raises it: wrapped, with the SDK's
    error as its cause."""
    import anthropic
    import httpx
    import openai
    from agno.exceptions import ModelProviderError
    from google.genai import errors

    response = httpx.Response(
        status, request=httpx.Request("POST", "https://provider.test")
    )
    body = {"type": error_type, "code": "credit_balance_exhausted"}
    cause: Exception
    if provider == "openai":
        cause = openai.APIStatusError("synthetic", response=response, body=body)
    elif provider == "anthropic":
        cause = anthropic.APIStatusError("synthetic", response=response, body=body)
    else:
        cause = errors.ClientError(status, {"error": {"status": "RESOURCE_EXHAUSTED"}})
    try:
        raise ModelProviderError("synthetic", status_code=status) from cause
    except ModelProviderError as error:
        return error


@pytest.mark.parametrize(
    ("provider", "status", "error_type", "category"),
    [
        # Confirmed with a real response: credit runs out as a 429 of its own type.
        ("openai", 429, "insufficient_quota", "credit"),
        ("openai", 429, "requests", "rate_limit"),
        ("openai", 401, "invalid_request_error", "authentication"),
        ("openai", 500, "server_error", "other"),
        ("anthropic", 403, "permission_error", "authentication"),
        ("anthropic", 429, "rate_limit_error", "rate_limit"),
        # Not confirmed against a real response: told as no more than "other".
        ("anthropic", 400, "invalid_request_error", "other"),
        ("anthropic", 429, "insufficient_quota", "rate_limit"),
        # RESOURCE_EXHAUSTED is a rate limit and an exhausted quota alike.
        ("gemini", 429, "", "other"),
        ("gemini", 401, "", "authentication"),
    ],
)
def test_a_providers_refusal_is_told_by_its_status_and_error_type(
    provider: str, status: int, error_type: str, category: str
) -> None:
    failure = InferenceFailure(_provider_error(provider, status, error_type))

    assert failure.status_code == status
    assert classify_failure(provider, failure) == category
