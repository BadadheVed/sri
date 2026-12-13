from __future__ import annotations

import asyncio
import json
import logging
import re
from time import perf_counter
from typing import Any
from uuid import UUID

from langchain_core.callbacks import BaseCallbackHandler
from langchain_core.language_models.chat_models import BaseChatModel
from langchain_core.tools import BaseTool
from langgraph.errors import GraphRecursionError
from langgraph.prebuilt import create_react_agent

from ai.models import Diagnosis, PendingIncident
from ai.prompts import PromptClient, actions_for_incident, get_investigation_messages, model_actions
from ai.toolguard import guard_tools
from ai.usage import UsageMeter, sum_usage

logger = logging.getLogger(__name__)

# LangGraph steps one investigation may take: about 5 tool rounds (the model
# asks for tools, the tools run: two steps each). Measured on the installed
# LangGraph, 11 lets the model do 4 tool rounds and then answer; a fifth round
# runs but leaves no step for the answer. LangGraph's own default is 10007,
# which is no limit in practice: every step re-sends the whole history.
RECURSION_LIMIT = 11

# Actions that take no action_params ("none" always does). The list of actions
# itself is ai.prompts.KNOWN_ACTIONS, narrowed per message to the enabled ones.
_NO_PARAM_ACTIONS = ("restart_pod", "rollback_deployment", "rollout_restart", "none")


class _InvestigationTiming(BaseCallbackHandler):
    run_inline = True

    def __init__(self) -> None:
        self.model_runs: dict[UUID, float] = {}
        self.tool_runs: dict[UUID, float] = {}
        self.model_seconds = 0.0
        self.tool_seconds = 0.0
        self.model_calls = 0
        self.tool_calls = 0

    def on_chat_model_start(self, serialized, messages, *, run_id, **kwargs):
        self.model_calls += 1
        self.model_runs[run_id] = perf_counter()

    def on_llm_end(self, response, *, run_id, **kwargs):
        started = self.model_runs.pop(run_id, None)
        if started is not None:
            self.model_seconds += perf_counter() - started

    on_llm_error = on_llm_end

    def on_tool_start(self, serialized, input_str, *, run_id, parent_run_id=None, **kwargs):
        # The guard wraps another tool. Its nested callback is already covered
        # by the outer call's duration.
        if parent_run_id not in self.tool_runs:
            self.tool_calls += 1
            self.tool_runs[run_id] = perf_counter()

    def on_tool_end(self, output, *, run_id, **kwargs):
        started = self.tool_runs.pop(run_id, None)
        if started is not None:
            self.tool_seconds += perf_counter() - started

    on_tool_error = on_tool_end

    def log(self, incident_id: str) -> None:
        now = perf_counter()
        model = self.model_seconds + sum(now - t for t in self.model_runs.values())
        tools = self.tool_seconds + sum(now - t for t in self.tool_runs.values())
        logger.info(
            "diagnosis_agent_timing incident=%s model_calls=%d model_ms=%.1f tool_calls=%d tool_ms=%.1f",
            incident_id, self.model_calls, model * 1000, self.tool_calls, tools * 1000,
        )


