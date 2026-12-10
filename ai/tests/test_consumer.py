from datetime import datetime, timezone
from unittest.mock import AsyncMock, patch

import pytest
from langchain_core.exceptions import ModelAPIError, ModelAuthenticationError

from ai.consumer import _process_message, handle_message, run
from ai.models import PendingIncident, SignalPayload
from ai.settings import Settings
from ai.usage import UsageMeter


def _settings() -> Settings:
    return Settings(
        nats_url="nats://localhost:4222", backend_callback_url="http://backend:8080",
        diagnosis_callback_token="t", mcp_readonly_url="http://mcp:8091",
        mcp_readonly_token="t", llm_provider="anthropic", llm_api_key="sk-test", llm_model="claude-sonnet-4-5",
        diagnosis_strategy="rules_first",  # these tests have no model; the rule must answer
    )


async def test_handle_message_diagnoses_and_posts_back():
    now = datetime.now(timezone.utc)
    incident = PendingIncident(
        incident_id="incident-1", namespace="default", kind="Pod", name="web-1",
        group_key="default/Pod/web-1",
        signals=[SignalPayload(type="CrashLoopBackOff", severity="warning", timestamp=now, raw="")],
        first_seen=now, last_seen=now,
    )
    data = incident.model_dump_json().encode()

    with patch("ai.consumer.post_diagnosis", new=AsyncMock()) as mock_post:
        # model=None, tools=[], prompt_client=None is safe here: CrashLoopBackOff
        # matches a rule in ai.analyzers, so diagnose() never touches the
        # model or Langfuse.
        await handle_message(data, _settings(), model=None, tools=[], prompt_client=None)

    mock_post.assert_awaited_once()
    call_args = mock_post.call_args.args
    assert call_args[1] == "incident-1"
    assert call_args[2].failure_mode == "CrashLoopBackOff"


async def test_process_message_acks_on_success():
    msg = AsyncMock()
    msg.data = b"irrelevant"

    with patch("ai.consumer.handle_message", new=AsyncMock()) as mock_handle:
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)

    mock_handle.assert_awaited_once()
    msg.ack.assert_awaited_once()


async def test_process_message_swallows_retryable_model_error_without_acking():
    msg = AsyncMock()
    msg.data = b"irrelevant"
    error = ModelAPIError("upstream overloaded")
    assert error.is_retryable  # sanity: this is the class this test exists to cover

    with patch("ai.consumer.handle_message", new=AsyncMock(side_effect=error)):
        # Must not raise — a retryable provider hiccup is swallowed (logged
        # concisely, not as a full traceback) so the consumer loop keeps
        # running instead of crashing the whole process.
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)

    msg.ack.assert_not_awaited()


async def test_process_message_reraises_non_retryable_model_error_without_acking():
    msg = AsyncMock()
    msg.data = b"irrelevant"
    error = ModelAuthenticationError("bad credentials")
    assert not error.is_retryable  # sanity: this is the class this test exists to cover

    with patch("ai.consumer.handle_message", new=AsyncMock(side_effect=error)):
        with pytest.raises(ModelAuthenticationError):
            await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)

    msg.ack.assert_not_awaited()


async def test_handle_message_uses_the_runtime_resolved_model_tools_and_prompt_client():
    now = datetime.now(timezone.utc)
    incident = PendingIncident(
        incident_id="incident-2", namespace="default", kind="Pod", name="web-1",
        group_key="default/Pod/web-1",
        signals=[SignalPayload(type="CrashLoopBackOff", severity="warning", timestamp=now, raw="")],
        first_seen=now, last_seen=now,
    )
    runtime = AsyncMock()
    runtime.resolve.return_value = ("live-model", ["live-tool"], "live-prompt", ("restart_pod",))

    with patch("ai.consumer.post_diagnosis", new=AsyncMock()), patch("ai.consumer.diagnose", new=AsyncMock()) as mock_diagnose:
        await handle_message(
            incident.model_dump_json().encode(), _settings(),
            model="env-model", tools=["env-tool"], prompt_client="env-prompt", runtime=runtime,
        )

    runtime.resolve.assert_awaited_once()
    assert mock_diagnose.call_args.args[1:] == ("live-model", ["live-tool"], "live-prompt", ("restart_pod",))


