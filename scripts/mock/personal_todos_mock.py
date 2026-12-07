"""Personal To-dos for the clients' Personal To-dos pages (#24892), MOCK_PERSONAL_TODOS=1: the module's routes
(GET / POST /api/v1/modules/personal-todos/items, GET / PATCH /items/{id}, GET /calendar) over a few made-up items
around today, one done, one a task with a personal schedule, one without a date, and the hello's `modules` and
`module.personal-todos`. With MOCK_CORE_TASKS=1 the clients show Personal To-dos beside Tasks. Edits change the items
until /mock/reset.

=off and =restart: the module not loaded yet (#24893), the hello's `modules` without it: switched off, or switched on
and waiting for the assistant's restart (GET / PUT /api/v1/assistant/modules). POST /api/v1/managers/{id}/restart
loads it three seconds later, after which a new hello names it and its routes answer.
With the split on, Personal To-dos joins navigation when the module loads. Item and calendar links can open setup before then.

The assistant's `tasks_kernel` setting (Labs' switch, #24893) is served beside the others on GET / PUT /api/v1/assistant
for a named assistant. MOCK_CORE_TASKS=1 starts the fixture with the setting on, and PUT changes the settings response."""
import copy
import os
import threading
from datetime import datetime, timedelta, timezone

MODE = os.environ.get("MOCK_PERSONAL_TODOS", "")
# how long a restart takes before the module is up (MOCK_PERSONAL_TODOS_RESTART seconds, default 3): screenshots of the
# restart under way
RESTART_S = float(os.environ.get("MOCK_PERSONAL_TODOS_RESTART") or 3)
PREFIX = r"/api/v1/modules/personal-todos"


def _stamp(at):
    return at.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _items():
    """The items, dated from today in this machine's time zone (the simulator's and the browser's)."""
    now = datetime.now().astimezone()
    today = now.replace(hour=0, minute=0, second=0, microsecond=0)

    def at(days, hour, minute=0):
        return _stamp(today + timedelta(days=days, hours=hour, minutes=minute))

    def day(days):
        return (today + timedelta(days=days)).strftime("%Y-%m-%d")

    rows = [
        ("todo_pt_dentist", "Dentist appointment", {"due_at": at(0, 9, 30), "remind_at": at(0, 9)}),
        ("todo_pt_groceries", "Buy groceries for the weekend", {"due_at": at(0, 18)}),
        ("todo_pt_rent", "Pay the rent", {"due_date": day(1), "priority": "high"}),
        ("todo_pt_call", "Call Mum", {"due_at": at(2, 20)}),
        ("todo_pt_passport", "Renew the passport", {"due_date": day(5)}),
        ("todo_pt_flowers", "Water the plants", {"due_date": day(-1), "done_at": at(-1, 10)}),
        ("todo_pt_report", "Weekly report", {"due_at": at(3, 15), "schedule_only": True}),
        ("todo_pt_books", "Return the library books", {}),
    ]
    out = []
    for i, (tid, title, extra) in enumerate(rows):
        item = {"id": tid, "title": title, "created_at": _stamp(now - timedelta(days=3, hours=i)),
                "updated_at": _stamp(now - timedelta(hours=i))}
        item.update(extra)
        out.append(item)
    return out


