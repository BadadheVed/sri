import asyncio
import json
import logging
from types import SimpleNamespace
from unittest.mock import AsyncMock, patch

import httpx
import pytest

from ai.runtime_config import RuntimeConfig, RuntimeConfigClient, RuntimeResolver, build_runtime, fingerprint
from ai.settings import Settings

# Distinct dummy secrets so a leak into a log line is greppable.
LLM_KEY = "sk-test-LLMKEY-aaaa1111"
LF_SECRET = "sk-lf-test-LFSECRET-bbbb2222"

ALL_TOOLS = [
    "get_pod_logs", "get_pod_events", "describe_pod", "describe_deployment", "describe_cronjob",
    "list_pull_secret_candidates",
    # the cluster-state tools mcp-readonly-server registers
    "cluster_overview", "list_namespaces", "list_pods", "list_deployments", "list_nodes",
]

WITHOUT_LOGS = [n for n in ALL_TOOLS if n != "get_pod_logs"]

ALL_ACTIONS = ["restart_pod", "scale_deployment", "patch_resources", "rollback_deployment", "rollout_restart"]


def _body(**overrides) -> dict:
    body = {
        "llm": {"provider": "openai", "model": "gpt-4o", "api_key": LLM_KEY},
        "langfuse": {"host": "http://lf:3000", "public_key": "pk-1", "secret_key": LF_SECRET},
        "enabled_read_tools": ALL_TOOLS,
        "enabled_actions": ALL_ACTIONS,
    }
    body.update(overrides)
    return body


class Clock:
    def __init__(self) -> None:
        self.now = 1000.0

    def __call__(self) -> float:
        return self.now


class Backend:
    """A fake backend behind httpx.MockTransport that counts requests."""

    def __init__(self, respond) -> None:
        self.respond = respond
        self.requests: list[httpx.Request] = []

    def factory(self, **kwargs) -> httpx.AsyncClient:
        def handler(request: httpx.Request) -> httpx.Response:
            self.requests.append(request)
            return self.respond(request)

        return httpx.AsyncClient(transport=httpx.MockTransport(handler), **kwargs)


def _ok(body=None):
    return lambda request: httpx.Response(200, json=body if body is not None else _body())


def _client(backend: Backend, clock: Clock | None = None, token: str = "rc-token", ttl: float = 30) -> RuntimeConfigClient:
    return RuntimeConfigClient(
        "http://backend:8080", token, ttl_seconds=ttl, http=backend.factory, clock=clock or Clock(),
    )


# --- fetching and parsing ----------------------------------------------------


async def test_get_fetches_with_its_own_bearer_token_and_parses_the_response():
    backend = Backend(_ok())
    cfg = await _client(backend).get()

    assert [str(r.url) for r in backend.requests] == ["http://backend:8080/internal/runtime-config"]
    assert backend.requests[0].method == "GET"
    assert backend.requests[0].headers["Authorization"] == "Bearer rc-token"
    assert cfg == RuntimeConfig(
        llm_provider="openai", llm_model="gpt-4o", llm_api_key=LLM_KEY,
        langfuse_host="http://lf:3000", langfuse_public_key="pk-1", langfuse_secret_key=LF_SECRET,
        enabled_read_tools=tuple(ALL_TOOLS), enabled_actions=tuple(ALL_ACTIONS), fetched=True,
    )


async def test_concurrent_reads_share_the_first_permission_snapshot():
    client = RuntimeConfigClient("http://backend:8080", "t", clock=Clock())
    entered = asyncio.Event()
    release = asyncio.Event()
    config = RuntimeConfig(enabled_read_tools=(), enabled_actions=(), fetched=True)

    async def fetch():
        entered.set()
        await release.wait()
        return config

    with patch.object(client, "_fetch", AsyncMock(side_effect=fetch)) as request:
        first = asyncio.create_task(client.get())
        await entered.wait()
        second = asyncio.create_task(client.get())
        await asyncio.sleep(0)
        assert not second.done()
        release.set()
        assert await asyncio.gather(first, second) == [config, config]
        request.assert_awaited_once()


