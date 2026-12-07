// Tool approval is not part of the chat's first screen: load the complete card with the first permission interaction,
// as CommandScreenCard does. Its optional question editor is a further chunk loaded only when that action opens.
import { Suspense, useEffect, useMemo, useRef, useState, type MouseEvent } from "react";
import { formatList, t } from "../../i18n";
import { useApprovalReview } from "./ApprovalReview";
import { offersHandBack } from "../../lib/card-actions";
import { approvalAction, approvalCommand } from "../../lib/approval-action";
import { alwaysScope, offersAlways } from "../../lib/always-scope";
import { gatedCommandRiskLabel } from "../../lib/inbox";
import { lazyPage } from "../../lib/lazy-page";
import { ownerApprovalAttempt, replyOwnerApproval } from "../../lib/owner-approval";
import { cardToolName } from "../../lib/turns";
import type { Interaction } from "../../lib/types";
import { Button, cx, Kbd, toast } from "../../ui/atoms";
import { Disclosure } from "../../ui/Disclosure";
import { ErrorDetailsText } from "../../ui/ErrorNotice";
import { isCommandInput, permissionDetail, permissionReason, summaryExtra } from "../../lib/tool-detail";
import { DIFF_TOOLS, DiffBlocks, diffStats, editDiffs, lineDiff } from "./ActionRow";
import { useChatCardTapGuard } from "./card-tap-guard";
import { useDecisionEditor } from "./decision-card";
import { CommandInputCard } from "./CommandInputCard";
import { RowConfirm } from "../settings/SettingsParts";
import { Card, permissionFrom, resolve, useCardKeys } from "./Interactions";
import { CardDetails, CardFold, CardText, WholeText } from "./CardDetails";
import { useOutboundToneAdapt } from "./outbound-sender";
import { usePermissionSender } from "./permission-sender";
import { usePermissionText } from "./permission-text";
import { useApprovalExplanation } from "./approval-explanation";

const ApprovalQuestion = lazyPage(() => import("./ApprovalQuestion").then((m) => m.ApprovalQuestion));

/** A permission card: a command waiting for a line (#14527) has a card of its own, in this chunk so the chat's first
 *  screen carries none of it; any other is a tool approval. */
