// Small shared bits for the four space-entry panels: loading/error states and a ticking clock for countdowns.
import { useEffect, useState } from "react";
import { Button, Loading } from "../../../ui/atoms";
import { t } from "../../../i18n";

export function PanelLoading({ testId = "space-entry-loading" }: { testId?: string }) {
  return (
    <div data-testid={testId} role="status" aria-label={t("space-entries.loading")} className="flex justify-center py-10">
      <Loading />
    </div>
  );
}

export function PanelError({ onRetry, message, testId = "space-entry-error" }: { onRetry: () => void; message?: string; testId?: string }) {
  return (
    <div data-testid={testId} className="flex flex-col items-center gap-3 px-4 py-10 text-center">
      <p className="text-meta text-ink-2">{message ?? t("space-entries.load_failed")}</p>
      <Button size="sm" icon="retry" onClick={onRetry}>{t("space-entries.retry")}</Button>
    </div>
  );
}

/** Re-renders every `intervalMs` so a mode's "until" countdown stays fresh; tests can pass a fixed now via props. */
export function useNow(intervalMs = 30_000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), intervalMs);
    return () => window.clearInterval(id);
  }, [intervalMs]);
  return now;
}
