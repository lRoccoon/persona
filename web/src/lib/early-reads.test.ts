// @vitest-environment jsdom
import { setImmediate } from "node:timers/promises";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { currentLanguage } from "../i18n";
import { api, ApiError, credentialOwner, getToken, handleUnauthorized, sessionPath, setToken } from "./api";
import { clientInstance } from "./device-id";
import { noteItemsRead, PAGE, startEarlyReads, takeEarlyAssistant, takeEarlyItems } from "./early-reads";
import type { EarlyWire, PersonaEarlyReads } from "./early-reads-global";
import { reloadForSignIn } from "./edge-auth";
import { feedCacheScope, writeFeedCache } from "./feed-cache";
import { chooseManager, chosenManager, MANAGER_HEADER, managerHeaderFor, noteItemManager, resetManagerChoice, setRosterDefault } from "./manager-choice";

vi.mock("./edge-auth", async (load) => ({
  ...await load<typeof import("./edge-auth")>(),
  reloadForSignIn: vi.fn(),
}));

const body = { main: "main", conversations: [] };
const etag = 'W/"early"';
const fetcher = vi.fn<typeof fetch>();
const mainPath = sessionPath("main-machine", "main");
const cachedPath = sessionPath("cached-machine", "cached/main");
const page = { items: [], has_more: false };
const saveFeed = (manager?: string) => writeFeedCache(feedCacheScope(), {
  machineID: "cached-machine", sessionID: "cached/main", manager, items: [], hasMore: false,
});
const requestPaths = () => fetcher.mock.calls.map(([path]) => path);
const itemsURL = (path: string) => `/api/v1${path}/items?${PAGE}`;
const context = () => ({
  owner: credentialOwner(),
  token: getToken(),
  page: chosenManager() ?? "",
  route: managerHeaderFor("/assistant") ?? "",
});

const wire: EarlyWire = {
  status: 200, type: "basic", redirected: false, contentType: "application/json", etag, text: JSON.stringify(body),
};

function preload(answer = Promise.resolve<EarlyWire | null>(wire)): PersonaEarlyReads {
  return window.__personaEarlyReads = {
    v: 1, instance: clientInstance, token: getToken(), lang: currentLanguage(), manager: "", base: "",
    assistant: { url: "/api/v1/assistant", at: Date.now(), answer, abort: vi.fn() },
  };
}

beforeEach(() => {
  history.replaceState(null, "", "/");
  localStorage.setItem("persona.language", currentLanguage());
  setToken("saved-token");
  fetcher.mockReset().mockImplementation(async () => Response.json(body, { headers: { ETag: etag } }));
  vi.stubGlobal("fetch", fetcher);
  vi.mocked(reloadForSignIn).mockClear();
});

