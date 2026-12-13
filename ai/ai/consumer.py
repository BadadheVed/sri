from __future__ import annotations

import asyncio
import logging
from contextlib import nullcontext
from dataclasses import dataclass
from datetime import datetime, timezone
from functools import partial
from time import perf_counter

import httpx
import nats
from langchain_core.exceptions import ModelError
from nats.errors import NotJSMessageError
from nats.js.api import AckPolicy, ConsumerConfig
from pydantic import ValidationError

from ai.callback import post_diagnosis
from ai.diagnose import diagnose
from ai.models import PendingIncident
from ai.prompts import PromptClient
from ai.runtime_config import RuntimeResolver
from ai.settings import Settings
from ai.usage import UsageMeter

logger = logging.getLogger("ai.consumer")

# Must match backend/internal/incidentqueue.StreamName / PendingSubject
# exactly — this and that Go file are the two ends of the same contract.
STREAM_NAME = "SAGE_INCIDENTS"
PENDING_SUBJECT = "sage.incidents.pending"
DURABLE_NAME = "ai-diagnosis-worker"

# A message that keeps failing is delivered at most this many times, then
# JetStream stops. nats-py applies the consumer config only when it CREATES the
# durable: an existing consumer keeps its old settings (see helm NOTES.txt).
MAX_DELIVER = 5

# JetStream redelivers a message that is not acked within ack_wait. One message
# can take an investigation plus the callback (verify + 70 s, see helm
# CALLBACK_TIMEOUT_SECONDS), well past any fixed ack_wait that is still short
# enough to recover a crashed replica. So ack_wait stays the recovery time after
# a crash, and while a message is being handled it is renewed every
# KEEPALIVE_SECONDS with in_progress().
ACK_WAIT_SECONDS = 180
KEEPALIVE_SECONDS = 30

# One counter for the whole process: the daily token budget is shared by every
# incident this replica diagnoses (and is lost when the process restarts).
_meter = UsageMeter()


async def run(settings: Settings, model, tools, prompt_client: PromptClient | None, runtime: RuntimeResolver | None = None) -> None:
    """Durable JetStream consumer loop: pulls pending incidents published by
    backend/, diagnoses each, POSTs the result back, then acks. Runs
    forever — called once from __main__.py at process startup."""
    nc = await nats.connect(settings.nats_url, **settings.nats_connect_auth())
    try:
        js = nc.jetstream()
        sub = await js.pull_subscribe(
            PENDING_SUBJECT,
            durable=DURABLE_NAME,
            # ack_wait (seconds: nats-py's ConsumerConfig.ack_wait is a float, not a
            # timedelta) is how long JetStream waits before redelivering a message
            # whose replica died. A live replica renews it every KEEPALIVE_SECONDS
            # while it works (_process_message), so a slow investigation or callback
            # is never redelivered and diagnosed twice.
            config=ConsumerConfig(ack_policy=AckPolicy.EXPLICIT, ack_wait=ACK_WAIT_SECONDS, max_deliver=MAX_DELIVER),
        )

        logger.info("ai/ consumer started, subscribed to %s", PENDING_SUBJECT)
        if settings.diagnosis_concurrency > 1:
            await _consume_concurrently(sub, settings, model, tools, prompt_client, runtime)
            return
        while True:
            try:
                msgs = await sub.fetch(1, timeout=5)
            except TimeoutError:
                continue
            for msg in msgs:
                await _process_message(msg, settings, model, tools, prompt_client, runtime)
    finally:
        await nc.close()


async def _consume_concurrently(sub, settings, model, tools, prompt_client, runtime) -> None:
    capacity = 2 * settings.diagnosis_concurrency
    slots = asyncio.Semaphore(settings.diagnosis_concurrency)
    pending: set[asyncio.Task] = set()
    tails: dict[str, asyncio.Task] = {}

    def finished(key: str, task: asyncio.Task) -> None:
        pending.discard(task)
        if tails.get(key) is task:
            del tails[key]

    try:
        while True:
            if len(pending) >= capacity:
                await asyncio.wait(pending, return_when=asyncio.FIRST_COMPLETED)
                continue
            try:
                messages = await sub.fetch(1, timeout=5)
            except TimeoutError:
                continue
            for msg in messages:
                timing = _MessageTiming.from_message(msg)
                try:
                    incident = _parse_incident(msg.data)
                except InvalidMessageError as error:
                    await _terminate_invalid(msg, error)
                    continue
                key = incident.group_key or f"{incident.namespace}/{incident.kind}/{incident.name}"
                task = asyncio.create_task(_process_message(
                    msg, settings, model, tools, prompt_client, runtime,
                    incident=incident, timing=timing, previous=tails.get(key), slots=slots,
                ))
                pending.add(task)
                tails[key] = task
                task.add_done_callback(partial(finished, key))
    finally:
        for task in pending:
            task.cancel()
        await asyncio.gather(*pending, return_exceptions=True)


