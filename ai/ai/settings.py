from __future__ import annotations

from typing import Literal

from pydantic import Field
from pydantic_settings import BaseSettings, SettingsConfigDict


class Settings(BaseSettings):
    """Single source of truth for every environment-derived value used
    anywhere in ai/ — mirrors backend/internal/settings/settings.go's rule
    that no other module reads the environment directly."""

    model_config = SettingsConfigDict(extra="ignore")

    nats_url: str
    # Optional shared token the NATS server requires of every client (Helm
    # natsToken). Unset means no authentication (local dev). Hidden from repr so
    # a logged Settings cannot show it.
    nats_token: str = Field(default="", repr=False)
    backend_callback_url: str
    diagnosis_callback_token: str
    mcp_readonly_url: str
    mcp_readonly_token: str

    # Optional: unset keeps runtime config off and ai/ on its environment.
    # Authenticates GET {backend_callback_url}/internal/runtime-config, and is
    # deliberately not diagnosis_callback_token.
    runtime_config_token: str = ""

    # Wall-clock budget for resolving settings and diagnosing one incident.
    # The callback has its own budget because the backend may verify a fix.
    diagnosis_timeout_seconds: float = Field(default=300.0, gt=0, allow_inf_nan=False)
    diagnosis_concurrency: int = Field(default=1, ge=1, le=8)

    # How long ai/ waits for backend/'s answer to the diagnosis callback. The
    # backend answers only after it has executed the fix and verified it, and
    # verify waits up to VERIFY_TIMEOUT_SECONDS (default 60), so this must stay
    # above that. If you raise VERIFY_TIMEOUT_SECONDS, raise this with it.
    callback_timeout_seconds: float = Field(default=130.0, gt=0)

    llm_provider: str  # "anthropic" | "openai" | "openrouter" | "google" — see ai/llm.py
    llm_api_key: str
    llm_model: str

    # "llm_first": the model investigates every incident and picks among the
    # enabled actions, with the rule diagnosis only as a fallback if the model
    # call fails. "rules_first": a matching rule (CrashLoopBackOff and
    # ProbeFailure, both restart_pod) wins and the model is never asked. A
    # misspelling fails at startup rather than silently changing behaviour.
    diagnosis_strategy: Literal["llm_first", "rules_first"] = "llm_first"

    # Hard cap on the tokens the model may write per call (every provider has
    # its own parameter name for it; see ai/llm.py).
    llm_max_output_tokens: int = Field(default=2048, ge=1)
    # Tokens (input plus output, as the provider reports them) all
    # investigations together may use per UTC day, counted in memory by this
    # process only: it resets when the process restarts, and each replica
    # counts for itself. Once reached, an incident a rule can answer is
    # answered by the rule without asking the model. 0 = no budget.
    diagnosis_daily_token_budget: int = Field(default=0, ge=0)

    langfuse_enabled: bool = False
    langfuse_host: str = ""
    langfuse_public_key: str = ""
    langfuse_secret_key: str = ""
    langfuse_prompt_cache_ttl_seconds: int = 60

    def nats_connect_auth(self) -> dict[str, str]:
        """Keyword arguments for nats.connect that authenticate this process:
        the token when one is configured, nothing otherwise. Both NATS
        connections (consumer and chat) spread this, so there is one place that
        knows how the token is presented."""
        return {"token": self.nats_token} if self.nats_token else {}


def load_settings() -> Settings:
    return Settings()  # type: ignore[call-arg]  # fields are populated from the environment by pydantic-settings
