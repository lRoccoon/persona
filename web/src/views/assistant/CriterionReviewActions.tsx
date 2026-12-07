import { useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, enc, errorText } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { apiOp } from "../../lib/ops";
import { hubHas, putTodo, refreshTodos, useStore } from "../../lib/store";
import { checklist } from "../../lib/supervision";
import type { Todo } from "../../lib/todos";
import { Button, Dialog, toast } from "../../ui/atoms";
import { CardOption } from "../../ui/CardHead";
import { todoWithDetail, useTodoDetail } from "../../features/todos/todo-reads";

/** The card's single return action; choose the scope here instead of adding controls to each criterion. */
export function CriterionReviewActions({ todo, disabled, admission, onBusyChange, option }: {
  todo: Todo; disabled?: boolean; admission?: { current: boolean }; onBusyChange?: (busy: boolean) => void;
  /** Drawn as one of the card's answer rows (an acceptance card, card audit P1), saying what follows from it. */
  option?: { detail: string };
}) {
  const [busy, setBusy] = useState(false);
  const ownAdmission = useRef(false);
  const admitted = admission ?? ownAdmission;
  const [target, setTarget] = useState<{ entries: { criterion: string; revision: string }[]; owner: string; todoId: string; manager?: string }>();
  const [selected, setSelected] = useState("");
  const [reason, setReason] = useState("");
  const [changed, setChanged] = useState(false);
  const supported = useStore((s) => hubHas(s.features, "todo_criterion_review"));
  const detail = useTodoDetail(supported ? todo.id : undefined, todo.manager);
  const entries = checklist(todoWithDetail(todo, detail).supervision).filter((c) => c.review?.actions.includes("return"));
  if (!supported || !entries.length) return null;
  async function submit() {
    const entry = target?.entries.find((c) => c.criterion === selected);
    if (!entry || !target || target.owner !== credentialOwner() || target.todoId !== todo.id || target.manager !== todo.manager || admitted.current || !reason.trim()) return;
    admitted.current = true;
    setBusy(true);
    onBusyChange?.(true);
    const owner = target.owner;
    try {
      const result = await apiOp<{ todo: Todo; delivery: "none" | "sent" | "failed" }>(`/todos/${enc(target.todoId)}/criteria/review`, {
        method: "POST", headers: target.manager ? { [MANAGER_HEADER]: target.manager } : undefined,
        body: JSON.stringify({ ...entry, action: "return", reason: reason.trim() }),
      });
      if (credentialOwner() !== owner) return;
      putTodo({ ...result.todo, manager: todo.manager });
      setTarget(undefined);
      setReason("");
      toast(t(result.delivery === "failed" ? "criterion-review.acceptance_delivery_failed" : "criterion-review.acceptance_returned"), result.delivery === "failed" ? "error" : "ok");
    } catch (error) {
      if (credentialOwner() !== owner) return;
      const conflict = error instanceof ApiError && error.status === 409;
      if (conflict) { setChanged(true); void refreshTodos(); }
      toast(conflict ? t("criterion-review.acceptance_changed") : t("criterion-review.acceptance_failed", { error: errorText(error) }), "error");
    } finally { admitted.current = false; setBusy(false); onBusyChange?.(false); }
  }
  const openReturn = () => {
    if (admitted.current) return;
    setChanged(false);
    setSelected(entries[0].criterion);
    setTarget({ entries: entries.map((c) => ({ criterion: c.criterion, revision: c.review!.revision })), owner: credentialOwner(), todoId: todo.id, manager: todo.manager });
  };
  return <>
    {option
      ? <CardOption label={t("criterion-review.acceptance_return_short")} detail={option.detail} disabled={disabled} busy={busy} onClick={openReturn} testId="accept-return" onFill />
      : <Button size="sm" tone="secondary" className="touch-hit font-normal!" disabled={disabled || busy} onClick={openReturn}>{t("criterion-review.acceptance_return_short")}</Button>}
    <Dialog open={!!target} onClose={() => { if (!busy) setTarget(undefined); }} title={t("criterion-review.acceptance_return_title")} footer={<>
      <Button disabled={busy} onClick={() => setTarget(undefined)}>{t("common.cancel")}</Button>
      <Button tone="accent" busy={busy} disabled={!reason.trim() || changed} onClick={() => void submit()}>{t("criterion-review.acceptance_return_short")}</Button>
    </>}>
      <label className="block text-meta text-ink-2">{t("criterion-review.acceptance_return_select")}
        <select value={selected} onChange={(e) => setSelected(e.target.value)} disabled={busy || changed} className="mt-2 w-full rounded-control border border-line bg-field p-2 text-body text-ink">
          {target?.entries.map((c) => <option key={c.criterion} value={c.criterion}>{c.criterion}</option>)}
        </select>
      </label>
      <p className="mt-2 text-meta text-ink-2">{t("criterion-review.acceptance_return_scope")}</p>
      <label className="mt-3 block text-meta text-ink-2">{t("criterion-review.acceptance_reason")}
        <textarea value={reason} onChange={(e) => setReason(e.target.value)} disabled={busy} maxLength={1000} className="mt-2 min-h-24 w-full rounded-control border border-line bg-field p-3 text-body text-ink" />
      </label>
      {changed && <p role="alert" className="mt-2 text-meta text-orange">{t("criterion-review.acceptance_changed")}</p>}
    </Dialog>
  </>;
}
