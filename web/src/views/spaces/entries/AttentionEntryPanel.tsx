// Attention Modes entry (#13531) on a domain space home. The mode is hub-wide (normal/fragment/immersive/quiet) with
// a time limit; from a space the natural action is Deep focus with immersive focus={track: slug}. The picker uses the
// house radio-group pattern (ui/Segmented's onSegmentKey + role="radio" rows, as #24946's KnowledgeMap views).
import { useCallback, useEffect, useState } from "react";
import { errorText } from "../../../lib/api";
import { formatDate, t } from "../../../i18n";
import {
  ATTENTION_MODES,
  attentionActive,
  getAttention,
  setAttention,
  type AttentionMode,
  type AttentionReply,
} from "../../../lib/space-entries";
import { Button, cx, toast } from "../../../ui/atoms";
import { Icon, type IconName } from "../../../ui/icons";
import { Switch } from "../../assistant/parts";
import { ATTENTION_DURATION_OPTIONS, attentionModeLabel } from "./labels";
import { PanelError, PanelLoading, useNow } from "./EntryBits";

const MODE_ICON: Record<AttentionMode, IconName> = {
  normal: "bell",
  fragment: "clock",
  immersive: "target",
  quiet: "moon",
};

const MODE_DESC_KEY: Record<AttentionMode, string> = {
  normal: "space-entries.mode_normal_desc",
  fragment: "space-entries.mode_fragment_desc",
  immersive: "space-entries.mode_immersive_desc",
  quiet: "space-entries.mode_quiet_desc",
};

