"""A reply with a code block much taller than a screen (#25186; #25133 on the web): its title bar stays under the
chat's header while the block scrolls under it, and leaves with the block's bottom edge.

MOCK_CODE_BAR=1: an Agents chat on the MacBook ("Site config loader") whose answer has a short bash block, a Python
block of 140 lines, and words after it, so the long block can scroll past the header. Made-up content.
"""
import os

MODE = os.environ.get("MOCK_CODE_BAR", "")
HELP = ("MOCK_CODE_BAR=1  an Agents chat whose answer has a short bash block, a 140-line Python block and words after it "
        "(a long code block's title bar stays under the header, #25186)")

SESSION = "a1f3c2d4-0000-4000-8000-000000025186"
QUESTION = "Write the loader for the docs site's settings"
LAST = "Run it once to see that every option has its default."


def long_code():
    lines = ["import json", "from pathlib import Path", "", "", "class SiteConfig:",
             '    """Reads site.json and fills in defaults."""', ""]
    for i in range(1, 66):
        lines += [f"    def option_{i:02d}(self) -> str:",
                  f'        return self.values.get("option_{i}", "default {i}")']
    lines += ["", 'if __name__ == "__main__":', '    print(SiteConfig(Path("site.json")).option_01())']
    return "\n".join(lines)


# Enough words after the long block that its bottom edge can scroll up past the header.
AFTER = [
    "Each option falls back to its default when `site.json` leaves it out, so an old file keeps working.",
    "The file is read once, when the loader is made. A change to `site.json` while the site runs is picked up on the "
    "next start, not at once.",
    "An option the file names but the loader does not know is kept as it is, so a newer file still loads in an older build.",
    "A value of the wrong type falls back to its default too, with a line in the log that names the option and the "
    "value it found.",
    "If the file is missing altogether, every option takes its default and the site starts as a fresh one would.",
    "To check a file before you deploy it, run the loader by hand: it prints the first option, and an error names the "
    "line that could not be read.",
    "Nothing here writes to the file: the loader only reads it.",
]

REPLY = ("Install what it needs first:\n\n```bash\npip install -r requirements.txt\n```\n\n"
         "Then the loader itself, in `site_config.py`:\n\n```python\n" + long_code() + "\n```\n\n"
         + "\n\n".join(AFTER) + "\n\n" + LAST)


def register(d):
    d.help(HELP)
    if MODE != "1":
        return
    hub = d.hub
    hub.ITEMS[SESSION] = [hub.it("user", "text", 6, text=QUESTION), hub.it("assistant", "text", 5, text=REPLY)]
    hub.SESSIONS.append(hub.sess("macbook", SESSION, "Site config loader", "/Users/me/code/docs-site", "done", "read",
                                 "docs-site", 18, "config", 2, 4, LAST))
