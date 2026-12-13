from datetime import datetime, timezone

import pytest

from ai.analyzers import run_rule_based_analyzers
from ai.models import PendingIncident, SignalPayload


def _incident(signal_type: str) -> PendingIncident:
    now = datetime.now(timezone.utc)
    return PendingIncident(
        incident_id="incident-1", namespace="default", kind="Pod", name="web-1",
        group_key="default/Pod/web-1",
        signals=[SignalPayload(type=signal_type, severity="warning", timestamp=now, raw="")],
        first_seen=now, last_seen=now,
    )


def test_matches_crashloop():
    diagnosis = run_rule_based_analyzers(_incident("CrashLoopBackOff"))
    assert diagnosis is not None
    assert diagnosis.failure_mode == "CrashLoopBackOff"
    assert diagnosis.recommended_action == "restart_pod"


def test_matches_probe_failure():
    diagnosis = run_rule_based_analyzers(_incident("ProbeFailure"))
    assert diagnosis is not None
    assert diagnosis.recommended_action == "restart_pod"


def test_no_rule_matches_scheduling_failed():
    assert run_rule_based_analyzers(_incident("SchedulingFailed")) is None


def test_no_rule_matches_image_pull_error():
    assert run_rule_based_analyzers(_incident("ImagePullError")) is None


def _evicted(raw: str, *, kind: str = "Pod", name: str = "web-abc-xyz") -> PendingIncident:
    now = datetime.now(timezone.utc)
    return PendingIncident(
        incident_id="incident-2", namespace="default", kind=kind, name=name,
        group_key="default/ReplicaSet/web-abc",
        signals=[SignalPayload(type="PodEvicted", severity="warning", timestamp=now, raw=raw)],
        first_seen=now, last_seen=now,
    )


_EVICTION_MESSAGE = (
    "The node was low on resource: memory. Threshold quantity: 100Mi, available: 51200Ki. "
    "Container app was using 812Mi, request is 256Mi, has larger consumption of memory."
)


def test_evicted_pod_gets_a_no_action_rule_diagnosis_that_quotes_the_reason():
    diagnosis = run_rule_based_analyzers(_evicted(_EVICTION_MESSAGE))
    assert diagnosis is not None
    assert diagnosis.failure_mode == "PodEvicted"
    assert diagnosis.recommended_action == "none"
    assert diagnosis.action_params == {}
    assert "evicted" in diagnosis.summary.lower()
    assert "default/web-abc-xyz" in diagnosis.summary
    assert f'"{_EVICTION_MESSAGE}"' in diagnosis.summary
    assert "cleanup" in diagnosis.summary.lower() and "separately" in diagnosis.summary.lower()


def test_evicted_pod_without_a_message_still_says_evicted():
    diagnosis = run_rule_based_analyzers(_evicted(""))
    assert diagnosis is not None and diagnosis.recommended_action == "none"
    assert "evicted" in diagnosis.summary.lower()
    assert '""' not in diagnosis.summary


def test_eviction_message_is_bounded_and_stripped_of_control_characters():
    diagnosis = run_rule_based_analyzers(_evicted("low on memory\x1b[31m\n" + "x" * 5000))
    assert diagnosis is not None
    assert "\x1b" not in diagnosis.summary and "\n" not in diagnosis.summary
    assert len(diagnosis.summary) < 600


@pytest.mark.parametrize("other", ["CrashLoopBackOff", "ProbeFailure"])
def test_the_eviction_rule_wins_over_a_crash_loop_or_probe_failure_in_the_same_incident(other):
    # The eviction is terminal for the pod; an earlier crash loop or probe
    # failure is stale, and restarting a dead pod is wrong.
    incident = _evicted(_EVICTION_MESSAGE)
    incident.signals.insert(0, SignalPayload(type=other, severity="warning", timestamp=incident.first_seen, raw=""))
    diagnosis = run_rule_based_analyzers(incident)
    assert diagnosis is not None
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("PodEvicted", "none")


def test_no_rule_matches_job_failed():
    assert run_rule_based_analyzers(_incident("JobFailed")) is None


# --- cleanup_failed_pod: the rule recommends it only when it is enabled -------------

_ENABLED = ("restart_pod", "cleanup_failed_pod")


def test_an_evicted_pod_gets_cleanup_failed_pod_when_it_is_enabled():
    diagnosis = run_rule_based_analyzers(_evicted(_EVICTION_MESSAGE), _ENABLED)
    assert diagnosis is not None
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("PodEvicted", "cleanup_failed_pod")
    assert diagnosis.action_params == {}
    assert diagnosis.confidence == 0.9
    # The summary still explains the eviction: what was evicted and what the kubelet said.
    assert "evicted" in diagnosis.summary.lower()
    assert "default/web-abc-xyz" in diagnosis.summary
    assert f'"{_EVICTION_MESSAGE}"' in diagnosis.summary
    assert "cleanup_failed_pod" in diagnosis.summary


@pytest.mark.parametrize("enabled", [(), ("restart_pod", "rollout_restart"), None])
def test_an_evicted_pod_gets_none_when_cleanup_is_not_in_the_enabled_list(enabled):
    # None (no list given) is not an opt-in either: deleting a pod object needs
    # the action to be on, and the rule never assumes it.
    diagnosis = run_rule_based_analyzers(_evicted(_EVICTION_MESSAGE), enabled)
    assert diagnosis is not None
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("PodEvicted", "none")
    assert diagnosis.action_params == {}
    assert f'"{_EVICTION_MESSAGE}"' in diagnosis.summary
    assert "cleanup_failed_pod" not in diagnosis.summary or "not enabled" in diagnosis.summary


@pytest.mark.parametrize("other", ["CrashLoopBackOff", "ProbeFailure"])
def test_a_mixed_incident_with_an_eviction_gets_cleanup_not_a_restart(other):
    incident = _evicted(_EVICTION_MESSAGE)
    incident.signals.insert(0, SignalPayload(type=other, severity="warning", timestamp=incident.first_seen, raw=""))
    diagnosis = run_rule_based_analyzers(incident, _ENABLED)
    assert (diagnosis.failure_mode, diagnosis.recommended_action) == ("PodEvicted", "cleanup_failed_pod")


@pytest.mark.parametrize("signal_type,action", [("CrashLoopBackOff", "restart_pod"), ("ProbeFailure", "restart_pod")])
def test_no_other_rule_ever_recommends_cleanup_failed_pod(signal_type, action):
    diagnosis = run_rule_based_analyzers(_incident(signal_type), _ENABLED)
    assert diagnosis.recommended_action == action
    assert run_rule_based_analyzers(_incident("SchedulingFailed"), _ENABLED) is None
    assert run_rule_based_analyzers(_incident("ImagePullError"), _ENABLED) is None
    assert run_rule_based_analyzers(_incident("JobFailed"), _ENABLED) is None
