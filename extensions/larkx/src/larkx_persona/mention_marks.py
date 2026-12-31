"""Marks for the real mentions in a message, so the read-back of an answer is told from one that only looks like it.

A mark stands where the mention is and says whom it means: the account, only the name when all there is is an <at> tag
with an id larkx cannot look up (ou_…), or nobody for certain. Two private-use characters enclose it. without_marks()
takes those out of everything people write, so no text passes for a mark.
"""
import re
import unicodedata

_OPEN, _CLOSE = "\ue000", "\ue001"
_FORGED = {ord(_OPEN): "\ufffd", ord(_CLOSE): "\ufffd"}
_NAME_MARK_RE = re.compile("%s(n[0-9a-f]+)%s" % (_OPEN, _CLOSE))
_UNKNOWN = _OPEN + "x" + _CLOSE
_UNCERTAIN_RE = re.compile(_OPEN + "[nx]")
# Bounded, and neither part can run past the next angle bracket: one look at each character, closed or not.
_AT_TAG_RE = re.compile(r"<at(\s[^<>]{0,500})?>([^<>]{0,200})</at>", re.I)
_ATTRIBUTE_RE = re.compile(r"""\s+([\w-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=]+))""")
_ID_ATTRIBUTES = ("user_id", "open_id", "union_id", "id")
_OPEN_ID_RE = re.compile(r"ou_[A-Za-z0-9_-]{1,128}")
_EVERYONE = ("all", "ou_all")


def without_marks(text):
    """text without the characters that only marks have."""
    return text.translate(_FORGED)


def has_marks(text):
    return _OPEN in text


def mark(account):
    return "%sa%s%s" % (_OPEN, str(account).encode().hex(), _CLOSE)


def _name_key(name):
    """A name as marks compare it: without its @ and whatever whitespace Feishu keeps or drops."""
    return "n" + "".join(unicodedata.normalize("NFC", name).split()).lstrip("@").encode().hex()


def mark_unknown():
    """A mention of nobody for certain."""
    return _UNKNOWN


def mark_name(name):
    """A mention of which only the name is known."""
    key = _name_key(name)
    return _OPEN + key + _CLOSE if key != "n" else _UNKNOWN


def _tagged_id(attributes):
    """The id the attributes of an <at> tag give, "" when there is none, more than one or something else among them."""
    ids, end = set(), 0
    while found := _ATTRIBUTE_RE.match(attributes, end):
        if found.group(1).lower() in _ID_ATTRIBUTES:
            ids.add(found.group(found.lastindex))
        end = found.end()
    return ids.pop() if len(ids) == 1 and not attributes[end:].strip() else ""


def mark_tags(text, code=()):
    """text with its <at> tags as marks, except inside the code spans [(start, end)], where they are ordinary words. A
    number is the account itself. Only an ou_… id leaves it to the name; any other id, or none, is nobody's."""
    code, passed = sorted(code), 0

    def marked(tag):
        nonlocal passed
        while passed < len(code) and code[passed][1] <= tag.start():
            passed += 1
        if passed < len(code) and code[passed][0] <= tag.start():
            return tag.group(0)
        ident = _tagged_id(tag.group(1) or "")
        if ident.lower() in _EVERYONE:
            return mark("all")
        if ident.isascii() and ident.isdigit():
            return mark(ident)
        return mark_name(tag.group(2)) if _OPEN_ID_RE.fullmatch(ident) else _UNKNOWN

    return _AT_TAG_RE.sub(marked, text)


def with_accounts(text, names):
    """text with each mark of a name as the mark of the account names ({account: [name, …]}) gives that name to. A name
    nobody or more than one of them has stays as it is."""
    if not names or not _NAME_MARK_RE.search(text):
        return text
    owners = {}
    for account, known in names.items():
        for name in known:
            owners.setdefault(_name_key(name), set()).add(account)

    def resolved(found):
        accounts = owners.get(found.group(1), ())
        return mark(next(iter(accounts))) if len(accounts) == 1 else found.group(0)

    return _NAME_MARK_RE.sub(resolved, text)


def same_answer(fingerprint, read_back, names):
    """Whether a read-back's form is the answer with this fingerprint, with every mention in it certainly the same."""
    return fingerprint == with_accounts(read_back, names) and not _UNCERTAIN_RE.search(fingerprint)
