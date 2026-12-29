import { useEffect, useMemo, useRef, useState } from "react";
import { AgentsAdd } from "./agents/AgentsAdd";
// The phone's "Agents" page (`/agents`, #1996): full-width directory of active agent sessions with title, computer,
// state, last line, and pending approvals. Its top bar keeps ChatView's side slots (sidebar on the left, "New agent"
// on the right), so switching pages leaves the buttons in place. A wide screen opens it too, as a page titled Agents.
import { HiddenAgentSessions } from "./HiddenAgentSessions";
import { IconButton, Button } from "../ui/atoms";
import { ShellHeaderSlots } from "./ShellSwitch";
import { t } from "../i18n";
import { navigate } from "../lib/router";
import type { Route } from "../lib/router";
import { openPalette } from "../lib/palette-state";
import { useScrollMemory } from "../lib/scroll-memory";
import { useFullAgentSessions } from "../lib/sessions";
import { usePublicUIPlacements } from "../lib/ui-placements-client";
import { PHONE, useMedia } from "../lib/viewport";
import type { WorkspaceTreeActions } from "./SidebarTree";
import { AGENTS_DIR_SEARCH, projectAgentsDirectory } from "./agents/agents-directory-placements";

type AgentsDirectoryComponent = (typeof import("./agents/AgentsDirectory"))["AgentsDirectory"];
let cachedAgentsDirectory: AgentsDirectoryComponent | null = null;
const loadAgentsDirectory = () => import("./agents/AgentsDirectory").then((m) => (cachedAgentsDirectory = m.AgentsDirectory));

export function AgentsPage({ route, onToggleSidebar, onNewAgent }: { route: Route; onToggleSidebar: () => void; onNewAgent: () => void; workspaceActions?: WorkspaceTreeActions }) {
  const scroller = useRef<HTMLDivElement>(null);
  useScrollMemory(scroller, "/agents");
  const full = useFullAgentSessions(true, false);
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const dirPlacements = useMemo(() => projectAgentsDirectory(publicPlacements, formFactor), [publicPlacements, formFactor]);
  const [Directory, setDirectory] = useState<AgentsDirectoryComponent | null>(() => cachedAgentsDirectory);
  useEffect(() => {
    if (Directory) return;
    let alive = true;
    void loadAgentsDirectory().then((Component) => {
      if (alive) setDirectory(() => Component);
    });
    return () => { alive = false; };
  }, [Directory]);
  return (
    <div className="flex h-full min-w-0 flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line bg-page/85 px-3 backdrop-blur-md sm:px-4">
        <h1 className="hidden min-w-0 flex-1 truncate text-[14px] font-semibold text-ink lg:block">{t("agentspage.title")}</h1>
        <ShellHeaderSlots page="agents" onToggleSidebar={onToggleSidebar} endWide end={<>
          {/* host-protected navigation to personal agents */}
          <Button tone="quiet" icon="chat" onClick={() => navigate({ name: "agents" })}>{t("sidebar.personal_agents")}</Button>
          {dirPlacements.showSearch && (
            <span data-ui-placement={AGENTS_DIR_SEARCH} className="inline-flex shrink-0 items-center">
              {/* projected core/agents.directory-search action */}
              <IconButton icon="search" label={t("sidebar.search_sessions")} onClick={() => openPalette("jump")} />
            </span>
          )}
          <AgentsAdd header onNewAgent={onNewAgent} />
        </>} />
      </header>
      <div className="relative flex min-h-0 flex-1 flex-col">
        <div ref={scroller} data-row-scroller className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
          {Directory && <Directory route={route} onNewAgent={onNewAgent} fullSessions={full.sessions} hiddenControl={<HiddenAgentSessions />} />}
        </div>
      </div>
    </div>
  );
}
