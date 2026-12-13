import asyncio
import inspect
from datetime import datetime, timedelta, timezone
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock, patch

import httpx
import pytest
from langchain_core.exceptions import ModelAPIError, ModelAuthenticationError
from nats.aio.msg import Msg

from ai.consumer import MAX_DELIVER, _process_message, handle_message, run
from ai.models import PendingIncident, SignalPayload
from ai.settings import Settings
from ai.usage import UsageMeter


class _FakeMsg:
    """A JetStream message with the things the consumer touches: data and async
    in_progress/ack/term, which record the order they were called in."""

    def __init__(self, data: bytes):
        self.data = data
        self.calls: list[str] = []

    async def in_progress(self) -> None:
        self.calls.append("in_progress")

    async def ack(self) -> None:
        self.calls.append("ack")

    async def term(self) -> None:
        self.calls.append("term")


def _incident_bytes(
    incident_id: str = "incident-1", *, signal_type: str = "CrashLoopBackOff", group: str = "default/Pod/web-1",
) -> bytes:
    now = datetime.now(timezone.utc)
    return PendingIncident(
        incident_id=incident_id, namespace="default", kind="Pod", name="web-1",
        group_key=group,
        signals=[SignalPayload(type=signal_type, severity="warning", timestamp=now, raw="")],
        first_seen=now, last_seen=now,
    ).model_dump_json().encode()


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


@pytest.mark.parametrize("delivery", [1, 2])
async def test_timing_distinguishes_queue_wait_from_redelivery_age(caplog, delivery):
    msg = _FakeMsg(_incident_bytes())
    msg.metadata = SimpleNamespace(
        timestamp=datetime.now(timezone.utc) - timedelta(seconds=2), num_delivered=delivery,
    )
    with caplog.at_level("INFO"), patch("ai.consumer.post_diagnosis", AsyncMock()):
        await _process_message(msg, _settings(), None, [], None)
    line = next(r.message for r in caplog.records if r.message.startswith("diagnosis_timing "))
    fields = dict(word.split("=", 1) for word in line.split()[1:])
    assert float(fields["stream_age_ms"]) >= 1999
    assert fields["queue_wait_ms"] == (fields["stream_age_ms"] if delivery == 1 else "None")
    assert float(fields["diagnosis_ms"]) >= 0
    assert float(fields["callback_ms"]) >= 0
    assert fields["outcome"] == "acked"


async def test_concurrent_worker_is_bounded_and_keeps_workloads_ordered_through_ack():
    messages = [
        _FakeMsg(_incident_bytes("a1", group="a")),
        _FakeMsg(_incident_bytes("a2", group="a")),
        _FakeMsg(_incident_bytes("b", group="b")),
        _FakeMsg(_incident_bytes("c", group="c")),
    ]
    queued = iter(messages)
    release = {name: asyncio.Event() for name in ("a1", "a2", "b", "c")}
    entered: asyncio.Queue[str] = asyncio.Queue()
    got_last = asyncio.Event()

    async def fetch(*args, **kwargs):
        msg = next(queued, None)
        if msg is None:
            await asyncio.Future()
        return [msg]

    async def callback(settings, name, diagnosis):
        if name == "a2":
            assert messages[0].calls[-1] == "ack"
        entered.put_nowait(name)
        await release[name].wait()

    async def last_ack():
        messages[-1].calls.append("ack")
        got_last.set()

    messages[-1].ack = last_ack
    nc = MagicMock(close=AsyncMock())
    nc.jetstream.return_value.pull_subscribe = AsyncMock(return_value=MagicMock(fetch=fetch))
    settings = _settings().model_copy(update={"diagnosis_concurrency": 2})
    with patch("ai.consumer.nats.connect", AsyncMock(return_value=nc)), patch("ai.consumer.post_diagnosis", callback):
        worker = asyncio.create_task(run(settings, None, [], None))
        try:
            async with asyncio.timeout(2):
                assert {await entered.get(), await entered.get()} == {"a1", "b"}
                release["b"].set()
                assert await entered.get() == "c"
                release["c"].set()
                await got_last.wait()
                assert entered.empty()
                release["a1"].set()
                assert await entered.get() == "a2"
        finally:
            worker.cancel()
            with pytest.raises(asyncio.CancelledError):
                await worker
    assert messages[1].calls == []
    assert messages[2].calls == ["ack"]
    nc.close.assert_awaited_once()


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


async def test_process_message_swallows_non_retryable_model_error_without_acking():
    msg = _FakeMsg(b"irrelevant")
    error = ModelAuthenticationError("bad credentials")
    assert not error.is_retryable  # sanity: this is the class this test exists to cover

    with patch("ai.consumer.handle_message", new=AsyncMock(side_effect=error)):
        # Not re-raised any more: one bad credential must not take the process
        # (and the chat service with it) down. The message stays unacked, and
        # max_deliver stops the redelivery.
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)

    assert msg.calls == []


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