export function AttentionEntryPanel({ slug, spaceTitle, readOnly, onMutated }: {
  slug: string;
  spaceTitle: string;
  readOnly?: boolean;
  onMutated?: () => void;
}) {
  const now = useNow(30_000);
  const [reply, setReply] = useState<AttentionReply | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [draft, setDraft] = useState<AttentionMode>("normal");
  const [minutes, setMinutes] = useState(60);
  const [focusSpace, setFocusSpace] = useState(true);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    setLoadError(false);
    try {
      const r = await getAttention();
      setReply(r);
      const current = (r.attention?.mode ?? "normal") as AttentionMode;
      setDraft(ATTENTION_MODES.includes(current) ? current : "normal");
    } catch {
      setLoadError(true);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const current = reply?.attention ?? null;
  const active = attentionActive(current, now);
  const canWrite = reply?.can_write !== false && !readOnly;

  const apply = async (mode: AttentionMode, opts?: { minutes?: number; focus?: boolean }) => {
    if (!canWrite || busy) return;
    setBusy(true);
    try {
      const r = await setAttention({
        mode,
        minutes: opts?.minutes ?? minutes,
        focus: mode === "immersive" && (opts?.focus ?? focusSpace) ? { track: slug } : null,
      });
      setReply(r);
      setDraft(mode);
      toast(mode === "normal" ? t("space-entries.attention_off") : t("space-entries.attention_updated"), "ok");
      onMutated?.();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  if (reply === null && !loadError) return <PanelLoading testId="space-entry-loading-attention" />;
  if (loadError || !reply) return <PanelError onRetry={() => void load()} message={t("space-entries.attention_load_failed")} testId="space-entry-error-attention" />;

  return (
    <div data-testid="space-entry-panel-attention" className="flex flex-col gap-4">
      <p className="text-meta leading-relaxed text-ink-2">{t("space-entries.attention_intro")}</p>

      <div data-testid="space-attention-current" className="flex flex-wrap items-center gap-2 rounded-card bg-inset px-3 py-2.5">
        <span className="text-label font-medium text-ink-3">{t("space-entries.attention_current")}</span>
        <span className="inline-flex items-center gap-1.5 text-meta font-medium text-ink">
          <Icon name={MODE_ICON[(current?.mode as AttentionMode) ?? "normal"] ?? "bell"} size={14} className="text-accent-ink" />
          {attentionModeLabel(current?.mode ?? "normal")}
        </span>
        {active && current?.until && (
          <span className="text-label text-ink-3" data-testid="space-attention-until">
            {t("space-entries.active_until", { time: formatDate(current.until, { hour: "2-digit", minute: "2-digit" }) })}
          </span>
        )}
        {active && canWrite && (
          <Button size="sm" tone="quiet" icon="x" busy={busy} disabled={busy} testId="space-attention-off" onClick={() => void apply("normal")}>
            {t("space-entries.turn_off")}
          </Button>
        )}
      </div>

      {!canWrite && <p role="status" className="text-label text-ink-3">{t("space-entries.attention_readonly")}</p>}

      <div role="radiogroup" aria-label={t("space-entries.attention_title")} data-testid="space-attention-modes" className="flex flex-col gap-1.5">
        {ATTENTION_MODES.map((mode, i) => {
          const selected = draft === mode;
          return (
            <button
              key={mode}
              type="button"
              role="radio"
              aria-checked={selected}
              tabIndex={selected ? 0 : -1}
              data-selected={selected}
              data-testid={`space-attention-mode-${mode}`}
              disabled={!canWrite || busy}
              onClick={() => setDraft(mode)}
              onKeyDown={(e) => {
                const n = ATTENTION_MODES.length;
                const k = e.key;
                const next = k === "ArrowRight" || k === "ArrowDown" ? (i + 1) % n : k === "ArrowLeft" || k === "ArrowUp" ? (i - 1 + n) % n : k === "Home" ? 0 : k === "End" ? n - 1 : -1;
                if (next < 0) return;
                e.preventDefault();
                setDraft(ATTENTION_MODES[next]);
                e.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="radio"]')[next]?.focus();
              }}
              className={cx(
                "flex items-start gap-3 rounded-card border px-3 py-2.5 text-left transition-colors disabled:opacity-60",
                selected ? "border-accent bg-accent-tint" : "border-line bg-surface hover:bg-hover",
              )}
            >
              <Icon name={MODE_ICON[mode]} size={16} className={cx("mt-0.5 shrink-0", selected ? "text-accent-ink" : "text-ink-3")} />
              <span className="min-w-0 flex-1">
                <span className="block text-meta font-medium text-ink">{attentionModeLabel(mode)}</span>
                <span className="mt-0.5 block text-label leading-relaxed text-ink-3">{t(MODE_DESC_KEY[mode])}</span>
              </span>
              {selected && <Icon name="check" size={15} className="mt-1 shrink-0 text-accent-ink" />}
            </button>
          );
        })}
      </div>

      {draft !== "normal" && (
        <div className="flex flex-col gap-2.5 rounded-card bg-inset p-3" data-testid="space-attention-duration-box">
          <span className="text-label font-medium text-ink-2">{t("space-entries.duration_label")}</span>
          <div className="flex flex-wrap gap-1.5" role="group" aria-label={t("space-entries.duration_label")}>
            {ATTENTION_DURATION_OPTIONS.map((d) => (
              <button
                key={d.minutes}
                type="button"
                aria-pressed={minutes === d.minutes}
                data-testid={`space-attention-duration-${d.minutes}`}
                onClick={() => setMinutes(d.minutes)}
                className={cx(
                  "h-8 rounded-control px-3 text-tree-row transition-colors",
                  minutes === d.minutes ? "bg-ink font-medium text-surface" : "bg-surface text-ink-2 shadow-btn hover:bg-hover",
                )}
              >
                {t(d.key)}
              </button>
            ))}
          </div>
          {draft === "immersive" && (
            <div className="flex items-center justify-between gap-3 pt-0.5">
              <div className="min-w-0">
                <p className="text-tree-row font-medium text-ink">{t("space-entries.focus_space_label", { space: spaceTitle || slug })}</p>
                <p className="mt-0.5 text-submeta leading-relaxed text-ink-3">{t("space-entries.focus_space_hint")}</p>
              </div>
              <Switch checked={focusSpace} onChange={setFocusSpace} label={t("space-entries.focus_space_label", { space: spaceTitle || slug })} disabled={!canWrite} />
            </div>
          )}
        </div>
      )}

      <Button
        tone="primary"
        icon="check"
        busy={busy}
        disabled={!canWrite || busy}
        testId="space-attention-apply"
        onClick={() => void apply(draft)}
      >
        {busy ? t("space-entries.applying") : t("space-entries.apply")}
      </Button>
    </div>
  );
}