async def test_trailing_slash_on_base_url_is_tolerated():
    backend = Backend(_ok())
    client = RuntimeConfigClient("http://backend:8080/", "t", http=backend.factory, clock=Clock())
    await client.get()
    assert str(backend.requests[0].url) == "http://backend:8080/internal/runtime-config"


async def test_empty_stored_fields_stay_empty_and_explicit_empty_tools_is_kept():
    body = _body(llm={"provider": "", "model": "", "api_key": ""}, langfuse={"host": "", "public_key": "", "secret_key": ""}, enabled_read_tools=[])
    cfg = await _client(Backend(_ok(body))).get()
    assert cfg.llm_api_key == "" and cfg.langfuse_host == ""
    assert cfg.enabled_read_tools == ()  # explicit "no tools", not "unrestricted"


async def test_explicit_empty_actions_is_kept_and_a_subset_is_parsed_in_order():
    none_on = await _client(Backend(_ok(_body(enabled_actions=[])))).get()
    assert none_on.enabled_actions == ()  # explicit "no action", not "all actions"
    some = await _client(Backend(_ok(_body(enabled_actions=["restart_pod", "rollout_restart"])))).get()
    assert some.enabled_actions == ("restart_pod", "rollout_restart")


async def test_a_backend_that_does_not_send_enabled_actions_means_every_known_action():
    body = {k: v for k, v in _body().items() if k != "enabled_actions"}
    cfg = await _client(Backend(_ok(body))).get()
    assert cfg.enabled_actions is None
    assert cfg.llm_api_key == LLM_KEY  # the rest of the response is still used


def test_the_default_config_is_empty_and_marked_as_never_fetched():
    cfg = RuntimeConfig()
    assert cfg.llm_provider == cfg.llm_model == cfg.llm_api_key == ""
    assert cfg.enabled_read_tools is None
    assert cfg.enabled_actions is None
    assert cfg.fetched is False


async def test_a_parsed_response_is_marked_as_fetched_even_when_it_stores_nothing():
    body = _body(llm={"provider": "", "model": "", "api_key": ""}, langfuse={"host": "", "public_key": "", "secret_key": ""})
    assert (await _client(Backend(_ok(body))).get()).fetched is True


def test_fetched_does_not_change_the_fingerprint():
    assert fingerprint(RuntimeConfig(fetched=True)) == fingerprint(RuntimeConfig())


# --- TTL cache ---------------------------------------------------------------


async def test_value_is_cached_within_the_ttl_and_refetched_after_it():
    backend, clock = Backend(_ok()), Clock()
    client = _client(backend, clock, ttl=30)

    first = await client.get()
    clock.now += 29
    assert await client.get() == first
    assert len(backend.requests) == 1

    clock.now += 2  # 31s since the fetch
    await client.get()
    assert len(backend.requests) == 2


async def test_a_change_on_the_backend_is_picked_up_after_the_ttl():
    state = {"body": _body()}
    backend, clock = Backend(lambda r: httpx.Response(200, json=state["body"])), Clock()
    client = _client(backend, clock)
    await client.get()

    state["body"] = _body(llm={"provider": "openai", "model": "gpt-4o", "api_key": "sk-rotated-zzzz9999"})
    clock.now += 31
    assert (await client.get()).llm_api_key == "sk-rotated-zzzz9999"


# --- fallback ----------------------------------------------------------------

FAILURES = {
    "http 500": lambda r: httpx.Response(500, text="boom"),
    "http 401": lambda r: httpx.Response(401, text="invalid bearer token"),
    "http 404": lambda r: httpx.Response(404),
    "bad json": lambda r: httpx.Response(200, text="{not json"),
    "json array": lambda r: httpx.Response(200, json=[1, 2]),
    "llm not an object": lambda r: httpx.Response(200, json=_body(llm="x")),
    "non-string field": lambda r: httpx.Response(200, json=_body(llm={"provider": 1, "model": "m", "api_key": "k"})),
    "tools not a list": lambda r: httpx.Response(200, json=_body(enabled_read_tools="get_pod_logs")),
    "tools missing": lambda r: httpx.Response(200, json={k: v for k, v in _body().items() if k != "enabled_read_tools"}),
    "tool not a string": lambda r: httpx.Response(200, json=_body(enabled_read_tools=[1])),
    "actions not a list": lambda r: httpx.Response(200, json=_body(enabled_actions="restart_pod")),
    "actions null": lambda r: httpx.Response(200, json=_body(enabled_actions=None)),
    "action not a string": lambda r: httpx.Response(200, json=_body(enabled_actions=[1])),
}