export function PermissionCard({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  return isCommandInput(ix) ? <CommandInputCard ix={ix} /> : <ToolPermissionCard ix={ix} sourceLabel={sourceLabel} sourceHref={sourceHref} onOpenSource={onOpenSource} />;
}

/** Where the "which subagent asks" line leads: with `sourceHref` it is a link; `onOpenSource` takes a plain click or
 *  Enter in the page instead of a navigation. Without `sourceHref` the line stays plain text. */
type SourceLink = { sourceLabel?: string; sourceHref?: string; onOpenSource?: () => void };

function ToolPermissionCard({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  const [busy, setBusy] = useState<"allow" | "always" | "deny" | "deny-inline" | "dismiss" | null>(null);
  const [replyBusy, setReplyBusy] = useState(false);
  const question = useDecisionEditor(ix.created_at ?? "");
  const questionOpen = Boolean(ix.can_clarify && question.value.open);
  const closeQuestion = () => question.change();
  const sending = useRef(false);
  const replyAttempt = useRef<{ target: string; id: string } | null>(null);
  const anyBusy = busy !== null || replyBusy;
  const sender = usePermissionSender(ix, { busy: anyBusy });
  const review = useApprovalReview(ix, sender.reviewToken);
  const action = approvalAction(ix);
  const impactLine = action.impact;
  const confirming = review.choice !== null;
  const go = async (body: Record<string, unknown>, kind: "allow" | "always" | "deny" | "deny-inline" | "dismiss") => {
    if (sending.current) return;
    sending.current = true;
    setBusy(kind);
    try {
      await resolve(ix, body);
    } finally {
      sending.current = false;
      setBusy(null);
    }
  };
  const editable = usePermissionText(ix, {
    reviewing: confirming,
    busy: anyBusy,
    denying: busy === "deny-inline",
    onDeny: (body) => void go(body, "deny-inline"),
  });
  const tone = useOutboundToneAdapt(sender.selection, {
    scopeKey: sender.scopeKey,
    enabled: ix.editable_text !== undefined,
    text: editable.text,
    onApplyText: editable.applyText,
    manager: ix.manager,
    disabled: anyBusy || confirming,
  });
  const canAllow = editable.canAllow && sender.canAllow && !tone.converting;
  const { cancel: cancelReview } = review;
  useEffect(() => {
    if (confirming && !canAllow) cancelReview();
  }, [confirming, canAllow, cancelReview]);
  const allowResolution = () => {
    if (!canAllow) return null;
    const body = editable.allow();
    const senderBody = sender.payload();
    if (!body || !senderBody) return null;
    return { ...body, ...senderBody };
  };
  const replyPhrase = ix.owner_proposal ? ix.owner_approval_phrases?.[0] : undefined;
  const canReply = Boolean(replyPhrase) && canAllow && (!sender.hasOptions || sender.selectedKey === ix.default_sender);
  const reply = async () => {
    if (!replyPhrase || !canReply || sending.current) return;
    sending.current = true;
    setReplyBusy(true);
    try {
      const attempt = ownerApprovalAttempt(ix, replyAttempt.current);
      replyAttempt.current = attempt;
      const error = await replyOwnerApproval(ix, replyPhrase, attempt.id);
      if (error) toast(error, "error");
      else replyAttempt.current = null;
    } finally {
      sending.current = false;
      setReplyBusy(false);
    }
  };
  const approve = (asReply = false) => {
    if (anyBusy || sending.current || (asReply ? !canReply : !canAllow)) return;
    if (review.request(asReply ? "reply" : "allow")) return;
    if (asReply) {
      void reply();
      return;
    }
    const body = allowResolution();
    if (!body) return;
    void go(body, "allow");
  };
  const allowAlways = () => {
    if (anyBusy || sending.current || !canAllow || editable.changed || sender.hasOptions) return;
    if (review.request("allow")) return;
    void go({ allow: true, always: true }, "always");
  };
  const confirm = () => {
    if (!confirming || anyBusy || sending.current || !canAllow) return;
    const choice = review.choice;
    review.cancel();
    if (choice === "reply") {
      if (!canReply) return;
      void reply();
      return;
    }
    const body = allowResolution();
    if (!body) return;
    void go(body, "allow");
  };
  // Enter allows (the Allow button), except while the independent question
  // editor is open, text/deny editing is active, or allowing is disabled. Deny is never a card-level key away.
  const keys = useCardKeys({
    enter: () => {
      if (confirming || anyBusy || sending.current || questionOpen || editable.composing || tone.converting || !canAllow) return false;
      approve();
    },
  });
  // Opening confirmation is deliberate. Keep the guard for the incoming request, so its first confirmation tap lands.
  const tapGuard = useChatCardTapGuard(ix);
  const gated = ix.gated_command;
  const title = action.verbs[0] === "unknown" && !gated && (!ix.tool_input || impactLine === "local_change")
    ? t("chat-interactions.permission_title", { tool: cardToolName(ix) })
    : t("approval-action.sentence", { actions: formatList(action.verbs.map(verb => t(`approval-action.action_${verb}`))) });
  const subtitleParts = [impactLine === "local_read" || impactLine === "local_change"
    ? t(`approval-action.${impactLine}`) : t(`approval-impact.${impactLine}`)];
  if (gated?.risk === "unknown" && impactLine !== "unknown") subtitleParts.push(t("chat-interactions.gated_script_unknown"));
  if (gated?.local_files) subtitleParts.push(t("chat-interactions.gated_local_files"));
  const dotTone = impactLine === "local_read" || impactLine === "local_change" && !review.impact ? "needs" : "warm";
  return (
    <Card
      compact
      dotTone={dotTone}
      kicker={t("chat-interactions.permission_kicker")}
      title={title}
      subtitle={subtitleParts.join(" · ")}
      subtitleRole="status"
      previewWhenTitleHidden={gated?.script}
      cardKeys={keys}
      tapGuard={tapGuard}
      onDismiss={!offersHandBack(ix) ? undefined : () => void go({ dismiss: true }, "dismiss")}
      busy={anyBusy}
      footer={
        <>
          {!confirming && ix.can_clarify && (
            <Button
              tone="quiet"
              disabled={anyBusy || question.value.sending}
              aria-expanded={questionOpen}
              onClick={() => questionOpen ? closeQuestion() : question.change({ ...question.value, open: true })}
              className="-ml-2 rounded-control px-2 text-ink-3 enabled:hover:text-ink"
            >
              {t("chat-interactions.have_question")}
            </Button>
          )}
          <span className="ml-auto flex flex-wrap items-center justify-end gap-2">
            <Button
              tone={editable.hasDenyNote ? (editable.denyOpen ? "secondary" : "primary") : "secondary"}
              busy={busy === "deny"}
              disabled={anyBusy}
              onClick={() => void go(editable.deny(), "deny")}
              className={cx("rounded-control", !editable.hasDenyNote && "bg-transparent text-ink-2 enabled:hover:bg-danger-wash enabled:hover:text-red")}
            >
              {t("chat-interactions.deny")}
            </Button>
            <RowConfirm open={confirming && canAllow} onCancel={review.cancel} onConfirm={confirm} alignEnd
              confirm={t("approval-impact.confirm")} busy={anyBusy} trigger={<span className="flex flex-wrap items-center justify-end gap-2">
              {/* Only where an Always is kept (offersAlways): never on the manager's own cards or sender-option cards. */}
              {!review.impact && !sender.hasOptions && offersAlways(ix) && !editable.changed && (
                <Button tone="secondary" busy={busy === "always"} disabled={anyBusy || !canAllow} onClick={allowAlways} className="rounded-control">
                  {t("chat-interactions.always_allow")}
                </Button>
              )}
              {replyPhrase && (
                <Button tone="secondary" busy={replyBusy} disabled={anyBusy || !canReply} onClick={() => approve(true)} className="rounded-control">
                  {t("chat-interactions.owner_reply", { phrase: replyPhrase })}
                </Button>
              )}
              <Button tone={editable.hasDenyNote ? "secondary" : "primary"} busy={busy === "allow"} disabled={anyBusy || !canAllow} onClick={() => approve()} className="rounded-control">
                {t("chat-interactions.allow")}
                {keys.focused && !questionOpen && !editable.composing && canAllow && <Kbd>Enter</Kbd>}
              </Button>
            </span>} />
          </span>
        </>
      }
    >
      <PermissionBody ix={ix} complex={action.complex} sourceLabel={sourceLabel} sourceHref={sourceHref} onOpenSource={onOpenSource} />
      {sender.renderPicker(tone)}
      {editable.editor}
      {questionOpen && <Suspense fallback={null}><ApprovalQuestion ix={ix} busy={anyBusy} onClose={closeQuestion} editor={question} /></Suspense>}
      {!review.impact && !sender.hasOptions && alwaysScope(ix) && <p className="mt-2 text-label leading-relaxed text-ink-3">{alwaysScope(ix)}</p>}
    </Card>
  );
}

const SETTINGS_DIFF_MIN_CHARS = 80;

interface SettingsTextChange {
  setting: string;
  before: string;
  after: string;
  note?: string;
  truncated: boolean;
}

/** Extract a non-sensitive long or multi-line persona_settings change for line-level diff preview and full-text
 *  expansion. Short single-line settings stay compact on the hub's summary; redacted or secret-field cards never
 *  render plaintext diffs. */
function settingsTextChange(ix: Interaction): SettingsTextChange | null {
  if (ix.tool_name !== "persona_settings") return null;
  if (ix.fields?.some((f) => f.secret)) return null;
  const input = ix.tool_input;
  if (!input || typeof input !== "object" || input.redacted === true) return null;
  if (typeof input.before !== "string" || typeof input.after !== "string") return null;
  const { before, after } = input;
  const longOrMultiline =
    before.includes("\n") || after.includes("\n") || before.length > SETTINGS_DIFF_MIN_CHARS || after.length > SETTINGS_DIFF_MIN_CHARS;
  if (!longOrMultiline) return null;
  const setting =
    typeof input.setting === "string" && input.setting.trim()
      ? input.setting.trim()
      : typeof input.key === "string"
        ? input.key.trim()
        : "";
  const note = typeof input.note === "string" && input.note.trim() ? input.note.trim() : undefined;
  return { setting, before, after, note, truncated: input.truncated === true };
}

/** The card's source and original evidence. */
export function PermissionBody({ ix, sourceLabel, sourceHref, onOpenSource, complex = approvalAction(ix).complex }: { ix: Interaction; complex?: boolean } & SourceLink) {
  // a subagent's call (Claude Code sends its parent's session with agent_id and agent_type): say which one asks
  // (#4376); the main session's own cards (agent_type alone, as `claude --agent x` sets it, or "main") say nothing
  const from = sourceLabel ?? permissionFrom(ix);
  // a plain left click or a keyboard Enter goes to onOpenSource; modifier and middle clicks, and a link with no
  // callback, keep the browser's own navigation (new tab, new window, copy link)
  const openSource = (e: MouseEvent<HTMLAnchorElement>) => {
    if (!onOpenSource || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    onOpenSource();
  };
  return (
    <div className="flex flex-col gap-2">
      {from &&
        (sourceHref ? (
          <p data-permission-from title={from} className="flex min-w-0 text-label leading-snug text-ink-3">
            <a
              href={sourceHref}
              onClick={openSource}
              className="relative -my-4 flex w-full min-w-0 items-center rounded-sm py-4 underline underline-offset-2 transition-colors hover:text-ink focus-visible:text-ink focus-visible:outline-2 focus-visible:outline-offset-2"
            >
              <span className="truncate">{from}</span>
            </a>
          </p>
        ) : (
          <p data-permission-from title={from} className="truncate text-[12px] leading-snug text-ink-3">{from}</p>
        ))}
      {ix.gated_command || (ix.tool_name !== "persona_settings" && ix.tool_input && Object.keys(ix.tool_input).length > 0)
        ? <ApprovalDetails ix={ix} complex={complex} />
        : <ToolPermissionDetails ix={ix} />}
    </div>
  );
}

/** Raw material under its own fold inside Details (DESIGN_SYSTEM 3.10.1 "Original"): closed by default, with Copy. */
function Original({ text, testId, label }: { text: string; testId: string; label?: string }) {
  return (
    <div className="flex min-w-0 flex-col">
      {label && <p className="mb-1 text-submeta text-ink-3">{label}</p>}
      <Disclosure kind="raw" testId={testId}>
        <ErrorDetailsText text={text} />
      </Disclosure>
    </div>
  );
}

/** What the card's title says it is for, in its own words: the panel's title. */
function detailsTitle(ix: Interaction): string {
  return ix.session_title?.trim() || cardToolName(ix) || t("ui-disclosure.details");
}

function ApprovalDetails({ ix, complex }: { ix: Interaction; complex: boolean }) {
  const explanation = useApprovalExplanation(ix, complex);
  const gated = ix.gated_command;
  const command = approvalCommand(ix);
  const input = ix.tool_input ?? {};
  const commandKey = typeof command === "string" ? (input.command === command ? "command" : "cmd") : undefined;
  const parameters = commandKey ? Object.fromEntries(Object.entries(input).filter(([key]) => key !== commandKey)) : input;
  const diffs = DIFF_TOOLS.has(ix.tool_name ?? "")
    ? editDiffs({ id: ix.id, seq: 0, role: "assistant", kind: "tool_use", tool_name: ix.tool_name, tool_input: input })
    : null;
  const reason = permissionReason(ix.agent, ix.reason);
  // Extensions can supply the recipient and message in the hub's summary, while their raw arguments carry IDs.
  const context = !gated && !command && !permissionDetail(ix.tool_name, input) ? ix.summary : undefined;
  const look = ix.format === "markdown" ? "markdown" : "text";
  const outward = ix.outward_write === true;
  const trusted = ix.summary && !context && ix.summary !== command && (!gated || !gated.script && gated.risk !== "unknown") ? ix.summary : undefined;
  const title = detailsTitle(ix);
  return (
    <>
      {/* the hub's sentence, a few lines of it: its whole text is in Details, with the rest */}
      {context && <CardText id={`${ix.id}:context`} title={title} text={context} look={look} outward={outward} details={false} data-approval-context="" />}
      <div className="flex flex-wrap items-center gap-x-2 text-label">
        {gated && <span data-gated-risk={gated.risk} className="text-ink-2">{gatedCommandRiskLabel(gated.risk)}</span>}
        <CardDetails id={`${ix.id}:details`} title={title} testId="approval-details-toggle">
          <div aria-live="polite" data-approval-details>
            {explanation && <div className="text-label text-ink-2" data-approval-explanation>
              <p className="font-medium">{t("approval-action.ai_label")}</p>
              <p className="break-words">{explanation}</p>
            </div>}
          </div>
          {context && <WholeText text={context} look={look} outward={outward} />}
          {ix.tool_name && <p className="break-words text-label text-ink-3">{ix.tool_name}</p>}
          {gated?.references?.length && (gated.script || !command) ? (
            <p className="break-words text-label text-ink-3">{gated.references.join(" · ")}</p>
          ) : null}
          {/* what is approved, every character as it will run (a trailing line break too) */}
          {typeof command === "string" && <pre className={COMMAND_WELL} data-gated-command={gated ? "" : undefined} data-approval-command>{command}</pre>}
          {diffs && diffs.length > 0 && <div className="flex flex-col gap-2"><DiffBlocks diffs={diffs} wrap /></div>}
          {reason && <p className="whitespace-pre-wrap text-label text-ink-2">{reason}</p>}
          {trusted && <p className="whitespace-pre-wrap text-label text-ink-2" data-gated-trusted-summary={gated ? "" : undefined}>{trusted}</p>}
          {Object.keys(parameters).length > 0 && (
            <div data-approval-parameters>
              <Original text={JSON.stringify(parameters, null, 2)} testId="approval-parameters-original" label={t("chat-interactions.gated_parameters")} />
            </div>
          )}
          {context && look === "markdown" && <Original text={context} testId="approval-context-original" />}
        </CardDetails>
      </div>
    </>
  );
}

/** A command in the Details panel: the code well, wrapped, never scrolling (the panel scrolls). */
const COMMAND_WELL = "rounded-control bg-inset px-2.5 py-2 font-mono text-label leading-relaxed whitespace-pre-wrap break-words text-ink-2 shadow-hairline";

/** Regular tools keep their field-by-field preview; their raw parameters are the Original under Details. */
function ToolPermissionDetails({ ix }: { ix: Interaction }) {
  const input = ix.tool_input ?? {};
  const hasInput = Object.keys(input).length > 0;
  const detail = permissionDetail(ix.tool_name, input);
  const settingsChange = settingsTextChange(ix);
  const settingsDiffs = useMemo(
    () => (settingsChange ? [lineDiff(settingsChange.before, settingsChange.after)] : null),
    [settingsChange?.before, settingsChange?.after],
  );
  const settingsStats = useMemo(() => (settingsDiffs ? diffStats(settingsDiffs) : null), [settingsDiffs]);
  const reason = permissionReason(ix.agent, ix.reason);
  const extra = detail ? summaryExtra(ix.summary, detail.fields) : "";
  const extraShown = extra && extra !== detail?.note && extra !== reason && !detail?.fields.some((f) => f.value === extra);
  const lead = detail || settingsChange ? undefined : ix.summary?.trim();
  const hasPreview = Boolean(detail || settingsChange || lead);
  const look = ix.format === "markdown" ? "markdown" : "text";
  const outward = ix.outward_write === true;
  const title = detailsTitle(ix);
  const inputText = hasInput ? JSON.stringify(input, null, 2) : "";
  // the card's Details hold the whole lead with the raw input: the lead offers none of its own then
  const leadInDetails = Boolean(lead) && (hasInput || look === "markdown");
  return (
    <>
      {reason && <p className="text-meta leading-relaxed whitespace-pre-wrap text-ink-2">{reason}</p>}
      {detail?.note && <p className="text-meta leading-relaxed whitespace-pre-wrap text-ink">{detail.note}</p>}
      {detail?.fields.map((f) => (
        <div key={f.label}>
          <div className="mb-1 text-submeta font-medium text-ink-3">{t(`chat-interactions.field_${f.label}`)}</div>
          <CardText id={`${ix.id}:field:${f.label}`} title={title} text={f.value} look="code" lines={4} />
        </div>
      ))}
      {settingsChange && settingsDiffs && (
        <div className="flex flex-col gap-2" data-settings-change>
          {(settingsChange.setting || (settingsStats && (settingsStats.add > 0 || settingsStats.del > 0))) && (
            <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5" data-settings-diff-header>
              {settingsChange.setting && <span className="min-w-0 text-xs font-medium text-ink">{settingsChange.setting}</span>}
              {settingsStats && (settingsStats.add > 0 || settingsStats.del > 0) && (
                <span className="flex items-center gap-1.5 font-mono text-xs tabular-nums">
                  {settingsStats.add > 0 && <span className="text-diff-add-fg">+{settingsStats.add}</span>}
                  {settingsStats.del > 0 && <span className="text-diff-del-fg">−{settingsStats.del}</span>}
                </span>
              )}
            </div>
          )}
          {settingsChange.note && <p className="text-xs leading-relaxed whitespace-pre-wrap text-ink-2">{settingsChange.note}</p>}
          <div>
            <div className="mb-1 text-submeta font-medium text-ink-3">{t("chat-interactions.field_changes")}</div>
            {/* what changes, as many rows as fit; the whole change and the exact before and after are in Details */}
            <CardFold
              id={`${ix.id}:settings`}
              title={title}
              always
              data-settings-diff=""
              whole={
                <>
                  <DiffBlocks diffs={settingsDiffs} wrap />
                  <div className="flex flex-col gap-3" data-settings-full-change>
                    <Original text={settingsChange.before || t("chat-interactions.empty_value")} testId="settings-before-original" label={t("chat-interactions.field_before")} />
                    <Original text={settingsChange.after || t("chat-interactions.empty_value")} testId="settings-after-original" label={t("chat-interactions.field_after")} />
                  </div>
                  {hasInput && <Original text={inputText} testId="permission-input-original" />}
                </>
              }
            >
              <DiffBlocks diffs={settingsDiffs} wrap />
            </CardFold>
          </div>
          {settingsChange.truncated && <p className="text-submeta text-ink-3">{t("chat-interactions.diff_truncated")}</p>}
        </div>
      )}
      {extraShown && <p className="text-label leading-relaxed whitespace-pre-wrap text-ink-2">{extra}</p>}
      {lead && <CardText id={`${ix.id}:lead`} title={title} text={lead} look={look} outward={outward} details={!leadInDetails} data-approval-lead="" />}
      {/* nothing else says what it asks: its parameters, a few lines of them */}
      {!hasPreview && hasInput && <CardText id={`${ix.id}:input`} title={title} text={inputText} look="code" lines={4} data-permission-input="" />}
      {/* the raw parameters (and a Markdown text's source) under Details, where there is something to say beside them */}
      {hasPreview && !settingsChange && (hasInput || (lead && look === "markdown")) && (
        <CardDetails id={`${ix.id}:details`} title={title} testId="permission-details-toggle">
          {lead && <WholeText text={lead} look={look} outward={outward} />}
          {hasInput && <Original text={inputText} testId="permission-input-original" />}
          {lead && look === "markdown" && <Original text={lead} testId="permission-lead-original" />}
        </CardDetails>
      )}
    </>
  );
}
