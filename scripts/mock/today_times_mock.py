"""The Today card's task rows with their times (#25119, #25225): MOCK_TODAY_AT=1.

A hub since #25119 writes `at` on the `today` item's done, waiting and pending_review rows (when each finished, began
waiting on the owner, began waiting for review), the same key the failed rows always had. Without the switch the mock's
card has none, as a card made before it, and the apps leave those rows' time column empty. With MOCK_TASKS=1 (and
MOCK_TASKS_PENDING_REVIEW=1 for a row waiting for review).
"""
import os

HELP = ("MOCK_TODAY_AT=1  the Today card's done, waiting and pending_review rows carry the hub's `at` (#25119), so the "
        "apps show when each got there (#25225)")

# Minutes ago for each kind of row: done finished in the night, a task began waiting on the owner, one began waiting
# for review.
AGO = {"done": 7 * 60, "waiting": 40, "pending_review": 95}


def register(d):
    d.help(HELP)
    if os.environ.get("MOCK_TODAY_AT") != "1":
        return

    def stamp():
        hub = d.hub
        for items in hub.TASK_FEED.values():
            for item in items:
                if item.get("kind") != "today":
                    continue
                body = item.get("body") or {}
                for key, minutes in AGO.items():
                    for n, row in enumerate(body.get(key) or []):
                        row.setdefault("at", hub.ago(minutes=minutes + n * 20))

    stamp()
    d.on_reset(stamp)
