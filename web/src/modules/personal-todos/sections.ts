// Pure helpers for Personal To-dos views (List / Board / Calendar) and custom section ordering,
// validation (64-rune backend cap), and lightweight local persistence of empty custom sections (#19908 P4-15d).
import { parseDayKey, startOfDay, type CalendarMode } from "../../lib/todo-calendar";
import { PERSONAL_TODO_SECTION_MAX, type PersonalTodo } from "./api";

export type PersonalTodoViewMode = "list" | "board" | "calendar";

const VIEW_STORAGE_KEY = "persona.personal-todos.view";
const CALENDAR_MODE_KEY = "persona.personal-todos.calendar-mode";
const SECTIONS_STORAGE_PREFIX = "persona.personal-todos.sections.";

function storage(): Storage | undefined {
  try {
    return typeof localStorage === "undefined" ? undefined : localStorage;
  } catch {
    return undefined;
  }
}

export function isViewMode(value: string | null | undefined): value is PersonalTodoViewMode {
  return value === "list" || value === "board" || value === "calendar";
}

export function resolveInitialView(path: readonly string[]): PersonalTodoViewMode {
  const seg = path[0];
  if (isViewMode(seg)) return seg;
  const saved = readSavedView();
  return saved ?? "list";
}

export function readSavedView(): PersonalTodoViewMode | null {
  try {
    const raw = storage()?.getItem(VIEW_STORAGE_KEY);
    return isViewMode(raw) ? raw : null;
  } catch {
    return null;
  }
}

export function saveView(mode: PersonalTodoViewMode): void {
  try {
    storage()?.setItem(VIEW_STORAGE_KEY, mode);
  } catch {
    // Ignore private-mode or quota errors.
  }
}

function sectionsKey(manager: string): string {
  return `${SECTIONS_STORAGE_PREFIX}${manager || "default"}`;
}

/** Count Unicode code points (matching Go utf8.RuneCountInString for the 64-rune backend limit). */
export function runeCount(text: string): number {
  return Array.from(text).length;
}

export function readSavedSections(manager: string): string[] {
  try {
    const raw = storage()?.getItem(sectionsKey(manager));
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    const seen = new Set<string>();
    const out: string[] = [];
    for (const entry of parsed) {
      if (typeof entry !== "string") continue;
      const trimmed = entry.trim();
      if (!trimmed || runeCount(trimmed) > PERSONAL_TODO_SECTION_MAX || seen.has(trimmed)) continue;
      seen.add(trimmed);
      out.push(trimmed);
    }
    return out;
  } catch {
    return [];
  }
}

export function saveSavedSections(manager: string, sections: readonly string[]): void {
  try {
    const clean = dedupeSections(sections);
    if (clean.length === 0) {
      storage()?.removeItem(sectionsKey(manager));
    } else {
      storage()?.setItem(sectionsKey(manager), JSON.stringify(clean));
    }
  } catch {
    // Ignore storage errors.
  }
}