def _raise(exc):
    def respond(request):
        raise exc

    return respond


FAILURES["timeout"] = _raise(httpx.ReadTimeout("slow"))
FAILURES["connection refused"] = _raise(httpx.ConnectError("refused"))


@pytest.mark.parametrize("name", sorted(FAILURES))
async def test_any_failure_with_nothing_cached_returns_an_empty_never_fetched_config(name):
    cfg = await _client(Backend(FAILURES[name])).get()
    assert cfg == RuntimeConfig()
    assert cfg.enabled_read_tools is None
    assert cfg.fetched is False


@pytest.mark.parametrize("name", sorted(FAILURES))
async def test_any_failure_after_a_good_fetch_keeps_the_last_good_value(name):
    mode = {"fail": False}

    def respond(request):
        return FAILURES[name](request) if mode["fail"] else httpx.Response(200, json=_body())

    backend, clock = Backend(respond), Clock()
    client = _client(backend, clock)
    good = await client.get()

    mode["fail"] = True
    clock.now += 31
    assert await client.get() == good
    assert len(backend.requests) == 2


async def test_without_a_token_nothing_is_requested_and_the_result_is_empty(caplog):
    backend = Backend(_ok())
    with caplog.at_level(logging.WARNING, logger="ai.runtime_config"):
        cfg = await _client(backend, token="").get()
    assert cfg == RuntimeConfig()
    assert backend.requests == []
    assert any("RUNTIME_CONFIG_TOKEN" in r.getMessage() for r in caplog.records)


async def test_a_failure_is_not_retried_until_the_ttl_so_a_down_backend_adds_no_latency():
    backend, clock = Backend(FAILURES["http 500"]), Clock()
    client = _client(backend, clock)
    await client.get()
    clock.now += 5
    await client.get()
    assert len(backend.requests) == 1

    clock.now += 30
    await client.get()
    assert len(backend.requests) == 2


async def test_get_never_raises_even_for_unexpected_errors():
    def factory(**kwargs):
        raise RuntimeError("factory exploded")

    client = RuntimeConfigClient("http://b", "t", http=factory, clock=Clock())
    assert await client.get() == RuntimeConfig()


# --- fingerprint -------------------------------------------------------------


def test_fingerprint_is_stable_and_does_not_contain_the_secrets():
    cfg = RuntimeConfig(llm_provider="openai", llm_model="m", llm_api_key=LLM_KEY, langfuse_secret_key=LF_SECRET)
    same = RuntimeConfig(llm_provider="openai", llm_model="m", llm_api_key=LLM_KEY, langfuse_secret_key=LF_SECRET)
    fp = fingerprint(cfg)
    assert fp == fingerprint(same)
    assert len(fp) == 64 and all(c in "0123456789abcdef" for c in fp)
    assert LLM_KEY not in fp and LF_SECRET not in fp


@pytest.mark.parametrize(
    "field",
    ["llm_provider", "llm_model", "llm_api_key", "langfuse_host", "langfuse_public_key", "langfuse_secret_key"],
)
def test_fingerprint_changes_when_any_model_or_langfuse_field_changes(field):
    base = RuntimeConfig()
    assert fingerprint(RuntimeConfig(**{field: "x"})) != fingerprint(base)


def test_fingerprint_does_not_confuse_values_that_shift_between_fields():
    assert fingerprint(RuntimeConfig(llm_provider="ab", llm_model="c")) != fingerprint(RuntimeConfig(llm_provider="a", llm_model="bc"))


