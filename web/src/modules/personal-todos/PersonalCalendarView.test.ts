// @vitest-environment jsdom
// D3 (#24893): the module's calendar entries as the To-dos calendar's to-dos, a move, and the address's level and day.
import { afterEach, describe, expect, it } from "vitest";
import type { PersonalCalendarEntry } from "./api";
import { entryTodo, movedEntry } from "./PersonalCalendarView";
import { calendarDayAt, calendarModeAt, saveCalendarMode } from "./sections";

const timed: PersonalCalendarEntry = { id: "todo_1", title: "Dentist", day: "2026-12-08", due_at: "2026-12-08T09:30:00Z", all_day: false, done: false, reminding: true };
const allDay: PersonalCalendarEntry = { id: "todo_2", title: "Pay rent", day: "2026-12-09", all_day: true, done: true, reminding: false };

afterEach(() => localStorage.clear());

describe("entryTodo", () => {
  it("puts a timed entry at its moment and an all-day one on its day, done and reminding as read", () => {
    expect(entryTodo(timed)).toMatchObject({ id: "todo_1", due_at: "2026-12-08T09:30:00Z", due_date: null, done_at: null, item_type: "personal" });
    expect(entryTodo(timed).remind_at).toBeTruthy();
    expect(entryTodo(allDay)).toMatchObject({ due_at: null, due_date: "2026-12-09", remind_at: null });
    expect(entryTodo(allDay).done_at).toBeTruthy();
    expect(entryTodo(allDay, "beta").manager).toBe("beta");
  });
});

describe("movedEntry", () => {
  it("makes a moment or a day of a move", () => {
    expect(movedEntry(allDay, { due_at: "2026-12-10T08:00:00Z" })).toMatchObject({ all_day: false, due_at: "2026-12-10T08:00:00Z" });
    expect(movedEntry(timed, { due_date: "2026-12-11" })).toMatchObject({ all_day: true, due_at: null, day: "2026-12-11" });
  });
});

describe("the calendar's address", () => {
  it("reads the level and day from the address, else the level last used and today", () => {
    expect(calendarModeAt(["calendar", "week", "2026-12-09"])).toBe("week");
    expect(calendarModeAt(["calendar"])).toBe("month");
    saveCalendarMode("year");
    expect(calendarModeAt(["calendar"])).toBe("year");
    expect(calendarModeAt(["calendar", "fortnight"])).toBe("year");
    expect(new Date(calendarDayAt(["calendar", "day", "2026-12-09"])).getDate()).toBe(9);
    const now = new Date(2026, 11, 7, 15, 30).getTime();
    expect(new Date(calendarDayAt(["calendar"], now)).getHours()).toBe(0);
  });
});
