import type { CodeSpot } from "./comments";
import { openPanel } from "./panel";

/** Opens a code comment's file or diff at its lines once the comment view is loaded. */
export function openSpot(s: CodeSpot): boolean {
  if (!s.mid) return false;
  if (s.diff?.kind === "review") {
    const d = s.diff;
    if (d.scope === "uncommitted") {
      openPanel({ kind: "review", mid: s.mid, sid: s.sid ?? "", cwd: s.cwd ?? "", scope: d.scope, at: { path: s.path, line: s.from, old: s.old } });
      return true;
    }
    const base = d.emptyBase ? undefined : d.scope === "branch" ? d.ref ?? d.baseHash ?? d.base : d.baseHash ?? d.base;
    openPanel({
      kind: "review",
      mid: s.mid,
      sid: s.sid ?? "",
      cwd: s.cwd ?? "",
      scope: d.scope,
      base,
      target: d.target,
      live: d.live,
      at: { path: s.path, line: s.from, old: s.old },
    });
  } else if (s.diff) openPanel({ kind: "git", mid: s.mid, sid: s.sid ?? "", cwd: s.cwd ?? "", at: { path: s.path, diff: s.diff, line: s.from, to: s.to, old: s.old } });
  else openPanel({ kind: "file", mid: s.mid, path: s.path, cwd: s.cwd, line: s.from, to: s.to, sid: s.sid });
  return true;
}
