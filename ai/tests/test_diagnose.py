import logging
from datetime import datetime, timezone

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
