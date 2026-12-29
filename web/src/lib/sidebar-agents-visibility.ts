import { useMemo, useSyncExternalStore } from "react";
import { hasActiveDimensionFilters, useAgentListFilters } from "./agent-list-filters";
import { useAgentsSnapshot } from "./agents-snapshot";
import { useActivePlacementDrag } from "./conversation-placement";
import { useAgentsSidebar } from "./looks";
import { runtimeAgents } from "./runtime-list";
import { useAgentSessions } from "./sessions";
import { isSidebarAgent } from "./sidebar-agent";
import { useStore } from "./store";
import type { ProjectedSidebarAgents } from "../views/sidebar-placements";

const K = "sidebar.agents.always_show";
const L = new Set<() => void>();
const sub = (l: () => void) => {
  L.add(l);
  const w = typeof window === "undefined" ? null : window;
  w?.addEventListener("storage", l);
  return () => { L.delete(l); w?.removeEventListener("storage", l); };
};
export const getAlwaysShowSidebarAgents = (): boolean => { try { return localStorage.getItem(K) === "1"; } catch { return false; } };
export function setAlwaysShowSidebarAgents(on: boolean): void {
  try { on ? localStorage.setItem(K, "1") : localStorage.removeItem(K); } catch {}
  L.forEach((l) => l());
}
export const useAlwaysShowSidebarAgents = () => useSyncExternalStore(sub, getAlwaysShowSidebarAgents, () => false);

export function useEffectiveSidebarAgentsPlacement(p: ProjectedSidebarAgents, gateAdd = false): ProjectedSidebarAgents {
  const always = useAlwaysShowSidebarAgents();
  const agentsOnly = useAgentsSidebar();
  const filters = useAgentListFilters();
  const drag = useActivePlacementDrag();
  const sessions = useAgentSessions();
  const snap = useAgentsSnapshot();
  const paged = useSyncExternalStore(runtimeAgents.subscribe, runtimeAgents.getSnapshot, runtimeAgents.getSnapshot);
  const busy = useStore((s) =>
    !s.loaded ||
    (s.features.includes("sessions_list") && s.features.includes("sessions_agents_only") && (!paged.loaded || paged.loading) && !paged.error) ||
    Object.values(s.launches).some((l) => l.phase !== "ready") ||
    Boolean(s.pins?.sessions.length || s.sessionCounts?.total) ||
    s.agentSummaries.some(isSidebarAgent) ||
    s.interactions.some((ix) => !ix.mirror_of && Boolean(ix.session_id)),
  );
  const shown = p.showSection && (
    busy || Boolean(p.explicitPinned) || always || agentsOnly ||
    sessions.some(isSidebarAgent) || paged.error !== null || Boolean(paged.total) || paged.rows.some(isSidebarAgent) ||
    Boolean(snap?.sessions.some(isSidebarAgent)) || hasActiveDimensionFilters(filters) || drag?.from === "chats"
  );
  return useMemo(() => (shown === p.showSection ? p : { ...p, showSection: shown, ...(gateAdd ? { showAdd: false } : {}) }), [p, shown, gateAdd]);
}