# --- one bad message must not stop the consumer -------------------------------


async def test_a_successful_message_is_acked_and_not_terminated():
    msg = _FakeMsg(_incident_bytes())
    with patch("ai.consumer.post_diagnosis", new=AsyncMock()) as mock_post:
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    mock_post.assert_awaited_once()
    assert msg.calls == ["ack"]


@pytest.mark.parametrize("data", [b"this is not json", b"", b'{"incident_id": "x"}', b"[]"], ids=["text", "empty", "missing fields", "wrong shape"])
async def test_an_invalid_message_is_terminated_not_acked_and_never_raises(data):
    msg = _FakeMsg(data)
    with patch("ai.consumer.post_diagnosis", new=AsyncMock()) as mock_post:
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    # A poison message can never succeed: term() stops its redelivery so it does
    # not block the durable consumer. It was never diagnosed.
    assert msg.calls == ["term"]
    mock_post.assert_not_awaited()


async def test_the_log_line_for_an_invalid_message_names_the_problem_not_the_content(caplog):
    msg = _FakeMsg(b'{"incident_id": "secret-looking-value-123"}')
    with caplog.at_level("ERROR", logger="ai.consumer"):
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    lines = [r.getMessage() for r in caplog.records]
    assert len(lines) == 1
    assert "namespace" in lines[0] and "secret-looking-value-123" not in lines[0]


async def test_an_invalid_message_is_dropped_before_the_runtime_config_is_asked_for():
    runtime = AsyncMock()
    msg = _FakeMsg(b"this is not json")
    await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None, runtime=runtime)
    runtime.resolve.assert_not_awaited()
    assert msg.calls == ["term"]


@pytest.mark.parametrize("error", [
    httpx.ReadTimeout("timed out"),
    httpx.ConnectError("connection refused"),
    httpx.HTTPStatusError("401", request=httpx.Request("POST", "http://backend/x"), response=httpx.Response(401)),
], ids=["read timeout", "connect error", "non-2xx"])
async def test_a_failing_callback_leaves_the_message_unacked_and_never_raises(error):
    msg = _FakeMsg(_incident_bytes())
    with patch("ai.consumer.post_diagnosis", new=AsyncMock(side_effect=error)):
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    assert msg.calls == []  # not acked and not terminated: JetStream redelivers it after ack_wait


async def test_an_unexpected_error_is_logged_with_its_traceback_and_leaves_the_message_unacked(caplog):
    msg = _FakeMsg(_incident_bytes())
    with patch("ai.consumer.post_diagnosis", new=AsyncMock(side_effect=RuntimeError("boom"))):
        with caplog.at_level("ERROR", logger="ai.consumer"):
            await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    assert msg.calls == []
    assert any(r.exc_info and r.exc_info[0] is RuntimeError for r in caplog.records)


async def test_a_value_error_from_the_diagnosis_is_not_mistaken_for_an_invalid_message():
    # json.JSONDecodeError (a ValueError) from a model's reply must not throw a
    # valid incident away: only a message that fails to PARSE is terminated.
    msg = _FakeMsg(_incident_bytes())
    with patch("ai.consumer.diagnose", new=AsyncMock(side_effect=ValueError("bad model output"))):
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    assert msg.calls == []


async def test_a_failing_ack_never_raises():
    msg = _FakeMsg(_incident_bytes())
    msg.ack = AsyncMock(side_effect=RuntimeError("connection closed"))
    with patch("ai.consumer.post_diagnosis", new=AsyncMock()):
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    msg.ack.assert_awaited_once()


async def test_a_failing_term_never_raises():
    msg = _FakeMsg(b"this is not json")
    msg.term = AsyncMock(side_effect=RuntimeError("connection closed"))
    await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    msg.term.assert_awaited_once()


async def test_a_retryable_model_error_never_raises_and_leaves_the_message_unacked():
    msg = _FakeMsg(_incident_bytes())
    error = ModelAPIError("upstream overloaded")
    assert error.is_retryable
    with patch("ai.consumer.diagnose", new=AsyncMock(side_effect=error)):
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    assert msg.calls == []


async def test_cancellation_still_propagates():
    msg = _FakeMsg(_incident_bytes())
    with patch("ai.consumer.post_diagnosis", new=AsyncMock(side_effect=asyncio.CancelledError)):
        with pytest.raises(asyncio.CancelledError):
            await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    assert msg.calls == []


