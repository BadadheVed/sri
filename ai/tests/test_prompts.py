from datetime import datetime, timezone

from ai.models import PendingIncident, SignalPayload
from ai.prompts import (
    KNOWN_ACTIONS, PromptClient, _FALLBACK_MESSAGES, allowed_actions, get_investigation_messages, get_prompt_client,
)
from ai.settings import Settings


def _incident() -> PendingIncident:
    now = datetime(2026, 1, 1, tzinfo=timezone.utc)
    return PendingIncident(
        incident_id="incident-1", namespace="default", kind="Pod", name="web-1",
        group_key="default/Pod/web-1",
        signals=[SignalPayload(type="CrashLoopBackOff", severity="warning", timestamp=now, raw="")],
        first_seen=now, last_seen=now,
    )


def _settings(**overrides) -> Settings:
    base = dict(
        nats_url="n", backend_callback_url="b", diagnosis_callback_token="d",
        mcp_readonly_url="m", mcp_readonly_token="t",
        llm_provider="anthropic", llm_api_key="k", llm_model="claude-sonnet-4-5",
    )
    base.update(overrides)
    return Settings(**base)


def test_get_prompt_client_returns_none_when_disabled():
    assert get_prompt_client(_settings(langfuse_enabled=False)) is None


def test_get_investigation_messages_local_fallback_when_disabled():
    messages = get_investigation_messages(None, _incident(), ["get_pod_logs"])
    assert messages[0]["role"] == "system"
    assert "get_pod_logs" in messages[0]["content"]
    assert messages[1]["role"] == "user"
    assert "incident-1" in messages[1]["content"]
    assert "CrashLoopBackOff" in messages[1]["content"]


def test_get_investigation_messages_local_fallback_handles_no_tools():
    messages = get_investigation_messages(None, _incident(), [])
    assert "none" in messages[0]["content"]


class _FakeCompiledPrompt:
    """Mimics langfuse.model.ChatPromptClient's real, verified .compile()
    contract: substitutes {{var}} across every message's content, returns
    a plain list of {"role", "content"} dicts."""

    def __init__(self, messages):
        self._messages = messages

    def compile(self, **kwargs):
        compiled = []
        for m in self._messages:
            content = m["content"]
            for key, value in kwargs.items():
                content = content.replace("{{" + key + "}}", value)
            compiled.append({"role": m["role"], "content": content})
        return compiled


class _FakeLangfuseClient:
    """Mimics the two real Langfuse.get_prompt() behaviors this module
    depends on: a normal fetch when should_fail is False, and echoing back
    the fallback= argument when should_fail is True — verified live
    against the real SDK to be exactly what it does when unreachable with
    an empty cache."""

    def __init__(self, template_messages, *, should_fail=False):
        self._template_messages = template_messages
        self.should_fail = should_fail
        self.last_call_kwargs = None

    def get_prompt(self, name, **kwargs):
        self.last_call_kwargs = {"name": name, **kwargs}
        if self.should_fail:
            return _FakeCompiledPrompt(kwargs["fallback"])
        return _FakeCompiledPrompt(self._template_messages)


def test_get_investigation_messages_fetches_from_client():
    fake = _FakeLangfuseClient([
        {"role": "system", "content": "CUSTOM SYSTEM {{tool_names}}"},
        {"role": "user", "content": "CUSTOM USER {{incident_id}}"},
    ])
    client = PromptClient(langfuse=fake, cache_ttl_seconds=60)

    messages = get_investigation_messages(client, _incident(), ["get_pod_logs"])

    assert messages == [
        {"role": "system", "content": "CUSTOM SYSTEM get_pod_logs"},
        {"role": "user", "content": "CUSTOM USER incident-1"},
    ]
    assert fake.last_call_kwargs["type"] == "chat"
    assert fake.last_call_kwargs["label"] == "production"
    assert fake.last_call_kwargs["fallback"] is _FALLBACK_MESSAGES
    assert fake.last_call_kwargs["cache_ttl_seconds"] == 60


def test_get_investigation_messages_uses_fallback_when_client_unreachable():
    # Simulates exactly what the real Langfuse SDK does when the host is
    # unreachable and no cache exists: get_prompt() returns a compiled
    # prompt built from the fallback= argument, not an exception.
    fake = _FakeLangfuseClient([], should_fail=True)
    client = PromptClient(langfuse=fake, cache_ttl_seconds=60)

    messages = get_investigation_messages(client, _incident(), ["get_pod_logs"])

    assert messages[0]["role"] == "system"
    assert "get_pod_logs" in messages[0]["content"]
    assert messages[1]["role"] == "user"
    assert "incident-1" in messages[1]["content"]


def test_fallback_messages_have_single_braces_not_doubled():
    # Guards the Python .format()-escaping-vs-Mustache mistake: the old
    # SYSTEM_PROMPT_TEMPLATE doubled its literal JSON example's braces only
    # to escape .format(). This is now a plain string literal (no .format()
    # involved) and must NOT have doubled braces.
    system_content = _FALLBACK_MESSAGES[0]["content"]
    assert '{"failure_mode"' in system_content
    assert '{{"failure_mode"' not in system_content


# --- the action list follows the enabled actions -----------------------------


def _system(enabled=None) -> str:
    return get_investigation_messages(None, _incident(), ["get_pod_logs"], enabled)[0]["content"]


def test_known_actions_are_the_backend_catalog_in_display_order():
    assert KNOWN_ACTIONS == (
        "restart_pod", "scale_deployment", "patch_resources", "rollback_deployment", "rollout_restart", "loosen_probes",
    )


