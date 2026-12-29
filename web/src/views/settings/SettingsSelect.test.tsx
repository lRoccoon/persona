// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SettingsSelect, type SettingsSelectOption } from "./SettingsSelect";

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const OPTIONS: SettingsSelectOption<"a" | "b" | "c">[] = [
  { value: "a", label: "Alpha" },
  { value: "b", label: "Beta", hint: "Default" },
  { value: "c", label: "Gamma", disabled: true },
];

describe("SettingsSelect", () => {
  it("renders selected label, native button menu ARIA attributes, and opens/selects via click", () => {
    const onChange = vi.fn();
    act(() => {
      root.render(
        <SettingsSelect
          value="a"
          options={OPTIONS}
          onChange={onChange}
          ariaLabel="Choice"
          testId="choice-select"
        />,
      );
    });

    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="choice-select"]')!;
    expect(trigger.tagName).toBe("BUTTON");
    expect(trigger.getAttribute("role")).toBeNull();
    expect(trigger.getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(trigger.getAttribute("aria-label")).toBe("Choice");
    expect(trigger.dataset.value).toBe("a");
    expect(trigger.textContent).toBe("Alpha");
    expect(trigger.className).toContain("pointer-coarse:min-h-11");

    act(() => trigger.click());
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    const menu = document.querySelector<HTMLElement>('[role="menu"]');
    expect(menu).not.toBeNull();
    const items = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
    expect(items).toHaveLength(3);
    expect(items[0]!.getAttribute("aria-checked")).toBe("true");
    expect(items[1]!.getAttribute("aria-checked")).toBe("false");
    expect(items[1]!.textContent).toContain("Default");
    expect(items[2]!.disabled).toBe(true);

    // Selecting the already-selected option does not fire onChange.
    act(() => items[0]!.click());
    expect(onChange).not.toHaveBeenCalled();
    expect(document.querySelector('[role="menu"]')).toBeNull();

    // Selecting another enabled option fires onChange with its value.
    act(() => trigger.click());
    const nextItems = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
    act(() => nextItems[1]!.click());
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith("b");
    expect(document.querySelector('[role="menu"]')).toBeNull();
  });

  it.each(["ArrowDown", "ArrowUp", "Enter", " "])("opens with %s and closes with Escape", (key) => {
    act(() => {
      root.render(
        <SettingsSelect value="a" options={OPTIONS} onChange={() => {}} ariaLabel="Keyboard" />,
      );
    });
    const trigger = host.querySelector<HTMLButtonElement>("[data-settings-select]")!;
    act(() => {
      trigger.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
    });
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(document.querySelector('[role="menu"]')).not.toBeNull();

    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(document.querySelector('[role="menu"]')).toBeNull();
  });

  it("does not open when disabled or when options are empty", () => {
    const onChange = vi.fn();
    act(() => {
      root.render(
        <>
          <SettingsSelect value="a" options={OPTIONS} onChange={onChange} disabled ariaLabel="Disabled" testId="disabled-sel" />
          <SettingsSelect value="" options={[]} onChange={onChange} ariaLabel="Empty" testId="empty-sel" />
        </>,
      );
    });

    for (const testId of ["disabled-sel", "empty-sel"]) {
      const trigger = host.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`)!;
      expect(trigger.disabled).toBe(true);
      act(() => trigger.click());
      act(() => {
        trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
      });
      expect(trigger.getAttribute("aria-expanded")).toBe("false");
      expect(document.querySelector('[role="menu"]')).toBeNull();
    }
  });

  it("handles unknown value fallback, empty-string value key, lang/systemFont, long label truncation, and align/menuWidth", () => {
    const onChange = vi.fn();
    const longLabel = "A very long settings option label that should truncate cleanly inside the trigger";
    act(() => {
      root.render(
        <SettingsSelect
          value=""
          options={[
            { value: "", label: longLabel, lang: "ja", systemFont: true },
            { value: "x", label: "Extra" },
          ]}
          onChange={onChange}
          ariaLabel="Custom"
          align="left"
          menuWidth={260}
        />,
      );
    });

    const trigger = host.querySelector<HTMLButtonElement>("[data-settings-select]")!;
    const labelSpan = trigger.querySelector<HTMLSpanElement>("span")!;
    expect(labelSpan.textContent).toBe(longLabel);
    expect(labelSpan.className).toContain("truncate");
    expect(labelSpan.lang).toBe("ja");
    expect(labelSpan.classList.contains("font-system")).toBe(true);

    act(() => trigger.click());
    const menu = document.querySelector<HTMLElement>('[role="menu"]')!;
    expect(menu.style.width).toBe("260px");
    act(() => trigger.click());

    // Unknown value renders empty label gracefully without crashing.
    act(() => {
      root.render(
        <SettingsSelect value="missing" options={[{ value: "a", label: "Alpha" }]} onChange={onChange} ariaLabel="Fallback" />,
      );
    });
    expect(trigger.dataset.value).toBe("missing");
    expect(trigger.querySelector("span")!.textContent).toBe("");
  });
});