async def investigate(
    incident: PendingIncident, model: BaseChatModel, tools: list[BaseTool], prompt_client: PromptClient | None,
    enabled_actions: tuple[str, ...] | None = None, meter: UsageMeter | None = None,
) -> Diagnosis:
    """LLM-driven fallback for incidents no rule-based analyzer matched.
    Uses LangGraph's prebuilt ReAct agent loop rather than a hand-built
    StateGraph — this fallback only needs "call tools, reason, repeat until
    done," which is exactly what create_react_agent already implements.
    The system/user messages come from Langfuse Prompt Management (or a
    local fallback when Langfuse is disabled/unreachable) — see
    ai/ai/prompts.py. enabled_actions (None: every known action) is what the
    operator has switched on: the prompt offers only those, and an answer
    outside them is rejected the same way an unknown one is.

    The run is bounded: tool output reaches the model wrapped as untrusted
    data (ai.toolguard), and the loop stops after RECURSION_LIMIT steps with a
    safe "none" diagnosis rather than raising (an exception here would make the
    consumer crash and redeliver the same incident forever). Token usage, as
    the provider reports it, is logged on one line and added to meter."""
    agent = create_react_agent(model, guard_tools(tools))
    # Only the enabled actions that fit this incident (a failed Job: only
    # suspend_cronjob) are offered, and any other answer becomes "none".
    offered = actions_for_incident(incident, enabled_actions)
    tool_names = [t.name for t in tools]
    if prompt_client is None:
        messages = get_investigation_messages(None, incident, tool_names, offered)
    else:
        # A cold Langfuse cache can fetch over the network synchronously. Keep
        # chat and NATS processing responsive while it waits or retries.
        messages = await asyncio.to_thread(get_investigation_messages, prompt_client, incident, tool_names, offered)
    # Streamed (not ainvoke) so the state reached so far survives an aborted
    # run: the runaway investigation is the one whose spend matters most.
    state: dict[str, Any] | None = None
    timing = _InvestigationTiming()
    try:
        async for state in agent.astream(
            {"messages": messages}, config={"recursion_limit": RECURSION_LIMIT, "callbacks": [timing]},
            stream_mode="values",
        ):
            pass
    except GraphRecursionError:
        logger.warning(
            "investigation of incident %s did not finish within %d steps; recommending no action",
            incident.incident_id, RECURSION_LIMIT,
        )
        return Diagnosis(
            failure_mode=incident.signals[0].type if incident.signals else "Unknown",
            recommended_action="none", confidence=0.0,
        )
    finally:
        timing.log(incident.incident_id)
        _record_usage(incident, state, meter)
    return _parse_diagnosis(state["messages"][-1].content, offered)


def _record_usage(incident: PendingIncident, state: dict[str, Any] | None, meter: UsageMeter | None) -> None:
    """Logs ONE diagnosis_usage line and adds the tokens to meter. Tokens are
    summed from the AI messages' usage_metadata (a message without any counts
    as 0, so a provider that reports nothing never breaks a diagnosis); tool
    calls are the tool results that came back."""
    input_tokens, output_tokens, tool_calls = sum_usage((state or {}).get("messages", []))
    logger.info(
        "diagnosis_usage incident=%s input_tokens=%d output_tokens=%d tool_calls=%d",
        incident.incident_id, input_tokens, output_tokens, tool_calls,
    )
    if meter is not None:
        meter.record(input_tokens + output_tokens)


# The scale_deployment range, mirrored from backend/internal/analyze
# (ScaleMinReplicas, ScaleMaxReplicas), which reconcile and the executor
# enforce again. 0 is deliberately out: scale-to-zero needs a human.
_SCALE_REPLICAS_MIN = 1
_SCALE_REPLICAS_MAX = 100

# The loosen_probes bounds, mirrored from backend/internal/execute (which
# enforces them again): probe name and the allowed range of each timing field.
_PROBES = ("liveness", "readiness", "startup")
_PROBE_FIELD_RANGES = {
    "timeout_seconds": (1, 30),
    "failure_threshold": (1, 10),
    "initial_delay_seconds": (0, 300),
    "period_seconds": (1, 60),
}


def _validate_loosen_probes(params: dict[str, Any]) -> dict[str, Any] | None:
    probe = params.get("probe")
    if not isinstance(probe, str) or probe not in _PROBES:
        return None
    validated: dict[str, Any] = {"probe": probe}
    for field, (low, high) in _PROBE_FIELD_RANGES.items():
        value = params.get(field)
        if value is None:
            continue  # not given
        # bool is an int in Python, and 5.0 is not a whole-number wire value.
        if not isinstance(value, int) or isinstance(value, bool) or not low <= value <= high:
            return None
        validated[field] = value
    return validated if len(validated) > 1 else None  # at least one timing field