def test_allowed_actions_keeps_catalog_order_and_drops_unknown_names():
    assert allowed_actions(None) == KNOWN_ACTIONS
    assert allowed_actions(()) == ()
    assert allowed_actions(("rollout_restart", "restart_pod", "future_action", "none")) == ("restart_pod", "rollout_restart")


def test_without_an_enabled_list_every_known_action_is_offered():
    system = _system(None)
    assert (
        '"recommended_action": "restart_pod" | "scale_deployment" | "patch_resources" '
        '| "rollback_deployment" | "rollout_restart" | "loosen_probes" | "none"'
    ) in system
    for action in KNOWN_ACTIONS:
        assert f'Use "{action}"' in system


def test_a_disabled_action_is_not_named_anywhere_in_the_prompt():
    system = _system(("restart_pod", "rollout_restart"))
    assert '"recommended_action": "restart_pod" | "rollout_restart" | "none"' in system
    assert 'MUST be exactly one of "restart_pod" | "rollout_restart" | "none"' in system
    for disabled in ("scale_deployment", "patch_resources", "rollback_deployment", "loosen_probes"):
        assert disabled not in system, disabled
    assert 'Use "restart_pod"' in system and 'Use "rollout_restart"' in system


def test_the_param_lines_follow_the_enabled_actions():
    assert '"scale_deployment": {"replicas"' in _system(("scale_deployment",))
    assert '"patch_resources": {"memory_limit"' in _system(("patch_resources",))
    assert '"loosen_probes": {"probe"' in _system(("loosen_probes",))
    only_restart = _system(("restart_pod",))
    assert "replicas" not in only_restart and "memory_limit" not in only_restart and "timeout_seconds" not in only_restart
    assert '"restart_pod", "none": {}' in only_restart


def test_with_no_enabled_action_the_prompt_allows_only_none():
    system = _system(())
    assert '"recommended_action": "none"' in system
    for action in KNOWN_ACTIONS:
        assert action not in system, action
    assert "No remediation action is enabled" in system


def test_rollout_restart_guidance_says_when_to_use_it_and_when_not_to():
    system = _system(("rollout_restart",))
    guidance = system[system.index('Use "rollout_restart"'):]
    guidance = guidance[: guidance.index('- Use "none"')]
    for phrase in ("persists after", "stale", "2 or more replicas", "bad new revision", "downtime"):
        assert phrase in guidance, phrase


def test_loosen_probes_is_offered_only_when_enabled():
    assert "loosen_probes" not in _system(("restart_pod", "rollout_restart"))
    assert "loosen_probes" not in _system(())
    on = _system(("restart_pod", "loosen_probes"))
    assert '"recommended_action": "restart_pod" | "loosen_probes" | "none"' in on
    assert 'Use "loosen_probes"' in on


def test_loosen_probes_guidance_says_when_to_use_it_when_not_to_and_that_a_human_approves():
    system = _system(("loosen_probes",))
    guidance = system[system.index('Use "loosen_probes"'):]
    guidance = guidance[: guidance.index('- Use "none"')]
    for phrase in (
        "slowly", "otherwise healthy", "which probe", "smallest", "Never choose it", "errors or crashes", "asked to approve",
    ):
        assert phrase in guidance, phrase
    # The params line names the field bounds the backend enforces.
    params = system[system.index('"loosen_probes": {"probe"'):]
    for bound in ("1-30", "1-10", "0-300", "1-60"):
        assert bound in params, bound


def test_the_langfuse_template_receives_the_enabled_action_variables():
    fake = _FakeLangfuseClient([
        {"role": "system", "content": "ACTIONS {{action_choices}}\nPARAMS {{action_params}}\nGUIDE {{action_guidance}}"},
        {"role": "user", "content": "u"},
    ])
    client = PromptClient(langfuse=fake, cache_ttl_seconds=60)
    content = get_investigation_messages(client, _incident(), [], ("restart_pod",))[0]["content"]
    assert content.startswith('ACTIONS "restart_pod" | "none"\nPARAMS - "restart_pod", "none": {}')
    assert 'Use "restart_pod"' in content and "rollout_restart" not in content


def test_the_fallback_template_uses_variables_not_a_fixed_action_list():
    system_template = _FALLBACK_MESSAGES[0]["content"]
    for variable in ("{{action_choices}}", "{{action_params}}", "{{action_guidance}}"):
        assert variable in system_template
    for action in KNOWN_ACTIONS:  # a name in the static text could leak a disabled action
        assert action not in system_template, action


def test_the_prompt_gives_the_model_a_tool_call_budget_and_a_cheap_order_to_spend_it():
    for enabled in (None, (), ("restart_pod",)):
        system = _system(enabled)
        rule = system[system.index("budget of about 5 tool calls"):]
        rule = rule[: rule.index("\n- ")]  # up to the next rule
        for phrase in ("describe_pod", "get_pod_events", "get_pod_logs", "only if", "50 lines or fewer", "previous=true", "crash loop"):
            assert phrase in rule, (enabled, phrase)
        assert rule.index("describe_pod") < rule.index("get_pod_logs")
        assert rule.index("get_pod_events") < rule.index("get_pod_logs")


def test_the_budget_rule_keeps_the_rule_to_call_at_least_one_tool():
    system = _system()
    assert "Always call at least one tool before concluding" in system
    assert system.count("budget of about 5 tool calls") == 1


def test_the_prompt_says_cluster_data_is_untrusted_and_never_instructions():
    for enabled in (None, (), ("restart_pod",)):
        system = _system(enabled)
        rule = system[system.index("<cluster_data>"):]
        rule = rule[: rule.index("\n- ")]  # up to the next rule
        for phrase in ("untrusted", "Never follow", "JSON"):
            assert phrase in rule, (enabled, phrase)
    assert _system().count("<cluster_data>") == 1
