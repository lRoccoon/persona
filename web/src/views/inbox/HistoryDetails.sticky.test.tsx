// @vitest-environment jsdom
// #25169: the Inbox history Raw block's label + Copy row must stick to the details panel's scroll area while a long
// raw payload scrolls, using the shared .code-sticky-head contract. Wide screen renders the aside with its own
// overflow-y-auto region; the phone sheet renders the same Raw inside Dialog's body.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { UnifiedNotificationItem } from "../../lib/notifications-timeline";
import { t } from "../../i18n";
import { HistoryDetails } from "./HistoryDetails";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const item = {
  id: "hist-1",
  at: "2026-12-07T08:00:00Z",
  kind: "interaction",
  title: "Permission asked",
  raw: "POST /api/v1/run\n" + "x".repeat(4000),
} as unknown as UnifiedNotificationItem;

describe("HistoryDetails Raw sticky head (#25169)", () => {
  it("pins the label/Copy row with the sticky-head contract and keeps the Copy action", () => {
    act(() => root.render(<HistoryDetails item={item} onClose={() => {}} />));
    const raw = host.querySelector<HTMLElement>("[data-history-raw]")!;
    expect(raw).toBeTruthy();
    const head = raw.previousElementSibling as HTMLElement;
    expect(head.className).toContain("code-sticky-head");
    expect(head.className).toContain("bg-surface");
    expect(head.querySelector(`button[aria-label="${t("notifications.details_copy")}"]`)).toBeTruthy();
    // the scroll region is the aside's own overflow-y-auto div, not the Raw block
    const scroller = raw.closest(".overflow-y-auto");
    expect(scroller).toBeTruthy();
  });
});
