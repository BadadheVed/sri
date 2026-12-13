from __future__ import annotations

from langchain_core.language_models.chat_models import BaseChatModel

from ai.settings import Settings


def get_chat_model(settings: Settings) -> BaseChatModel:
    """Returns a LangChain chat model for whichever provider the deployer
    configured via LLM_PROVIDER — the seam that makes ai/ usable against a
    self-hosted OpenRouter endpoint instead of one hardcoded provider (see
    docs/superpowers/specs/2026-08-08-ai-diagnosis-service-design.md).
    Every provider gets LLM_MAX_OUTPUT_TOKENS as its output cap, under the
    parameter name its client takes (max_tokens, or max_output_tokens for Google)."""
    if settings.llm_provider == "anthropic":
        from langchain_anthropic import ChatAnthropic

        return ChatAnthropic(
            model=settings.llm_model, api_key=settings.llm_api_key, max_tokens=settings.llm_max_output_tokens,
        )
    if settings.llm_provider == "openai":
        from langchain_openai import ChatOpenAI

        return ChatOpenAI(
            model=settings.llm_model, api_key=settings.llm_api_key, max_tokens=settings.llm_max_output_tokens,
        )
    if settings.llm_provider == "openrouter":
        # OpenRouter speaks the OpenAI-compatible API — same client, just a
        # different base_url, so no separate SDK is needed for this branch.
        from langchain_openai import ChatOpenAI

        return ChatOpenAI(
            model=settings.llm_model,
            api_key=settings.llm_api_key,
            max_tokens=settings.llm_max_output_tokens,
            base_url="https://openrouter.ai/api/v1",
        )
    if settings.llm_provider == "google":
        from langchain_google_genai import ChatGoogleGenerativeAI

        return ChatGoogleGenerativeAI(
            model=settings.llm_model, api_key=settings.llm_api_key, max_output_tokens=settings.llm_max_output_tokens,
        )
    raise ValueError(f"unknown LLM_PROVIDER {settings.llm_provider!r}: must be \"anthropic\", \"openai\", \"openrouter\", or \"google\"")
