// @vitest-environment jsdom
// Plan and Today load on their first render. A delayed or rejected chunk stays in the card's slot, and Retry must not
// reset the stateful wrapper or replace the conversation around it.
import { act, Component, type ComponentType, type Dispatch, type ReactNode, type SetStateAction } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { FeedItem, TaskPlan, TaskWorkspace, TodayBody } from "../../lib/feed";
import { lazyPage } from "../../lib/lazy-page";

const reported = vi.hoisted(() => vi.fn());
vi.mock("../../lib/error-hook", async (original) => ({
  ...(await original<typeof import("../../lib/error-hook")>()),
  reportBoundary: reported,
}));

const chunks = vi.hoisted(() => {
  type Module = Record<string, unknown>;
  const deferred = () => {
    const make = () => {
      let resolve!: (module: Module) => void;
      let reject!: (error: unknown) => void;
      const promise = new Promise<Module>((yes, no) => { resolve = yes; reject = no; });
      return { promise, resolve, reject };
    };
    let current = make();
    return {
      requests: 0,
      renderError: null as Error | null,
      get promise() { return current.promise; },
      resolve(module: Module) { current.resolve(module); },
      reject(error: unknown) { current.reject(error); },
      reset() { current = make(); },
    };
  };
  return { plan: deferred(), today: deferred() };
});

vi.mock("./AssistantPlanCard", () => {
  chunks.plan.requests++;
  return chunks.plan.promise;
});
vi.mock("./TodayCard", () => {
  chunks.today.requests++;
  return chunks.today.promise;
});

const { AssistantCardBoundary, FeedLineView, PlanCard } = await import("./Tasks");

type PlanViewProps = {
  remember: boolean;
  scheduleGrant: boolean;
  editing: boolean;
  ultraChoice: Record<number, boolean>;
  workspaceChoice: Record<number, TaskWorkspace>;
  setRemember: Dispatch<SetStateAction<boolean>>;
  setScheduleGrant: Dispatch<SetStateAction<boolean>>;
  setEditing: Dispatch<SetStateAction<boolean>>;
  setUltraChoice: Dispatch<SetStateAction<Record<number, boolean>>>;
  setWorkspaceChoice: Dispatch<SetStateAction<Record<number, TaskWorkspace>>>;
  rule?: ReactNode;
};
type TodayViewProps = {
  body: TodayBody;
  waitingAsks: string[];
};

function PlanView(props: PlanViewProps) {
  if (chunks.plan.renderError) throw chunks.plan.renderError;
  const state = {
    remember: props.remember,
    scheduleGrant: props.scheduleGrant,
    editing: props.editing,
    ultraChoice: props.ultraChoice,
    workspaceChoice: props.workspaceChoice,
  };
  return <div data-plan-view>
    <span data-plan-state>{JSON.stringify(state)}</span>
    <button type="button" data-plan-set onClick={() => {
      props.setRemember(true);
      props.setScheduleGrant(true);
      props.setEditing(true);
      props.setUltraChoice({ 0: true });
      props.setWorkspaceChoice({ 0: "none" });
    }}>Set every choice</button>
  </div>;
}

function TodayView({ body, waitingAsks }: TodayViewProps) {
  if (chunks.today.renderError) throw chunks.today.renderError;
  return <div data-today-view>
    <span data-today-date>{body.date}</span>
    <span data-today-asks>{waitingAsks.length}</span>
  </div>;
}

/** Stands for the route boundary: if a card error reaches it, the whole conversation disappears. */
class Page extends Component<{ children: ReactNode }, { error: unknown }> {
  state = { error: null as unknown };
  static getDerivedStateFromError(error: unknown) { return { error }; }
  render() {
    return this.state.error ? <p data-page-error /> : this.props.children;
  }
}

const plan: TaskPlan = {
  id: "p1",
  conversation: "c1",
  state: "open",
  tasks: [{ title: "Write tests", prompt: "Test", machine: "m1", cwd: "/work" }],
};
const todayItem = (date: string): FeedItem => ({
  id: "today-1",
  conversation: "c1",
  at: "2026-12-01T00:00:00Z",
  kind: "today",
  body: { date, working: 1 },
});
const allPlanChoices = JSON.stringify({
  remember: true,
  scheduleGrant: true,
  editing: true,
  ultraChoice: { 0: true },
  workspaceChoice: { 0: "none" },
});

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const draw = async (card: ReactNode) => {
  await act(async () => {
    root.render(<Page>{card}<p data-sibling>Another card</p></Page>);
    await Promise.resolve();
  });
};
const retry = async () => {
  await act(async () => {
    [...host.querySelectorAll("button")].find((button) => button.textContent === "重试")!.click();
    await Promise.resolve();
  });
};

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.spyOn(console, "error").mockImplementation(() => {});
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reported.mockClear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  sessionStorage.clear();
});