def _calendar_day(item):
    if item.get("due_date"):
        return item["due_date"]
    if item.get("due_at"):
        at = datetime.strptime(item["due_at"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
        return at.astimezone().strftime("%Y-%m-%d")
    return None


def register(d):
    d.help("MOCK_PERSONAL_TODOS=1|off|restart  Personal To-dos module routes and items around today (#24892), with MOCK_CORE_TASKS=1 beside Tasks; off / restart: not loaded yet, switched off or waiting for a restart, which loads it (#24893)")
    if not MODE:
        return

    state = {"items": _items(), "enabled": MODE != "off", "up": MODE not in ("off", "restart"), "at": None}

    def flag_managers():
        """The roster's per-manager module flags, which the iPhone reads before the hello's (TasksDiscovery.module)."""
        for m in d.hub.MANAGERS["list"]:
            m["module_features"] = ["modules", "module.personal-todos"] if state["up"] else ["modules"]

    def up():
        if not state["up"] and state["at"] is not None and datetime.now().timestamp() >= state["at"]:
            state["up"] = True
            flag_managers()
            # restarted: the roster says since when, as the clients wait for
            for m in d.hub.MANAGERS["list"]:
                m["since"] = _stamp(datetime.now())
        return state["up"]

    def reset():
        state.update(items=_items(), enabled=MODE != "off", up=MODE not in ("off", "restart"), at=None)
        flag_managers()

    def ledger():
        """The items in the hub's one to-do ledger too (`GET /api/v1/todos`), as personal ones (`item_type`), as the real
        manager keeps them: what the apps read to tell a personal to-do from a task (#24893)."""
        todos = d.hub.TODOS
        known = {t.get("id") for t in todos}
        for item in state["items"]:
            if item["id"] in known or item.get("schedule_only"):
                continue
            row = {"id": item["id"], "title": item["title"], "created_at": item["created_at"],
                   "updated_at": item["updated_at"], "item_type": "personal", "agents": [], "spaces": []}
            for key in ("due_at", "due_date", "done_at", "priority", "remind_at"):
                if item.get(key):
                    row[key] = item[key]
            todos.append(row)

    d.feature("modules")
    d.feature("module.personal-todos", when=up)
    flag_managers()
    ledger()
    d.on_reset(lambda: (reset(), ledger()))

    def modules_view():
        loaded = ["personal-todos"] if up() else []
        return {"enabled": ["personal-todos"] if state["enabled"] else [], "disabled": [], "opt_in": ["personal-todos", "task-workspace"],
                "loaded": loaded, "restart_required": state["enabled"] != bool(loaded)}

    def switch(h, req):
        body = req.json()
        if body.get("module") == "personal-todos":
            state["enabled"] = body.get("state") == "enabled"
        h.send_json(modules_view())

    def restart(h, req):
        if state["enabled"]:
            state["at"] = datetime.now().timestamp() + RESTART_S
            # comes up by itself, as a restarted assistant does, whoever asks next
            timer = threading.Timer(RESTART_S + 0.1, up)
            timer.daemon = True
            timer.start()
        h.send_json({"ok": True, "manager": req.match["id"]})

    kernel = {"on": bool(os.environ.get("MOCK_CORE_TASKS"))}
    d.on_reset(lambda: kernel.update(on=bool(os.environ.get("MOCK_CORE_TASKS"))))

    def assistant(h, req):
        """The named assistant's settings with `tasks_kernel`; the mock's own answer otherwise."""
        if not h.headers.get("X-Persona-Manager"):
            return False
        if req.method == "PUT":
            body = req.json()
            if not isinstance(body.get("tasks_kernel"), bool):
                return False
            kernel["on"] = body["tasks_kernel"]
        answer = d.hub.assistant_for_manager(h)
        if answer is None:  # the default assistant: the mock's own
            answer = (d.hub.assistant_state("", False), 200)
        if answer[1] != 200:
            return False
        h.send_json(dict(answer[0], tasks_kernel=kernel["on"]))

    d.route(["GET", "PUT"], r"/api/v1/assistant", assistant)
    d.route("GET", r"/api/v1/assistant/modules", lambda h, req: h.send_json(modules_view()))
    d.route("PUT", r"/api/v1/assistant/modules", switch)
    d.route("POST", r"/api/v1/managers/(?P<id>[^/]+)/restart", restart)

    def served(handler):
        """The module's routes answer only once it is loaded, as the real assistant's do."""
        def answer(h, req):
            if not up():
                return h.send_json({"error": "not found", "code": "not_found"}, 404)
            return handler(h, req)
        return answer

    def find(item_id):
        return next((x for x in state["items"] if x["id"] == item_id), None)

    def listed(h, req):
        h.send_json({"items": [x for x in state["items"] if not x.get("schedule_only")]})

    def one(h, req):
        item = find(req.match["id"])
        if item is None:
            return h.send_json({"error": "personal to-do not found", "code": "not_found"}, 404)
        h.send_json({"item": item})

    def edit(h, req):
        item = find(req.match["id"])
        if item is None:
            return h.send_json({"error": "personal to-do not found", "code": "not_found"}, 404)
        body = req.json()
        for key in ("title", "notes", "priority", "section", "checklist", "due_at", "due_date", "remind_at"):
            if key in body:
                if body[key] is None:
                    item.pop(key, None)
                else:
                    item[key] = body[key]
        if "done" in body:
            if body["done"]:
                item["done_at"] = _stamp(datetime.now())
            else:
                item.pop("done_at", None)
        item["updated_at"] = _stamp(datetime.now())
        h.send_json({"item": item})

    def create(h, req):
        body = req.json()
        now = _stamp(datetime.now())
        item = {k: v for k, v in body.items() if v is not None}
        item.update(id="todo_pt_new_%d" % len(state["items"]), created_at=now, updated_at=now)
        state["items"].insert(0, item)
        h.send_json({"item": item}, 201)

    def calendar(h, req):
        start, end = (req.query.get("from") or [""])[0], (req.query.get("to") or [""])[0]
        show_done = (req.query.get("show_done") or ["false"])[0] == "true"
        entries = []
        for item in state["items"]:
            day = _calendar_day(item)
            done = bool(item.get("done_at"))
            if day is None or not start <= day < end or done and not show_done:
                continue
            entry = {"id": item["id"], "title": item["title"], "day": day, "all_day": not item.get("due_at"),
                     "done": done, "reminding": bool(item.get("remind_at")) and not done and not item.get("reminded_at")}
            if item.get("due_at"):
                entry["due_at"] = item["due_at"]
            if item.get("schedule_only"):
                entry["schedule_only"] = True
            entries.append(entry)
        entries.sort(key=lambda e: (e["day"], not e["all_day"], e.get("due_at", ""), e["id"]))
        zone = datetime.now().astimezone().tzname() or "UTC"
        h.send_json({"time_zone": zone, "entries": copy.deepcopy(entries)})

    d.route("GET", PREFIX + r"/items", served(listed))
    d.route("POST", PREFIX + r"/items", served(create))
    d.route("GET", PREFIX + r"/items/(?P<id>[^/?]+)", served(one))
    d.route("PATCH", PREFIX + r"/items/(?P<id>[^/?]+)", served(edit))
    d.route("GET", PREFIX + r"/calendar", served(calendar))