def test_fingerprint_ignores_the_tool_and_action_lists_because_they_need_no_rebuild():
    assert fingerprint(RuntimeConfig(enabled_read_tools=("describe_pod",))) == fingerprint(RuntimeConfig())
    assert fingerprint(RuntimeConfig(enabled_actions=("restart_pod",))) == fingerprint(RuntimeConfig())


# --- no secret in logs -------------------------------------------------------


@pytest.mark.parametrize("name", sorted(FAILURES))
async def test_logs_never_contain_secret_values(name, caplog):
    leaky = {
        "http 500": lambda r: httpx.Response(500, text=f"upstream said {LLM_KEY} {LF_SECRET}"),
        "bad json": lambda r: httpx.Response(200, text=f'{{"api_key": "{LLM_KEY}" oops'),
        "non-string field": lambda r: httpx.Response(200, json=_body(llm={"provider": 1, "model": "m", "api_key": LLM_KEY})),
    }
    respond = leaky.get(name, FAILURES[name])
    with caplog.at_level(logging.DEBUG):
        await _client(Backend(respond), token="rc-token-SECRET-cccc3333").get()
    text = "\n".join(r.getMessage() + " " + str(r.exc_info) + " " + str(r.args) for r in caplog.records)
    for secret in (LLM_KEY, LF_SECRET, "rc-token-SECRET-cccc3333"):
        assert secret not in text
    assert any(r.levelno == logging.WARNING for r in caplog.records)  # the failure is reported


async def test_a_successful_fetch_logs_no_secret_values(caplog):
    with caplog.at_level(logging.DEBUG):
        await _client(Backend(_ok())).get()
    text = "\n".join(r.getMessage() + " " + str(r.args) for r in caplog.records)
    assert LLM_KEY not in text and LF_SECRET not in text


def test_the_config_does_not_print_its_secrets():
    cfg = RuntimeConfig(llm_api_key=LLM_KEY, langfuse_secret_key=LF_SECRET)
    for text in (repr(cfg), str(cfg), f"{cfg!r}"):
        assert LLM_KEY not in text and LF_SECRET not in text


# --- resolver: effective settings, rebuild, tool filtering --------------------


def _settings(**overrides) -> Settings:
    base = dict(
        nats_url="n", backend_callback_url="http://backend:8080", diagnosis_callback_token="d",
        mcp_readonly_url="m", mcp_readonly_token="t",
        llm_provider="anthropic", llm_api_key="sk-env-key", llm_model="claude-env",
        langfuse_enabled=True, langfuse_host="http://env-lf", langfuse_public_key="pk-env", langfuse_secret_key="sk-env-lf",
        runtime_config_token="rc-token",
    )
    base.update(overrides)
    return Settings(**base)


def _tools(*names):
    return [SimpleNamespace(name=n) for n in (names or ALL_TOOLS)]


class FakeClient:
    """Stands in for RuntimeConfigClient: returns whatever `cfg` is now."""

    def __init__(self, cfg: RuntimeConfig) -> None:
        self.cfg = cfg
        self.calls = 0

    async def get(self) -> RuntimeConfig:
        self.calls += 1
        return self.cfg


def _resolver(cfg: RuntimeConfig, settings=None, tools=None, *, build_model=None, build_prompt=None):
    built_models: list[Settings] = []
    built_prompts: list[Settings] = []

    def default_model(s):
        built_models.append(s)
        return f"model#{len(built_models)}"

    def default_prompt(s):
        built_prompts.append(s)
        return f"prompt#{len(built_prompts)}"

    client = FakeClient(cfg)
    resolver = RuntimeResolver(
        settings or _settings(), client, "env-model", tools or _tools(), "env-prompt",
        build_model=build_model or default_model, build_prompt=build_prompt or default_prompt,
    )
    return resolver, client, built_models, built_prompts


