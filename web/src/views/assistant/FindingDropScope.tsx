import { t } from "../../i18n";
import type { TodoDecisionOption } from "../../lib/todo-board-wire";

// Remove only the hub's exact compatibility text. Leave the original wire
// values intact for plain-text readers and the second-opinion hash.
export function optionEffect(o: TodoDecisionOption) {
  const prefix = o.drops_findings?.length && o.finding_drop_notice ? o.finding_drop_notice + "\n" : "";
  return prefix && o.leads_to?.startsWith(prefix) ? o.leads_to.slice(prefix.length) : o.leads_to;
}

export function structuredQuestion(question: string, options: TodoDecisionOption[]) {
  return options.reduceRight((text, o) => {
    const suffix = o.drops_findings?.length && o.finding_drop_notice ? "\n\n" + o.finding_drop_notice : "";
    return suffix && text.endsWith(suffix) ? text.slice(0, -suffix.length) : text;
  }, question);
}

export function FindingDropScope({ ids }: { ids?: string[] }) {
  if (!ids?.length) return null;
  return (
    <span data-finding-drop-scope className="block w-full min-w-0 whitespace-normal text-meta [overflow-wrap:anywhere]">
      <strong>{t("assistant-decisionrow.findings_to_drop")}</strong>
      {ids.map((id) => <span className="block" key={id}>{id}</span>)}
    </span>
  );
}