it("reloads once when a stale card chunk keeps failing after Retry", async () => {
  const reload = vi.fn();
  vi.stubGlobal("location", { reload });
  const failure = () => new TypeError("Failed to fetch dynamically imported module");
  const load = vi.fn<() => Promise<ComponentType>>().mockRejectedValue(failure());
  const Loaded = lazyPage(load);
  await draw(<AssistantCardBoundary kind="plan"><Loaded /></AssistantCardBoundary>);
  await flush();
  expect(host.querySelector('[role="alert"]')).not.toBeNull();
  expect(reload).toHaveBeenCalledTimes(0);
  expect(load).toHaveBeenCalledTimes(1);

  await retry();
  await flush();
  expect(load).toHaveBeenCalledTimes(2);
  expect(reload).toHaveBeenCalledTimes(1);
  expect(host.querySelector("[data-page-error]")).toBeNull();
  expect(host.querySelector("[data-sibling]")).not.toBeNull();

  // The reload is stubbed: another rejection in the same tab must not start a reload loop.
  await retry();
  await flush();
  expect(load).toHaveBeenCalledTimes(3);
  expect(reload).toHaveBeenCalledTimes(1);
  expect(host.querySelector('[role="alert"]')).not.toBeNull();
});

it("keeps a rejected Plan chunk local, retries it, and preserves every choice", async () => {
  expect(chunks.plan.requests).toBe(0);
  await draw(<PlanCard plan={plan} />);
  expect(chunks.plan.requests).toBe(1);
  expect(host.querySelector("[data-plan-view]")).toBeNull();
  expect(host.textContent).toBe("Another card");

  const error = new TypeError("Failed to fetch dynamically imported module");
  chunks.plan.reject(error);
  await flush();
  expect(host.querySelector("[data-page-error]")).toBeNull();
  expect(host.querySelector("[data-sibling]")).not.toBeNull();
  expect(host.querySelector('[role="alert"]')).not.toBeNull();
  expect(reported).toHaveBeenCalledWith(expect.anything(), "assistant_plan_card", expect.anything(), expect.anything());

  chunks.plan.reset();
  await retry();
  expect(chunks.plan.requests).toBe(2);
  expect(host.querySelector("[data-plan-view]")).toBeNull();
  chunks.plan.resolve({ PlanCardView: PlanView });
  await flush();
  expect(host.querySelector('[role="alert"]')).toBeNull();
  act(() => host.querySelector<HTMLButtonElement>("[data-plan-set]")!.click());
  expect(host.querySelector("[data-plan-state]")?.textContent).toBe(allPlanChoices);

  chunks.plan.renderError = new Error("force a card-local retry");
  await draw(<PlanCard plan={{ ...plan }} />);
  expect(host.querySelector("[data-page-error]")).toBeNull();
  expect(host.querySelector("[data-sibling]")).not.toBeNull();
  chunks.plan.renderError = null;
  await retry();
  expect(host.querySelector("[data-plan-state]")?.textContent).toBe(allPlanChoices);
  expect(chunks.plan.requests).toBe(2);
});

// The Today card no longer owns a board ("N in progress" opens the In progress tray, S16): what stays is the chunk's retry.
it("keeps a rejected Today chunk local and retries it", async () => {
  expect(chunks.today.requests).toBe(0);
  await draw(<FeedLineView item={todayItem("2026-12-01")} />);
  expect(chunks.today.requests).toBe(1);
  expect(host.querySelector("[data-today-view]")).toBeNull();
  expect(host.textContent).toBe("Another card");

  chunks.today.reject(new TypeError("Failed to fetch dynamically imported module"));
  await flush();
  expect(host.querySelector("[data-page-error]")).toBeNull();
  expect(host.querySelector("[data-sibling]")).not.toBeNull();
  expect(host.querySelector('[role="alert"]')).not.toBeNull();

  chunks.today.reset();
  await retry();
  expect(chunks.today.requests).toBe(2);
  chunks.today.resolve({ TodayCardView: TodayView });
  await flush();
  expect(host.querySelector("[data-today-date]")?.textContent).toBe("2026-12-01");

  chunks.today.renderError = new Error("force a card-local retry");
  await draw(<FeedLineView item={todayItem("2026-12-02")} />);
  expect(host.querySelector("[data-page-error]")).toBeNull();
  chunks.today.renderError = null;
  await retry();
  expect(host.querySelector("[data-today-date]")?.textContent).toBe("2026-12-02");
  expect(chunks.today.requests).toBe(2);
});