afterEach(() => {
  delete window.__personaEarlyReads;
  takeEarlyAssistant(context());
  takeEarlyItems(mainPath, credentialOwner());
  takeEarlyItems(cachedPath, credentialOwner());
  setToken("");
  resetManagerChoice();
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("takes over the existing assistant response and its validator without another request", async () => {
  const existing = preload();
  startEarlyReads();
  await expect(takeEarlyAssistant(context())).resolves.toEqual({ body, etag });
  expect(existing.assistant.abort).not.toHaveBeenCalled();
  expect(fetcher).not.toHaveBeenCalled();
});

it("drops the global immediately so it can only be taken once", async () => {
  preload();
  startEarlyReads();
  expect(Object.hasOwn(window, "__personaEarlyReads")).toBe(false);
  await expect(takeEarlyAssistant(context())).resolves.toEqual({ body, etag });
  startEarlyReads();
  expect(fetcher).toHaveBeenCalledOnce();
  await expect(takeEarlyAssistant(context())).resolves.toEqual({ body, etag });
});

it("aborts the preloaded request after another tab changes the token", async () => {
  const existing = preload();
  localStorage.setItem("persona.token", "replacement-token");
  startEarlyReads();
  expect(existing.assistant.abort).toHaveBeenCalledOnce();
  expect(fetcher).toHaveBeenCalledOnce();
  expect(new Headers(fetcher.mock.calls[0][1]?.headers).get("Authorization")).toBe("Bearer replacement-token");
  await expect(takeEarlyAssistant(context())).resolves.toEqual({ body, etag });
});

it.each(["lang", "manager", "base", "instance", "url"] as const)(
  "aborts the preloaded request and starts a module read when %s differs", async (field) => {
    const existing = preload();
    if (field === "url") existing.assistant.url = "/api/v1/other";
    else existing[field] = "different";
    startEarlyReads();
    expect(existing.assistant.abort).toHaveBeenCalledOnce();
    expect(fetcher).toHaveBeenCalledOnce();
    await expect(takeEarlyAssistant(context())).resolves.toEqual({ body, etag });
  },
);

it("aborts a preload older than 15 seconds and starts a module read", async () => {
  const clock = vi.spyOn(Date, "now").mockReturnValue(1_000);
  const existing = preload();
  clock.mockReturnValue(16_001);
  startEarlyReads();
  expect(existing.assistant.abort).toHaveBeenCalledOnce();
  expect(fetcher).toHaveBeenCalledOnce();
  await expect(takeEarlyAssistant(context())).resolves.toEqual({ body, etag });
});

it("keeps the preload's original send time when checking the answer's age", () => {
  const clock = vi.spyOn(Date, "now").mockReturnValue(1_000);
  const existing = preload();
  clock.mockReturnValue(16_000);
  startEarlyReads();
  expect(existing.assistant.abort).not.toHaveBeenCalled();
  expect(fetcher).not.toHaveBeenCalled();
  clock.mockReturnValue(16_001);
  expect(takeEarlyAssistant(context())).toBeUndefined();
});

it.each([
  { address: "/settings" },
  { address: "/#authorize-browser" },
  { address: "/?token=new" },
  { address: "/#token=new" },
  { address: "/", signOut: true },
  { address: "/", devMode: true },
])("aborts the preload without a new request on $address ($signOut $devMode)", ({ address, signOut, devMode }) => {
  const existing = preload();
  history.replaceState(null, "", address);
  if (signOut) setToken("");
  if (devMode) localStorage.setItem("persona.devMode", "");
  startEarlyReads();
  expect(existing.assistant.abort).toHaveBeenCalledOnce();
  expect(fetcher).not.toHaveBeenCalled();
  expect(window.__personaEarlyReads).toBeUndefined();
  expect(takeEarlyAssistant(context())).toBeUndefined();
});

it.each([
  { name: "network failure", answer: null, response: () => Response.json(body) },
  { name: "JSON 401", answer: { ...wire, status: 401 }, status: 401, response: () => Response.json({}, { status: 401 }), unauthorized: true },
  { name: "JSON 403", answer: { ...wire, status: 403 }, status: 403, response: () => Response.json({}, { status: 403 }) },
  {
    name: "opaque redirect", answer: { ...wire, status: 0, type: "opaqueredirect" as const }, status: 401, reload: true,
    response: () => Object.defineProperties(new Response(), { type: { value: "opaqueredirect" }, status: { value: 0 } }),
  },
  {
    name: "HTML 200", answer: { ...wire, contentType: "text/html", text: "<html></html>" }, status: 200, reload: true,
    response: () => new Response("<html></html>", { headers: { "Content-Type": "text/html" } }),
  },
])("leaves $name to the ordinary read", async ({ answer, status, response, unauthorized, reload }) => {
  const onUnauthorized = vi.fn();
  const restore = handleUnauthorized(onUnauthorized);
  try {
    preload(Promise.resolve(answer));
    startEarlyReads();
    const early = takeEarlyAssistant(context());
    if (status === undefined) await expect(early).rejects.toThrow();
    else {
      await expect(early).rejects.toBeInstanceOf(ApiError);
      await expect(early).rejects.toMatchObject({ status });
    }
    expect(fetcher).not.toHaveBeenCalled();
    expect(onUnauthorized).not.toHaveBeenCalled();
    expect(reloadForSignIn).not.toHaveBeenCalled();

    fetcher.mockResolvedValueOnce(response());
    const ordinary = api("/assistant", { cache: "no-store" });
    if (status === undefined) await expect(ordinary).resolves.toEqual(body);
    else await expect(ordinary).rejects.toMatchObject({ status });
    expect(fetcher).toHaveBeenCalledOnce();
    expect(onUnauthorized).toHaveBeenCalledTimes(unauthorized ? 1 : 0);
    expect(reloadForSignIn).toHaveBeenCalledTimes(reload ? 1 : 0);
  } finally {
    restore();
  }
});

it.each(["/settings", "/persona/chat-id", "/#authorize-browser?code=example", "/?token=new", "/#token=new", "/?token="])(
  "skips the early request at %s", (address) => {
    history.replaceState(null, "", address);
    startEarlyReads();
    expect(fetcher).not.toHaveBeenCalled();
    expect(takeEarlyAssistant(context())).toBeUndefined();
  },
);

it("skips the early request without a token", () => {
  setToken("");
  startEarlyReads();
  expect(fetcher).not.toHaveBeenCalled();
});

it("skips the early request when Developing Persona is enabled", () => {
  localStorage.setItem("persona.devMode", "2026-12-05T00:00:00.000Z");
  startEarlyReads();
  expect(fetcher).not.toHaveBeenCalled();
});

it("sends the saved token, preferred language and picked manager before the catalog changes", () => {
  history.replaceState(null, "", "/persona/");
  chooseManager("other-manager");
  localStorage.setItem("persona.language", "ja");
  expect(currentLanguage()).not.toBe("ja");
  startEarlyReads();

  expect(fetcher).toHaveBeenCalledExactlyOnceWith("/api/v1/assistant", expect.objectContaining({ cache: "no-store" }));
  const headers = new Headers(fetcher.mock.calls[0][1]?.headers);
  expect(headers.get("Authorization")).toBe("Bearer saved-token");
  expect(headers.get("Accept-Language")).toBe("ja");
  expect(headers.get(MANAGER_HEADER)).toBe("other-manager");
  expect(headers.get("If-None-Match")).toBeNull();
});

it("sends the temporary view token from session storage and omits the default manager header", async () => {
  setToken("");
  sessionStorage.setItem("persona.viewToken", "jv_view");
  startEarlyReads();

  expect(fetcher).toHaveBeenCalledOnce();
  const headers = new Headers(fetcher.mock.calls[0][1]?.headers);
  expect(headers.get("Authorization")).toBe("Bearer jv_view");
  expect(headers.get(MANAGER_HEADER)).toBeNull();
  await expect(takeEarlyAssistant(context())).resolves.toEqual({ body, etag });
});

it("hands out the answer only once, even while the request is in flight", async () => {
  startEarlyReads();
  const answer = takeEarlyAssistant(context());
  expect(takeEarlyAssistant(context())).toBeUndefined();
  await expect(answer).resolves.toEqual({ body, etag });
});

it.each(["owner", "token", "page", "route"] as const)("discards the answer when its %s differs", (field) => {
  startEarlyReads();
  expect(takeEarlyAssistant({ ...context(), [field]: "different" })).toBeUndefined();
  expect(takeEarlyAssistant(context())).toBeUndefined();
});

it("discards the answer when its language differs from the loaded catalog", () => {
  localStorage.setItem("persona.language", "ja");
  startEarlyReads();
  expect(takeEarlyAssistant(context())).toBeUndefined();
});

it("discards an answer older than 15 seconds", () => {
  const clock = vi.spyOn(Date, "now").mockReturnValue(1_000);
  startEarlyReads();
  clock.mockReturnValue(16_001);
  expect(takeEarlyAssistant(context())).toBeUndefined();
});

it("does not call the unauthorized handler on a JSON 401", async () => {
  const unauthorized = vi.fn();
  const restore = handleUnauthorized(unauthorized);
  try {
    fetcher.mockResolvedValueOnce(Response.json({}, { status: 401 }));
    startEarlyReads();
    await expect(takeEarlyAssistant(context())).rejects.toMatchObject({ status: 401 });
    expect(unauthorized).not.toHaveBeenCalled();
    expect(reloadForSignIn).not.toHaveBeenCalled();
  } finally {
    restore();
  }
});

it("does not reload when the front sign-in layer intercepts the request", async () => {
  fetcher.mockResolvedValueOnce(new Response(null, { status: 302 }));
  startEarlyReads();
  await expect(takeEarlyAssistant(context())).rejects.toMatchObject({ status: 302 });
  expect(reloadForSignIn).not.toHaveBeenCalled();
});

it("does not emit an unhandled rejection when an unclaimed early request returns 503", async () => {
  const unhandled = vi.fn();
  process.on("unhandledRejection", unhandled);
  try {
    fetcher.mockResolvedValueOnce(Response.json({}, { status: 503 }));
    startEarlyReads();

    // Let Node report any unhandled rejection from the request's promise chain.
    await setImmediate();
    expect(fetcher).toHaveBeenCalledOnce();
    expect(unhandled).not.toHaveBeenCalled();
  } finally {
    process.off("unhandledRejection", unhandled);
  }
});

it("keeps the early request out of the GET deduplication table", async () => {
  startEarlyReads();
  const { owner, token } = context();
  await api("/assistant", {
    token, tokenOwner: owner, cache: "no-store", skipManagerSelection: true,
  });
  await takeEarlyAssistant(context());
  expect(fetcher).toHaveBeenCalledTimes(2);
});

it("starts the cached main's items before the assistant answer and hands them out once", async () => {
  saveFeed();
  let finishAssistant!: (response: Response) => void;
  fetcher.mockImplementationOnce(() => new Promise((resolve) => { finishAssistant = resolve; }));
  fetcher.mockResolvedValueOnce(Response.json(page));
  startEarlyReads();

  expect(requestPaths()).toEqual(["/api/v1/assistant", itemsURL(cachedPath)]);
  const answer = takeEarlyItems(cachedPath, credentialOwner());
  expect(takeEarlyItems(cachedPath, credentialOwner())).toBeUndefined();
  await expect(answer).resolves.toEqual(page);

  finishAssistant(Response.json({ ...body, main_machine_id: "main-machine" }));
  await takeEarlyAssistant(context());
  expect(requestPaths()).toEqual(["/api/v1/assistant", itemsURL(cachedPath)]);
});

it("ignores a cached page from a different manager and uses the matching assistant answer", async () => {
  chooseManager("picked");
  saveFeed("other");
  fetcher.mockResolvedValueOnce(Response.json({ ...body, manager: "picked", main_machine_id: "main-machine" }));
  fetcher.mockResolvedValueOnce(Response.json(page));
  startEarlyReads();

  expect(requestPaths()).toEqual(["/api/v1/assistant"]);
  await takeEarlyAssistant(context());
  expect(requestPaths()).toEqual(["/api/v1/assistant", itemsURL(mainPath)]);
  expect(takeEarlyItems(cachedPath, credentialOwner())).toBeUndefined();
  await expect(takeEarlyItems(mainPath, credentialOwner())).resolves.toEqual(page);
});

it("without a feed cache waits for the assistant before reading the main's items even if another path has been read", async () => {
  fetcher.mockResolvedValueOnce(Response.json({
    ...body, machine_id: "new-chat-machine", conversations: [{ session_id: "main", machine_id: "main-machine" }],
  }));
  fetcher.mockResolvedValueOnce(Response.json(page));
  startEarlyReads();

  expect(requestPaths()).toEqual(["/api/v1/assistant"]);
  expect(takeEarlyItems(mainPath, credentialOwner())).toBeUndefined();
  noteItemsRead(cachedPath);
  await takeEarlyAssistant(context());
  expect(requestPaths()).toEqual(["/api/v1/assistant", itemsURL(mainPath)]);
  await expect(takeEarlyItems(mainPath, credentialOwner())).resolves.toEqual(page);
});

it.each(["address", "token"])("does not start items if the %s changes while the early assistant is pending", async (field) => {
  let finishAssistant!: (response: Response) => void;
  fetcher.mockImplementationOnce(() => new Promise((resolve) => { finishAssistant = resolve; }));
  startEarlyReads();
  const answer = takeEarlyAssistant(context());
  if (field === "address") history.replaceState(null, "", "/persona/other-chat");
  else setToken("different-token");

  finishAssistant(Response.json({ ...body, main_machine_id: "main-machine" }));
  await expect(answer).resolves.toMatchObject({ body });
  expect(requestPaths()).toEqual(["/api/v1/assistant"]);
});

it.each([503, 201])("does not read items when the assistant answers with HTTP %i", async (status) => {
  fetcher.mockResolvedValueOnce(Response.json({ ...body, main_machine_id: "main-machine" }, { status }));
  startEarlyReads();
  await expect(takeEarlyAssistant(context())).rejects.toMatchObject({ status });
  expect(requestPaths()).toEqual(["/api/v1/assistant"]);
});

it.each([
  { ...body, main: "", machine_id: "main-machine" },
  body,
  { ...body, main_machine_id: "main-machine", manager: "other" },
])("requires both main IDs and a consistent manager before reading items (%j)", async (assistant) => {
  setRosterDefault("default");
  fetcher.mockResolvedValueOnce(Response.json(assistant));
  startEarlyReads();
  await takeEarlyAssistant(context());
  expect(requestPaths()).toEqual(["/api/v1/assistant"]);
});

it.each(["owner", "manager", "language", "age"])("discards early items when the %s no longer matches", async (field) => {
  saveFeed();
  if (field === "language") localStorage.setItem("persona.language", "ja");
  const clock = vi.spyOn(Date, "now").mockReturnValue(1_000);
  startEarlyReads();
  if (field === "owner") setToken("different");
  if (field === "manager") chooseManager("different");
  if (field === "age") clock.mockReturnValue(16_001);
  expect(takeEarlyItems(cachedPath, credentialOwner())).toBeUndefined();
  expect(takeEarlyItems(cachedPath, credentialOwner())).toBeUndefined();
  await setImmediate();
});

it("discards early items when only the item's manager route changes", () => {
  saveFeed();
  noteItemManager(cachedPath, "original-manager");
  startEarlyReads();
  expect(new Headers(fetcher.mock.calls[1][1]?.headers).get(MANAGER_HEADER)).toBe("original-manager");
  const assistantContext = context();
  noteItemManager(cachedPath, "new-manager");
  expect(context()).toEqual(assistantContext);
  expect(takeEarlyItems(cachedPath, credentialOwner())).toBeUndefined();
});

it("leaves the early page unclaimed during a history replacement", async () => {
  saveFeed();
  fetcher.mockResolvedValueOnce(Response.json(body)).mockResolvedValueOnce(Response.json(page));
  startEarlyReads();

  expect(takeEarlyItems(cachedPath, credentialOwner(), { replacing: true })).toBeUndefined();
  await expect(takeEarlyItems(cachedPath, credentialOwner())).resolves.toEqual(page);
});

it("clears expired items even when the requested path differs", () => {
  saveFeed();
  const clock = vi.spyOn(Date, "now").mockReturnValue(1_000);
  startEarlyReads();

  clock.mockReturnValue(16_001);
  expect(takeEarlyItems(mainPath, credentialOwner())).toBeUndefined();
  clock.mockReturnValue(1_000);
  expect(takeEarlyItems(cachedPath, credentialOwner())).toBeUndefined();
});

it("leaves a JSON 401 from early items to the ordinary read", async () => {
  const unauthorized = vi.fn();
  const restore = handleUnauthorized(unauthorized);
  try {
    saveFeed();
    fetcher.mockResolvedValueOnce(Response.json(body));
    fetcher.mockResolvedValueOnce(Response.json({}, { status: 401 }));
    startEarlyReads();
    await expect(takeEarlyItems(cachedPath, credentialOwner())).rejects.toMatchObject({ status: 401 });
    expect(unauthorized).not.toHaveBeenCalled();
    expect(reloadForSignIn).not.toHaveBeenCalled();
  } finally {
    restore();
  }
});
