// Settings dropdown selector built on Persona's Menu popover so selects read as clickable controls
// (bg-surface + shadow-btn + hover:bg-hover + chevron) instead of recessed grey text inputs.
import { useRef } from "react";
import { cx, Menu, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export interface SettingsSelectOption<T extends string = string> {
  value: T;
  label: string;
  lang?: string;
  systemFont?: boolean;
  disabled?: boolean;
  hint?: string;
}

/** Trigger look shared by settings dropdown controls: elevated surface button rather than an inset text field. */
export const settingsSelectTriggerClass =
  "button-press inline-flex h-8 min-w-0 max-w-full cursor-pointer items-center justify-between gap-2 rounded-control bg-surface px-2.5 text-left text-meta font-normal text-ink shadow-btn outline-none transition-[background-color,box-shadow] duration-120 enabled:hover:bg-hover enabled:active:scale-[0.985] focus-visible:shadow-[0_0_0_2px_var(--accent)] disabled:cursor-not-allowed disabled:opacity-55 dark:disabled:bg-transparent dark:disabled:text-ink-3 dark:disabled:shadow-hairline pointer-coarse:min-h-11";

/** Default harmonized width for adjacent dropdowns inside Settings rows; full width on phones. */
export const settingsSelectWidthClass = "w-[216px] max-sm:w-full";

export function SettingsSelect<T extends string = string>({
  value,
  options,
  onChange,
  disabled,
  ariaLabel,
  className,
  align = "right",
  menuWidth,
  testId,
}: {
  value: T;
  options: readonly SettingsSelectOption<T>[];
  onChange: (value: T) => void;
  disabled?: boolean;
  ariaLabel: string;
  className?: string;
  align?: "left" | "right";
  menuWidth?: number;
  testId?: string;
}) {
  const menu = useMenu();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const open = Boolean(menu.anchor) && !disabled && options.length > 0;
  const selected = options.find((opt) => opt.value === value);
  const isDisabled = Boolean(disabled) || options.length === 0;
  const computedWidth =
    menuWidth ??
    Math.max(triggerRef.current?.offsetWidth ?? 216, 188);

  const items: MenuItem[] = options.map((opt) => ({
    key: opt.value || "__empty__",
    label: opt.label,
    lang: opt.lang,
    systemFont: opt.systemFont,
    hint: opt.hint,
    radio: true,
    checked: opt.value === value,
    disabled: opt.disabled,
    onSelect: () => {
      if (opt.value !== value) onChange(opt.value);
    },
  }));

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={ariaLabel}
        data-testid={testId}
        data-settings-select=""
        data-value={value}
        disabled={isDisabled}
        onClick={(e) => {
          if (isDisabled) return;
          menu.open(e);
        }}
        onKeyDown={(e) => {
          if (isDisabled || open) return;
          if (e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            menu.openAt(triggerRef.current);
          }
        }}
        className={cx(
          settingsSelectTriggerClass,
          settingsSelectWidthClass,
          open && "bg-hover shadow-[0_0_0_1px_var(--line-strong)]",
          className,
        )}
      >
        <span
          lang={selected?.lang}
          className={cx("min-w-0 flex-1 truncate", selected?.systemFont && "font-system")}
        >
          {selected?.label ?? ""}
        </span>
        <Icon
          name="chevron"
          size={12}
          stroke={2}
          className={cx(
            "shrink-0 text-ink-3 transition-transform duration-150",
            open && "rotate-180 text-ink-2",
          )}
        />
      </button>
      {open && (
        <Menu
          items={items}
          anchor={menu.anchor}
          onClose={menu.close}
          align={align}
          width={computedWidth}
          maxHeight={320}
        />
      )}
    </>
  );
}