async def test_the_durable_consumer_is_created_with_a_delivery_limit_and_the_long_ack_wait():
    class StopLoop(Exception):
        pass

    js = MagicMock()
    js.pull_subscribe = AsyncMock(side_effect=StopLoop)
    nc = MagicMock(close=AsyncMock())
    nc.jetstream.return_value = js
    with patch("ai.consumer.nats.connect", AsyncMock(return_value=nc)):
        with pytest.raises(StopLoop):
            await run(_settings(), model=None, tools=[], prompt_client=None)

    config = js.pull_subscribe.call_args.kwargs["config"]
    assert config.max_deliver == MAX_DELIVER == 5
    assert config.ack_wait == 180


# --- keep the message alive while it is being handled --------------------------

# ack_wait is 180 s but one message can take an investigation plus the callback
# timeout (verify + 70 s). JetStream redelivers a message that is not acked or
# touched within ack_wait, which would investigate it a second time while the
# first attempt is still running. While handle_message runs, a background task
# sends in_progress every KEEPALIVE seconds, which restarts the ack_wait clock.

FAST = 0.01  # keep-alive interval injected so these tests take milliseconds


def _slow_post(seconds: float, error: BaseException | None = None):
    async def post(*_args, **_kwargs):
        await asyncio.sleep(seconds)
        if error is not None:
            raise error
    return AsyncMock(side_effect=post)


def _stray_tasks(before: set) -> set:
    return {t for t in asyncio.all_tasks() if t not in before and t is not asyncio.current_task()}


async def test_the_fake_message_matches_the_real_nats_message():
    # The tests below record in_progress on a fake, so pin that the real Msg has it
    # as a coroutine function (it takes no arguments besides self).
    assert inspect.iscoroutinefunction(Msg.in_progress)
    assert list(inspect.signature(Msg.in_progress).parameters) == ["self"]


async def test_a_slow_handler_is_kept_alive_with_in_progress_and_then_acked():
    msg = _FakeMsg(_incident_bytes())
    with patch("ai.consumer.post_diagnosis", new=_slow_post(0.15)):
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None, keepalive_interval=FAST)
    assert msg.calls.count("in_progress") >= 3
    assert msg.calls[-1] == "ack" and msg.calls.count("ack") == 1
    # in_progress only while the handler ran: never after the final ack.
    assert set(msg.calls[:-1]) == {"in_progress"}


async def test_a_handler_that_finishes_inside_the_interval_sends_no_in_progress():
    msg = _FakeMsg(_incident_bytes())
    with patch("ai.consumer.post_diagnosis", new=AsyncMock()):
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None)
    assert msg.calls == ["ack"]


async def test_the_default_keepalive_interval_is_30_seconds_well_inside_ack_wait():
    from ai import consumer

    assert consumer.KEEPALIVE_SECONDS == 30
    assert consumer.KEEPALIVE_SECONDS * 3 <= consumer.ACK_WAIT_SECONDS  # several chances before JetStream gives up


@pytest.mark.parametrize("error", [
    None,
    RuntimeError("boom"),
    httpx.ReadTimeout("timed out"),
    ModelAPIError("upstream overloaded"),
    asyncio.CancelledError(),
], ids=["success", "unexpected error", "callback timeout", "model error", "cancelled"])
async def test_the_keepalive_task_is_gone_and_silent_after_the_handler_ends(error):
    msg = _FakeMsg(_incident_bytes())
    before = set(asyncio.all_tasks())
    with patch("ai.consumer.post_diagnosis", new=_slow_post(0.05, error)):
        if isinstance(error, asyncio.CancelledError):
            with pytest.raises(asyncio.CancelledError):
                await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None, keepalive_interval=FAST)
        else:
            await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None, keepalive_interval=FAST)

    assert _stray_tasks(before) == set(), "the keep-alive task must be cancelled and awaited"
    seen = len(msg.calls)
    await asyncio.sleep(FAST * 5)
    assert len(msg.calls) == seen, "no in_progress may be sent once the handler has ended"


