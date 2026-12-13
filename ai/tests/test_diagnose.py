import asyncio
import logging
from datetime import datetime, timezone
from unittest.mock import AsyncMock, patch

import pytest
from langchain_core.language_models.fake_chat_models import GenericFakeChatModel
from langchain_core.messages import AIMessage

from ai.diagnose import diagnose
from ai.models import PendingIncident, SignalPayload
from ai.usage import UsageMeter


def _incident(signal_type: str) -> PendingIncident:
    now = datetime.now(timezone.utc)
    return PendingIncident(
        incident_id="incident-1", namespace="default", kind="Pod", name="web-1",
        group_key="default/Pod/web-1",
        signals=[SignalPayload(type=signal_type, severity="warning", timestamp=now, raw="")],
        first_seen=now, last_seen=now,
    )


async def test_diagnose_uses_rule_when_available_without_touching_the_model():
    # An empty message iterator would raise if the model were ever invoked —
    # this proves the rule path really does short-circuit before the LLM.
    fake_model = GenericFakeChatModel(messages=iter([]))
    diagnosis = await diagnose(_incident("CrashLoopBackOff"), fake_model, tools=[], prompt_client=None)
    assert diagnosis.failure_mode == "CrashLoopBackOff"


async def test_diagnose_falls_back_to_llm_when_no_rule_matches():
    fake_model = GenericFakeChatModel(
        messages=iter([AIMessage(content='{"failure_mode": "SchedulingFailed", "recommended_action": "none", "confidence": 0.5}')])
    )
    diagnosis = await diagnose(_incident("SchedulingFailed"), fake_model, tools=[], prompt_client=None)
    assert diagnosis.failure_mode == "SchedulingFailed"
    assert diagnosis.recommended_action == "none"


async def test_diagnose_passes_the_enabled_actions_to_the_llm_path():
    fake_model = GenericFakeChatModel(
        messages=iter([AIMessage(content='{"failure_mode": "SchedulingFailed", "recommended_action": "restart_pod", "confidence": 0.5}')])
    )
    # restart_pod is not enabled, so the model's answer is rejected.
    diagnosis = await diagnose(_incident("SchedulingFailed"), fake_model, [], None, ("scale_deployment",))
    assert diagnosis.recommended_action == "none"


_LLM_ANSWER = '{"failure_mode": "ProbeFailure", "recommended_action": "rollout_restart", "confidence": 0.8}'


async def test_llm_first_asks_the_model_even_when_a_rule_matches():
    # restart_pod is what the rule says; rollout_restart is what the model
    # decided after investigating. llm_first must return the model's answer.
    fake_model = GenericFakeChatModel(messages=iter([AIMessage(content=_LLM_ANSWER)]))
    diagnosis = await diagnose(_incident("ProbeFailure"), fake_model, [], None, strategy="llm_first")
    assert diagnosis.recommended_action == "rollout_restart"


async def test_llm_first_respects_a_model_answer_of_none_instead_of_the_rule():
    fake_model = GenericFakeChatModel(
        messages=iter([AIMessage(content='{"failure_mode": "CrashLoopBackOff", "recommended_action": "none", "confidence": 0.4}')])
    )
    diagnosis = await diagnose(_incident("CrashLoopBackOff"), fake_model, [], None, strategy="llm_first")
    assert diagnosis.recommended_action == "none"


async def test_llm_first_falls_back_to_the_rule_when_the_model_call_fails():
    class Broken(GenericFakeChatModel):
        def _generate(self, *args, **kwargs):
            raise RuntimeError("provider down")

    diagnosis = await diagnose(_incident("CrashLoopBackOff"), Broken(messages=iter([])), [], None, strategy="llm_first")
    assert diagnosis.recommended_action == "restart_pod"
    assert diagnosis.failure_mode == "CrashLoopBackOff"


