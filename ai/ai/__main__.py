from __future__ import annotations

import asyncio
import logging

from ai import chat, consumer
from ai.llm import get_chat_model
from ai.mcp_client import get_readonly_tools
from ai.prompts import get_prompt_client
from ai.runtime_config import build_runtime
from ai.settings import load_settings


async def main() -> None:
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
    settings = load_settings()
    model = get_chat_model(settings)
    tools = await get_readonly_tools(settings)
    prompt_client = get_prompt_client(settings)
    runtime = build_runtime(settings, model, tools, prompt_client)
    # The cluster chat answers on its own NATS subscription in this same
    # process. chat.run logs and ends on its own failure, so it never stops
    # the diagnosis consumer; the reference keeps the task from being collected.
    chat_task = asyncio.create_task(chat.run(settings, model, tools, runtime))
    try:
        await consumer.run(settings, model, tools, prompt_client, runtime)
    finally:
        chat_task.cancel()


if __name__ == "__main__":
    asyncio.run(main())
