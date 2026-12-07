"""Model prices from OpenRouter's public model list (#25200, #25214): the two switches that came with it.

Moved out of mock_hub.py under the switch freeze (#12737, scripts/mock/mock_hub_switches.txt). mock_hub.py keeps the
list's pricing (reference_price, _catalog_price, price_launchers_from_reference) and the exchange's usage
(mock_turn_usage, TURN_USAGE_ITEMS); this module turns them on at registration (the usage_models_mock.py pattern).
"""
import os

HELP_MODEL = ("MOCK_TURN_USAGE_MODEL=<id>  The model MOCK_TURN_USAGE's exchanges ran on instead (gemini-4-neon-high, "
              "claude-opus-5-5-high) (#25200)")
HELP_PRICES = ("MOCK_REFERENCE_PRICES=1  The hub has read OpenRouter's model list (the Go tests' copy): models the catalog "
               "has no price for are priced from it, in the catalog lookup and the launchers' model lists (#25200)")


def register(d):
    d.help(HELP_MODEL)
    d.help(HELP_PRICES)
    hub = d.hub
    if os.environ.get("MOCK_REFERENCE_PRICES") == "1":
        hub.REFERENCE_PRICES = True
        hub.price_launchers_from_reference()
    model = os.environ.get("MOCK_TURN_USAGE_MODEL", "")
    if model and hub.MOCK_TURN_USAGE in hub.TURN_USAGE_MODELS:
        retag(hub.TURN_USAGE_ITEMS, hub.TURN_USAGE_MODELS[hub.MOCK_TURN_USAGE], model)


def retag(items, was, model):
    """The exchange's usage on `was` (its items, the main conversation's last replies) put on `model`; a subagent's,
    on a model of its own, keeps it."""
    for item in items:
        for usage in item.get("usage") or []:
            if usage.get("model") == was:
                usage["model"] = model
