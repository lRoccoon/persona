// @vitest-environment jsdom
// The Resources page's gateway quotas (#29464): the hub's one list drawn as the launcher page draws a quota, a
// launcher that could not be read saying why, and nothing from a hub without the route.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({ answer: null as unknown, status: 200, calls: [] as string[] }));
vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (path: string) => {
      hub.calls.push(path);
      if (hub.status !== 200) return Promise.reject(new real.ApiError(hub.status, "not found", {}));
      return Promise.resolve(hub.answer);
    },
  };
});
import { GatewayQuotas } from "./GatewayQuotas";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  hub.answer = null;
  hub.status = 200;
  hub.calls = [];
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function show() {
  await act(async () => root.render(<GatewayQuotas />));
  await act(async () => {});
}

const now = new Date().toISOString();

describe("gateway quotas", () => {
  it("draws each gateway and key once with the launchers it serves, and a launcher that could not be read with why", async () => {
    hub.answer = {
      gateways: [
        {
          launchers: [{ name: "pool", display_name: "Team pool" }, { name: "pool-codex" }],
          checked_at: now,
          quota: { gateway: "pool", gateway_name: "Pool", key_name: "team", budget: [{ label: "Today", used_ratio: 0.42, used: 4.2, limit: 10, unit: "usd" }] },
        },
        { launchers: [{ name: "refused" }], checked_at: now, error: "The gateway refused the key" },
      ],
    };
    await show();
    expect(hub.calls).toEqual(["/launchers/quotas"]);
    const section = host.querySelector("[data-gateway-quotas]")!;
    expect(section.textContent).toContain("网关额度");
    const cards = [...section.querySelectorAll<HTMLElement>(".rs-gateway")];
    expect(cards).toHaveLength(2);
    expect(cards[0].querySelector(".rs-gateway-head")?.textContent).toContain("Pool");
    expect(cards[0].querySelector(".rs-gateway-head")?.textContent).toContain("team");
    expect(cards[0].querySelector(".rs-gateway-for")?.textContent).toBe("用于 Team pool、pool-codex");
    expect(cards[0].querySelector("[role=meter]")?.getAttribute("aria-valuenow")).toBe("42");
    expect(cards[1].dataset.gatewayFailed).toBe("true");
    expect(cards[1].textContent).toContain("refused");
    expect(cards[1].querySelector(".rs-gateway-error")?.textContent).toBe("The gateway refused the key");
  });

  it("deduplicates repeated launcher display names while preserving order", async () => {
    hub.answer = {
      gateways: [
        {
          launchers: [
            { name: "fake-model-claude", display_name: "FakeModel" },
            { name: "fake-model-codex", display_name: "FakeModel" },
            { name: "other-gw", display_name: "Other" },
            { name: "fake-model-omp", display_name: "FakeModel" },
            { name: "raw-name" },
          ],
          checked_at: now,
          quota: { gateway: "relay", gateway_name: "Relay", budget: [{ label: "Today", used_ratio: 0.2 }] },
        },
        {
          launchers: [
            { name: "broken-a", display_name: "Broken" },
            { name: "broken-b", display_name: "Broken" },
          ],
          checked_at: now,
          error: "Gateway unavailable",
        },
      ],
    };
    await show();
    const cards = [...host.querySelectorAll<HTMLElement>(".rs-gateway")];
    expect(cards).toHaveLength(2);
    expect(cards[0].querySelector(".rs-gateway-for")?.textContent).toBe("用于 FakeModel、Other、raw-name");
    expect(cards[0].querySelector(".rs-gateway-for")?.getAttribute("title")).toBe("FakeModel、Other、raw-name");
    expect(cards[1].querySelector(".rs-name")?.textContent).toBe("Broken");
  });

  it("shows nothing with no gateway to read, nor from a hub without the route", async () => {
    hub.answer = { gateways: [] };
    await show();
    expect(host.querySelector("[data-gateway-quotas]")).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    hub.status = 404;
    await show();
    expect(host.querySelector("[data-gateway-quotas]")).toBeNull();
  });
});
