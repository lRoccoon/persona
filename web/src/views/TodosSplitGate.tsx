// To-dos split into Personal To-dos and Tasks (#24893, lib/todos-split.ts). A To-dos address opens the matching page in
// its place, replacing the address so Back does not come back to it; with the split off, To-dos. Personal To-dos'
// address while its module is not up shows how far it is (PersonalTodosStarting) rather than nothing.
import { useEffect, type ReactNode } from "react";
import { navigate, type Route } from "../lib/router";
import { getState } from "../lib/store";
import { isPersonalTodosAddress, todosSplitTarget, usePersonalTodosReady, useTodosSplit } from "../lib/todos-split";
import { lazyPage } from "../lib/lazy-page";

const PersonalTodosStarting = lazyPage(() => import("./PersonalTodosStarting").then((m) => m.PersonalTodosStarting), { listed: false });

export function TodosSplitGate({ route, children }: { route: Extract<Route, { name: "todos" }>; children: ReactNode }) {
  const split = useTodosSplit();
  const ready = usePersonalTodosReady();
  const { id, view, manager } = route;
  useEffect(() => {
    if (!split) return;
    const asked = new AbortController();
    const known = (todo: string) => getState().todos.find((t) => t.id === todo);
    todosSplitTarget({ name: "todos", id, view, manager }, ready, asked.signal, known).then(
      (to) => asked.signal.aborted || navigate(to, true),
      () => {},
    );
    return () => asked.abort();
  }, [split, ready, id, view, manager]);
  return split ? null : children;
}

/** Personal To-dos' address with the split on and its module not up: the module's progress; otherwise `children`. */
export function PersonalTodosGate({ route, onToggleSidebar, children }: { route: Route; onToggleSidebar?: () => void; children: ReactNode }) {
  const split = useTodosSplit();
  const ready = usePersonalTodosReady();
  if (split && !ready && isPersonalTodosAddress(route)) return <PersonalTodosStarting onToggleSidebar={onToggleSidebar} />;
  return children;
}