class InvalidMessageError(Exception):
    """The message cannot be parsed into a PendingIncident, so no retry can
    succeed. Kept apart from ValueError so a ValueError raised later, while
    diagnosing, is never mistaken for a bad message and the incident thrown away."""


def _describe_invalid(error: ValueError) -> str:
    """One short line for the log: which fields failed and why, never the
    message content (pydantic's own text quotes the input)."""
    if isinstance(error, ValidationError):
        problems = [
            f"{'.'.join(str(part) for part in err['loc']) or 'message'}: {err['msg']}"
            for err in error.errors(include_input=False, include_url=False)[:3]
        ]
        return "; ".join(problems) or "validation failed"
    return type(error).__name__


def _parse_incident(data: bytes) -> PendingIncident:
    try:
        return PendingIncident.model_validate_json(data)
    except ValueError as error:
        raise InvalidMessageError(_describe_invalid(error)) from error


async def _terminate_invalid(msg, error: InvalidMessageError) -> None:
    logger.error("dropping a message that cannot be parsed (it can never succeed): %s", error)
    try:
        await msg.term()
    except Exception:
        logger.exception("could not terminate the invalid message")


@dataclass
class _MessageTiming:
    received: float
    stream_age_ms: float | None = None
    delivery: int | None = None
    incident_id: str | None = None
    worker_wait_ms: float | None = None
    diagnosis_ms: float | None = None
    callback_ms: float | None = None

    @classmethod
    def from_message(cls, msg) -> _MessageTiming:
        timing = cls(perf_counter())
        try:
            metadata = msg.metadata
        except (AttributeError, NotJSMessageError, ValueError, OverflowError, OSError):
            return timing
        if isinstance(metadata.timestamp, datetime) and isinstance(metadata.num_delivered, int):
            # JetStream puts the stored message timestamp in the ACK subject.
            age = (datetime.now(timezone.utc) - metadata.timestamp).total_seconds()
            timing.stream_age_ms = round(max(0, age) * 1000, 1)
            timing.delivery = metadata.num_delivered
        return timing

    def log(self, outcome: str) -> None:
        if self.incident_id is None:
            return
        queue_wait = self.stream_age_ms if self.delivery == 1 else None
        logger.info(
            "diagnosis_timing incident=%s delivery=%s queue_wait_ms=%s stream_age_ms=%s "
            "worker_wait_ms=%s diagnosis_ms=%s callback_ms=%s total_ms=%s outcome=%s",
            self.incident_id, self.delivery, queue_wait, self.stream_age_ms,
            self.worker_wait_ms, self.diagnosis_ms, self.callback_ms,
            _elapsed_ms(self.received), outcome,
        )


def _elapsed_ms(start: float) -> float:
    return round((perf_counter() - start) * 1000, 1)


async def _keep_alive(msg, interval: float) -> None:
    """Tells JetStream every interval seconds that msg is still being worked on,
    which restarts its ack_wait. Runs until cancelled. A failed in_progress (say
    the connection is reconnecting) is logged once and the loop goes on, because
    losing a keep-alive must never fail the message being handled."""
    warned = False
    while True:
        await asyncio.sleep(interval)
        try:
            await msg.in_progress()
        except Exception as e:
            if not warned:
                warned = True
                logger.warning(
                    "could not send in_progress for a message still being handled (%s); "
                    "it may be redelivered after ack_wait. Not logged again for this message",
                    type(e).__name__,
                )


async def _handle_keeping_alive(msg, interval: float, data, *args, previous, slots, timing, **kwargs) -> None:
    """handle_message, with _keep_alive running beside it. The keep-alive task is
    always cancelled and awaited here, however the handler ends."""
    keep_alive = asyncio.create_task(_keep_alive(msg, interval))
    try:
        if previous is not None:
            await asyncio.shield(previous)
        async with slots if slots is not None else nullcontext():
            timing.worker_wait_ms = _elapsed_ms(timing.received)
            await handle_message(data, *args, timing=timing, **kwargs)
    finally:
        keep_alive.cancel()
        # return_exceptions swallows the child's own CancelledError, but a
        # cancellation of this task still propagates.
        await asyncio.gather(keep_alive, return_exceptions=True)


