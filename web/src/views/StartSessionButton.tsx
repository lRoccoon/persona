import { t } from "../i18n";
import { navigate } from "../lib/router";
import { Button, IconButton } from "../ui/atoms";

/** Primary action in the main conversation header: starts a fresh Persona conversation instead of steering users into manual work sessions. */
export function StartSessionButton({ compact, className }: { compact?: boolean; className?: string }) {
  const label = t("sidebar.new_chat");
  const open = () => navigate({ name: "persona-new" });
  return compact
    ? <IconButton icon="compose" label={label} onClick={open} className={className} />
    : <Button icon="compose" onClick={open} className={className}>{label}</Button>;
}
