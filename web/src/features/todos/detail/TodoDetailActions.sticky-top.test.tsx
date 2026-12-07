// @vitest-environment jsdom
// #25169: the to-do detail's --sticky-top is the sticky actions bar's REAL height. TODO_DETAIL_BAR_ROW is the
// one-row first-paint value; when the bar wraps to two rows in a narrow column the measured height is larger and the
// variable must track it (via ResizeObserver), or a long code block's sticky head stops behind the bar's second row.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { CSSProperties } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TodoDetailActions, TODO_DETAIL_BAR_ROW } from "./TodoDetailActions";

class FakeResizeObserver {
  static instances: FakeResizeObserver[] = [];
  cb: () => void;
  constructor(cb: () => void) {
    this.cb = cb;
    FakeResizeObserver.instances.push(this);
  }
  observe() {}
  unobserve() {}
  disconnect() {}
}

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let heightSpy: ReturnType<typeof vi.spyOn>;

const menu = { anchor: null, open: vi.fn(), close: vi.fn() } as unknown as Parameters<typeof TodoDetailActions>[0]["menu"];

function renderBar() {
  root.render(
    <div data-testid="todo-detail" style={{ "--sticky-top": TODO_DETAIL_BAR_ROW } as CSSProperties}>
      <TodoDetailActions
        overviewItems={[]}
        canRetry={false}
        retrying={false}
        retry={() => {}}
        isWorkGoalV2={false}
        open
        onOpenHandover={() => {}}
        onToggleDone={() => {}}
        completeLabel="完成"
        menu={menu}
        v2MenuItems={[]}
      />
    </div>,
  );
}

beforeEach(() => {
  FakeResizeObserver.instances = [];
  (globalThis as unknown as { ResizeObserver: unknown }).ResizeObserver = FakeResizeObserver;
  heightSpy = vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(51);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  heightSpy.mockRestore();
  vi.restoreAllMocks();
});

describe("TodoDetailActions tracks its wrapped height in --sticky-top (#25169)", () => {
  it("keeps the one-row constant as the first-paint fallback", () => {
    expect(TODO_DETAIL_BAR_ROW).toBe("calc(3.125rem + 1px)");
  });

  it("writes the measured bar height to the detail root's --sticky-top on mount", () => {
    act(() => renderBar());
    const detail = host.querySelector<HTMLElement>("[data-testid=todo-detail]")!;
    expect(detail.style.getPropertyValue("--sticky-top")).toBe("51px");
  });

  it("updates --sticky-top when the bar wraps taller and ResizeObserver fires", () => {
    act(() => renderBar());
    const detail = host.querySelector<HTMLElement>("[data-testid=todo-detail]")!;
    expect(FakeResizeObserver.instances).toHaveLength(1);
    heightSpy.mockReturnValue(89); // two wrapped rows: 20px padding + 60px controls + 8px gap + 1px border
    act(() => FakeResizeObserver.instances[0].cb());
    expect(detail.style.getPropertyValue("--sticky-top")).toBe("89px");
  });
});