async def test_llm_first_falls_back_to_the_rule_on_its_investigation_deadline():
    async def investigate(*_args):
        await asyncio.Future()

    with patch("ai.diagnose.investigate", investigate):
        diagnosis = await diagnose(
            _incident("CrashLoopBackOff"), None, [], None, strategy="llm_first",
            deadline=asyncio.get_running_loop().time(),
        )
    assert diagnosis.recommended_action == "restart_pod"


async def test_llm_first_does_not_treat_external_cancellation_as_a_failed_investigation():
    with patch("ai.diagnose.investigate", AsyncMock(side_effect=asyncio.CancelledError)), pytest.raises(asyncio.CancelledError):
        await diagnose(
            _incident("CrashLoopBackOff"), None, [], None, strategy="llm_first",
            deadline=asyncio.get_running_loop().time() + 60,
        )


async def test_llm_first_still_raises_when_the_model_fails_and_no_rule_matches():
    class Broken(GenericFakeChatModel):
        def _generate(self, *args, **kwargs):
            raise RuntimeError("provider down")

    with pytest.raises(RuntimeError):
        await diagnose(_incident("SchedulingFailed"), Broken(messages=iter([])), [], None, strategy="llm_first")


async def test_rules_first_strategy_never_touches_the_model_for_a_matching_rule():
    fake_model = GenericFakeChatModel(messages=iter([]))
    diagnosis = await diagnose(_incident("ProbeFailure"), fake_model, [], None, strategy="rules_first")
    assert diagnosis.recommended_action == "restart_pod"


# --- daily token budget -----------------------------------------------------------


def _spent(tokens: int) -> UsageMeter:
    meter = UsageMeter()
    meter.record(tokens)
    return meter


async def test_an_exhausted_budget_answers_from_the_rule_without_asking_the_model(caplog):
    fake_model = GenericFakeChatModel(messages=iter([]))  # any model call would raise
    with caplog.at_level(logging.WARNING, logger="ai.diagnose"):
        diagnosis = await diagnose(
            _incident("CrashLoopBackOff"), fake_model, [], None,
            strategy="llm_first", meter=_spent(5000), daily_token_budget=5000,
        )
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("CrashLoopBackOff", "restart_pod")
    warnings = [r for r in caplog.records if r.levelno == logging.WARNING]
    assert len(warnings) == 1 and "budget" in warnings[0].getMessage() and "incident-1" in warnings[0].getMessage()


async def test_an_exhausted_budget_still_investigates_an_incident_no_rule_matches(caplog):
    fake_model = GenericFakeChatModel(
        messages=iter([AIMessage(content='{"failure_mode": "SchedulingFailed", "recommended_action": "none", "confidence": 0.5}')])
    )
    with caplog.at_level(logging.WARNING, logger="ai.diagnose"):
        diagnosis = await diagnose(
            _incident("SchedulingFailed"), fake_model, [], None,
            strategy="llm_first", meter=_spent(9000), daily_token_budget=5000,
        )
    assert diagnosis.failure_mode == "SchedulingFailed"
    assert any("budget" in r.getMessage() and "exceeded" in r.getMessage() for r in caplog.records)


async def test_a_budget_that_is_not_yet_reached_leaves_llm_first_alone():
    fake_model = GenericFakeChatModel(messages=iter([AIMessage(content=_LLM_ANSWER)]))
    diagnosis = await diagnose(
        _incident("ProbeFailure"), fake_model, [], None, strategy="llm_first", meter=_spent(4999), daily_token_budget=5000,
    )
    assert diagnosis.recommended_action == "rollout_restart"


async def test_a_budget_of_zero_means_no_budget():
    fake_model = GenericFakeChatModel(messages=iter([AIMessage(content=_LLM_ANSWER)]))
    diagnosis = await diagnose(
        _incident("ProbeFailure"), fake_model, [], None, strategy="llm_first", meter=_spent(10**9), daily_token_budget=0,
    )
    assert diagnosis.recommended_action == "rollout_restart"