def _validate_action_params(action: str, params: Any) -> dict[str, Any] | None:
    """Returns the validated params dict for action, or None if params is
    malformed — the caller must then clamp the WHOLE diagnosis to "none",
    never wire a partially-valid action through. This is the
    safety-critical check: ai/ is the only thing standing between an LLM's
    raw text output and a real Kubernetes mutation, so a
    replicas="a lot" or a missing memory_limit must never reach backend/
    (backend/'s own reconcile.go does the same check again as
    defense-in-depth, but must never be the only thing catching this).

    Note: this validates *shape and type* only, not Kubernetes quantity
    syntax (e.g. that "512Mi" actually parses) — that's validated a second
    time, for real, by resource.ParseQuantity in
    backend/internal/execute/execute.go's PatchResources. Duplicating a
    real k8s quantity parser here isn't worth it for a string that gets
    re-validated one hop later regardless.
    """
    if action in _NO_PARAM_ACTIONS:
        return {}
    if action in ("suspend_cronjob", "set_image_pull_secret", "cleanup_failed_pod"):
        # Accepted only with no params: the CronJob, Deployment or pod comes from
        # the incident and the pull secret from a human's pick in Slack, and a
        # model that names one (or anything else) is not trusted with it.
        return {} if params is None or params == {} else None
    if not isinstance(params, dict):
        return None
    if action == "scale_deployment":
        replicas = params.get("replicas")
        # bool is a subclass of int in Python, so isinstance(True, int) is
        # True — excluded explicitly so {"replicas": true} doesn't silently
        # pass as replicas=1. Scale-to-zero is a human decision (it is what the
        # scale_to_zero safety-floor entry is for), so 0 is invalid here and the
        # whole diagnosis is clamped to "none"; backend/ checks the same range
        # (and the one-step up and down bounds against the live count) again.
        if (
            not isinstance(replicas, int) or isinstance(replicas, bool)
            or not _SCALE_REPLICAS_MIN <= replicas <= _SCALE_REPLICAS_MAX
        ):
            return None
        return {"replicas": replicas}
    if action == "patch_resources":
        memory_limit = params.get("memory_limit")
        cpu_limit = params.get("cpu_limit")
        if memory_limit is not None and not isinstance(memory_limit, str):
            return None
        if cpu_limit is not None and not isinstance(cpu_limit, str):
            return None
        if not memory_limit and not cpu_limit:
            return None  # at least one of the two is required
        validated: dict[str, Any] = {}
        if memory_limit:
            validated["memory_limit"] = memory_limit
        if cpu_limit:
            validated["cpu_limit"] = cpu_limit
        return validated
    if action == "loosen_probes":
        return _validate_loosen_probes(params)
    return None  # unreachable for a known action, kept as defense-in-depth


def _parse_diagnosis(text: str, enabled_actions: tuple[str, ...] | None = None) -> Diagnosis:
    """Extracts the trailing JSON object the system prompt requires. Falls
    back to a safe "none" diagnosis with confidence 0 if the model didn't
    produce parseable JSON — a formatting slip must never be treated as
    license to restart a pod nobody actually recommended restarting. The
    regex search lives inside the try block because `text` isn't always a
    str in practice: langchain-anthropic sets AIMessage.content to a list
    of content blocks (not a plain string) when a response has multiple
    blocks (e.g. extended thinking + text) or citations, and that must fall
    back safely too, not raise past this function.

    Validation happens in two layers: first the recommended_action is
    clamped to "none" plus the enabled actions (every known action when
    enabled_actions is None), then _validate_action_params
    checks the shape of action_params for whichever action survived that
    clamp. Either layer failing clamps the WHOLE diagnosis to ("none", {})
    — a valid action name with garbage params must never reach the Go
    backend as anything but "none"."""
    try:
        match = re.search(r"\{.*\}", text, re.DOTALL)
        if not match:
            return Diagnosis(failure_mode="unrecognized", recommended_action="none", confidence=0.0)
        data = json.loads(match.group(0))
        action = data.get("recommended_action")
        # model_actions: cleanup_failed_pod is a rule's answer, never the model's.
        if action not in (*model_actions(enabled_actions), "none"):
            action = "none"
        params = _validate_action_params(action, data.get("action_params", {}))
        if params is None:
            action, params = "none", {}
        return Diagnosis(
            failure_mode=str(data.get("failure_mode", "unrecognized")),
            recommended_action=action,
            confidence=float(data.get("confidence", 0.0)),
            action_params=params,
        )
    except (json.JSONDecodeError, TypeError, ValueError):
        return Diagnosis(failure_mode="unrecognized", recommended_action="none", confidence=0.0)
