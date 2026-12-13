from __future__ import annotations

import re
from collections.abc import Callable

from ai.models import Diagnosis, PendingIncident

# An analyzer gets the incident and the enabled action names (None: no list
# was given). Only analyze_evicted looks at the list.
Analyzer = Callable[[PendingIncident, "tuple[str, ...] | None"], "Diagnosis | None"]


def analyze_crashloop(incident: PendingIncident, enabled_actions: tuple[str, ...] | None = None) -> Diagnosis | None:
    """Ported from the deleted backend/internal/analyze.CrashLoopAnalyzer —
    same match condition, same confidence, same recommended action."""
    for s in incident.signals:
        if s.type == "CrashLoopBackOff":
            return Diagnosis(failure_mode="CrashLoopBackOff", recommended_action="restart_pod", confidence=0.9)
    return None


def analyze_probe_failure(incident: PendingIncident, enabled_actions: tuple[str, ...] | None = None) -> Diagnosis | None:
    for s in incident.signals:
        if s.type == "ProbeFailure":
            return Diagnosis(failure_mode="ProbeFailure", recommended_action="restart_pod", confidence=0.7)
    return None


_EVICTION_MESSAGE_MAX = 300
_CONTROL_CHARS = re.compile(r"[\x00-\x1f\x7f]+")


def _quote_event_message(raw: str) -> str:
    """The kubelet's message, as quoted data: control characters (newlines,
    ANSI escapes) collapsed to a space, cut to _EVICTION_MESSAGE_MAX."""
    text = " ".join(_CONTROL_CHARS.sub(" ", raw).split())
    if len(text) > _EVICTION_MESSAGE_MAX:
        text = text[:_EVICTION_MESSAGE_MAX] + "..."
    return text


def analyze_evicted(incident: PendingIncident, enabled_actions: tuple[str, ...] | None = None) -> Diagnosis | None:
    """An evicted pod is answered by this rule alone (see
    diagnose.RULE_ONLY_MODES): node pressure evicts many pods at once, and its
    cause is the node, not the pod, so there is nothing for the model to find
    that is worth one paid investigation per pod. The workload's controller has
    already replaced the pod, so the answer is cleanup_failed_pod (delete the
    dead pod object) when that action is in enabled_actions, and "none"
    otherwise, including when no list was given: deleting needs the action to
    be on, and the backend still decides whether it runs."""
    for s in incident.signals:
        if s.type == "PodEvicted":
            message = _quote_event_message(s.raw)
            reason = f' The kubelet said: "{message}".' if message else ""
            head = f"Pod {incident.namespace}/{incident.name} was evicted by the kubelet.{reason} "
            if enabled_actions is not None and "cleanup_failed_pod" in enabled_actions:
                summary = (
                    head + "Its controller has replaced it, so SAGE recommends cleanup_failed_pod: delete the leftover "
                    "Failed pod object (the reason and message above are recorded in the audit log first)."
                )
                return Diagnosis(failure_mode="PodEvicted", recommended_action="cleanup_failed_pod", confidence=0.9, summary=summary)
            summary = head + "SAGE takes no action on the evicted pod here; cleanup of failed pods is handled separately."
            return Diagnosis(failure_mode="PodEvicted", recommended_action="none", confidence=0.9, summary=summary)
    return None


# Tried in order; the first analyzer to return a non-None Diagnosis wins.
# SchedulingFailed and ImagePullError are deliberately NOT covered by a
# rule here — restarting the pod doesn't fix either one (a scheduling
# constraint or a bad image reference survives a restart unchanged), so
# they're exactly the cases meant to reach the LLM investigation loop
# (investigate.py) instead of being force-matched to a wrong rule.
# JobFailed has no rule either: why a Job keeps failing needs investigating.
# analyze_evicted is first: an eviction is terminal for the pod, so an earlier
# crash loop or probe failure in the same incident is stale, and restarting a
# pod that is already gone is wrong.
REGISTRY: list[Analyzer] = [analyze_evicted, analyze_crashloop, analyze_probe_failure]


def run_rule_based_analyzers(incident: PendingIncident, enabled_actions: tuple[str, ...] | None = None) -> Diagnosis | None:
    for analyzer in REGISTRY:
        diagnosis = analyzer(incident, enabled_actions)
        if diagnosis is not None:
            return diagnosis
    return None
