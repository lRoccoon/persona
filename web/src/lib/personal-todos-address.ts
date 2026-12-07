// Personal To-dos' address (#24893), known to the app with or without its module: the sidebar lights its row and the
// split shows its progress there while the module is not up (lib/todos-split.ts). No other import, so the sidebar's
// pure row rules (lib/persona-nav.ts) can use it.
import type { Route } from "./router";

/** The Personal To-dos module's page key and address (its nav item, modules/personal-todos/module.ts). */
export const PERSONAL_TODOS_PAGE = "personal-todos";

const ADDRESS = new RegExp(`^/${PERSONAL_TODOS_PAGE}(?:[/?#]|$)`);

/** Whether `route` is Personal To-dos' address: the module's page, or (the module not up, so the router does not know
 *  it) the address itself. */
export function isPersonalTodosAddress(route: Route): boolean {
  if (route.name === "module") return route.module === PERSONAL_TODOS_PAGE;
  return route.name === "not-found" && ADDRESS.test(route.path);
}
