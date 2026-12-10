import pytest
from pydantic import ValidationError

from ai.settings import Settings


def test_settings_requires_all_fields(monkeypatch):
    for key in [
        "NATS_URL", "BACKEND_CALLBACK_URL", "DIAGNOSIS_CALLBACK_TOKEN",
        "MCP_READONLY_URL", "MCP_READONLY_TOKEN", "LLM_PROVIDER", "LLM_API_KEY", "LLM_MODEL",
    ]:
        monkeypatch.delenv(key, raising=False)
    with pytest.raises(ValidationError):
        Settings()


def test_settings_loads_from_environment(monkeypatch):
    monkeypatch.setenv("NATS_URL", "nats://localhost:4222")
    monkeypatch.setenv("BACKEND_CALLBACK_URL", "http://backend:8080")
    monkeypatch.setenv("DIAGNOSIS_CALLBACK_TOKEN", "token-a")
    monkeypatch.setenv("MCP_READONLY_URL", "http://mcp-readonly:8091")
    monkeypatch.setenv("MCP_READONLY_TOKEN", "token-b")
    monkeypatch.setenv("LLM_PROVIDER", "anthropic")
    monkeypatch.setenv("LLM_API_KEY", "sk-test")
    monkeypatch.setenv("LLM_MODEL", "claude-sonnet-4-5")

    settings = Settings()

    assert settings.nats_url == "nats://localhost:4222"
    assert settings.llm_provider == "anthropic"
    assert settings.llm_model == "claude-sonnet-4-5"


def test_settings_langfuse_defaults_to_disabled():
    s = Settings(
        nats_url="n", backend_callback_url="b", diagnosis_callback_token="d",
        mcp_readonly_url="m", mcp_readonly_token="t",
        llm_provider="anthropic", llm_api_key="k", llm_model="claude-sonnet-4-5",
    )
    assert s.langfuse_enabled is False
    assert s.langfuse_host == ""
    assert s.langfuse_prompt_cache_ttl_seconds == 60


def test_settings_langfuse_overrides_from_environment(monkeypatch):
    for key, val in {
        "NATS_URL": "n", "BACKEND_CALLBACK_URL": "b", "DIAGNOSIS_CALLBACK_TOKEN": "d",
        "MCP_READONLY_URL": "m", "MCP_READONLY_TOKEN": "t",
        "LLM_PROVIDER": "anthropic", "LLM_API_KEY": "k", "LLM_MODEL": "claude-sonnet-4-5",
        "LANGFUSE_ENABLED": "true", "LANGFUSE_HOST": "http://langfuse:3000",
        "LANGFUSE_PUBLIC_KEY": "pk-1", "LANGFUSE_SECRET_KEY": "sk-1",
        "LANGFUSE_PROMPT_CACHE_TTL_SECONDS": "120",
    }.items():
        monkeypatch.setenv(key, val)

    s = Settings()

    assert s.langfuse_enabled is True
    assert s.langfuse_host == "http://langfuse:3000"
    assert s.langfuse_public_key == "pk-1"
    assert s.langfuse_secret_key == "sk-1"
    assert s.langfuse_prompt_cache_ttl_seconds == 120


def test_settings_runtime_config_token_is_optional_and_off_by_default():
    s = Settings(
        nats_url="n", backend_callback_url="b", diagnosis_callback_token="d",
        mcp_readonly_url="m", mcp_readonly_token="t",
        llm_provider="anthropic", llm_api_key="k", llm_model="claude-sonnet-4-5",
    )
    assert s.runtime_config_token == ""


def test_settings_runtime_config_token_loads_from_environment(monkeypatch):
    for key, val in {
        "NATS_URL": "n", "BACKEND_CALLBACK_URL": "b", "DIAGNOSIS_CALLBACK_TOKEN": "d",
        "MCP_READONLY_URL": "m", "MCP_READONLY_TOKEN": "t",
        "LLM_PROVIDER": "anthropic", "LLM_API_KEY": "k", "LLM_MODEL": "claude-sonnet-4-5",
        "RUNTIME_CONFIG_TOKEN": "rc-token",
    }.items():
        monkeypatch.setenv(key, val)
    assert Settings().runtime_config_token == "rc-token"


