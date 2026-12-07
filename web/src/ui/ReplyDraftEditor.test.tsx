// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { ReplyDraftEditor } from "./ReplyDraftEditor";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

it("grows and shrinks from wrapped content, preserves the scroll position and respects a native resize", () => {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const height = vi.spyOn(HTMLTextAreaElement.prototype, "scrollHeight", "get").mockReturnValue(186);
  const render = (value: string) => act(() => root.render(<ReplyDraftEditor value={value} onChange={() => {}} />));
  try {
    render("请查收最新的交付安排，期待周五同步。".repeat(8));
    const field = host.querySelector("textarea")!;
    const auto = () => field.style.getPropertyValue("--reply-draft-height");
    expect(auto()).toBe("186px");
    field.scrollTop = 15;
    height.mockReturnValue(60);
    render("谢谢");
    expect(auto()).toBe("60px");
    expect(field.scrollTop).toBe(15);

    // Native resizing writes the user's chosen height inline.
    field.style.height = "240px";
    height.mockReturnValue(270);
    render("请查收会前准备清单和更新后的交付安排。".repeat(8));
    expect(field.style.height).toBe("240px");
    expect(auto()).toBe("60px");
  } finally {
    act(() => root.unmount());
    host.remove();
    height.mockRestore();
  }
});