async def test_empty_config_uses_the_env_model_prompt_and_every_tool_but_pod_logs_without_building_anything():
    resolver, client, models, prompts = _resolver(RuntimeConfig())
    model, tools, prompt, actions = await resolver.resolve()
    assert (model, prompt) == ("env-model", "env-prompt")
    assert [t.name for t in tools] == WITHOUT_LOGS  # never fetched: no get_pod_logs
    assert actions is None  # nothing stored: every known action
    assert models == [] and prompts == []
    assert client.calls == 1


async def test_stored_values_override_env_per_field_and_empty_fields_fall_back_to_env():
    # A new Langfuse host needs its own stored secret (see the F5 tests below),
    # so the public key is the field left to fall back to the environment.
    cfg = RuntimeConfig(llm_model="gpt-4o", llm_api_key="sk-stored", langfuse_host="http://stored-lf", langfuse_secret_key="sk-stored-lf")
    resolver, _, models, prompts = _resolver(cfg)
    await resolver.resolve()

    eff = models[0]
    assert (eff.llm_provider, eff.llm_model, eff.llm_api_key) == ("anthropic", "gpt-4o", "sk-stored")
    lf = prompts[0]
    assert (lf.langfuse_host, lf.langfuse_public_key, lf.langfuse_secret_key) == ("http://stored-lf", "pk-env", "sk-stored-lf")
    # Everything else is the env settings, untouched.
    assert eff.nats_url == "n" and lf.langfuse_enabled is True


# --- F5: the environment's secret only goes to the provider/host it belongs to ---


def _warnings(caplog) -> str:
    return "\n".join(r.getMessage() + " " + str(r.args) for r in caplog.records if r.levelno >= logging.WARNING)


async def test_a_changed_llm_provider_without_a_stored_key_is_ignored_and_never_gets_the_env_key(caplog):
    cfg = RuntimeConfig(llm_provider="openrouter", llm_model="some/model", fetched=True)
    resolver, _, models, _ = _resolver(cfg)
    with caplog.at_level(logging.DEBUG):
        await resolver.resolve()

    eff = models[0]  # built from the environment's settings, not the stored overlay
    assert (eff.llm_provider, eff.llm_model, eff.llm_api_key) == ("anthropic", "claude-env", "sk-env-key")
    text = _warnings(caplog)
    assert "provider" in text  # a warning says why
    assert "sk-env-key" not in "\n".join(r.getMessage() + str(r.args) for r in caplog.records)


async def test_a_changed_llm_provider_with_its_own_stored_key_is_used():
    cfg = RuntimeConfig(llm_provider="openrouter", llm_model="some/model", llm_api_key="sk-or-stored", fetched=True)
    resolver, _, models, _ = _resolver(cfg)
    await resolver.resolve()
    eff = models[0]
    assert (eff.llm_provider, eff.llm_model, eff.llm_api_key) == ("openrouter", "some/model", "sk-or-stored")


async def test_the_same_llm_provider_without_a_stored_key_keeps_the_env_key_and_takes_the_stored_model(caplog):
    cfg = RuntimeConfig(llm_provider="anthropic", llm_model="claude-other", fetched=True)
    resolver, _, models, _ = _resolver(cfg)
    with caplog.at_level(logging.DEBUG):
        await resolver.resolve()
    eff = models[0]
    assert (eff.llm_provider, eff.llm_model, eff.llm_api_key) == ("anthropic", "claude-other", "sk-env-key")
    assert _warnings(caplog) == ""


async def test_a_stored_model_alone_keeps_the_env_provider_and_key():
    resolver, _, models, _ = _resolver(RuntimeConfig(llm_model="claude-other", fetched=True))
    await resolver.resolve()
    eff = models[0]
    assert (eff.llm_provider, eff.llm_model, eff.llm_api_key) == ("anthropic", "claude-other", "sk-env-key")


async def test_a_changed_langfuse_host_without_a_stored_secret_is_ignored_and_never_gets_the_env_secret(caplog):
    cfg = RuntimeConfig(langfuse_host="http://other-lf", langfuse_public_key="pk-stored", fetched=True)
    resolver, _, _, prompts = _resolver(cfg)
    with caplog.at_level(logging.DEBUG):
        await resolver.resolve()

    lf = prompts[0]  # built from the environment's settings, not the stored overlay
    assert (lf.langfuse_host, lf.langfuse_public_key, lf.langfuse_secret_key) == ("http://env-lf", "pk-env", "sk-env-lf")
    assert "host" in _warnings(caplog)
    logged = "\n".join(r.getMessage() + str(r.args) for r in caplog.records)
    assert "sk-env-lf" not in logged and "http://other-lf" not in logged