export function dedupeSections(sections: readonly string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const s of sections) {
    const trimmed = s.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

export type SectionNameError = "empty" | "too_long" | "duplicate";

export function validateSectionName(
  raw: string,
  existing: readonly string[],
  ignoreCurrent?: string,
): { ok: true; value: string } | { ok: false; error: SectionNameError } {
  const trimmed = raw.trim();
  if (!trimmed) return { ok: false, error: "empty" };
  if (runeCount(trimmed) > PERSONAL_TODO_SECTION_MAX) return { ok: false, error: "too_long" };
  const ignored = ignoreCurrent?.trim();
  const duplicate = existing.some((s) => {
    const cur = s.trim();
    if (!cur || (ignored && cur === ignored)) return false;
    return cur === trimmed;
  });
  if (duplicate) return { ok: false, error: "duplicate" };
  return { ok: true, value: trimmed };
}

/** Stable list of custom section names: saved order first, then any item-backed sections sorted alphabetically. */
export function orderedSectionNames(
  allItems: readonly Pick<PersonalTodo, "section">[],
  savedSections: readonly string[],
): string[] {
  const ordered = dedupeSections(savedSections);
  const seen = new Set<string>(ordered);
  const discovered: string[] = [];
  for (const item of allItems) {
    const sec = item.section?.trim();
    if (sec && !seen.has(sec)) {
      seen.add(sec);
      discovered.push(sec);
    }
  }
  discovered.sort((a, b) => a.localeCompare(b));
  return [...ordered, ...discovered];
}

export interface PersonalTodoSectionColumn {
  /** Stable React key (`"__default__"` for default section, otherwise `"sec:<name>"`). */
  key: string;
  /** Wire section value (`""` for default section). */
  section: string;
  /** Display heading. */
  label: string;
  /** True only for the default (empty-section) column. */
  isDefault: boolean;
  /** Items matching the active status filter in this section. */
  items: PersonalTodo[];
  /** Total items across all statuses (active/someday/done) in this section; 0 means removable when custom. */
  totalCount: number;
}

export const DEFAULT_SECTION_COLUMN_KEY = "__default__";

export function sectionColumnKey(section: string): string {
  return section ? `sec:${section}` : DEFAULT_SECTION_COLUMN_KEY;
}

export function buildSectionColumns(
  visibleItems: readonly PersonalTodo[],
  allItems: readonly PersonalTodo[],
  savedSections: readonly string[],
  defaultLabel: string,
): PersonalTodoSectionColumn[] {
  const customOrder = orderedSectionNames(allItems, savedSections);

  const visibleBySection = new Map<string, PersonalTodo[]>();
  for (const item of visibleItems) {
    const sec = item.section?.trim() ?? "";
    const list = visibleBySection.get(sec);
    if (list) list.push(item);
    else visibleBySection.set(sec, [item]);
  }

  const totalBySection = new Map<string, number>();
  for (const item of allItems) {
    const sec = item.section?.trim() ?? "";
    totalBySection.set(sec, (totalBySection.get(sec) ?? 0) + 1);
  }

  const columns: PersonalTodoSectionColumn[] = [
    {
      key: DEFAULT_SECTION_COLUMN_KEY,
      section: "",
      label: defaultLabel,
      isDefault: true,
      items: visibleBySection.get("") ?? [],
      totalCount: totalBySection.get("") ?? 0,
    },
  ];

  for (const name of customOrder) {
    columns.push({
      key: sectionColumnKey(name),
      section: name,
      label: name,
      isDefault: false,
      items: visibleBySection.get(name) ?? [],
      totalCount: totalBySection.get(name) ?? 0,
    });
  }

  return columns;
}

export interface PersonalTodoListGroup {
  key: string;
  section: string;
  label: string;
  isDefault: boolean;
  items: PersonalTodo[];
}

/** Group visible list items by section only when at least one visible item has a custom section.
 *  Returns null when all visible items belong to the default section so the flat list stays quiet. */
export function buildListSectionGroups(
  visibleItems: readonly PersonalTodo[],
  sectionOrder: readonly string[],
  defaultLabel: string,
): PersonalTodoListGroup[] | null {
  const hasCustom = visibleItems.some((item) => Boolean(item.section?.trim()));
  if (!hasCustom) return null;

  const bySection = new Map<string, PersonalTodo[]>();
  for (const item of visibleItems) {
    const sec = item.section?.trim() ?? "";
    const list = bySection.get(sec);
    if (list) list.push(item);
    else bySection.set(sec, [item]);
  }

  const groups: PersonalTodoListGroup[] = [];
  const defaultItems = bySection.get("");
  if (defaultItems && defaultItems.length > 0) {
    groups.push({
      key: DEFAULT_SECTION_COLUMN_KEY,
      section: "",
      label: defaultLabel,
      isDefault: true,
      items: defaultItems,
    });
  }

  const seen = new Set<string>([""]);
  for (const name of sectionOrder) {
    if (seen.has(name)) continue;
    seen.add(name);
    const items = bySection.get(name);
    if (items && items.length > 0) {
      groups.push({
        key: sectionColumnKey(name),
        section: name,
        label: name,
        isDefault: false,
        items,
      });
    }
  }

  // Include any section present in visibleItems not yet in sectionOrder.
  for (const [sec, items] of bySection) {
    if (seen.has(sec) || items.length === 0) continue;
    groups.push({
      key: sectionColumnKey(sec),
      section: sec,
      label: sec,
      isDefault: false,
      items,
    });
  }

  return groups;
}

/** Whether `item` matches a search (D2, #24893): its title, notes, section or a checklist step has the query, case
 *  ignored, the query's ends trimmed. An empty query matches everything. As the To-dos page, it only narrows what the
 *  current filter shows; the filters' counts stay whole. */
export function matchesPersonalSearch(item: PersonalTodo, query: string): boolean {
  const q = query.trim().toLocaleLowerCase();
  if (!q) return true;
  const has = (text: string | undefined) => (text ?? "").toLocaleLowerCase().includes(q);
  return has(item.title) || has(item.notes) || has(item.section) || (item.checklist ?? []).some((step) => has(step.title));
}

const CALENDAR_MODES: readonly CalendarMode[] = ["day", "week", "month", "year"];
const isCalendarMode = (v: string | undefined | null): v is CalendarMode => CALENDAR_MODES.includes(v as CalendarMode);

/** The calendar's level (D3, #24893): the address's (`/personal-todos/calendar/<mode>`), else the one last used, else
 *  the month. */
export function calendarModeAt(path: readonly string[]): CalendarMode {
  if (path[0] === "calendar" && isCalendarMode(path[1])) return path[1];
  const saved = storage()?.getItem(CALENDAR_MODE_KEY);
  return isCalendarMode(saved) ? saved : "month";
}

/** The calendar's day: the address's (`/personal-todos/calendar/<mode>/<YYYY-MM-DD>`), else today. */
export function calendarDayAt(path: readonly string[], now = Date.now()): number {
  const day = path[0] === "calendar" && path[2] ? parseDayKey(path[2]) : undefined;
  return day ?? startOfDay(now);
}

export function saveCalendarMode(mode: CalendarMode): void {
  try {
    storage()?.setItem(CALENDAR_MODE_KEY, mode);
  } catch {
    // the level is only a preference
  }
}
