// @vitest-environment jsdom
// The Resources page's load overview (#29570): the computers side by side in the hub's placement order with its
// figures, the hub's placement suggestions as they are, and a hub without the route (rows from the page's samples, no
// suggestions).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { Machine, MachineMetrics } from "../../lib/types";

const hub = vi.hoisted(() => ({
  answer: null as unknown,
  status: 200,
  features: [] as string[],
  liveRate: null as unknown,
  livePaths: [] as string[],
}));
vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (path: string) => {
      if (path.startsWith("/machines/live-rate")) {
        hub.livePaths.push(path);
        return hub.liveRate ? Promise.resolve(hub.liveRate) : Promise.reject(new real.ApiError(404, "not found", {}));
      }
      return hub.status === 200 ? Promise.resolve(hub.answer) : Promise.reject(new real.ApiError(hub.status, "not found", {}));
    },
  };
});
vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return { ...real, useStore: <T,>(select: (s: { features: string[] }) => T): T => select({ features: hub.features }) };
});
import { FleetOverview } from "./FleetOverview";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const GB = 2 ** 30;
let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  hub.status = 200;
  hub.answer = null;
  hub.features = [];
  hub.liveRate = null;
  hub.livePaths = [];
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const machine = (id: string, name: string, online = true): Machine => ({ id, name, online, system: { cores: 8, memory: 16 * GB } }) as Machine;
const resource = (id: string, name: string, cpu: number | null, free: number, agents: number, online = true) => ({
  id, name, state: online ? "online" : "offline", online, cores: 8, cpu_busy_percent: cpu, load_1m: cpu === null ? null : (cpu / 100) * 8,
  memory_available_bytes: free * GB, memory_total_bytes: 16 * GB, working_agents: online ? agents : null, is_hub: id === "a",
});
const machines = [machine("a", "Server"), machine("b", "Studio"), machine("c", "Lab", false)];

async function show(onMachine: (id: string) => void = () => {}, metrics: MachineMetrics[] | null = null) {
  await act(async () => root.render(<FleetOverview machines={machines} metrics={metrics} onMachine={onMachine} />));
  await act(async () => {});
}

