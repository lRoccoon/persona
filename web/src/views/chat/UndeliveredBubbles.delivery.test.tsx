// @vitest-environment jsdom
// A logical conversation's input that has not gone in (#17431): the bubble says why and how long it still waits, an
// expired one offers Resend and Ignore (each runs once however often it is tapped), and the banner over the composer
// sums it up. Never an idle chat that swallowed the message.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { UndeliveredMessage } from "../../lib/types";

const actions = vi.hoisted(() => ({
  retry: vi.fn<(mid: string, sid: string, m: { id: string }) => Promise<void>>(),
  remove: vi.fn<(mid: string, sid: string, m: { id: string }) => Promise<void>>(),
  stopBackground: vi.fn<(mid: string, sid: string, m: { id: string }) => Promise<void>>(),
}));
vi.mock("../../lib/undelivered-actions", () => ({
  retryUndelivered: actions.retry,
  deleteUndelivered: actions.remove,
  stopBackgroundTasksAndSend: actions.stopBackground,
}));
vi.mock("./SegmentView", () => ({
  UserBubble: ({ msg, dimmed, gutterState, onDelete }: { msg: { text: string }; dimmed?: boolean; gutterState?: string; onDelete?: () => void }) => (
    <div data-bubble={msg.text} data-dimmed={dimmed ? "" : undefined} data-gutter={gutterState} data-deletable={onDelete ? "" : undefined} />
  ),
}));
vi.mock("../../ui/atoms", () => ({ toast: vi.fn() }));

const { DeliveryBanner, UndeliveredBubble } = await import("./UndeliveredBubbles");

const now = Date.parse("2026-11-27T12:00:00Z");
const at = new Date(now).toISOString();
const head: UndeliveredMessage = { id: "head", text: "first words", at, state: "waiting", reason: "awaiting_receipt", error: "awaiting line", since: at, deadline: new Date(now + 90_000).toISOString(), behind: 2 };
const behind: UndeliveredMessage = { id: "q1", text: "second words", at, state: "waiting", reason: "behind_unconfirmed", error: "behind line", blocked_by: "head", ahead: 1 };
const expired: UndeliveredMessage = { id: "old", text: "lost words", at, state: "failed", reason: "receipt_expired", error: "expired line" };

