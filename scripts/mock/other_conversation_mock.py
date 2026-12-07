"""The to-dos' conversation as another conversation, not the main one: MOCK_MAIN_OTHER=1.

The main conversation lists in Needs You only what asks the user directly (#13167): a task whose start failed or that
the model service cut off is left to its supervisor there. Another conversation's tray still lists them, with Continue,
Retry and Remove in the opened row (#8237). With the switch the morning briefing (ASK2) is the main conversation, so the
to-do conversation (ASK1) and the tasks it dispatched are another conversation's; open it with
`-openAssistant server/<ASK1>`. With MOCK_TASKS=1 MOCK_TASKS_CUT=1 its Needs You has the release task cut off and the
settings task that did not start.
"""
import os

HELP = ("MOCK_MAIN_OTHER=1  the morning briefing is the main conversation, so the to-do conversation's Needs You lists "
        "the tasks whose start failed or that were cut off, as another conversation's tray does (#25010)")


def register(d):
    d.help(HELP)
    if os.environ.get("MOCK_MAIN_OTHER") != "1":
        return

    def other():
        d.hub.ASSISTANT_CONFIG["main"] = d.hub.ASK2

    other()
    d.on_reset(other)
