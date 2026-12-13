from __future__ import annotations

import asyncio
import hashlib
import logging
import time
from collections.abc import Callable
from dataclasses import dataclass, field

import httpx
from langchain_core.tools import BaseTool

from ai.llm import get_chat_model
from ai.prompts import PromptClient, get_prompt_client
from ai.settings import Settings

logger = logging.getLogger("ai.runtime_config")

_REQUEST_TIMEOUT_SECONDS = 5.0


@dataclass(frozen=True)
class RuntimeConfig:
    """What backend/ says to run with (GET /internal/runtime-config). Empty
    strings mean "not stored" and are filled from the environment by
    RuntimeResolver. enabled_read_tools and enabled_actions are None when
    there is no restriction (nothing fetched, or a backend that does not send
    enabled_actions), and () only when the backend explicitly returned [].

    fetched tells "nothing was ever fetched" (the default instance, False) from
    a config parsed out of a successful response (True). A None list on its own
    cannot: the RuntimeResolver treats a never-fetched config as unsafe for
    get_pod_logs (pod logs go to a third-party LLM), whatever the lists say.

    The two secrets are kept out of repr so an accidental log of the object
    cannot print them."""

    llm_provider: str = ""
    llm_model: str = ""
    llm_api_key: str = field(default="", repr=False)
    langfuse_host: str = ""
    langfuse_public_key: str = ""
    langfuse_secret_key: str = field(default="", repr=False)
    enabled_read_tools: tuple[str, ...] | None = None
    enabled_actions: tuple[str, ...] | None = None
    fetched: bool = False


def fingerprint(cfg: RuntimeConfig) -> str:
    """sha256 over everything that needs the chat model or Langfuse client
    rebuilt, so a rotated key is noticed without ever logging it. NUL
    separates the fields so values cannot shift between them unnoticed. The
    tool and action lists (and fetched) are not included: they are applied per
    message, not rebuilt."""
    parts = (
        cfg.llm_provider, cfg.llm_model, cfg.llm_api_key,
        cfg.langfuse_host, cfg.langfuse_public_key, cfg.langfuse_secret_key,
    )
    return hashlib.sha256("\x00".join(parts).encode()).hexdigest()


class _BadResponse(Exception):
    """A response we cannot use. The message is fixed text, never response
    content, so it is safe to log."""


def _section(data: dict, name: str, keys: tuple[str, ...]) -> list[str]:
    section = data.get(name)
    if not isinstance(section, dict):
        raise _BadResponse(f"{name!r} is not an object")
    values = [section.get(k, "") for k in keys]
    if not all(isinstance(v, str) for v in values):
        raise _BadResponse(f"a field in {name!r} is not a string")
    return values


def _parse(data: object) -> RuntimeConfig:
    if not isinstance(data, dict):
        raise _BadResponse("body is not an object")
    provider, model, api_key = _section(data, "llm", ("provider", "model", "api_key"))
    host, public_key, secret_key = _section(data, "langfuse", ("host", "public_key", "secret_key"))
    tools = data.get("enabled_read_tools")
    if not isinstance(tools, list) or not all(isinstance(t, str) for t in tools):
        raise _BadResponse("'enabled_read_tools' is not a list of strings")
    actions = None  # absent from an older backend: every known action
    if "enabled_actions" in data:
        actions = data["enabled_actions"]
        if not isinstance(actions, list) or not all(isinstance(a, str) for a in actions):
            raise _BadResponse("'enabled_actions' is not a list of strings")
        actions = tuple(actions)
    return RuntimeConfig(provider, model, api_key, host, public_key, secret_key, tuple(tools), actions, fetched=True)


