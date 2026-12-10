from __future__ import annotations

import re
from typing import Any

from langchain_core.tools import BaseTool, StructuredTool

# Everything below is free of investigation-specific code on purpose: any agent
# that hands cluster text to a model (the investigation, the chat) wraps its
# tools with guard_tools.

_TAG = "cluster_data"
_CONTROL = re.compile(r"[\x00-\x08\x0b-\x1f\x7f-\x9f]")  # all control characters except \n and \t
_CLOSING_TAG = re.compile(rf"</(?={_TAG})", re.IGNORECASE)


def guard_tool_result(text: str, limit: int = 6000) -> str:
    """Wraps text that came from the cluster (logs, events, names: anything an
    attacker who controls a workload can write) so a model sees it as quoted
    data. In order: control characters other than newline and tab are dropped;
    text over limit characters keeps its start and its end with the middle
    replaced by a marker saying how much was omitted; any closing tag in the
    text is escaped so it cannot end the envelope early; the result is wrapped
    in <cluster_data> tags. This bounds and labels the data, it does not make a
    model immune to instructions hidden in it."""
    text = _CONTROL.sub("", text)
    if len(text) > limit:
        head = limit // 2
        tail = limit - head
        text = f"{text[:head]}\n[... {len(text) - limit} characters omitted ...]\n{text[len(text) - tail:]}"
    text = _CLOSING_TAG.sub(r"<\\/", text)
    return f"<{_TAG}>\n{text}\n</{_TAG}>"


def _as_text(content: Any) -> str:
    """A tool's content as text: MCP tools answer with a string or a list of
    content blocks, and only the text of the blocks is data for the model."""
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "\n".join(
            block if isinstance(block, str) else str(block.get("text", "")) for block in content
            if isinstance(block, str) or (isinstance(block, dict) and block.get("type") == "text")
        )
    return str(content)


def guard_tools(tools: list[BaseTool]) -> list[BaseTool]:
    """Copies of tools (same name, description and argument schema) whose
    output, errors the tool reports to the model included, goes through
    guard_tool_result. The originals are untouched."""

    def guarded(tool: BaseTool) -> BaseTool:
        async def run(**arguments: Any) -> str:
            return guard_tool_result(_as_text(await tool.ainvoke(arguments)))

        return StructuredTool(
            name=tool.name, description=tool.description, args_schema=tool.args_schema,
            coroutine=run, metadata=tool.metadata,
        )

    return [guarded(t) for t in tools]