async def test_a_stalled_diagnosis_times_out_and_the_consumer_handles_the_next_incident():
    class StopLoop(Exception):
        pass

    stalled = _FakeMsg(_incident_bytes("stalled", signal_type="SchedulingFailed"))
    next_msg = _FakeMsg(_incident_bytes("next"))
    cancelled = asyncio.Event()

    async def investigate(*_args):
        try:
            await asyncio.Future()
        finally:
            cancelled.set()

    async def callback(*_args):
        # The callback yields even though the pre-callback deadline is already due.
        await asyncio.sleep(0)

    post = AsyncMock(side_effect=callback)
    sub = MagicMock(fetch=AsyncMock(side_effect=[[stalled], [next_msg], StopLoop]))
    nc = MagicMock(close=AsyncMock())
    nc.jetstream.return_value.pull_subscribe = AsyncMock(return_value=sub)
    # Expire on the next event loop turn without depending on a short real-time sleep.
    settings = _settings().model_copy(update={"diagnosis_timeout_seconds": 0.0})
    before = set(asyncio.all_tasks())
    with (
        patch("ai.consumer.nats.connect", AsyncMock(return_value=nc)),
        patch("ai.diagnose.investigate", investigate),
        patch("ai.consumer.post_diagnosis", post),
        pytest.raises(StopLoop),
    ):
        async with asyncio.timeout(2):
            await run(settings, model=None, tools=[], prompt_client=None)

    assert cancelled.is_set()
    assert stalled.calls == []  # Unacked for redelivery.
    assert next_msg.calls == ["ack"]
    post.assert_awaited_once()
    assert post.await_args.args[1] == "next"
    assert not _stray_tasks(before)


async def test_an_invalid_message_starts_no_keepalive_that_outlives_it():
    msg = _FakeMsg(b"this is not json")
    before = set(asyncio.all_tasks())
    await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None, keepalive_interval=FAST)
    assert msg.calls == ["term"]
    assert _stray_tasks(before) == set()


async def test_a_failing_in_progress_is_logged_once_and_does_not_stop_the_handler(caplog):
    msg = _FakeMsg(_incident_bytes())
    msg.in_progress = AsyncMock(side_effect=RuntimeError("connection closed"))
    post = _slow_post(0.15)
    with patch("ai.consumer.post_diagnosis", new=post):
        with caplog.at_level("WARNING", logger="ai.consumer"):
            await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None, keepalive_interval=FAST)

    assert msg.in_progress.await_count >= 3  # it kept trying, quietly
    post.assert_awaited_once()  # the handler ran to the end
    assert msg.calls == ["ack"]
    warnings = [r for r in caplog.records if r.levelname == "WARNING" and "in_progress" in r.getMessage()]
    assert len(warnings) == 1


async def test_a_failing_in_progress_does_not_hide_a_handler_failure():
    msg = _FakeMsg(_incident_bytes())
    msg.in_progress = AsyncMock(side_effect=RuntimeError("connection closed"))
    with patch("ai.consumer.post_diagnosis", new=_slow_post(0.05, httpx.ReadTimeout("timed out"))):
        await _process_message(msg, _settings(), model=None, tools=[], prompt_client=None, keepalive_interval=FAST)
    assert msg.calls == []  # still left unacked for redelivery, exactly as before


async def test_handle_message_logs_a_rule_summary_and_never_asks_the_model_for_an_eviction(caplog):
    import logging

    now = datetime.now(timezone.utc)
    incident = PendingIncident(
        incident_id="incident-ev", namespace="default", kind="Pod", name="web-1",
        group_key="default/ReplicaSet/web",
        signals=[SignalPayload(type="PodEvicted", severity="warning", timestamp=now, raw="The node was low on resource: memory.")],
        first_seen=now, last_seen=now,
    )
    settings = _settings().model_copy(update={"diagnosis_strategy": "llm_first"})
    with patch("ai.consumer.post_diagnosis", new=AsyncMock()) as mock_post, caplog.at_level(logging.INFO, logger="ai.consumer"):
        # model=None: any model call would raise.
        await handle_message(incident.model_dump_json().encode(), settings, model=None, tools=[], prompt_client=None)

    posted = mock_post.call_args.args[2]
    assert (posted.failure_mode, posted.recommended_action) == ("PodEvicted", "none")
    assert any("was evicted" in r.getMessage() and "low on resource" in r.getMessage() for r in caplog.records)


async def test_handle_message_posts_cleanup_failed_pod_for_an_eviction_when_the_runtime_enables_it():
    now = datetime.now(timezone.utc)
    incident = PendingIncident(
        incident_id="incident-ev2", namespace="default", kind="Pod", name="web-1",
        group_key="default/ReplicaSet/web",
        signals=[SignalPayload(type="PodEvicted", severity="warning", timestamp=now, raw="The node was low on resource: memory.")],
        first_seen=now, last_seen=now,
    )
    for enabled, want in ((("restart_pod", "cleanup_failed_pod"), "cleanup_failed_pod"), (("restart_pod",), "none")):
        runtime = AsyncMock()
        runtime.resolve.return_value = (None, [], None, enabled)  # model=None: any model call would raise
        with patch("ai.consumer.post_diagnosis", new=AsyncMock()) as mock_post:
            await handle_message(incident.model_dump_json().encode(), _settings(), model=None, tools=[], prompt_client=None, runtime=runtime)
        posted = mock_post.call_args.args[2]
        assert (posted.failure_mode, posted.recommended_action, posted.action_params) == ("PodEvicted", want, {})
