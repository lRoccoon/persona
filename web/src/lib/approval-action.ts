// Presentation only. ApprovalReview continues to use the conservative approvalImpact decision.
import { approvalImpact, literalShellCommands, type ApprovalImpact } from "./approval-impact";
import { PERSONA_SERVERS } from "./compatibility";
import type { Interaction } from "./types";

type Impact = ApprovalImpact | "local_read" | "local_change";
type Action = { verb: string; impact: Impact };
const effect = (verb: string, impact: Impact): Action => ({ verb, impact });
const localRead = effect("read_files", "local_read");
const localChange = effect("edit_files", "local_change");
const remoteRead = effect("remote_read", "remote_read");
const unknown = effect("unknown", "unknown");

const shellTools = ["Bash", "exec_command", "shell"];
const shells = ["sh", "bash", "zsh"];
const rank: Impact[] = ["irreversible", "money", "in_person", "deploy", "publish", "push", "send", "external", "remote_read", "unknown", "local_change", "local_read"];
const basename = (program: string) => program.split(/[\\/]/).at(-1)?.replace(/\.exe$/i, "") ?? "";

export function approvalCommand(ix: Interaction): string | string[] | undefined {
  if (!ix.gated_command && !shellTools.includes(ix.tool_name ?? "")) return;
  const input = ix.tool_input;
  if (input?.command !== undefined && input.cmd !== undefined) return;
  const value = input?.command ?? input?.cmd;
  if (typeof value === "string") return value;
  if (Array.isArray(value) && value.length && value.every(v => typeof v === "string")) return value;
}

function gitAction(args: string[]): Action {
  let index = 0;
  while (args[index] === "-C" && args[index + 1]) index += 2;
  const [verb, ...flags] = args.slice(index);
  switch (verb) {
    case "push": return effect("push", "push");
    case "send-email": return effect("send", "send");
    case "fetch": case "ls-remote": return remoteRead;
    case "pull": return effect("git_pull", "external");
    case "reset": return effect("git_reset", flags.includes("--hard") ? "irreversible" : "local_change");
    case "rebase": return effect("git_rebase", "local_change");
    case "checkout": case "switch": return effect("git_checkout", flags.includes("--force") || flags.includes("-f") || flags.includes("--") ? "irreversible" : "local_change");
    case "status": case "diff": case "log": case "show": return effect("git_read", "local_read");
    case "add": case "commit": case "merge": return effect("git_edit", "local_change");
    default: return unknown;
  }
}

function shellAction([program, ...args]: string[]): Action {
  const name = basename(program);
  const [verb, action] = args;
  if (name === "git") return gitAction(args);
  if (["rm", "rmdir", "unlink"].includes(name)) return effect("delete_files", "irreversible");
  if (name === "mv") return effect("move_files", "local_change");
  if (["chmod", "chown", "chgrp"].includes(name)) return effect("file_access", "local_change");
  if (["ssh", "scp", "sftp", "rsync"].includes(name)) return effect("remote_command", "external");
  if (name === "curl" || name === "wget") {
    if (args.some(a => /^(?:-K|--config|-i$|--input-file|-e$|--execute)/.test(a)) && name === "wget" ||
        name === "curl" && args.some(a => /^(?:-K|--config)/.test(a))) return unknown;
    if (args.some(a => /^(?:--(?:data|form|upload-file|json|post-|body-)|-[dFT]|-X(?!GET)|--method(?:=|$)|--request(?:=|$))/.test(a))) {
      return effect("remote_request", "external");
    }
    if (name === "wget" || args.some(a => /^(?:-[oO]|--output|--remote-name)/.test(a))) return effect("download", "remote_read");
    return remoteRead;
  }
  if ((name === "docker" && verb === "push") || (["npm", "pnpm", "yarn", "cargo", "gem", "bun"].includes(name) && verb === "publish") ||
      (name === "twine" && verb === "upload") || (name === "gh" && verb === "release" && ["create", "upload"].includes(action))) return effect("publish", "publish");
  if ((["vercel", "netlify", "firebase", "wrangler"].includes(name) && verb === "deploy") ||
      (name === "kubectl" && (["apply", "delete", "replace", "set", "patch", "scale"].includes(verb) ||
        (verb === "rollout" && ["restart", "undo", "pause", "resume"].includes(action)))) ||
      (name === "terraform" && ["apply", "destroy"].includes(verb)) ||
      (name === "helm" && ["install", "upgrade", "uninstall"].includes(verb))) return effect("deploy", "deploy");
  if (name === "kubectl" && (["get", "describe", "logs"].includes(verb) || (verb === "rollout" && ["status", "history"].includes(action)))) return remoteRead;
  if (name === "gh" || name === "glab") {
    if (verb === "api") {
      return args.slice(1).some(a => /^(?:-[fFX]|--(?:field|raw-field|input|method))/.test(a)) ? effect("remote_request", "external") : remoteRead;
    }
    if (["issue", "pr", "mr"].includes(verb) && ["comment", "review", "create", "note"].includes(action)) return effect("send", "send");
    if (["issue", "pr", "mr", "repo", "release", "run"].includes(verb) && ["view", "list", "status", "checks", "diff"].includes(action)) return remoteRead;
    if (["merge", "close", "reopen", "edit", "delete", "update"].includes(action)) return effect("remote_change", "external");
    return unknown;
  }
  if (name === "lark-cli") {
    if (verb === "im" && /^(?:\+(?:send|reply)|\+messages-(?:send|reply)|messages\.(?:create|reply))$/.test(action)) return effect("send", "send");
    if (["+search", "+fetch", "+list", "+get", "status"].includes(action) || /(?:\.|-)(?:list|get|search)$/.test(action)) return remoteRead;
    if (/^(?:\+(?:update|create|delete)|[\w.-]+[.-](?:update|create|delete))$/.test(action)) return effect("remote_change", "external");
    return unknown;
  }
  if (["mail", "mailx", "sendmail"].includes(name)) return effect("send", "send");
  if (["ls", "cat", "head", "tail", "wc", "rg", "grep", "pwd"].includes(name)) return localRead;
  if (["mkdir", "touch", "cp"].includes(name)) return effect("write_files", "local_change");
  if (name === "echo" || name === "printf") return effect("display_text", "local_read");
  if (name === "cd") return effect("change_directory", "local_read");
  return unknown;
}