describe("logical delivery queue in the chat", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval", "setTimeout", "clearTimeout"] });
    vi.setSystemTime(now);
    actions.retry.mockReset();
    actions.remove.mockReset();
    actions.stopBackground.mockReset();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.useRealTimers();
  });

  const buttons = () => [...host.querySelectorAll("button")].map((b) => b.textContent);
  const button = (label: string, scope: ParentNode = host) => [...scope.querySelectorAll("button")].find((b) => b.textContent === label)!;

  it("counts down while its receipt is awaited, with nothing to delete or retry", () => {
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={head} />));
    const line = host.querySelector('[role="status"]')!.textContent!;
    expect(line).toContain("awaiting line");
    expect(line).toContain(t("chat-undeliveredbubbles.time_left", { seconds: 90 }));
    expect(buttons()).toEqual([]);
    expect(host.querySelector("[data-deletable]")).toBeNull();
    expect(host.querySelector("[data-dimmed]")).not.toBeNull();
    expect(host.querySelector('[data-gutter="inDoubt"]')).not.toBeNull();
    act(() => vi.advanceTimersByTime(30_000));
    expect(host.querySelector('[role="status"]')!.textContent).toContain(t("chat-undeliveredbubbles.time_left", { seconds: 60 }));
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={behind} />));
    expect(host.querySelector('[data-undelivered-reason="behind_unconfirmed"]')).not.toBeNull();
    expect(buttons()).toEqual([]);
  });

  it("offers Resend and Ignore once it expired, each sent once however often it is tapped", async () => {
    let finish!: () => void;
    actions.retry.mockImplementation(() => new Promise<void>((done) => { finish = done; }));
    actions.remove.mockResolvedValue();
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={expired} />));
    expect(host.querySelector('[role="alert"]')!.textContent).toContain("expired line");
    expect(host.querySelector("[data-dimmed]")).not.toBeNull();
    expect(host.querySelector('[data-gutter="failed"]')).not.toBeNull();
    expect(buttons()).toEqual([t("chat-undeliveredbubbles.resend"), t("chat-undeliveredbubbles.ignore")]);
    const resend = button(t("chat-undeliveredbubbles.resend"));
    act(() => { resend.click(); resend.click(); resend.click(); });
    expect(actions.retry).toHaveBeenCalledTimes(1);
    expect(actions.retry.mock.calls[0]![2].id).toBe("old");
    await act(async () => { finish(); await Promise.resolve(); });
    await act(async () => { button(t("chat-undeliveredbubbles.ignore")).click(); await Promise.resolve(); });
    expect(actions.remove).toHaveBeenCalledTimes(1);
  });

  it("sums up the queue over the composer and acts on expired inputs from there", async () => {
    actions.remove.mockResolvedValue();
    act(() => root.render(<DeliveryBanner mid="m" sid="s" list={[expired, head, behind]} />));
    const status = host.querySelector('[data-delivery-status="awaiting"]')!.textContent!;
    expect(status).toContain(t("chat-undeliveredbubbles.banner_awaiting", { seconds: 90 }));
    expect(status).toContain(t("chat-undeliveredbubbles.banner_behind", { count: 2 }));
    const alert = host.querySelector('[role="alert"]')!;
    expect(alert.textContent).toContain(t("chat-undeliveredbubbles.banner_expired", { count: 1 }));
    expect(alert.querySelector('[data-delivery-expired="old"]')!.textContent).toContain("lost words");
    await act(async () => { button(t("chat-undeliveredbubbles.ignore"), alert).click(); await Promise.resolve(); });
    expect(actions.remove).toHaveBeenCalledTimes(1);
    expect(actions.remove.mock.calls[0]![2].id).toBe("old");
    // past the deadline: it says the input leaves the queue now, not a countdown stuck at zero
    act(() => vi.advanceTimersByTime(91_000));
    expect(host.querySelector('[data-delivery-status="awaiting"]')!.textContent).toContain(t("chat-undeliveredbubbles.banner_awaiting_now"));
  });

  it("draws nothing for a chat without logical input on its way", () => {
    act(() => root.render(<DeliveryBanner mid="m" sid="s" list={[{ id: "k", text: "kept", at, state: "failed" }]} />));
    expect(host.innerHTML).toBe("");
    act(() => root.render(<DeliveryBanner mid="m" sid="s" list={[{ ...behind, blocked_by: undefined, reason: "queued" }]} />));
    expect(host.querySelector('[data-delivery-status="queued"]')!.textContent).toBe(t("chat-undeliveredbubbles.banner_queued", { count: 1 }));
  });

  it("keeps receipt uncertainty and expired-message actions visible during compaction", () => {
    act(() => root.render(<DeliveryBanner mid="m" sid="s" list={[head, behind, expired]} compacting />));
    expect(host.querySelector('[data-delivery-status="awaiting"]')?.textContent).toContain(
      t("chat-undeliveredbubbles.banner_awaiting", { seconds: 90 }),
    );
    expect(button(t("chat-undeliveredbubbles.resend"))).toBeDefined();
    expect(button(t("chat-undeliveredbubbles.ignore"))).toBeDefined();
  });

  it("renders a busy/compacting queued kept message in neutral style without Not delivered wrapper and keeps Delete", () => {
    const queued: UndeliveredMessage = {
      id: "q-busy",
      text: "follow up",
      at,
      state: "waiting",
      queued: true,
      error: "Queued — will send when the current work finishes",
    };
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={queued} />));
    const wrap = host.querySelector('[data-undelivered="q-busy"]')!;
    expect(wrap.hasAttribute("data-undelivered-queued")).toBe(true);
    expect(host.querySelector('[data-gutter="waiting"]')).not.toBeNull();
    const status = host.querySelector('[role="status"] span')!;
    expect(status.className).toContain("text-ink-2");
    expect(status.className).not.toContain("text-orange");
    expect(status.textContent).toBe("Queued — will send when the current work finishes");
    expect(buttons()).toEqual([t("chat-outboxbubbles.delete")]);
    expect(host.querySelector("[data-deletable]")).not.toBeNull();

    // Without server error text, falls back to localized queued copy.
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={{ ...queued, error: undefined }} />));
    expect(host.querySelector('[role="status"] span')!.textContent).toBe(t("chat-undeliveredbubbles.queued_default"));

    // Legacy / offline waiting (queued omitted) keeps caution warning styling and Not delivered copy.
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={{ id: "off", text: "offline", at, state: "waiting", error: "The assistant could not start" }} />));
    expect(host.querySelector('[data-gutter="inDoubt"]')).not.toBeNull();
    const warn = host.querySelector('[role="status"] span')!;
    expect(warn.className).toContain("text-orange");
    expect(warn.textContent).toBe(t("chat-undeliveredbubbles.waiting", { reason: "The assistant could not start" }));
  });

  it("shows the background-task blocker reason and single-flight Stop background tasks and send action on bubble and banner", async () => {
    let finish!: () => void;
    actions.stopBackground.mockImplementation(() => new Promise<void>((done) => { finish = done; }));
    const blocked: UndeliveredMessage = {
      id: "q-bg",
      text: "check status",
      at,
      state: "waiting",
      queued: true,
      blocker: "background_tasks",
      background_tasks: [{ description: "sleep 4200", started_at: new Date(now - 12 * 60_000).toISOString() }],
      background_tasks_count: 1,
      error: "Waiting for 1 background task: sleep 4200, running 12 min — will send when it ends",
    };

    // Bubble shows the hub-produced reason in caution tone (even when compacting prop is true) with Stop + Delete.
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={blocked} compacting />));
    const bubbleStatus = host.querySelector('[role="status"] span')!;
    expect(bubbleStatus.className).toContain("text-orange");
    expect(bubbleStatus.textContent).toContain("sleep 4200");
    expect(bubbleStatus.textContent).toContain("running 12 min");
    expect(buttons()).toEqual([t("chat-undeliveredbubbles.stop_background_and_send"), t("chat-outboxbubbles.delete")]);

    const bubbleStop = host.querySelector<HTMLButtonElement>('[data-undelivered-stop-background="q-bg"]')!;
    act(() => { bubbleStop.click(); bubbleStop.click(); });
    expect(actions.stopBackground).toHaveBeenCalledTimes(1);
    expect(actions.stopBackground.mock.calls[0]![2].id).toBe("q-bg");
    await act(async () => { finish(); await Promise.resolve(); });

    // Composer DeliveryBanner also renders the blocker reason and owner stop action.
    actions.stopBackground.mockReset();
    actions.stopBackground.mockResolvedValue();
    act(() => root.render(<DeliveryBanner mid="m" sid="s" list={[blocked]} />));
    const bannerRow = host.querySelector('[data-delivery-status="background_tasks"]')!;
    expect(bannerRow.textContent).toContain("sleep 4200");
    expect(bannerRow.textContent).toContain("running 12 min");
    const bannerStop = host.querySelector<HTMLButtonElement>('[data-delivery-stop-background="q-bg"]')!;
    await act(async () => { bannerStop.click(); await Promise.resolve(); });
    expect(actions.stopBackground).toHaveBeenCalledTimes(1);
    expect(actions.stopBackground.mock.calls[0]![2].id).toBe("q-bg");

    // Fallback text renders cleanly when server error is absent.
    act(() => root.render(<DeliveryBanner mid="m" sid="s" list={[{ ...blocked, error: undefined }]} />));
    expect(host.querySelector('[data-delivery-status="background_tasks"]')!.textContent).toContain("sleep 4200");
  });
});
