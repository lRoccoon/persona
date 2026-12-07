// @vitest-environment jsdom
// A link's prefilled text (?text=, lib/link-text.ts) goes to the box the Persona page shows once it is on screen, is
// taken off the address so a reload does not fill the box again, and never sends anything.
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { setToken } from "../lib/api";
import { onDraftEvent, storeDraft, type DraftEvent } from "../lib/drafts";
import { LINK_TEXT_MAX } from "../lib/link-text";
import { resetManagerChoice } from "../lib/manager-choice";
import { getState, reset } from "../lib/store";
import { toast } from "../ui/atoms";
import { storedValue } from "../lib/compatibility";
import { PersonaAssistant } from "./PersonaAssistant";

vi.mock("../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../ui/atoms")>()), toast: vi.fn() }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.hoisted(() => {
  Object.assign(globalThis, {
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    ResizeObserver: class { observe() {} unobserve() {} disconnect() {} },
    IntersectionObserver: class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } },
  });
});
const events = vi.hoisted(() => ({ list: [] as { key: string; e: unknown }[], listen: true }));
// the conversation's box, as far as drafts go: it hears its key's events while it is on the page
vi.mock("./chat/ChatView", () => ({
  ChatView: (p: { mid: string; sid: string }) => {
    const key = `${p.mid}/${p.sid}`;
    useEffect(() => (events.listen ? onDraftEvent(key, (e: DraftEvent) => events.list.push({ key, e })) : undefined), [key]);
    return <div data-chat={key} />;
  },
}));
vi.mock("./assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null }), ReadinessCard: () => null, ChatOnlyNote: () => null, FailureCard: () => null,
}));

let host: HTMLDivElement;
let root: Root;
const fetchMock = vi.fn((..._args: unknown[]) => new Promise(() => {}));
const render = (props: { sid?: string } = {}) => act(() => root.render(<PersonaAssistant {...props} onToggleSidebar={() => {}} />));
const at = (url: string) => history.replaceState(null, "", url);

beforeEach(() => {
  events.list = [];
  events.listen = true;
  localStorage.clear();
  resetManagerChoice();
  reset();
  setToken("test-credential");
  vi.mocked(toast).mockClear();
  fetchMock.mockClear();
  vi.stubGlobal("fetch", fetchMock);
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); reset(); resetManagerChoice(); vi.unstubAllGlobals(); at("/"); });

const sent = () => fetchMock.mock.calls.filter(([, init]) => ((init as RequestInit | undefined)?.method ?? "GET") !== "GET");

it("fills the main conversation's box once it is on screen, then takes the text off the address", () => {
  at("/persona?text=Plan%20a%20weekend%0Ain%20Kyoto");
  render();
  // the main conversation is not known yet: the text waits on the address
  expect(events.list).toEqual([]);
  expect(location.search).toBe("?text=Plan%20a%20weekend%0Ain%20Kyoto");
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", conversations: [] } });
  render();
  expect(events.list).toEqual([{ key: "hub/main", e: { type: "link", text: "Plan a weekend\nin Kyoto" } }]);
  expect(location.pathname + location.search).toBe("/persona");
  render();
  expect(events.list).toHaveLength(1);
  expect(sent()).toEqual([]);
});

it("fills one conversation's box by its id, keeping the address's other keys", () => {
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", conversations: [{ session_id: "c-7f3a", machine_id: "mac" }] } });
  at("/persona/c-7f3a?at=msg-1&text=hello");
  render({ sid: "c-7f3a" });
  expect(events.list).toEqual([{ key: "mac/c-7f3a", e: { type: "link", text: "hello" } }]);
  expect(location.pathname + location.search).toBe("/persona/c-7f3a?at=msg-1");
  expect(sent()).toEqual([]);
});

it("goes into a stored draft under its words when the box is not listening, and says so", () => {
  events.listen = false;
  storeDraft("hub/main", "my own words");
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", conversations: [] } });
  at("/persona?text=from%20the%20link");
  render();
  expect(storedValue("draft:hub/main")).toBe("my own words\nfrom the link");
  expect(toast).toHaveBeenCalledWith(expect.any(String), "ok");
});

it("fills nothing past the limit, says why, and still takes the text off the address", () => {
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", conversations: [] } });
  at(`/persona?text=${"x".repeat(LINK_TEXT_MAX + 1)}`);
  render();
  expect(events.list).toEqual([]);
  expect(toast).toHaveBeenCalledWith(expect.any(String), "error");
  expect(location.search).toBe("");
});

it("reads `text` only on the Persona conversation paths", () => {
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", conversations: [] } });
  at("/?text=hi");
  render();
  expect(events.list).toEqual([]);
  expect(location.search).toBe("?text=hi");
});
