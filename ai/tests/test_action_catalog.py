import re
from pathlib import Path

import pytest

from ai.prompts import KNOWN_ACTIONS

ACTIONS_GO = Path(__file__).resolve().parents[2] / "backend" / "internal" / "analyze" / "actions.go"


@pytest.mark.skipif(not ACTIONS_GO.exists(), reason="backend source is not part of this checkout")
def test_known_actions_match_the_backend_catalog():
    """backend/internal/analyze/actions.go is the one definition of the
    actions; this is the check that ai/ has not drifted from it."""
    names = set(re.findall(r'^\s*Action\w+\s*=\s*"([a-z_]+)"', ACTIONS_GO.read_text(), re.MULTILINE))
    assert names - {"none"} == set(KNOWN_ACTIONS)


@pytest.mark.skipif(not ACTIONS_GO.exists(), reason="backend source is not part of this checkout")
def test_rule_only_actions_are_exactly_the_catalog_entries_flagged_needs_evicted_pod():
    """An action the backend flags NeedsEvictedPod is decided by a rule (the
    PodEvicted analyzer), so ai/ must never offer it to the model; a new
    flagged entry with no matching RULE_ONLY_ACTIONS item would be offered."""
    from ai.prompts import RULE_ONLY_ACTIONS

    text = ACTIONS_GO.read_text()
    constants = dict(re.findall(r'^\s*(Action\w+)\s*=\s*"([a-z_]+)"', text, re.MULTILINE))
    flagged = {
        constants[const]
        for const in re.findall(r"\{[^{}]*?Name:\s*(Action\w+)[^{}]*?NeedsEvictedPod:\s*true[^{}]*?\}", text, re.DOTALL)
    }
    assert flagged, "the parser found no NeedsEvictedPod entry: it needs updating"
    assert flagged == set(RULE_ONLY_ACTIONS)