function commandActions(ix: Interaction): Action[] {
  const command = approvalCommand(ix);
  if (!command || ix.tool_input?.env || ix.tool_input?.shell) return [unknown];
  const wrapped = Array.isArray(command) && command.length === 3 && shells.includes(basename(command[0])) && /^-l?c$/.test(command[1]);
  const source = typeof command === "string" ? command : wrapped ? command[2] : undefined;
  const commands = source === undefined ? [command as string[]] : literalShellCommands(source.trim());
  if (!commands?.length) return [unknown];
  const actions = commands.map(shellAction);
  // A directory change just sets the context for the action that follows.
  return actions.length > 1 ? actions.filter(a => a.verb !== "change_directory") : actions;
}

const toolActions: Record<string, Action> = {
  Read: localRead, Grep: localRead, Glob: localRead,
  Write: effect("write_files", "local_change"), Edit: localChange, MultiEdit: localChange, NotebookEdit: localChange,
  WebFetch: remoteRead, WebSearch: remoteRead,
  kb_get: localRead, kb_search: localRead, kb_update: localChange,
  todo_create: effect("create_todo", "local_change"), todo_update: effect("edit_todo", "local_change"),
  todo_complete: effect("edit_todo", "local_change"), todo_delete: effect("delete_todo", "irreversible"),
  persona_settings: effect("settings", "local_change"),
  phone_calendar_create_event: effect("calendar", "external"), phone_calendar_update_event: effect("calendar", "external"),
  phone_calendar_delete_event: effect("calendar_delete", "irreversible"),
  phone_reminders_create: effect("reminder", "local_change"), phone_reminders_update: effect("reminder", "local_change"),
  mail_move: effect("move_mail", "external"), mail_read: remoteRead, mail_search: remoteRead,
  conversation_send: effect("send", "send"), file_transfer: effect("transfer", "external"),
};

function patchActions(raw: unknown): Action[] {
  if (typeof raw !== "string" || !raw.trim().startsWith("*** Begin Patch\n") || !raw.trim().endsWith("\n*** End Patch")) return [unknown];
  const actions: Action[] = [];
  if (/^\*\*\* Add File: /m.test(raw)) actions.push(effect("write_files", "local_change"));
  if (/^\*\*\* Update File: /m.test(raw)) actions.push(localChange);
  if (/^\*\*\* Delete File: /m.test(raw)) actions.push(effect("delete_files", "irreversible"));
  if (/^\*\*\* Move to: /m.test(raw)) actions.push(effect("move_files", "local_change"));
  return actions.length ? actions : [unknown];
}

/** A tool's name without its `mcp__<server>__` prefix when the server is Persona, under its current or an older name. */
function personaToolName(tool: string): string {
  const prefix = /^mcp__(.+?)__/.exec(tool);
  return prefix && PERSONA_SERVERS.has(prefix[1]) ? tool.slice(prefix[0].length) : tool;
}

export function approvalAction(ix: Interaction): { verbs: string[]; impact: Impact; complex: boolean } {
  const tool = ix.tool_name ?? "";
  const policyImpact = approvalImpact(ix);
  let actions: Action[];
  if (ix.editable_text !== undefined || ix.sender_options?.length) actions = [effect("send", "send")];
  else if (ix.gated_command || shellTools.includes(tool)) actions = commandActions(ix);
  else if (tool === "apply_patch") actions = patchActions(ix.tool_input?.input);
  else {
    const name = personaToolName(tool);
    actions = [Object.hasOwn(toolActions, name)
      ? toolActions[name]
      : policyImpact === null && ix.kind === "permission"
        ? effect("unknown", "local_change")
        : policyImpact && policyImpact !== "unknown"
          ? effect(policyImpact, policyImpact)
          : unknown];
  }
  const verbs = [...new Set(actions.map(({ verb }) => verb))];
  if (verbs.length === 0) verbs.push("change_directory");
  const impacts = new Set(actions.map(({ impact }) => impact));
  if (policyImpact && policyImpact !== "unknown") impacts.add(policyImpact);
  if (ix.outward_write) impacts.add("external");
  const impact = rank.find(risk => impacts.has(risk)) ?? "local_read";
  const complex = impacts.has("unknown") || verbs.length > 2 || ix.gated_command?.risk === "unknown" ||
    (policyImpact === "unknown" && (tool === "Edit" || tool === "apply_patch"));
  return { verbs, impact, complex };
}
