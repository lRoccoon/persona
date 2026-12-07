// @vitest-environment jsdom
// A chat's Put in terminal on a reply's code blocks (ui/code-terminal.ts, docs/design/DESIGN_SYSTEM.md §3.11): drawn only
// where a chat provides it, only on a shell's fences, never while the reply is still being written, after Copy and Wrap
// in the bar (Copy stays its first button), with the element under the bar to say what happened.
import { act, createElement, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { CodeTerminal, type CodeTerminalChat, type CodeTerminalProps } from "./code-terminal";

beforeAll(async () => {
  await import("./Markdown");
});

const seen: CodeTerminalProps[] = [];
function Fake(props: CodeTerminalProps) {
  seen.push(props);
  return <button type="button" data-fake-put="">put</button>;
}
const chat: CodeTerminalChat = { assistant: false, mid: "mac", sid: "s1", Action: Fake };

describe("Put in terminal in a code block's bar", () => {
  let host: HTMLDivElement;
  let root: Root;
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    seen.length = 0;
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  async function draw(text: string, { inChat = true, streaming = false } = {}) {
    const { Markdown } = await import("./Markdown");
    const md = createElement(Markdown, { text, streaming });
    const tree: ReactNode = inChat ? createElement(CodeTerminal.Provider, { value: chat }, md) : md;
    await act(async () => root.render(tree));
  }

  it("is offered on a shell's fences in a chat, after Copy and Wrap, with the block's text and language", async () => {
    await draw("```bash\ngit status\n```\n\n```python\nprint(1)\n```\n\n```console\n$ npm test\n```");
    const bars = [...host.querySelectorAll("[data-code-bar]")];
    expect(bars).toHaveLength(3);
    const buttons = [...bars[0].querySelectorAll("button")];
    expect(buttons.map((b) => b.getAttribute("title") ?? b.textContent)).toEqual(["复制代码", "切换自动换行", "put"]);
    expect(bars[1].querySelector("[data-fake-put]")).toBeNull(); // python
    expect(bars[2].querySelector("[data-fake-put]")).not.toBeNull(); // console
    const last = seen.filter((p) => p.lang === "bash").at(-1)!;
    expect(last.text).toBe("git status\n");
    expect(last.chat).toBe(chat);
    // the element under the bar it speaks in, between the bar and the code: in the block's head with the bar, so it
    // shows by the bar while the head is stuck over a long block (#25133)
    const notice = bars[0].nextElementSibling as HTMLElement;
    expect(notice.hasAttribute("data-code-notice")).toBe(true);
    expect(notice.parentElement?.hasAttribute("data-code-head")).toBe(true);
    expect(notice.parentElement?.nextElementSibling?.tagName).toBe("PRE");
    expect(last.notice).toBe(notice);
  });

  it("is not offered outside a chat, nor on a block without a language", async () => {
    await draw("```bash\nls\n```");
    expect(host.querySelector("[data-fake-put]")).not.toBeNull();
    await draw("```bash\nls\n```", { inChat: false });
    expect(host.querySelector("[data-fake-put]")).toBeNull();
    expect(host.querySelector("[data-code-notice]")).toBeNull();
    await draw("```\nls\n```");
    expect(host.querySelector("[data-fake-put]")).toBeNull();
  });

  it("is hidden while the reply is still being written", async () => {
    await draw("```bash\nnpm run build\n```\n", { streaming: true });
    expect(host.querySelector("[data-code-bar]")).not.toBeNull();
    expect(host.querySelector("[data-fake-put]")).toBeNull();
    await draw("```bash\nnpm run build\n```\n");
    expect(host.querySelector("[data-fake-put]")).not.toBeNull();
  });
});
