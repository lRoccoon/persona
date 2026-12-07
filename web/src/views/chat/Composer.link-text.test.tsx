// @vitest-environment jsdom
// A link's prefilled text (lib/link-text.ts) only fills the box: an empty box takes it, a draft keeps its words with the
// text under them and says so, the same words stay as typed, it lands while sending is off, and nothing is sent.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { sendDraft, setQuotes } from "../../lib/drafts";
import { toast } from "../../ui/atoms";
import { Composer, type Outgoing } from "./Composer";

vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: vi.fn() }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const KEY = "hub/link-text";
let host: HTMLDivElement;
let root: Root;
const onSend = vi.fn<(m: Outgoing) => Promise<boolean>>();

const mount = (props: Partial<React.ComponentProps<typeof Composer>> = {}) =>
  act(() => root.render(<Composer draftKey={KEY} placeholder="" onSend={onSend} {...props} />));
const box = () => host.querySelector("textarea")!;
const typeInto = (text: string) =>
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box(), text);
    box().dispatchEvent(new Event("input", { bubbles: true }));
  });
const link = (text: string) => act(() => void sendDraft(KEY, { type: "link", text }));

beforeEach(() => {
  localStorage.clear();
  setQuotes(KEY, []);
  onSend.mockReset().mockResolvedValue(true);
  vi.mocked(toast).mockClear();
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

it("fills an empty box without sending or saying anything", () => {
  mount();
  link("Plan a weekend in Kyoto");
  expect(box().value).toBe("Plan a weekend in Kyoto");
  expect(onSend).not.toHaveBeenCalled();
  expect(toast).not.toHaveBeenCalled();
});

it("keeps a draft and puts the text under it, saying so", () => {
  mount();
  typeInto("my own words");
  link("from the link");
  expect(box().value).toBe("my own words\nfrom the link");
  expect(toast).toHaveBeenCalledWith(expect.any(String), "ok");
  expect(onSend).not.toHaveBeenCalled();
});

it("leaves the same words already typed as they are", () => {
  mount();
  typeInto("same words");
  link("same words");
  expect(box().value).toBe("same words");
  expect(toast).not.toHaveBeenCalled();
});

it("lands while sending is off (offline or a send on its way)", () => {
  mount({ disabled: true });
  link("for later");
  expect(box().value).toBe("for later");
  expect(onSend).not.toHaveBeenCalled();
});