async def test_a_changed_langfuse_host_with_its_own_stored_secret_is_used():
    cfg = RuntimeConfig(langfuse_host="http://other-lf", langfuse_public_key="pk-stored", langfuse_secret_key="sk-lf-stored", fetched=True)
    resolver, _, _, prompts = _resolver(cfg)
    await resolver.resolve()
    lf = prompts[0]
    assert (lf.langfuse_host, lf.langfuse_public_key, lf.langfuse_secret_key) == ("http://other-lf", "pk-stored", "sk-lf-stored")


async def test_the_same_langfuse_host_without_a_stored_secret_keeps_the_env_secret(caplog):
    cfg = RuntimeConfig(langfuse_host="http://env-lf", langfuse_public_key="pk-stored", fetched=True)
    resolver, _, _, prompts = _resolver(cfg)
    with caplog.at_level(logging.DEBUG):
        await resolver.resolve()
    lf = prompts[0]
    assert (lf.langfuse_host, lf.langfuse_public_key, lf.langfuse_secret_key) == ("http://env-lf", "pk-stored", "sk-env-lf")
    assert _warnings(caplog) == ""


async def test_the_two_overlays_are_judged_independently():
    # A rejected LLM provider change must not throw away a valid Langfuse change, or the reverse.
    cfg = RuntimeConfig(
        llm_provider="openrouter", llm_model="some/model",
        langfuse_host="http://other-lf", langfuse_secret_key="sk-lf-stored", fetched=True,
    )
    resolver, _, models, prompts = _resolver(cfg)
    await resolver.resolve()
    assert (models[0].llm_provider, models[0].llm_api_key) == ("anthropic", "sk-env-key")
    assert (prompts[0].langfuse_host, prompts[0].langfuse_secret_key) == ("http://other-lf", "sk-lf-stored")


async def test_the_model_and_prompt_client_are_rebuilt_once_per_change_not_per_message():
    cfg = RuntimeConfig(llm_api_key="sk-one")
    resolver, client, models, prompts = _resolver(cfg)

    first = await resolver.resolve()
    again = await resolver.resolve()
    assert first[0] == again[0] == "model#1" and first[2] == again[2] == "prompt#1"
    assert len(models) == 1 and len(prompts) == 1

    client.cfg = RuntimeConfig(llm_api_key="sk-two")
    third = await resolver.resolve()
    assert third[0] == "model#2" and third[2] == "prompt#2"
    assert len(models) == 2 and len(prompts) == 2
    assert models[1].llm_api_key == "sk-two"


async def test_a_tool_change_alone_does_not_rebuild_anything():
    resolver, client, models, _ = _resolver(RuntimeConfig(llm_api_key="sk-one", enabled_read_tools=tuple(ALL_TOOLS)))
    await resolver.resolve()
    client.cfg = RuntimeConfig(llm_api_key="sk-one", enabled_read_tools=("describe_pod",))
    model, tools, _p, _a = await resolver.resolve()
    assert len(models) == 1 and model == "model#1"
    assert [t.name for t in tools] == ["describe_pod"]


async def test_clearing_the_stored_config_returns_to_the_env_objects():
    resolver, client, models, _ = _resolver(RuntimeConfig(llm_api_key="sk-one"))
    assert (await resolver.resolve())[0] == "model#1"
    client.cfg = RuntimeConfig()
    model, _t, prompt, _a = await resolver.resolve()
    assert (model, prompt) == ("env-model", "env-prompt")
    assert len(models) == 1


