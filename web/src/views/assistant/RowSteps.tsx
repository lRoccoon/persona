// What an In progress row opens onto (#24551, replacing #18327's Overview / Details switch): its subtasks or its Agent's
// checklist as steps, the Agent's own words the folded row leaves out (the original), and the link to the task.
// ProgressTaskRow (TaskRows.tsx) draws it under an opened row, in the trays' lazy chunk.
import { useId } from "react";
import { t } from "../../i18n";
import type { OverviewStep, RowSteps } from "../../lib/assistant-overview";
import { openTask } from "../../lib/handoff";
import { stateName } from "../../lib/state-labels";
import type { PlanStep } from "../../lib/types";
import { Button, cx, Pill } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";

function StepRow({ step }: { step: OverviewStep }) {
  const done = step.state === "done";
  const statusId = useId();
  const detailId = `${statusId}-detail`;
  const status = step.state === "shelved" ? t("todos.section_shelved")
    : step.state === "open" ? t("todos.section_other") : stateName(step.state);
  return (
    <div data-overview-step={step.todoId} data-overview-step-state={step.state}>
      <button
        type="button"
        data-overview-step-task={step.todoId}
        aria-label={t("assistant-tasks.overview_open_task_label", { title: step.title })}
        aria-describedby={step.statusText ? `${statusId} ${detailId}` : statusId}
        onClick={() => openTask(step.todoId, step.manager)}
        className="flex min-h-11 w-full min-w-0 items-center gap-2 rounded-control py-1 text-left hover:bg-hover"
      >
        <span aria-hidden className="flex w-4 shrink-0 justify-center">
          {done ? <Icon name="check" size={13} className="text-green" />
            : <StatusMark state={step.state === "working" || step.state === "needs_you" ? step.state : "idle"} size="sm" label={false} />}
        </span>
        <span className="min-w-0 flex-1">
          <span className={cx("block truncate text-xs", done ? "text-ink-2 line-through" : step.state === "working" ? "font-medium text-ink" : "text-ink")} title={step.title}>
            {step.title}
          </span>
          {step.statusText && (
            <span id={detailId} data-overview-step-status className="block truncate text-submeta text-ink-2" title={step.statusText}>
              {step.statusText}
            </span>
          )}
        </span>
        <span id={statusId} className="max-w-[40%] shrink-0 truncate text-right text-xs text-ink-2" title={status}>
          {step.state === "queued" ? <Pill data-overview-step-queued="">{status}</Pill> : status}
        </span>
      </button>
    </div>
  );
}

function planStepStatusLabel(status: PlanStep["status"]): string {
  switch (status) {
    case "done":
      return t("assistant-tasks.overview_plan_status_done");
    case "in_progress":
      return t("assistant-tasks.overview_plan_status_in_progress");
    case "pending":
      return t("assistant-tasks.overview_plan_status_pending");
    case "skipped":
      return t("assistant-tasks.overview_plan_status_skipped");
    case "failed":
      return t("assistant-tasks.overview_plan_status_failed");
  }
}

function PlanStepRow({ step, index }: { step: PlanStep; index: number }) {
  const statusLabel = planStepStatusLabel(step.status);
  return (
    <div data-overview-plan-step={index} data-overview-plan-step-status={step.status} className="flex min-w-0 items-center gap-2 py-1">
      <span className="flex w-4 shrink-0 justify-center">
        {step.status === "done" ? (
          <Icon name="check" size={13} className="text-green" />
        ) : step.status === "in_progress" ? (
          <StatusMark state="working" size="sm" label={false} />
        ) : step.status === "failed" ? (
          <Icon name="alertCircle" size={13} className="text-red" />
        ) : step.status === "skipped" ? (
          <Icon name="minus" size={13} className="text-ink-3" />
        ) : (
          <StatusMark state="idle" size="sm" label={false} />
        )}
      </span>
      <span className="sr-only">{statusLabel}</span>
      <span
        className={cx(
          "min-w-0 flex-1 truncate text-xs",
          step.status === "done"
            ? "text-ink-2 line-through"
            : step.status === "in_progress"
              ? "font-medium text-ink"
              : step.status === "failed"
                ? "font-medium text-red"
                : step.status === "skipped"
                  ? "text-ink-3 line-through"
                  : "text-ink-2",
        )}
        title={step.text}
      >
        {step.text}
      </span>
      {(step.status === "skipped" || step.status === "failed") && (
        <Pill data-overview-plan-step-badge={step.status} tone={step.status === "failed" ? "red" : undefined}>{statusLabel}</Pill>
      )}
    </div>
  );
}

/** The opened row's body, under its title's column: the steps, then the Agent's own words the folded row leaves out
 *  (Q4: until the hub sends a line in the owner's language, they are shown only here, marked as the original), then
 *  Open task as a quiet button. */
export function RowStepsBody({ todoId, steps, original }: { todoId: string; steps: RowSteps; original?: string }) {
  const planItems = steps.steps.length ? undefined : steps.planItems;
  // the checklist's own line for the step under way already says these words
  const shownOriginal = original && !planItems?.some((item) => item.status === "in_progress" && item.text === original) ? original : undefined;
  return (
    <div data-row-steps={todoId} data-row-steps-source={steps.steps.length ? "children" : planItems?.length ? "plan" : "none"} className="flex min-w-0 flex-col pb-2 pl-10 pr-3">
      {steps.steps.map((step) => <StepRow key={step.todoId} step={step} />)}
      {planItems?.map((step, index) => <PlanStepRow key={`${index}:${step.text}`} step={step} index={index} />)}
      {shownOriginal && (
        <p data-row-original className="flex min-w-0 items-baseline gap-1.5 py-1 text-xs">
          <span className="shrink-0 text-ink-3">{t("ui-disclosure.raw")}</span>
          <span className="min-w-0 truncate text-ink-2" title={shownOriginal}>{shownOriginal}</span>
        </p>
      )}
      <div className="-ml-3 flex flex-wrap items-center gap-1 pt-1">
        <Button tone="quiet" size="sm" className="touch-hit" data-row-open-task={todoId} onClick={() => openTask(todoId)}>
          {t("assistant-tasks.open_task")}
          <Icon name="chevronRight" size={12} />
        </Button>
      </div>
    </div>
  );
}
