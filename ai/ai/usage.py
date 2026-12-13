from __future__ import annotations

from collections.abc import Callable
from datetime import datetime, timezone
from typing import Any

from langchain_core.messages import AIMessage, ToolMessage


def sum_usage(messages: list[Any]) -> tuple[int, int, int]:
    """(input tokens, output tokens, tool results) over a run's messages. Tokens
    come from each AI message's usage_metadata (a message without any counts as
    0, so a provider that reports nothing never breaks a run); tool results are
    the tool calls that actually came back."""
    input_tokens = output_tokens = tool_results = 0
    for message in messages:
        if isinstance(message, AIMessage) and message.usage_metadata:
            input_tokens += message.usage_metadata.get("input_tokens") or 0
            output_tokens += message.usage_metadata.get("output_tokens") or 0
        elif isinstance(message, ToolMessage):
            tool_results += 1
    return input_tokens, output_tokens, tool_results


class UsageMeter:
    """Tokens used today (the UTC day), in memory. One instance is shared by
    everything in the process that calls the model; it starts from zero when
    the process starts and again when the UTC day changes, so it is a guard
    against runaway spend, not an accounting record. The counts are what the
    provider reported in usage_metadata, not the bill."""

    def __init__(self, clock: Callable[[], datetime] = lambda: datetime.now(timezone.utc)) -> None:
        self._clock = clock
        self._day = None
        self._tokens = 0

    def _roll(self) -> None:
        today = self._clock().astimezone(timezone.utc).date()
        if today != self._day:
            self._day, self._tokens = today, 0

    def record(self, tokens: int) -> None:
        self._roll()
        self._tokens += tokens

    @property
    def used(self) -> int:
        self._roll()
        return self._tokens

    def exhausted(self, budget: int) -> bool:
        """True once today's tokens have reached budget. A budget of 0 is
        "no budget" and is never exhausted."""
        return budget > 0 and self.used >= budget