async def test_each_investigation_adds_its_tokens_to_the_meter():
    usage = {"input_tokens": 700, "output_tokens": 30, "total_tokens": 730}
    meter = UsageMeter()
    fake_model = GenericFakeChatModel(messages=iter([AIMessage(content=_LLM_ANSWER, usage_metadata=usage)]))
    await diagnose(_incident("ProbeFailure"), fake_model, [], None, strategy="llm_first", meter=meter, daily_token_budget=5000)
    assert meter.used == 730


async def test_the_budget_only_applies_under_llm_first():
    # rules_first already answers from the rule; and with no rule it must still investigate.
    exhausted = _spent(10**9)
    no_model = GenericFakeChatModel(messages=iter([]))
    rule = await diagnose(_incident("ProbeFailure"), no_model, [], None, strategy="rules_first", meter=exhausted, daily_token_budget=1)
    assert rule.recommended_action == "restart_pod"
    usage = {"input_tokens": 10, "output_tokens": 5, "total_tokens": 15}
    model = GenericFakeChatModel(
        messages=iter([AIMessage(content='{"failure_mode": "X", "recommended_action": "none", "confidence": 0.5}', usage_metadata=usage)])
    )
    before = exhausted.used
    answer = await diagnose(_incident("SchedulingFailed"), model, [], None, strategy="rules_first", meter=exhausted, daily_token_budget=1)
    assert answer.failure_mode == "X" and exhausted.used == before + 15


# --- rule-only failure modes ------------------------------------------------------


class _ModelMustNotBeCalled(GenericFakeChatModel):
    """Records every call, so a call swallowed by diagnose()'s own fallback
    (llm_first catches a failed investigation) still fails the test."""

    calls: list[str] = []

    def _generate(self, *args, **kwargs):
        self.calls.append("_generate")
        raise AssertionError("the model was invoked for a rule-only failure mode")

    async def _agenerate(self, *args, **kwargs):
        self.calls.append("_agenerate")
        raise AssertionError("the model was invoked for a rule-only failure mode")

    def bind_tools(self, *args, **kwargs):
        self.calls.append("bind_tools")
        return super().bind_tools(*args, **kwargs)


def _evicted_incident(*types: str) -> PendingIncident:
    now = datetime.now(timezone.utc)
    return PendingIncident(
        incident_id="incident-ev", namespace="default", kind="Pod", name="web-1",
        group_key="default/ReplicaSet/web",
        signals=[SignalPayload(type=t, severity="warning", timestamp=now, raw="The node was low on resource: memory.") for t in types],
        first_seen=now, last_seen=now,
    )


def test_pod_evicted_is_a_rule_only_mode():
    from ai.diagnose import RULE_ONLY_MODES

    assert "PodEvicted" in RULE_ONLY_MODES
    assert "JobFailed" not in RULE_ONLY_MODES


@pytest.mark.parametrize("strategy", ["rules_first", "llm_first"])
@pytest.mark.parametrize("meter,budget", [(None, 0), (UsageMeter(), 0), (_spent(10**9), 1)])
async def test_pod_evicted_never_reaches_the_model_under_any_strategy(strategy, meter, budget):
    model = _ModelMustNotBeCalled(messages=iter([]), calls=[])
    diagnosis = await diagnose(
        _evicted_incident("PodEvicted", "PodEvicted"), model, [], None,
        strategy=strategy, meter=meter, daily_token_budget=budget,
    )
    assert model.calls == []
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("PodEvicted", "none")


@pytest.mark.parametrize("strategy", ["rules_first", "llm_first"])
async def test_rule_only_mode_with_no_confident_rule_still_never_asks_the_model(strategy, monkeypatch):
    # Even if the rule analyzers had nothing to say, a rule-only incident must
    # get a fixed "none" answer, not a paid investigation.
    import ai.diagnose as diagnose_module

    monkeypatch.setattr(diagnose_module, "run_rule_based_analyzers", lambda incident, enabled_actions=None: None)
    model = _ModelMustNotBeCalled(messages=iter([]), calls=[])
    diagnosis = await diagnose(_evicted_incident("PodEvicted"), model, [], None, strategy=strategy)
    assert model.calls == []
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("PodEvicted", "none")


