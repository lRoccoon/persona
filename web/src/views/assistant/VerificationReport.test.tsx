// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { Todo } from "../../lib/todos";
import { VerificationReport } from "./VerificationReport";
vi.mock("../../features/todos/todo-actions", () => ({ useTodoCompletion: () => vi.fn() }));
vi.mock("../TodoAsk", () => ({ TodoAskPanel: ({ todo }: { todo: Todo }) => todo.ask ? <button data-testid="accept-round">Accept round</button> : null }));
vi.mock("./ReviewChecklist", () => ({ ReviewChecklist: () => <section data-testid="criteria">Report opens</section> }));
const todo: Todo = { id: "review-example", title: "Report", created_at: "", updated_at: "" };
function render(value: Todo, allowDirectCompletion = false) {
  const host = new DOMParser().parseFromString(renderToStaticMarkup(<VerificationReport todo={value} lookup={() => undefined} allowDirectCompletion={allowDirectCompletion} />), "text/html");
  return host;
}
describe("verification report action placement", () => {
  it("keeps the report criteria read-only", () => {
    expect(render(todo).querySelector('[data-testid="criteria"]')).not.toBeNull();
  });
  it("keeps exactly one acceptance panel after the read-only criteria", () => {
    const doc = render({ ...todo, ask: { verdict: "Verify", asked_at: "2026-12-02T00:00:00Z" } }, true);
    const action = doc.querySelector('[data-testid="accept-round"]')!;
    expect(doc.querySelectorAll('[data-testid="accept-round"]')).toHaveLength(1);
    expect(doc.querySelector('[data-testid="criteria"]')!.compareDocumentPosition(action) & 4).toBeTruthy();
    expect(doc.querySelector('[data-testid="verification-complete"]')).toBeNull();
  });
  it("preserves upstream direct completion only when explicitly enabled without an open ask", () => {
    expect(render(todo).querySelector('[data-testid="verification-complete"]')).toBeNull();
    expect(render(todo, true).querySelectorAll('[data-testid="verification-complete"]')).toHaveLength(1);
  });
  it("never adds direct completion to a completed task or concern", () => {
    expect(render({ ...todo, done_at: "2026-12-02T00:00:00Z" }, true).querySelector('[data-testid="verification-complete"]')).toBeNull();
    expect(render({ ...todo, kind: "concern" }, true).querySelector('[data-testid="verification-complete"]')).toBeNull();
  });
});