describe("the load overview", () => {
  it("keeps stale reports and pending reads separate from a disconnect", async () => {
    hub.answer = { machines: [
      { ...resource("a", "First", null, 0, 0, false), state: "unresponsive" },
      { ...resource("b", "Second", null, 0, 0, false), state: "pending" },
      resource("c", "Third", null, 0, 0, false),
    ] };
    await show();
    const rows = [...host.querySelectorAll<HTMLElement>("[data-fleet-row]")];
    expect(rows.map((r) => r.dataset.offline)).toEqual([undefined, undefined, "true"]);
    expect(host.querySelector('[data-state="unresponsive"] .fl-offline')?.textContent).toBe(t("node-health.timeout_title"));
    expect(new Set(rows.map((r) => r.querySelector(".fl-offline")?.textContent)).size).toBe(3);
  });

  it("shows a read failure without inventing a disconnect", async () => {
    hub.status = 504;
    await show();
    expect(host.querySelector("[data-fleet-rows] [role=status]")?.textContent).toBeTruthy();
    expect(host.querySelector("[data-fleet-row=a][data-offline]")).toBeNull();
  });

  it("does not let stale metrics disconnect a connected computer", async () => {
    hub.status = 404;
    await show(undefined, [{ machine_id: "a", online: false, points: [] }]);
    expect(host.querySelector("[data-fleet-row=a]")?.getAttribute("data-state")).toBe("unresponsive");
    expect(host.querySelector("[data-fleet-row=a][data-offline]")).toBeNull();
  });

  it("lists the computers in the hub's placement order with its figures, shaded by the cards' levels", async () => {
    hub.answer = {
      machines: [resource("a", "Server", 96, 1, 2), resource("b", "Studio", 20, 12, 5), resource("c", "Lab", null, 0, 0, false), resource("x", "Elsewhere", 5, 14, 0)],
      recommendations: [
        { machine_id: "x", name: "Elsewhere", eligible: true, rank: 1, summary: "another assistant's" },
        { machine_id: "b", name: "Studio", eligible: true, rank: 2, summary: "12 GB free, load 0.2 per core, 5 working" },
        { machine_id: "a", name: "Server", eligible: false, summary: "busy", exclusions: [{ key: "load_per_core", reason: "Load too high" }, { key: "min_memory", reason: "1 GB free" }] },
        { machine_id: "c", name: "Lab", eligible: false, summary: "offline", exclusions: [{ key: "offline", reason: "Offline" }] },
      ],
    };
    const opened: string[] = [];
    await show((id) => opened.push(id));
    const rows = [...host.querySelectorAll<HTMLElement>("[data-fleet-row]")];
    // the hub's order, this page's computers only (another assistant's is not drawn)
    expect(rows.map((r) => r.dataset.fleetRow)).toEqual(["b", "a", "c"]);
    expect(rows[0].textContent).toContain("20%");
    expect(rows[1].textContent).toContain("96%");
    expect(rows[1].querySelector(".fl-cpu .fl-value")?.getAttribute("style")).toContain("var(--red)"); // ≥ 90 %
    expect(rows[1].textContent).toContain("94%"); // memory: 15 of 16 GB used
    expect(rows[2].dataset.offline).toBe("true");
    act(() => rows[0].click());
    expect(opened).toEqual(["b"]);
  });

  it("shows where to put new work first, the others that would do, and why not the rest, in the hub's words", async () => {
    hub.answer = {
      machines: [resource("a", "Server", 96, 1, 2), resource("b", "Studio", 20, 12, 5), resource("c", "Lab", null, 0, 0, false)],
      recommendations: [
        { machine_id: "b", name: "Studio", eligible: true, rank: 1, summary: "12 GB free, load 0.2 per core, 5 working" },
        { machine_id: "a", name: "Server", eligible: false, summary: "busy", exclusions: [{ key: "load_per_core", reason: "Load too high" }, { key: "min_memory", reason: "1 GB free" }] },
        { machine_id: "c", name: "Lab", eligible: false, summary: "offline", exclusions: [{ key: "offline", reason: "Offline" }] },
      ],
    };
    await show();
    const box = host.querySelector("[data-fleet-suggest]")!;
    expect(box.querySelector("[data-fleet-first]")?.getAttribute("data-fleet-first")).toBe("b");
    expect(box.querySelector("[data-fleet-first]")?.textContent).toContain("12 GB free, load 0.2 per core, 5 working");
    expect([...box.querySelectorAll("[data-fleet-not]")].map((e) => e.getAttribute("data-fleet-not"))).toEqual(["a", "c"]);
    expect([...box.querySelectorAll("[data-fleet-not=a] li")].map((e) => e.textContent)).toEqual(["Load too high", "1 GB free"]);
    // no computer can take work: said so instead of a first place
    act(() => root.unmount());
    root = createRoot(host);
    hub.answer = { machines: [], recommendations: [{ machine_id: "a", name: "Server", eligible: false, summary: "busy", exclusions: [{ key: "x", reason: "Load too high" }] }] };
    await show();
    expect(host.querySelector("[data-fleet-none]")).not.toBeNull();
  });

  it("draws the rows from the page's samples and no suggestions on a hub without the route", async () => {
    hub.status = 404;
    const metric = (id: string, cpu: number): MachineMetrics => ({ machine_id: id, online: true, points: [], latest: { t: 1, cpu, mem_used: 8 * GB, mem_total: 16 * GB, load: 4 } });
    await show(undefined, [metric("a", 40), metric("b", 10)]);
    expect([...host.querySelectorAll<HTMLElement>("[data-fleet-row]")].map((r) => r.dataset.fleetRow)).toEqual(["a", "b", "c"]);
    expect(host.querySelector("[data-fleet-row=a]")?.textContent).toContain("40%");
    expect(host.querySelector("[data-fleet-suggest]")).toBeNull();
    expect(host.querySelector("[data-fleet-live-rate]")).toBeNull();
    expect(hub.livePaths).toEqual([]);
  });

  it("shows live TPS/RPM columns, handles unsupported nodes, and renders the 5s live throughput chart with window and metric switches", async () => {
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(640);
    hub.features = ["machines_live_rate"];
    hub.answer = {
      machines: [resource("a", "Server", 35, 10, 2), resource("b", "Studio", 15, 12, 0), resource("c", "Lab", null, 0, 0, false)],
      recommendations: [
        { machine_id: "a", name: "Server", eligible: true, rank: 1, summary: "ready" },
        { machine_id: "b", name: "Studio", eligible: true, rank: 2, summary: "ready" },
      ],
    };
    hub.liveRate = {
      window_seconds: 180,
      bucket_seconds: 5,
      series_started_at: 1_788_480_000,
      series_ended_at: 1_788_480_180,
      generated_at: 1_788_480_182,
      state: "live",
      basis: "output",
      latest_tps: 120.4,
      avg_tps: 45.2,
      tpm: 2712,
      latest_rpm: 14,
      avg_rpm: 6.5,
      active_sessions: 3,
      points: [0, 50, 120.4],
      rpm_points: [0, 12, 36],
      sessions: [0, 1, 3],
      machines: [
        {
          machine: "a", name: "Server", online: true, supported: true, state: "live",
          latest_tps: 120.4, avg_tps: 45.2, tpm: 2712, latest_rpm: 14, avg_rpm: 6.5, active_sessions: 3, output: 8136, requests: 20,
        },
        {
          machine: "b", name: "Studio", online: true, supported: false, state: "idle",
          latest_tps: 0, avg_tps: 0, tpm: 0, latest_rpm: 0, avg_rpm: 0, active_sessions: 0, output: 0, requests: 0,
        },
        {
          machine: "c", name: "Lab", online: false, supported: false, state: "idle",
          latest_tps: 0, avg_tps: 0, tpm: 0, latest_rpm: 0, avg_rpm: 0, active_sessions: 0, output: 0, requests: 0,
        },
      ],
      models: [{ name: "claude-opus-4-6", output: 8136, requests: 20, tps: 45.2, rpm: 6.5 }],
      launchers: [{ name: "claude", output: 8136, requests: 20, tps: 45.2, rpm: 6.5 }],
    };
    const opened: string[] = [];
    await show((id) => opened.push(id));

    // Table shows live TPS/RPM for supported node "a", and "—" for unsupported node "b"
    expect(host.querySelector('[data-fleet-tps="a"]')?.textContent).toContain("120");
    expect(host.querySelector('[data-fleet-rpm="a"]')?.textContent).toContain("14");
    expect(host.querySelector('[data-fleet-tps="b"]')?.textContent).toContain("—");

    // 5s live throughput card renders with TPS headline, breakdowns and basis caption
    const card = host.querySelector<HTMLElement>("[data-fleet-live-rate]")!;
    expect(card).not.toBeNull();
    expect(card.querySelector("[data-live-primary]")?.textContent).toContain("120 tok/s");
    expect(card.querySelector('[data-live-model-row="claude-opus-4-6"]')).not.toBeNull();
    expect(card.querySelector("[data-live-basis-note]")?.textContent).toContain("429");

    // Switch metric to RPM
    await act(async () => card.querySelector<HTMLButtonElement>('[data-live-metric="rpm"]')!.click());
    expect(card.querySelector("[data-live-primary]")?.textContent).toContain("14");

    // Switch window to 10m and 30m
    await act(async () => card.querySelector<HTMLButtonElement>('[data-live-window="10m"]')!.click());
    await act(async () => {});
    expect(hub.livePaths).toContain("/machines/live-rate?window=10m");

    await act(async () => card.querySelector<HTMLButtonElement>('[data-live-window="30m"]')!.click());
    await act(async () => {});
    expect(hub.livePaths).toContain("/machines/live-rate?window=30m");

    // Clicking a computer breakdown row opens that computer
    act(() => card.querySelector<HTMLButtonElement>('[data-live-machine-row="a"]')!.click());
    expect(opened).toEqual(["a"]);
    // Legacy payload without total_tokens_supported hides the TPM tab cleanly.
    expect(card.querySelector('[data-live-metric="tpm"]')).toBeNull();
    vi.restoreAllMocks();
  });

  it("renders the rolling 60s TPM tab with dual curves, non-cache-only Y-axis zoom, hover/keyboard readout, and nested splits", async () => {
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(640);
    hub.features = ["machines_live_rate"];
    hub.answer = {
      machines: [resource("a", "Server", 35, 10, 2), resource("b", "Studio", 15, 12, 1), resource("c", "Lab", null, 0, 0, false)],
      recommendations: [
        { machine_id: "a", name: "Server", eligible: true, rank: 1, summary: "ready" },
        { machine_id: "b", name: "Studio", eligible: true, rank: 2, summary: "ready" },
      ],
    };
    hub.liveRate = {
      window_seconds: 180,
      bucket_seconds: 5,
      series_started_at: 1_788_480_000,
      series_ended_at: 1_788_480_015,
      generated_at: 1_788_480_016,
      state: "live",
      basis: "output",
      total_tokens_supported: true,
      latest_tps: 120,
      avg_tps: 60,
      tpm: 3600,
      latest_total_tpm: 4_140_000,
      avg_total_tpm: 2_500_000,
      latest_non_cache_tpm: 218_000,
      avg_non_cache_tpm: 140_000,
      latest_cache_hit_rate: 0.95,
      latest_rpm: 14,
      avg_rpm: 6.5,
      active_sessions: 3,
      points: [10, 50, 120],
      rpm_points: [12, 24, 36],
      total_tpm_points: [1_000_000, 2_400_000, 4_140_000],
      non_cache_tpm_points: [80_000, 160_000, 218_000],
      cache_hit_points: [0.92, 0.93, 0.95],
      sessions: [1, 2, 3],
      machines: [
        {
          machine: "a", name: "Server", online: true, supported: true, total_tokens_supported: true, state: "live",
          latest_tps: 120, avg_tps: 60, tpm: 3600,
          latest_total_tpm: 4_140_000, avg_total_tpm: 2_500_000,
          latest_non_cache_tpm: 218_000, avg_non_cache_tpm: 140_000,
          latest_rpm: 14, avg_rpm: 6.5, active_sessions: 3,
          output: 8136, total_tokens: 7_500_000, non_cache_tokens: 420_000, requests: 20,
        },
        {
          machine: "b", name: "Studio", online: true, supported: true, total_tokens_supported: false, state: "idle",
          latest_tps: 0, avg_tps: 0, tpm: 0, latest_rpm: 0, avg_rpm: 0, active_sessions: 0, output: 0, requests: 0,
        },
      ],
      models: [
        {
          name: "claude-opus-4-6", output: 8136, total_tokens_supported: true, total_tokens: 7_500_000, non_cache_tokens: 420_000,
          requests: 20, tps: 60, rpm: 6.5, total_tpm: 2_500_000, non_cache_tpm: 140_000,
        },
        {
          name: "legacy-only-model", output: 500, total_tokens_supported: false,
          requests: 2, tps: 2.8, rpm: 0.7,
        },
      ],
      launchers: [
        {
          name: "claude", output: 8136, total_tokens_supported: true, total_tokens: 7_500_000, non_cache_tokens: 420_000,
          requests: 20, tps: 60, rpm: 6.5, total_tpm: 2_500_000, non_cache_tpm: 140_000,
        },
      ],
    };
    await show();
    const card = host.querySelector<HTMLElement>("[data-fleet-live-rate]")!;
    const tpmBtn = card.querySelector<HTMLButtonElement>('[data-live-metric="tpm"]')!;
    expect(tpmBtn).not.toBeNull();

    // Switch to TPM tab
    await act(async () => tpmBtn.click());
    expect(card.querySelector("[data-live-primary]")?.textContent).toContain("4.14M");
    expect(card.querySelector("[data-live-non-cache]")?.textContent).toContain("218K");
    expect(card.querySelector("[data-live-cache-hit]")?.textContent).toContain("95%");
    expect(card.querySelector('[data-live-series="total-tpm"]')).not.toBeNull();
    expect(card.querySelector('[data-live-series="non-cache-tpm"]')).not.toBeNull();
    expect(card.querySelector("[data-live-basis-note]")?.textContent).toContain("60");

    // Nested splits show total/non-cache for upgraded node "a" and "—" for legacy node "b" & legacy-only model
    expect(card.querySelector('[data-live-machine-row="a"] [data-live-nested-bar]')).not.toBeNull();
    expect(card.querySelector('[data-live-machine-row="a"]')?.textContent).toContain("4.14M");
    expect(card.querySelector('[data-live-machine-row="a"]')?.textContent).toContain("218K");
    expect(card.querySelector('[data-live-machine-row="b"] .fl-split-val')?.textContent).toBe("—");
    expect(card.querySelector('[data-live-model-row="claude-opus-4-6"] [data-live-nested-bar]')).not.toBeNull();
    expect(card.querySelector('[data-live-model-row="legacy-only-model"] .fl-split-val')?.textContent).toBe("—");
    expect(card.querySelector<HTMLElement>('[data-live-model-row="legacy-only-model"] .fl-split-bar-total')?.style.width).toBe("0%");

    // Keyboard navigation updates readout to hovered bucket and renders dual dots
    const svg = card.querySelector<SVGSVGElement>(".fl-live-svg")!;
    await act(async () => {
      svg.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }));
    });
    expect(card.querySelector('[data-live-dot="total"]')).not.toBeNull();
    expect(card.querySelector('[data-live-dot="non-cache"]')).not.toBeNull();
    expect(card.querySelector("[data-live-primary]")?.textContent).toContain("2.4M");
    expect(card.querySelector("[data-live-non-cache]")?.textContent).toContain("160K");
    expect(card.querySelector("[data-live-cache-hit]")?.textContent).toContain("93%");
    expect(card.querySelector("[data-live-sessions]")?.textContent).toContain("2");

    // Toggle "Non-cache only": hides total series and rescales Y-axis to non-cache range
    const axisBefore = [...card.querySelectorAll(".fl-axis-text")].map((el) => el.textContent).join(" ");
    expect(axisBefore).toContain("M");
    await act(async () => card.querySelector<HTMLButtonElement>("[data-live-non-cache-only]")!.click());
    expect(card.querySelector('[data-live-series="total-tpm"]')).toBeNull();
    expect(card.querySelector('[data-live-series="non-cache-tpm"]')).not.toBeNull();
    expect(card.querySelector('[data-live-dot="total"]')).toBeNull();
    expect(card.querySelector('[data-live-dot="non-cache"]')).not.toBeNull();
    const axisAfter = [...card.querySelectorAll(".fl-axis-text")].map((el) => el.textContent).join(" ");
    expect(axisAfter).not.toContain("M");
    expect(axisAfter).toContain("K");

    // Escape clears hover
    await act(async () => {
      svg.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(card.querySelector("[data-live-crosshair]")).toBeNull();
    expect(card.querySelector("[data-live-primary]")?.textContent).toContain("4.14M");

    // A machine that has zero trailing-60s TPM despite positive window avg renders 0% bar matching "0 / 0"
    const quietLiveRate = {
      ...(hub.liveRate as Record<string, unknown>),
      machines: [
        {
          machine: "a", name: "Server", online: true, supported: true, total_tokens_supported: true, state: "idle",
          latest_tps: 0, avg_tps: 60, tpm: 3600,
          latest_total_tpm: 0, avg_total_tpm: 2_500_000,
          latest_non_cache_tpm: 0, avg_non_cache_tpm: 140_000,
          latest_rpm: 0, avg_rpm: 6.5, active_sessions: 0,
          output: 8136, total_tokens: 7_500_000, non_cache_tokens: 420_000, requests: 20,
        },
      ],
    };
    hub.liveRate = quietLiveRate;
    await act(async () => card.querySelector<HTMLButtonElement>('[data-live-window="10m"]')!.click());
    await act(async () => {});
    expect(card.querySelector<HTMLElement>('[data-live-machine-row="a"] .fl-split-bar-total')?.style.width).toBe("0%");
    expect(card.querySelector('[data-live-machine-row="a"] .fl-split-val')?.textContent).toBe("0/0");

    vi.restoreAllMocks();
  });
});