async def test_a_stored_config_that_cannot_build_falls_back_to_env_and_does_not_retry_each_message(caplog):
    def broken(s):
        raise ValueError(f"unknown provider with key {s.llm_api_key}")

    resolver, _, _, _ = _resolver(RuntimeConfig(llm_provider="bogus", llm_api_key=LLM_KEY), build_model=broken)
    with caplog.at_level(logging.DEBUG):
        model, _t, _p, _a = await resolver.resolve()
    assert model == "env-model"
    assert any(r.levelno >= logging.WARNING for r in caplog.records)
    assert LLM_KEY not in "\n".join(r.getMessage() + str(r.exc_info) for r in caplog.records)


async def test_the_failed_build_is_not_repeated_for_the_same_config():
    calls = []

    def broken(s):
        calls.append(1)
        raise ValueError("nope")

    resolver, _, _, _ = _resolver(RuntimeConfig(llm_provider="bogus"), build_model=broken)
    await resolver.resolve()
    await resolver.resolve()
    assert len(calls) == 1


async def test_the_langfuse_prompt_client_is_none_when_langfuse_is_disabled_in_env():
    # Stored Langfuse credentials do not switch the feature on: LANGFUSE_ENABLED stays the opt-in.
    from ai.prompts import get_prompt_client

    resolver = RuntimeResolver(
        _settings(langfuse_enabled=False), FakeClient(RuntimeConfig(langfuse_host="http://x", langfuse_secret_key="s")),
        "env-model", _tools(), None, build_model=lambda s: "m", build_prompt=get_prompt_client,
    )
    assert (await resolver.resolve())[2] is None


@pytest.mark.parametrize("enabled", [None, (), ("restart_pod", "rollout_restart"), tuple(ALL_ACTIONS)])
async def test_the_enabled_actions_are_passed_through_unchanged(enabled):
    resolver, *_ = _resolver(RuntimeConfig(enabled_actions=enabled))
    assert (await resolver.resolve())[3] == enabled


async def test_an_action_change_alone_does_not_rebuild_anything():
    resolver, client, models, _ = _resolver(RuntimeConfig(llm_api_key="sk-one", enabled_actions=tuple(ALL_ACTIONS)))
    await resolver.resolve()
    client.cfg = RuntimeConfig(llm_api_key="sk-one", enabled_actions=("restart_pod",))
    model, _t, _p, actions = await resolver.resolve()
    assert len(models) == 1 and model == "model#1"
    assert actions == ("restart_pod",)


@pytest.mark.parametrize(
    "enabled,expected",
    [
        (tuple(ALL_TOOLS), ALL_TOOLS),
        (("get_pod_logs", "describe_pod"), ["get_pod_logs", "describe_pod"]),
        (("list_pods", "cluster_overview"), ["cluster_overview", "list_pods"]),
        ((), []),
        (None, ALL_TOOLS),
        (("not_a_tool",), []),
    ],
    ids=["all nine", "subset", "cluster-state subset", "explicit empty", "fetched with no list is unrestricted", "unknown names match nothing"],
)
async def test_tools_are_filtered_to_the_enabled_list(enabled, expected):
    resolver, *_ = _resolver(RuntimeConfig(enabled_read_tools=enabled, fetched=True))
    _m, tools, _p, _a = await resolver.resolve()
    assert [t.name for t in tools] == expected


async def test_a_failed_first_fetch_drops_get_pod_logs_end_to_end_and_leaves_actions_alone():
    backend = Backend(FAILURES["http 500"])
    client = _client(backend)
    resolver = RuntimeResolver(_settings(), client, "env-model", _tools(), "env-prompt", build_model=lambda s: "m", build_prompt=lambda s: "p")
    model, tools, prompt, actions = await resolver.resolve()
    assert (model, prompt) == ("env-model", "env-prompt")
    assert [t.name for t in tools] == WITHOUT_LOGS
    assert actions is None  # every known action stays recommendable; backend/ still enforces its policy


# --- F2a: a config that was never fetched must not mean "every read tool" ------


