// @vitest-environment jsdom
// In-page tabs (docs/design/DESIGN_SYSTEM.md 3.5, #24539): one keyboard stop, Arrow / Home / End move and show at once
// (a disabled tab skipped), each tab names its panel and the panel its tab, counts through CountBadge.
import { act, useId, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { nextEnabled, TabPanel, Tabs, type TabItem } from "./Tabs";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

type Id = "overview" | "decisions" | "conflicts" | "tidy";
const ITEMS: TabItem<Id>[] = [
  { id: "overview", label: "Overview", icon: "grid" },
  { id: "decisions", label: "Decisions", count: 2, countTone: "needs" },
  { id: "conflicts", label: "Conflicts", count: 0, disabled: true },
  { id: "tidy", label: "Bulk tidy" },
];

function Page({ items = ITEMS, start = "overview" as Id, onChange }: { items?: TabItem<Id>[]; start?: Id; onChange?: (id: Id) => void }) {
  const [tab, setTab] = useState<Id>(start);
  const base = useId();
  return (
    <>
      <Tabs items={items} value={tab} onChange={(id) => { onChange?.(id); setTab(id); }} label="Workspace views" idBase={base} end={<button type="button">Refresh</button>} />
      <TabPanel idBase={base} id={tab}>{`panel ${tab}`}</TabPanel>
    </>
  );
}

const tabs = () => [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
const selected = () => tabs().find((b) => b.getAttribute("aria-selected") === "true")!;
const key = (el: HTMLElement, k: string) => act(() => { el.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true })); });

describe("Tabs", () => {
  it("is a named tablist whose chosen tab is the one keyboard stop and names its panel", () => {
    act(() => root.render(<Page />));
    const list = host.querySelector('[role="tablist"]')!;
    expect(list.getAttribute("aria-label")).toBe("Workspace views");
    expect(tabs().map((b) => b.textContent)).toEqual(["Overview", "Decisions2", "Conflicts", "Bulk tidy"]);
    expect(tabs().map((b) => b.tabIndex)).toEqual([0, -1, -1, -1]);
    const panel = host.querySelector('[role="tabpanel"]')!;
    expect(selected().getAttribute("aria-controls")).toBe(panel.id);
    expect(panel.getAttribute("aria-labelledby")).toBe(selected().id);
    expect(panel.textContent).toBe("panel overview");
    // the page's controls sit in the row, outside the tablist
    expect(list.textContent).not.toContain("Refresh");
    expect(host.querySelector("[data-tabs]")!.textContent).toContain("Refresh");
  });

  it("moves with Arrow keys, Home and End, showing that panel at once and skipping a disabled tab", () => {
    const changed = vi.fn();
    act(() => root.render(<Page onChange={changed} />));
    selected().focus();
    key(selected(), "ArrowRight");
    expect(selected().textContent).toContain("Decisions");
    expect(document.activeElement).toBe(selected());
    expect(host.querySelector('[role="tabpanel"]')!.textContent).toBe("panel decisions");
    key(selected(), "ArrowRight"); // Conflicts is disabled: on to Bulk tidy
    expect(selected().textContent).toBe("Bulk tidy");
    key(selected(), "ArrowRight"); // wraps
    expect(selected().textContent).toBe("Overview");
    key(selected(), "ArrowLeft");
    expect(selected().textContent).toBe("Bulk tidy");
    key(selected(), "Home");
    expect(selected().textContent).toBe("Overview");
    key(selected(), "End");
    expect(selected().textContent).toBe("Bulk tidy");
    expect(changed.mock.calls.map(([id]) => id)).toEqual(["decisions", "tidy", "overview", "tidy", "overview", "tidy"]);
    expect(tabs().filter((b) => b.tabIndex === 0)).toEqual([selected()]);
  });

  it("chooses on click, and a click on the chosen tab changes nothing", () => {
    const changed = vi.fn();
    act(() => root.render(<Page onChange={changed} />));
    act(() => tabs()[0]!.click());
    expect(changed).not.toHaveBeenCalled();
    act(() => tabs()[3]!.click());
    expect(changed).toHaveBeenCalledWith("tidy");
    expect(selected().textContent).toBe("Bulk tidy");
  });

  it("draws a count with CountBadge, nothing at zero", () => {
    act(() => root.render(<Page />));
    const badges = [...host.querySelectorAll("[data-count-badge]")];
    expect(badges.map((b) => [b.getAttribute("data-count-badge"), b.textContent])).toEqual([["needs", "2"]]);
  });

  it("keeps a keyboard stop when the chosen tab is not in the row", () => {
    act(() => root.render(<Page items={ITEMS.filter((it) => it.id !== "tidy")} start="tidy" />));
    expect(tabs().map((b) => b.tabIndex)).toEqual([0, -1, -1]);
  });
});

describe("nextEnabled", () => {
  it("skips disabled tabs both ways and finds the first and last enabled", () => {
    const off = [true, false, true, false, true];
    expect(nextEnabled(1, "ArrowRight", off)).toBe(3);
    expect(nextEnabled(3, "ArrowRight", off)).toBe(1);
    expect(nextEnabled(1, "ArrowLeft", off)).toBe(3);
    expect(nextEnabled(3, "Home", off)).toBe(1);
    expect(nextEnabled(1, "End", off)).toBe(3);
    expect(nextEnabled(1, "Enter", off)).toBeUndefined();
    expect(nextEnabled(0, "ArrowRight", [true, true])).toBeUndefined();
  });
});