async def _process_message(
    msg, settings: Settings, model, tools, prompt_client: PromptClient | None, runtime: RuntimeResolver | None = None,
    *, keepalive_interval: float = KEEPALIVE_SECONDS,
    incident: PendingIncident | None = None, timing: _MessageTiming | None = None,
    previous: asyncio.Task | None = None, slots: asyncio.Semaphore | None = None,
) -> None:
    """Handles one message and never lets a failure end the consumer loop (an
    exit here would also take the chat service down with it). What happens to
    the message depends on whether trying again can help:

    - success: ack. While the message is being handled, in_progress() is sent
      every keepalive_interval seconds so ack_wait does not run out first.
    - invalid message (it cannot be parsed): log one line and term() it, since a
      poison message can never succeed and must not block the durable consumer
      behind it.
    - Diagnosis timeout, ModelError (retryable or not), httpx.HTTPError (the
      callback timed out, could not connect or got a non-2xx answer), or any
      other exception: log and leave it unacked. JetStream redelivers it after
      ack_wait, up to MAX_DELIVER times. The backend ignores a duplicate
      diagnosis, so a redelivery after a callback that did land is harmless.

    asyncio.CancelledError is not an Exception subclass, so it still propagates."""
    timing = timing or _MessageTiming.from_message(msg)
    if incident is not None:
        timing.incident_id = incident.incident_id
    outcome = "unacked"
    try:
        await _handle_keeping_alive(
            msg, keepalive_interval, incident or msg.data, settings, model, tools, prompt_client,
            runtime=runtime, previous=previous, slots=slots, timing=timing,
        )
        await msg.ack()
        outcome = "acked"
    except InvalidMessageError as e:
        await _terminate_invalid(msg, e)
    except ModelError as e:
        logger.error("model call failed (retryable=%s), leaving the message for redelivery: %s", e.is_retryable, e)
    except TimeoutError:
        logger.warning("incident processing timed out, leaving the message for redelivery")
    except httpx.HTTPError as e:
        logger.error("HTTP call failed (%s: %s), leaving the message for redelivery", type(e).__name__, e)
    except Exception:
        logger.exception("unexpected error handling a message, leaving it for redelivery")
    finally:
        timing.log(outcome)


async def handle_message(
    data: bytes | PendingIncident, settings: Settings, model, tools, prompt_client: PromptClient | None,
    runtime: RuntimeResolver | None = None, *, timing: _MessageTiming | None = None,
) -> None:
    # Parse first: a message that can never succeed is dropped without a
    # runtime-config round trip.
    incident = _parse_incident(data) if isinstance(data, bytes) else data
    if timing is not None:
        timing.incident_id = incident.incident_id
    # With runtime config on, the model, tools, prompt client and enabled
    # actions for THIS incident come from the resolver (stored settings over
    # env, tools filtered); it never raises, so a backend outage means the
    # startup objects keep working and every known action stays recommendable.
    logger.info("diagnosing incident %s (%s/%s)", incident.incident_id, incident.namespace, incident.name)
    deadline = asyncio.get_running_loop().time() + settings.diagnosis_timeout_seconds
    enabled_actions = None
    started = perf_counter()
    try:
        if runtime is not None:
            async with asyncio.timeout_at(deadline):
                model, tools, prompt_client, enabled_actions = await runtime.resolve()
        diagnosis = await diagnose(
            incident, model, tools, prompt_client, enabled_actions, strategy=settings.diagnosis_strategy,
            meter=_meter, daily_token_budget=settings.diagnosis_daily_token_budget, deadline=deadline,
        )
    finally:
        if timing is not None:
            timing.diagnosis_ms = _elapsed_ms(started)
    logger.info(
        "diagnosis for %s: failure_mode=%s recommended_action=%s confidence=%s",
        incident.incident_id, diagnosis.failure_mode, diagnosis.recommended_action, diagnosis.confidence,
    )
    if diagnosis.summary:
        logger.info("diagnosis summary for %s: %s", incident.incident_id, diagnosis.summary)
    started = perf_counter()
    try:
        await post_diagnosis(settings, incident.incident_id, diagnosis)
    finally:
        if timing is not None:
            timing.callback_ms = _elapsed_ms(started)
