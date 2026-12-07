// @vitest-environment jsdom
// The Wrap up entry's tray (#24989): the items handed to this conversation that still want a write-back were a second
// row of blue chips over the composer; they are now rows in a tray of the capsule row, drawn like every other tray row.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { AssistantEntries } from "../../lib/assistant-entries";
import type { InboxItem } from "../../lib/inbox";
import { loadPages } from "../../lib/lazy-page";
import { reset } from "../../lib/store";
import { AssistantTrayContents } from "./AssistantTrayContents";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

const at = "2026-12-01T01:00:00Z";

function entriesWith(partial: Partial<AssistantEntries> = {}): AssistantEntries {
  return { needsYou: [], verify: [], running: [], runningRoots: new Map(), runningCount: 0, shelved: [], parked: [], review: [], finished: [], ...partial };
}

function handed(id: string, title: string, patch: Partial<InboxItem> = {}): InboxItem {
  return {
    id, title, source: "lark", created_at: at, updated_at: at,
    handoffs: [{ machine_id: "server", session_id: "main", at }],
    suggestion: { version: 1, kind: "reply", text: "A draft reply" },
    ...patch,
  } as InboxItem;
}

describe("the Wrap up tray (#24989)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    localStorage.clear();
    reset();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  async function renderTray(wrapUp: readonly InboxItem[]) {
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="wrapup" id="tray-wrapup" label={t("assistant-tasks.tray_wrapup")} count={wrapUp.length}
          openBoard={() => {}} close={() => {}} conversation="main" entries={entriesWith()} waiting={[]}
          directWaiting needsCount={0} ownAsks={[]} openRows={new Set<string>()} toggleRow={() => {}}
          openOwn={() => {}} showShelved={false} toggleShelved={() => {}} wrapUp={wrapUp}
        />,
      );
    });
  }

  it("draws one tray row per open item, with what it waits on in the row's own state column", async () => {
    await renderTray([
      handed("lark:f1:1", "Example customer"),
      handed("lark:f2:2", "Release operations", { suggestion: { version: 1, kind: "conclusion", text: "A summary" } }),
    ]);
    const rows = [...host.querySelectorAll<HTMLElement>('[data-testid="wrap-up-row"]')];
    expect(rows).toHaveLength(2);
    expect(rows[0].querySelector(".text-sm")?.textContent).toBe("Example customer");
    // a reply waits to be sent, any other suggestion waits to be confirmed; the note is a word in the row's tone,
    // not the white-on-accent badge the chip carried (under AA at that size)
    expect(rows[0].querySelector("[data-wrap-up-wait]")?.getAttribute("data-wrap-up-wait")).toBe("send");
    expect(rows[1].querySelector("[data-wrap-up-wait]")?.getAttribute("data-wrap-up-wait")).toBe("confirm");
    expect(host.querySelector(".bg-accent")).toBeNull();
    // the trays' row, not a chip of its own: a mark column and the row's end
    expect(rows[0].querySelector("[data-task-mark], .w-4")).not.toBeNull();
  });

  it("leads out to the Inbox, not to the task board, which does not hold these items", async () => {
    // every other tray's way out is the task board (#24596, S08). A wrap-up row is an Inbox item, which the board
    // never lists, so that button would send the owner to a list without a single row they were just looking at.
    // The Inbox is where these items live, so the header goes there instead, in the same quiet link and place.
    await renderTray([handed("lark:f4:4", "Example customer")]);
    expect(host.querySelector('[data-testid="wrap-up-row"]')).not.toBeNull();
    const header = host.querySelector('[data-tray-header]')!;
    expect(header.querySelector('[data-testid="tray-all-tasks"]')).toBeNull();
    const out = header.querySelector<HTMLButtonElement>('[data-testid="tray-open-inbox"]')!;
    expect(out).not.toBeNull();
    expect(out.textContent).toContain(t("assistant-tasks.tray_inbox"));
    // it navigates rather than opening a dialog over the tray, so it claims no dialog
    expect(out.getAttribute("aria-haspopup")).toBeNull();
    act(() => out.click());
    expect(location.pathname).toBe("/inbox");
  });

  it("says nothing is left when the tray is opened empty", async () => {
    await renderTray([]);
    expect(host.querySelector('[data-testid="wrap-up-row"]')).toBeNull();
    expect(host.textContent).toContain(t("assistant-tasks.tray_empty_wrapup"));
  });

  it("leaves the state column empty while an item is still being worked on", async () => {
    await renderTray([handed("lark:f3:3", "Still working", { suggestion: undefined, handling: { state: "agent" } })]);
    const row = host.querySelector<HTMLElement>('[data-testid="wrap-up-row"]')!;
    expect(row).not.toBeNull();
    expect(row.querySelector("[data-wrap-up-wait]")).toBeNull();
  });
});
