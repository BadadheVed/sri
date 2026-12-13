from __future__ import annotations

import asyncio
import logging

from langchain_core.language_models.chat_models import BaseChatModel
from langchain_core.tools import BaseTool

from ai.analyzers import run_rule_based_analyzers
from ai.investigate import investigate
from ai.models import Diagnosis, PendingIncident
from ai.prompts import PromptClient
from ai.usage import UsageMeter

logger = logging.getLogger(__name__)

# Failure modes that are answered by a rule and never sent to the model, under
# every strategy and whatever the token budget. A node-pressure storm evicts
# dozens of pods at once; each would otherwise be a paid investigation of a
# cause (the node) that the pod's own tools cannot fix.
RULE_ONLY_MODES: frozenset[str] = frozenset({"PodEvicted"})


def _rule_only_mode(incident: PendingIncident) -> str | None:
    """The rule-only mode of an incident in which ANY signal is one, else None.
    An incident is one object (correlate groups by involved object), and an
    eviction is terminal for it: an earlier probe failure or crash loop on the
    same pod (the usual node-pressure sequence) is stale, so the whole incident
    is answered by the rule."""
    types = {s.type for s in incident.signals} & RULE_ONLY_MODES
    if types:
        return sorted(types)[0]
    return None


async def diagnose(
    incident: PendingIncident, model: BaseChatModel, tools: list[BaseTool], prompt_client: PromptClient | None,
    enabled_actions: tuple[str, ...] | None = None, strategy: str = "rules_first",
    meter: UsageMeter | None = None, daily_token_budget: int = 0,
    *, deadline: float | None = None,
) -> Diagnosis:
    """Pick the diagnosis for one incident.

    rules_first: a matching rule wins and the model is never asked (fast, free,
    deterministic). The CrashLoopBackOff and ProbeFailure rules both answer
    restart_pod, so under this strategy the model never gets to choose
    rollout_restart, rollback or anything else for them. (The PodEvicted rule
    answers "none"; see RULE_ONLY_MODES below.)

    llm_first: the model investigates every incident with the read-only tools
    and chooses among the enabled actions, so it can pick a different fix than
    a restart. The rule is only the safety net: if the model call fails and a
    rule matches, the rule's diagnosis is used instead of dropping the incident.
    An answer from the model, including "none", is always respected.

    Every investigation adds its tokens to meter. Under llm_first, once meter
    says daily_token_budget (0 = no budget) is used up, an incident a rule can
    answer gets the rule's diagnosis without a model call; one no rule matches
    is still investigated, because nothing else could diagnose it. Incidents
    are degraded to the rule, never dropped.

    deadline is an absolute asyncio loop time. An expired investigation uses
    the normal rule fallback if available.

    An incident with any RULE_ONLY_MODES signal never reaches the model,
    whatever the strategy: the rule answers it, and if no rule is confident a
    fixed "none" diagnosis does."""
    rule_diagnosis = run_rule_based_analyzers(incident, enabled_actions)
    rule_only = _rule_only_mode(incident)
    if rule_only is not None:
        if rule_diagnosis is not None:
            return rule_diagnosis
        logger.warning("no rule answered rule-only incident %s (%s); recording no action", incident.incident_id, rule_only)
        return Diagnosis(failure_mode=rule_only, recommended_action="none", confidence=0.0)
    if strategy != "llm_first":
        if rule_diagnosis is not None:
            return rule_diagnosis
    elif meter is not None and meter.exhausted(daily_token_budget):
        if rule_diagnosis is not None:
            logger.warning(
                "daily token budget of %d reached (%d used); using the rule diagnosis for incident %s without asking the model",
                daily_token_budget, meter.used, incident.incident_id,
            )
            return rule_diagnosis
        logger.warning(
            "daily token budget of %d exceeded (%d used) but no rule matches incident %s; investigating anyway",
            daily_token_budget, meter.used, incident.incident_id,
        )

    try:
        async with asyncio.timeout_at(deadline):
            return await investigate(incident, model, tools, prompt_client, enabled_actions, meter)
    except Exception:
        if rule_diagnosis is None:
            raise
        logger.warning(
            "model investigation failed for incident %s; using the rule diagnosis", incident.incident_id, exc_info=True,
        )
        return rule_diagnosis
