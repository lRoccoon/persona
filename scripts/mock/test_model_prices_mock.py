"""The mock hub's model-price switches (model_prices_mock.py, #25200): MOCK_REFERENCE_PRICES turns mock_hub.py's list
pricing on and prices the launchers, MOCK_TURN_USAGE_MODEL puts the exchange's usage on another model (a subagent's
keeps its own), and off nothing changes.

    python3 -B -m unittest scripts/mock/test_model_prices_mock.py
"""
import os
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import model_prices_mock as m  # noqa: E402


class Hub:
    def __init__(self, mode=""):
        self.REFERENCE_PRICES = False
        self.priced = 0
        self.MOCK_TURN_USAGE = mode
        self.TURN_USAGE_MODELS = {"1": "claude-opus-5-5", "multi": "claude-opus-5-5", "unpriced": "claude-haiku-5-5"}
        self.TURN_USAGE_ITEMS = [
            {"usage": [{"model": "claude-opus-5-5", "in": 4}]},
            {"usage": [{"model": "claude-opus-5-5", "in": 2}, {"model": "claude-sonnet-5-5", "in": 9, "id": "agent:x"}]},
        ]

    def price_launchers_from_reference(self):
        self.priced += 1


class Domain:
    def __init__(self, hub):
        self.hub = hub
        self.helps = []

    def help(self, line):
        self.helps.append(line)


def registered(hub, **env):
    with patch.dict(os.environ, env, clear=False):
        for name in ("MOCK_REFERENCE_PRICES", "MOCK_TURN_USAGE_MODEL"):
            if name not in env:
                os.environ.pop(name, None)
        d = Domain(hub)
        m.register(d)
        return d


def models(hub):
    return [u["model"] for item in hub.TURN_USAGE_ITEMS for u in item["usage"]]


class ModelPricesMockTest(unittest.TestCase):
    def test_reference_prices_turn_the_lists_pricing_on(self):
        hub = Hub()
        d = registered(hub, MOCK_REFERENCE_PRICES="1")
        self.assertTrue(hub.REFERENCE_PRICES)
        self.assertEqual(hub.priced, 1)
        self.assertEqual(len(d.helps), 2)

    def test_the_exchange_runs_on_the_model_named_and_a_subagent_keeps_its_own(self):
        hub = Hub("multi")
        registered(hub, MOCK_TURN_USAGE_MODEL="gemini-4-neon-high")
        self.assertEqual(models(hub), ["gemini-4-neon-high", "gemini-4-neon-high", "claude-sonnet-5-5"])

    def test_a_model_without_an_exchange_changes_nothing(self):
        hub = Hub("")
        registered(hub, MOCK_TURN_USAGE_MODEL="gemini-4-neon-high")
        self.assertEqual(models(hub), ["claude-opus-5-5", "claude-opus-5-5", "claude-sonnet-5-5"])

    def test_off_nothing_changes(self):
        hub = Hub("1")
        registered(hub)
        self.assertFalse(hub.REFERENCE_PRICES)
        self.assertEqual(hub.priced, 0)
        self.assertEqual(models(hub), ["claude-opus-5-5", "claude-opus-5-5", "claude-sonnet-5-5"])


if __name__ == "__main__":
    unittest.main()