_REQUIRED = dict(
    nats_url="n", backend_callback_url="b", diagnosis_callback_token="d",
    mcp_readonly_url="m", mcp_readonly_token="t",
    llm_provider="anthropic", llm_api_key="k", llm_model="claude-sonnet-4-5",
)


def test_diagnosis_strategy_defaults_to_llm_first():
    assert Settings(**_REQUIRED).diagnosis_strategy == "llm_first"


def test_diagnosis_strategy_can_be_set_back_to_rules_first(monkeypatch):
    monkeypatch.setenv("DIAGNOSIS_STRATEGY", "rules_first")
    assert Settings(**_REQUIRED).diagnosis_strategy == "rules_first"


def test_a_misspelled_diagnosis_strategy_fails_at_startup(monkeypatch):
    monkeypatch.setenv("DIAGNOSIS_STRATEGY", "llm-first")
    with pytest.raises(ValidationError):
        Settings(**_REQUIRED)


def test_cost_controls_default_to_a_2048_token_output_cap_and_no_daily_budget():
    s = Settings(**_REQUIRED)
    assert s.llm_max_output_tokens == 2048
    assert s.diagnosis_daily_token_budget == 0  # 0 = off


def test_cost_controls_load_from_the_environment(monkeypatch):
    monkeypatch.setenv("LLM_MAX_OUTPUT_TOKENS", "1024")
    monkeypatch.setenv("DIAGNOSIS_DAILY_TOKEN_BUDGET", "2000000")
    s = Settings(**_REQUIRED)
    assert s.llm_max_output_tokens == 1024
    assert s.diagnosis_daily_token_budget == 2_000_000


def test_a_nonsensical_cost_control_fails_at_startup(monkeypatch):
    monkeypatch.setenv("LLM_MAX_OUTPUT_TOKENS", "0")
    with pytest.raises(ValidationError):
        Settings(**_REQUIRED)
    monkeypatch.setenv("LLM_MAX_OUTPUT_TOKENS", "2048")
    monkeypatch.setenv("DIAGNOSIS_DAILY_TOKEN_BUDGET", "-1")
    with pytest.raises(ValidationError):
        Settings(**_REQUIRED)


# --- NATS auth token ---------------------------------------------------------


def _with_nats_token(**extra) -> Settings:
    return Settings(
        nats_url="n", backend_callback_url="b", diagnosis_callback_token="d",
        mcp_readonly_url="m", mcp_readonly_token="t",
        llm_provider="anthropic", llm_api_key="k", llm_model="claude-sonnet-4-5", **extra,
    )


def test_nats_token_is_optional_and_means_no_auth_when_unset(monkeypatch):
    monkeypatch.delenv("NATS_TOKEN", raising=False)
    s = _with_nats_token()
    assert s.nats_token == ""
    assert s.nats_connect_auth() == {}


def test_nats_token_loads_from_the_environment_and_becomes_the_connect_kwarg(monkeypatch):
    for key, val in {
        "NATS_URL": "n", "BACKEND_CALLBACK_URL": "b", "DIAGNOSIS_CALLBACK_TOKEN": "d",
        "MCP_READONLY_URL": "m", "MCP_READONLY_TOKEN": "t",
        "LLM_PROVIDER": "anthropic", "LLM_API_KEY": "k", "LLM_MODEL": "claude-sonnet-4-5",
        "NATS_TOKEN": "shared-nats-token",
    }.items():
        monkeypatch.setenv(key, val)
    s = Settings()
    assert s.nats_connect_auth() == {"token": "shared-nats-token"}


def test_the_nats_token_is_not_in_repr_or_str():
    s = _with_nats_token(nats_token="shared-nats-token")
    assert "shared-nats-token" not in repr(s)
    assert "shared-nats-token" not in str(s)