async def test_handle_message_without_a_runtime_keeps_the_startup_objects():
    now = datetime.now(timezone.utc)
    incident = PendingIncident(
        incident_id="incident-3", namespace="default", kind="Pod", name="web-1",
        group_key="default/Pod/web-1", signals=[], first_seen=now, last_seen=now,
    )
    with patch("ai.consumer.post_diagnosis", new=AsyncMock()), patch("ai.consumer.diagnose", new=AsyncMock()) as mock_diagnose:
        await handle_message(incident.model_dump_json().encode(), _settings(), model="m", tools=["t"], prompt_client="p")
    assert mock_diagnose.call_args.args[1:] == ("m", ["t"], "p", None)  # no runtime config: every known action


async def test_process_message_passes_the_runtime_through():
    msg = AsyncMock()
    msg.data = b"irrelevant"
    runtime = object()
    with patch("ai.consumer.handle_message", new=AsyncMock()) as mock_handle:
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None, runtime=runtime)
    assert mock_handle.call_args.kwargs["runtime"] is runtime


async def test_handle_message_passes_the_configured_diagnosis_strategy():
    now = datetime.now(timezone.utc)
    incident = PendingIncident(
        incident_id="incident-1", namespace="default", kind="Pod", name="web-1",
        group_key="default/Pod/web-1",
        signals=[SignalPayload(type="CrashLoopBackOff", severity="warning", timestamp=now, raw="")],
        first_seen=now, last_seen=now,
    )
    settings = _settings().model_copy(update={"diagnosis_strategy": "llm_first"})
    with patch("ai.consumer.post_diagnosis", new=AsyncMock()), patch("ai.consumer.diagnose", new=AsyncMock()) as mock_diagnose:
        await handle_message(incident.model_dump_json().encode(), settings, model="m", tools=[], prompt_client=None)
    assert mock_diagnose.call_args.kwargs["strategy"] == "llm_first"


async def test_handle_message_gives_diagnose_one_process_wide_meter_and_the_configured_budget():
    now = datetime.now(timezone.utc)
    incident = PendingIncident(
        incident_id="incident-1", namespace="default", kind="Pod", name="web-1",
        group_key="default/Pod/web-1", signals=[], first_seen=now, last_seen=now,
    )
    data = incident.model_dump_json().encode()
    settings = _settings().model_copy(update={"diagnosis_daily_token_budget": 123456})
    with patch("ai.consumer.post_diagnosis", new=AsyncMock()), patch("ai.consumer.diagnose", new=AsyncMock()) as mock_diagnose:
        await handle_message(data, settings, model="m", tools=[], prompt_client=None)
        await handle_message(data, settings, model="m", tools=[], prompt_client=None)

    first, second = (call.kwargs for call in mock_diagnose.call_args_list)
    assert isinstance(first["meter"], UsageMeter)
    assert first["meter"] is second["meter"]  # the same counter for every incident, so the budget is shared
    assert first["daily_token_budget"] == second["daily_token_budget"] == 123456


async def test_run_connects_to_nats_without_a_token_when_none_is_configured():
    connect = AsyncMock(side_effect=RuntimeError("stop after connect"))
    with patch("ai.consumer.nats.connect", connect):
        with pytest.raises(RuntimeError, match="stop after connect"):
            await run(_settings(), model=None, tools=[], prompt_client=None)
    connect.assert_awaited_once_with("nats://localhost:4222")


async def test_run_presents_the_nats_token_when_one_is_configured():
    connect = AsyncMock(side_effect=RuntimeError("stop after connect"))
    settings = _settings().model_copy(update={"nats_token": "shared-nats-token"})
    with patch("ai.consumer.nats.connect", connect):
        with pytest.raises(RuntimeError, match="stop after connect"):
            await run(settings, model=None, tools=[], prompt_client=None)
    connect.assert_awaited_once_with("nats://localhost:4222", token="shared-nats-token")
