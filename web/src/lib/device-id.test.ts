// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";

afterEach(() => {
  delete window.__personaEarlyReads;
  vi.restoreAllMocks();
});

it("uses the inline request's client instance without generating another", async () => {
  vi.resetModules();
  const randomUUID = vi.spyOn(crypto, "randomUUID");
  window.__personaEarlyReads = {
    v: 1, instance: "preloaded-instance", token: "saved-token", lang: "en", manager: "", base: "",
    assistant: { url: "/api/v1/assistant", at: 0, answer: Promise.resolve(null), abort: vi.fn() },
  };
  const { clientInstance } = await import("./device-id");
  expect(clientInstance).toBe("preloaded-instance");
  expect(randomUUID).not.toHaveBeenCalled();
});

it("generates a random client instance when there is no inline request", async () => {
  vi.resetModules();
  const uuid = "00000000-0000-4000-8000-000000000001";
  const randomUUID = vi.spyOn(crypto, "randomUUID").mockReturnValue(uuid);
  const { clientInstance } = await import("./device-id");
  expect(clientInstance).toBe(uuid);
  expect(randomUUID).toHaveBeenCalledOnce();
});
