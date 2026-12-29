// Client helper for allowlisted Agent CLI one-click installation on a machine (#48933).
// Imported only from lazy chunks (ReadinessCards, ReadinessHelp, ToolchainPanel) so it adds
// zero bytes to the cold first screen bundle.
import { api, ApiError, enc, errorText, pastHub } from "./api";

export type AgentCLIStateKind = "idle" | "installing" | "installed" | "failed";

export interface AgentCLIInstallState {
  cli: string;
  state: AgentCLIStateKind | string;
  step?: string;
  version?: string;
  path?: string;
  error?: string;
  output?: string;
  method?: string;
  started_at?: string;
  finished_at?: string;
}

export interface AgentCLIStatusReport {
  supported: string[];
  clis: AgentCLIInstallState[];
}

export type AgentCLIInstallUnavailable = "old_node" | "old_hub" | "forbidden";

export const INSTALLABLE_AGENT_CLIS = new Set(["claude", "codex"]);

const AGENT_CLI_TIMEOUT_MS = 20_000;
const UNKNOWN_METHOD_RE = /\bunknown method(?::\s*|\s+)machine\.agent_cli\./i;

export function isInstallableAgentCLI(cli: string): boolean {
  return INSTALLABLE_AGENT_CLIS.has(cli);
}

export function classifyAgentCLIUnavailable(err: unknown): AgentCLIInstallUnavailable | null {
  if (!(err instanceof ApiError)) return null;
  if (err.status === 403) return "forbidden";
  if (err.status === 404 && !err.isJson) return "old_hub";
  if (err.status === 404 && err.code === "not_found") return "old_hub";
  if (err.code === "node_outdated" || err.status === 409 && UNKNOWN_METHOD_RE.test(err.message)) return "old_node";
  if (UNKNOWN_METHOD_RE.test(err.message)) return "old_node";
  return null;
}

export async function startAgentCLIInstall(
  mid: string,
  cli: string,
  signal?: AbortSignal,
): Promise<AgentCLIInstallState> {
  return api<AgentCLIInstallState>(`/machines/${enc(mid)}/agent-clis/${enc(cli)}/install`, {
    method: "POST",
    signal,
    timeout: pastHub(AGENT_CLI_TIMEOUT_MS),
  });
}

export async function fetchAgentCLIInstallStatus(
  mid: string,
  o: { cli?: string; invalidateIfInstalled?: boolean; signal?: AbortSignal } = {},
): Promise<AgentCLIStatusReport> {
  const params = new URLSearchParams();
  if (o.cli) params.set("cli", o.cli);
  if (o.invalidateIfInstalled) params.set("invalidate_if_installed", "1");
  const query = params.toString();
  return api<AgentCLIStatusReport>(`/machines/${enc(mid)}/agent-clis/install${query ? `?${query}` : ""}`, {
    signal: o.signal,
    timeout: pastHub(AGENT_CLI_TIMEOUT_MS),
    dedupe: false,
  });
}

export function agentCLIErrorText(err: unknown): string {
  return errorText(err);
}
