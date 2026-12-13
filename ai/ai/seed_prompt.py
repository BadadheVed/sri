"""One-time (or safe-to-rerun) bootstrap: creates/updates the
"sage-investigation" chat prompt (pods) and the "sage-investigation-job"
chat prompt (failed Jobs) in Langfuse from this module's own fallback text,
so the seeded content and the local fallback can never drift apart.

Run via: python -m ai.seed_prompt

Note: Langfuse prompts are versioned/append-only — re-running this creates
a new version and re-labels it "production" rather than being a strict
no-op. Safe to re-run, not idempotent in the strict sense.
"""
from __future__ import annotations

from langfuse import Langfuse

from ai.prompts import JOB_PROMPT_NAME, PROMPT_NAME, _FALLBACK_MESSAGES, _JOB_FALLBACK_MESSAGES
from ai.settings import load_settings


def seed() -> None:
    settings = load_settings()
    if not settings.langfuse_enabled:
        raise SystemExit(
            "LANGFUSE_ENABLED is false — nothing to seed. "
            "Set it and the other LANGFUSE_* vars first."
        )
    client = Langfuse(
        public_key=settings.langfuse_public_key,
        secret_key=settings.langfuse_secret_key,
        host=settings.langfuse_host,
        tracing_enabled=False,
    )
    for name, messages in ((PROMPT_NAME, _FALLBACK_MESSAGES), (JOB_PROMPT_NAME, _JOB_FALLBACK_MESSAGES)):
        client.create_prompt(name=name, type="chat", prompt=messages, labels=["production"])
        print(f"Seeded/updated prompt {name!r} in Langfuse, labeled 'production'.")


if __name__ == "__main__":
    seed()
