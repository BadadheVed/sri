from __future__ import annotations

import logging

from langchain_core.language_models.chat_models import BaseChatModel
from langchain_core.tools import BaseTool

from ai.analyzers import run_rule_based_analyzers
from ai.investigate import investigate
from ai.models import Diagnosis, PendingIncident
from ai.prompts import PromptClient
from ai.usage import UsageMeter

logger = logging.getLogger(__name__)


async def diagnose(
    incident: PendingIncident, model: BaseChatModel, tools: list[BaseTool], prompt_client: PromptClient | None,
    enabled_actions: tuple[str, ...] | None = None, strategy: str = "rules_first",
    meter: UsageMeter | None = None, daily_token_budget: int = 0,
) -> Diagnosis:
    """Pick the diagnosis for one incident.

    rules_first: a matching rule wins and the model is never asked (fast, free,
    deterministic). Rules exist only for CrashLoopBackOff and ProbeFailure and
    both answer restart_pod, so under this strategy the model never gets to
    choose rollout_restart, rollback or anything else for them.

    llm_first: the model investigates every incident with the read-only tools
    and chooses among the enabled actions, so it can pick a different fix than
    a restart. The rule is only the safety net: if the model call fails and a
    rule matches, the rule's diagnosis is used instead of dropping the incident.
    An answer from the model, including "none", is always respected.

    Every investigation adds its tokens to meter. Under llm_first, once meter
    says daily_token_budget (0 = no budget) is used up, an incident a rule can
    answer gets the rule's diagnosis without a model call; one no rule matches
    is still investigated, because nothing else could diagnose it. Incidents
    are degraded to the rule, never dropped."""
    rule_diagnosis = run_rule_based_analyzers(incident)
    if strategy != "llm_first":
        if rule_diagnosis is not None:
            return rule_diagnosis
        return await investigate(incident, model, tools, prompt_client, enabled_actions, meter)

    if meter is not None and meter.exhausted(daily_token_budget):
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
        return await investigate(incident, model, tools, prompt_client, enabled_actions, meter)
    except Exception:
        if rule_diagnosis is None:
            raise
        logger.warning(
            "model investigation failed for incident %s; using the rule diagnosis", incident.incident_id, exc_info=True,
        )
        return rule_diagnosis