@pytest.mark.parametrize("earlier", ["ProbeFailure", "CrashLoopBackOff", "SchedulingFailed"])
@pytest.mark.parametrize("strategy,meter,budget", [
    ("rules_first", None, 0),
    ("llm_first", None, 0),
    ("llm_first", UsageMeter(), 0),
    ("llm_first", _spent(10**9), 1),
])
async def test_an_incident_with_any_eviction_is_rule_only(earlier, strategy, meter, budget):
    # Node pressure: probes time out, then the kubelet evicts. The eviction is
    # terminal for the pod, so the whole incident is rule-only: no model call
    # and no restart of a dead pod.
    model = _ModelMustNotBeCalled(messages=iter([]), calls=[])
    diagnosis = await diagnose(
        _evicted_incident(earlier, "PodEvicted"), model, [], None,
        strategy=strategy, meter=meter, daily_token_budget=budget,
    )
    assert model.calls == []
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("PodEvicted", "none")


@pytest.mark.parametrize("strategy", ["rules_first", "llm_first"])
async def test_job_failed_goes_through_the_model(strategy):
    fake_model = GenericFakeChatModel(
        messages=iter([AIMessage(content='{"failure_mode": "JobFailed", "recommended_action": "none", "confidence": 0.6}')])
    )
    diagnosis = await diagnose(_incident("JobFailed"), fake_model, [], None, strategy=strategy)
    assert diagnosis.failure_mode == "JobFailed" and diagnosis.confidence == 0.6


# --- cleanup_failed_pod ---------------------------------------------------------------


@pytest.mark.parametrize("strategy", ["rules_first", "llm_first"])
@pytest.mark.parametrize("meter,budget", [(None, 0), (UsageMeter(), 0), (_spent(10**9), 1)])
async def test_an_evicted_pod_gets_cleanup_failed_pod_from_the_rule_when_enabled_and_never_asks_the_model(strategy, meter, budget):
    model = _ModelMustNotBeCalled(messages=iter([]), calls=[])
    diagnosis = await diagnose(
        _evicted_incident("PodEvicted"), model, [], None, ("restart_pod", "cleanup_failed_pod"),
        strategy=strategy, meter=meter, daily_token_budget=budget,
    )
    assert model.calls == []
    assert (diagnosis.failure_mode, diagnosis.recommended_action, diagnosis.action_params) == ("PodEvicted", "cleanup_failed_pod", {})


@pytest.mark.parametrize("strategy", ["rules_first", "llm_first"])
@pytest.mark.parametrize("enabled", [(), ("restart_pod",), None])
async def test_an_evicted_pod_gets_none_when_cleanup_is_not_enabled(strategy, enabled):
    model = _ModelMustNotBeCalled(messages=iter([]), calls=[])
    diagnosis = await diagnose(_evicted_incident("PodEvicted"), model, [], None, enabled, strategy=strategy)
    assert model.calls == []
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("PodEvicted", "none")


async def test_the_model_is_never_offered_cleanup_and_its_answer_for_it_is_rejected():
    # A crash loop is investigated by the model under llm_first; the action list
    # it sees must not name cleanup_failed_pod, and an answer naming it is "none".
    seen: list[str] = []

    class _Recording(GenericFakeChatModel):
        def _generate(self, messages, *args, **kwargs):
            seen.extend(str(m.content) for m in messages)
            return super()._generate(messages, *args, **kwargs)

    model = _Recording(messages=iter([AIMessage(content='{"failure_mode": "ProbeFailure", "recommended_action": "cleanup_failed_pod", "confidence": 0.9}')]))
    diagnosis = await diagnose(
        _incident("ProbeFailure"), model, [], None, ("restart_pod", "cleanup_failed_pod"), strategy="llm_first",
    )
    assert seen and all("cleanup_failed_pod" not in text for text in seen)
    assert diagnosis.recommended_action == "none"
