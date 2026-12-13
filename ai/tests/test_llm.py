import pytest
from langchain_anthropic import ChatAnthropic
from langchain_google_genai import ChatGoogleGenerativeAI
from langchain_openai import ChatOpenAI

from ai.llm import get_chat_model
from ai.settings import Settings


def _settings(**overrides) -> Settings:
    base = dict(
        nats_url="nats://localhost:4222", backend_callback_url="http://backend:8080",
        diagnosis_callback_token="t", mcp_readonly_url="http://mcp:8091", mcp_readonly_token="t",
        llm_provider="anthropic", llm_api_key="sk-test", llm_model="claude-sonnet-4-5",
    )
    base.update(overrides)
    return Settings(**base)


def test_anthropic_provider_returns_chat_anthropic():
    model = get_chat_model(_settings(llm_provider="anthropic"))
    assert isinstance(model, ChatAnthropic)


def test_openai_provider_returns_chat_openai():
    model = get_chat_model(_settings(llm_provider="openai", llm_model="gpt-4o"))
    assert isinstance(model, ChatOpenAI)


def test_openrouter_provider_returns_chat_openai_pointed_at_openrouter():
    model = get_chat_model(_settings(llm_provider="openrouter", llm_model="deepseek/deepseek-chat"))
    assert isinstance(model, ChatOpenAI)
    # ChatOpenAI's base_url field name has moved before across langchain-openai
    # versions (openai_api_base vs base_url) — see this phase's API-drift note.
    assert "openrouter.ai" in str(getattr(model, "openai_api_base", None) or getattr(model, "base_url", ""))


def test_google_provider_returns_chat_google_generative_ai():
    model = get_chat_model(_settings(llm_provider="google", llm_model="gemini-2.5-flash", llm_api_key="sk-google-test"))
    assert isinstance(model, ChatGoogleGenerativeAI)
    assert model.model == "gemini-2.5-flash"
    # api_key is an alias for the real field, google_api_key — assert it
    # actually resolved rather than trusting the alias silently worked.
    assert model.google_api_key.get_secret_value() == "sk-google-test"


def test_unknown_provider_raises():
    with pytest.raises(ValueError, match="unknown LLM_PROVIDER"):
        get_chat_model(_settings(llm_provider="bogus"))


def test_every_provider_gets_the_output_token_cap_under_its_own_parameter_name():
    cap = {"llm_max_output_tokens": 777}
    assert get_chat_model(_settings(llm_provider="anthropic", **cap)).max_tokens == 777
    assert get_chat_model(_settings(llm_provider="openai", llm_model="gpt-4o", **cap)).max_tokens == 777
    assert get_chat_model(_settings(llm_provider="openrouter", llm_model="deepseek/deepseek-chat", **cap)).max_tokens == 777
    assert get_chat_model(_settings(llm_provider="google", llm_model="gemini-2.5-flash", **cap)).max_output_tokens == 777


def test_the_default_output_token_cap_is_2048_for_every_provider():
    assert get_chat_model(_settings(llm_provider="anthropic")).max_tokens == 2048
    assert get_chat_model(_settings(llm_provider="openai", llm_model="gpt-4o")).max_tokens == 2048
    assert get_chat_model(_settings(llm_provider="openrouter", llm_model="x/y")).max_tokens == 2048
    assert get_chat_model(_settings(llm_provider="google", llm_model="gemini-2.5-flash")).max_output_tokens == 2048


def test_the_cap_reaches_the_constructor_kwargs(monkeypatch):
    # The attribute checks above prove the value landed; this one proves it is
    # passed by the name the constructor takes rather than set afterwards.
    def spy_for(target: str) -> dict:
        seen: dict = {}

        class Spy:
            def __init__(self, **kwargs):
                seen.update(kwargs)

        monkeypatch.setattr(target, Spy)
        return seen

    anthropic = spy_for("langchain_anthropic.ChatAnthropic")
    get_chat_model(_settings(llm_provider="anthropic", llm_max_output_tokens=321))
    assert anthropic["max_tokens"] == 321

    openai = spy_for("langchain_openai.ChatOpenAI")
    get_chat_model(_settings(llm_provider="openai", llm_model="gpt-4o", llm_max_output_tokens=322))
    assert openai["max_tokens"] == 322
    openai.clear()
    get_chat_model(_settings(llm_provider="openrouter", llm_model="x/y", llm_max_output_tokens=324))
    assert openai["max_tokens"] == 324 and "base_url" in openai

    google = spy_for("langchain_google_genai.ChatGoogleGenerativeAI")
    get_chat_model(_settings(llm_provider="google", llm_model="g", llm_max_output_tokens=323))
    assert google["max_output_tokens"] == 323 and "max_tokens" not in google
