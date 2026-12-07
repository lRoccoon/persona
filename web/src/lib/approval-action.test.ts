import { describe, expect, it } from "vitest";
import { approvalAction } from "./approval-action";
import { approvalImpact } from "./approval-impact";
import type { Interaction } from "./types";

const card: Interaction = { id: "approval", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash" };

describe("plain-language approval actions", () => {
  it.each([
    ["cat notes.txt | grep TODO && git push origin main; rm old.txt", ["read_files", "push", "delete_files"], "irreversible"],
    ["git -C /project reset --hard HEAD", ["git_reset"], "irreversible"],
    ["git rebase main && git checkout work", ["git_rebase", "git_checkout"], "local_change"],
    ["mv old new; chmod 644 new; chown user new", ["move_files", "file_access"], "local_change"],
    ["curl -d 'title=example' https://example.com/items", ["remote_request"], "external"],
    ["wget -O example.txt https://example.com/file", ["download"], "remote_read"],
    ["gh pr comment 1 --body 'Looks good'", ["send"], "send"],
    ["glab mr merge 1", ["remote_change"], "external"],
    ["lark-cli im +messages-send", ["send"], "send"],
    ["ssh example.com 'cat notes.txt'", ["remote_command"], "external"],
    ["npm publish", ["publish"], "publish"],
    ["kubectl rollout restart deployment/example", ["deploy"], "deploy"],
    ["cat local.txt | custom-transform", ["read_files", "unknown"], "unknown"],
  ] as const)("summarizes %s", (command, verbs, impact) => {
    expect(approvalAction({ ...card, tool_input: { command } })).toMatchObject({ verbs, impact });
  });

  it("reads the gated wrapper's argv without weakening review", () => {
    const ix: Interaction = {
      ...card, tool_name: "External tool", tool_input: { cmd: ["/bin/bash", "-lc", "cd /project && lark-cli im +messages-reply"] },
      gated_command: { risk: "unknown", script: true, references: [], line_count: 1 },
    };
    expect(approvalAction(ix)).toEqual({ verbs: ["send"], impact: "send", complex: true });
    expect(approvalImpact(ix)).toBe("unknown");
  });

  it("summarizes file tools, a mixed patch, and Persona tool calls", () => {
    expect(approvalAction({ ...card, tool_name: "Write", tool_input: { file_path: "/example.txt" } }).verbs).toEqual(["write_files"]);
    expect(approvalAction({
      ...card, tool_name: "apply_patch",
      tool_input: { workdir: "/project", input: "*** Begin Patch\n*** Update File: editable\n@@\n-old\n+new\n*** Delete File: obsolete\n*** End Patch" },
    })).toMatchObject({ verbs: ["edit_files", "delete_files"], impact: "irreversible" });
    expect(approvalAction({ ...card, tool_name: "mcp__persona__phone_calendar_delete_event" }))
      .toMatchObject({ verbs: ["calendar_delete"], impact: "irreversible" });
  });

  it.each(["echo $(custom)", "echo a > example.txt", "git status &&"])("leaves nonliteral shell effects for review: %s", command => {
    const ix = { ...card, tool_input: { command } };
    expect(approvalAction(ix)).toEqual({ verbs: ["unknown"], impact: "unknown", complex: true });
    expect(approvalImpact(ix)).toBe("unknown");
  });

  it("maps trusted non-settings decision classes to local or specific impacts", () => {
    expect(approvalAction({
      ...card, tool_name: "schedule_routine", tool_input: { cron: "0 9 * * *" }, decision_class: "direction",
    })).toEqual({ verbs: ["unknown"], impact: "local_change", complex: false });
    expect(approvalAction({
      ...card, tool_name: "agent_archive", tool_input: { close: true }, decision_class: "irreversible",
    })).toEqual({ verbs: ["irreversible"], impact: "irreversible", complex: false });
    expect(approvalAction({
      ...card, tool_name: "custom_unclassified_tool", tool_input: { key: "value" },
    })).toEqual({ verbs: ["unknown"], impact: "unknown", complex: true });
  });
});
