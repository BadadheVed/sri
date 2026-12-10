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