class RuntimeConfigClient:
    """Fetches the runtime config with a TTL cache. get() never raises: on any
    failure (no token, timeout, non-200, malformed body) it logs a warning
    with no values and returns the last good config, or an empty one, which
    makes ai/ use its environment.

    A failed fetch also waits out the TTL before the next try, so a backend
    that is down does not add a timeout to every incident."""

    def __init__(
        self,
        base_url: str,
        token: str,
        ttl_seconds: float = 30,
        http: Callable[..., httpx.AsyncClient] = httpx.AsyncClient,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self._url = f"{base_url.rstrip('/')}/internal/runtime-config"
        self._token = token
        self._ttl = ttl_seconds
        self._http = http
        self._clock = clock
        self._last_good = RuntimeConfig()
        self._attempted_at: float | None = None
        self._refresh = asyncio.Lock()

    async def get(self) -> RuntimeConfig:
        # Concurrent diagnoses share the same refresh before using permissions.
        async with self._refresh:
            now = self._clock()
            if self._attempted_at is not None and now - self._attempted_at < self._ttl:
                return self._last_good
            try:
                self._last_good = await self._fetch()
            except _BadResponse as e:
                logger.warning("runtime config unusable (%s); using the last good value or the environment", e)
            except Exception as e:
                # Type only: exception text can carry URLs or response fragments.
                logger.warning("runtime config fetch failed (%s); using the last good value or the environment", type(e).__name__)
            self._attempted_at = now
            return self._last_good

    async def _fetch(self) -> RuntimeConfig:
        if not self._token:
            raise _BadResponse("RUNTIME_CONFIG_TOKEN is not set")
        async with self._http(timeout=_REQUEST_TIMEOUT_SECONDS) as client:
            response = await client.get(self._url, headers={"Authorization": f"Bearer {self._token}"})
        if response.status_code != 200:
            raise _BadResponse(f"HTTP {response.status_code}")
        try:
            data = response.json()
        except ValueError:
            raise _BadResponse("body is not JSON") from None
        return _parse(data)


_EMPTY_FINGERPRINT = fingerprint(RuntimeConfig())

# The one read tool that sends cluster-pod output (possibly secrets or PII) to
# the LLM provider. It is withheld until a config has really been fetched.
_POD_LOGS_TOOL = "get_pod_logs"

_LLM_FIELDS = ("llm_provider", "llm_model", "llm_api_key")
_LANGFUSE_FIELDS = ("langfuse_host", "langfuse_public_key", "langfuse_secret_key")


class RuntimeResolver:
    """Turns the fetched config into what one investigation runs with:
    stored non-empty values over the environment, the chat model and Langfuse
    prompt client rebuilt only when the fingerprint changes, the MCP tools
    filtered to the enabled read tools, and the enabled actions passed on. LANGFUSE_ENABLED stays an environment
    opt-in: stored Langfuse credentials alone do not turn it on."""

    def __init__(
        self,
        settings: Settings,
        client: RuntimeConfigClient,
        model,
        tools: list[BaseTool],
        prompt_client: PromptClient | None,
        build_model: Callable[[Settings], object] = get_chat_model,
        build_prompt: Callable[[Settings], PromptClient | None] = get_prompt_client,
    ) -> None:
        self._settings = settings
        self._client = client
        self._all_tools = list(tools)
        self._base_model = model
        self._base_prompt = prompt_client
        self._build_model = build_model
        self._build_prompt = build_prompt
        self._model = model
        self._prompt = prompt_client
        self._fingerprint = _EMPTY_FINGERPRINT
        self._warned_unfetched = False

    async def resolve(self) -> tuple[object, list[BaseTool], PromptClient | None, tuple[str, ...] | None]:
        """(model, tools, prompt client, enabled actions); None actions means
        every known action."""
        cfg = await self._client.get()
        fp = fingerprint(cfg)
        if fp != self._fingerprint:
            self._rebuild(cfg)
            self._fingerprint = fp
        return self._model, self._filter_tools(cfg), self._prompt, cfg.enabled_actions

    def _effective(self, cfg: RuntimeConfig, names: tuple[str, ...], destination: str, secret: str) -> Settings:
        """The environment settings with the stored non-empty fields in names on
        top. destination (llm_provider, langfuse_host) says where the secret is
        sent. If the stored destination differs from the environment's and no
        secret is stored with it, the environment's secret would go to a place
        it was never meant for, so the whole stored overlay is ignored and the
        environment kept. The warning names the setting, never a value."""
        stored = getattr(cfg, destination)
        if stored and stored != getattr(self._settings, destination) and not getattr(cfg, secret):
            logger.warning(
                "stored %s differs from the environment's and has no stored secret of its own; "
                "ignoring the stored settings so the environment's secret is not sent there",
                destination.replace("_", " "),
            )
            return self._settings.model_copy()
        update = {n: getattr(cfg, n) for n in names if getattr(cfg, n)}
        return self._settings.model_copy(update=update)

    def _rebuild(self, cfg: RuntimeConfig) -> None:
        """Rebuilds both objects for a changed config. A config that cannot be
        built (say an unknown provider) falls back to the environment's
        object; it is not retried until the config changes again."""
        self._model, self._prompt = self._base_model, self._base_prompt
        if fingerprint(cfg) == _EMPTY_FINGERPRINT:
            logger.info("runtime config cleared; using environment settings")
            return
        try:
            self._model = self._build_model(self._effective(cfg, _LLM_FIELDS, "llm_provider", "llm_api_key"))
        except Exception as e:
            logger.warning("stored LLM settings could not be used (%s); using environment settings", type(e).__name__)
        try:
            self._prompt = self._build_prompt(self._effective(cfg, _LANGFUSE_FIELDS, "langfuse_host", "langfuse_secret_key"))
        except Exception as e:
            logger.warning("stored Langfuse settings could not be used (%s); using environment settings", type(e).__name__)
        logger.info("runtime config changed; rebuilt the chat model and prompt client")

    def _filter_tools(self, cfg: RuntimeConfig) -> list[BaseTool]:
        if cfg.enabled_read_tools is None:
            tools = list(self._all_tools)
        else:
            enabled = set(cfg.enabled_read_tools)
            tools = [t for t in self._all_tools if t.name in enabled]
        if cfg.fetched:
            return tools
        # Nothing was ever fetched (backend still starting, wrong token, 5xx), so
        # an admin's switch may be on and unknown to us. ai/ is the only place
        # the read-tool switches are enforced, so fail closed for pod logs.
        if not self._warned_unfetched:
            self._warned_unfetched = True
            logger.warning("runtime config never fetched; withholding %s until it is", _POD_LOGS_TOOL)
        return [t for t in tools if t.name != _POD_LOGS_TOOL]


def build_runtime(
    settings: Settings, model, tools: list[BaseTool], prompt_client: PromptClient | None,
) -> RuntimeResolver | None:
    """None keeps the feature fully off: without RUNTIME_CONFIG_TOKEN ai/
    never calls backend/ for config and runs on its environment alone."""
    if not settings.runtime_config_token:
        return None
    client = RuntimeConfigClient(settings.backend_callback_url, settings.runtime_config_token)
    return RuntimeResolver(settings, client, model, tools, prompt_client)