async def test_first_fetch_fails_then_succeeds_get_pod_logs_returns_when_the_list_allows_it():
    mode = {"fail": True}

    def respond(request):
        return FAILURES["http 500"](request) if mode["fail"] else httpx.Response(200, json=_body())

    clock = Clock()
    client = _client(Backend(respond), clock)
    resolver = RuntimeResolver(_settings(), client, "env-model", _tools(), "env-prompt", build_model=lambda s: "m", build_prompt=lambda s: "p")

    _m, tools, _p, _a = await resolver.resolve()
    assert "get_pod_logs" not in [t.name for t in tools]
    assert [t.name for t in tools] == WITHOUT_LOGS  # every other read tool still works

    mode["fail"] = False
    clock.now += 31
    _m, tools, _p, _a = await resolver.resolve()
    assert [t.name for t in tools] == ALL_TOOLS  # the backend's explicit list (all tools) is honoured


async def test_a_successful_fetch_with_an_explicit_list_that_includes_get_pod_logs_keeps_it():
    backend = Backend(_ok(_body(enabled_read_tools=["get_pod_logs", "describe_pod"])))
    resolver = RuntimeResolver(_settings(), _client(backend), "env-model", _tools(), "env-prompt", build_model=lambda s: "m", build_prompt=lambda s: "p")
    _m, tools, _p, _a = await resolver.resolve()
    assert [t.name for t in tools] == ["get_pod_logs", "describe_pod"]


async def test_a_successful_fetch_with_an_explicit_list_that_excludes_get_pod_logs_drops_it():
    backend = Backend(_ok(_body(enabled_read_tools=["describe_pod", "list_pods"])))
    resolver = RuntimeResolver(_settings(), _client(backend), "env-model", _tools(), "env-prompt", build_model=lambda s: "m", build_prompt=lambda s: "p")
    _m, tools, _p, _a = await resolver.resolve()
    assert [t.name for t in tools] == ["describe_pod", "list_pods"]


async def test_a_failure_after_a_good_fetch_keeps_the_explicit_list_not_the_never_fetched_rule():
    mode = {"fail": False}

    def respond(request):
        return FAILURES["http 500"](request) if mode["fail"] else httpx.Response(200, json=_body(enabled_read_tools=["get_pod_logs", "describe_pod"]))

    clock = Clock()
    resolver = RuntimeResolver(_settings(), _client(Backend(respond), clock), "env-model", _tools(), "env-prompt", build_model=lambda s: "m", build_prompt=lambda s: "p")
    assert [t.name for t in (await resolver.resolve())[1]] == ["get_pod_logs", "describe_pod"]

    mode["fail"] = True
    clock.now += 31
    assert [t.name for t in (await resolver.resolve())[1]] == ["get_pod_logs", "describe_pod"]


async def test_the_never_fetched_warning_is_logged_once_not_once_per_call(caplog):
    resolver, *_ = _resolver(RuntimeConfig())
    with caplog.at_level(logging.WARNING, logger="ai.runtime_config"):
        for _ in range(3):
            await resolver.resolve()
    warnings = [r for r in caplog.records if "get_pod_logs" in r.getMessage()]
    assert len(warnings) == 1
    assert warnings[0].levelno == logging.WARNING


async def test_no_never_fetched_warning_after_a_successful_fetch(caplog):
    resolver, *_ = _resolver(RuntimeConfig(enabled_read_tools=tuple(ALL_TOOLS), fetched=True))
    with caplog.at_level(logging.WARNING, logger="ai.runtime_config"):
        await resolver.resolve()
    assert [r for r in caplog.records if "get_pod_logs" in r.getMessage()] == []


def test_the_effective_settings_never_mutate_the_env_settings():
    import asyncio

    settings = _settings()
    resolver, *_ = _resolver(RuntimeConfig(llm_api_key="sk-stored"), settings=settings)
    asyncio.run(resolver.resolve())
    assert settings.llm_api_key == "sk-env-key"


# --- wiring ------------------------------------------------------------------


def test_the_feature_is_fully_off_without_a_token():
    assert build_runtime(_settings(runtime_config_token=""), "m", _tools(), None) is None


def test_the_feature_is_on_with_a_token():
    assert isinstance(build_runtime(_settings(), "m", _tools(), None), RuntimeResolver)
