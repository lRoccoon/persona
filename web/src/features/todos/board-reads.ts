import type { TodoBoardProjection, TodoBoardRead } from "../../lib/todo-board-wire";
import { api, credentialOwner } from "../../lib/api";
import { shownManager, stampedHeaders } from "../../lib/manager-choice";
import { applyScopedTodoBoard, getState } from "../../lib/store";
import { TODO_LIST_CLOSED_LIMIT } from "../../lib/todos";

export { applyTodoCountDelta } from "./board-local";

let requested: { manager: string; source: TodoBoardProjection } | undefined;

/** The merged list contains all managers' totals. The shown assistant's counts need its own projection. */
export async function refreshScopedTodoBoard(manager: string, source: TodoBoardProjection) {
  if (getState().boardsByManager || getState().todoBoard !== source) return;
  if (requested?.manager === manager && requested.source === source) return;
  const request = requested = { manager, source };
  const owner = credentialOwner();
  try {
    const answer = await api<TodoBoardRead>("/todos", {
      query: { closed_limit: TODO_LIST_CLOSED_LIMIT, fields: "list" }, headers: stampedHeaders(manager),
    });
    if (requested !== request) return;
    if (getState().todoBoard === source && shownManager() === manager && credentialOwner() === owner) {
      applyScopedTodoBoard({ manager, board: answer.board ?? null, countRevision: answer.count_revision }, source);
      return;
    }
  } catch {
    // Keep the previous projection for this assistant on a transient failure.
  }
  if (requested === request) requested = undefined;
}
