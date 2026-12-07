// @vitest-environment jsdom
// Unit & component tests for ConnectorSection's explicit host-auth contract (#17803).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import type { HubConnector } from "../../../lib/connectors";
import { bindScopedAssistant, ownedAssistant } from "../../../lib/scoped-assistant-api";
import { GitHubInbox } from "./ConnectorControls";
import { ConnectorConnectionBlock, showHubSideNote } from "./ConnectorSection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const HUB_CONFIGURED_CONNECTOR: HubConnector = {
  id: "storefront",
  name: "Storefront",
  status: "not_signed_in",
  via: "manager.json",
  enabled: true,
  capabilities: ["read"],
  config_source: "hub_config",
  auth_mode: "account",
};

const ACCOUNTLESS_EXTENSION_CONNECTOR: HubConnector = {
  id: "publiccatalog",
  name: "Public Catalog",
  status: "ok",
  via: "publiccatalog",
  enabled: true,
  capabilities: ["status", "tools"],
  config_source: "extension",
  auth_mode: "none",
};

describe("showHubSideNote", () => {
  it("shows hub_side_note for standalone hub-configured connectors without login capability", () => {
    expect(showHubSideNote(HUB_CONFIGURED_CONNECTOR)).toBe(true);
    expect(showHubSideNote(HUB_CONFIGURED_CONNECTOR, false)).toBe(true);
  });

  it("hides hub_side_note when the host integration already manages interactive auth", () => {
    expect(showHubSideNote(HUB_CONFIGURED_CONNECTOR, true)).toBe(false);
  });

  it("hides hub_side_note for UI-managed extensions and accountless connectors", () => {
    expect(showHubSideNote(ACCOUNTLESS_EXTENSION_CONNECTOR)).toBe(false);
    expect(showHubSideNote({ ...ACCOUNTLESS_EXTENSION_CONNECTOR, auth_mode: "account" })).toBe(false);
    expect(showHubSideNote({ ...HUB_CONFIGURED_CONNECTOR, status: "ok", auth_mode: "none" })).toBe(false);
    // Older hub fallback (omitted config_source/auth_mode) with extension host context.
    expect(showHubSideNote({
      id: "publiccatalog",
      name: "Public Catalog",
      status: "not_signed_in",
      enabled: true,
      capabilities: ["read"],
    }, { hostExtensionSource: "installed" })).toBe(false);
  });

  it("hides hub_side_note for iMessage, login-capable connectors, and undescribed connectors", () => {
    expect(showHubSideNote({ ...HUB_CONFIGURED_CONNECTOR, id: "imessage" }, false)).toBe(false);
    expect(showHubSideNote({ ...HUB_CONFIGURED_CONNECTOR, capabilities: ["login", "read"] }, false)).toBe(false);
    expect(showHubSideNote({ ...HUB_CONFIGURED_CONNECTOR, capabilities: [] }, false)).toBe(false);
  });
});

describe("ConnectorConnectionBlock", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("renders hub_side_note and signed_in_via for manager.json configured connectors", () => {
    act(() => {
      root.render(
        <ConnectorConnectionBlock
          manager="assistant"
          connector={HUB_CONFIGURED_CONNECTOR}
          reload={vi.fn(async () => {})}
        />,
      );
    });

    expect(host.textContent).toContain(t("settings-integrations.connector_status_title"));
    expect(host.textContent).toContain(t("lib-connectors.state_not_signed_in"));
    expect(host.textContent).toContain(t("settings-hubconnector.signed_in_via"));
    expect(host.textContent).toContain("manager.json");
    expect(host.textContent).toContain(t("settings-hubconnector.hub_side_note"));
  });

  it("suppresses hub_side_note when authManagedByHost is true while keeping the status card and signed_in_via", () => {
    act(() => {
      root.render(
        <ConnectorConnectionBlock
          manager="assistant"
          connector={HUB_CONFIGURED_CONNECTOR}
          reload={vi.fn(async () => {})}
          authManagedByHost
        />,
      );
    });

    expect(host.textContent).toContain(t("settings-integrations.connector_status_title"));
    expect(host.textContent).toContain(t("lib-connectors.state_not_signed_in"));
    expect(host.textContent).toContain(t("settings-hubconnector.signed_in_via"));
    expect(host.textContent).not.toContain(t("settings-hubconnector.hub_side_note"));
  });

  it("hides hub_side_note and uses neutral connection_via label for accountless extensions", () => {
    act(() => {
      root.render(
        <ConnectorConnectionBlock
          manager="assistant"
          connector={ACCOUNTLESS_EXTENSION_CONNECTOR}
          reload={vi.fn(async () => {})}
          hostExtensionSource="installed"
          hostHasAuth={false}
        />,
      );
    });

    expect(host.textContent).toContain("Public Catalog");
    expect(host.textContent).toContain(t("lib-connectors.state_ok"));
    expect(host.textContent).toContain(t("settings-hubconnector.connection_via"));
    expect(host.textContent).toContain("publiccatalog");
    expect(host.textContent).not.toContain(t("settings-hubconnector.signed_in_via"));
    expect(host.textContent).not.toContain(t("settings-hubconnector.hub_side_note"));
  });

  it("falls back cleanly on older hubs omitting config_source and auth_mode", () => {
    const legacyAccountless: HubConnector = {
      id: "publiccatalog",
      name: "Public Catalog",
      status: "ok",
      via: "publiccatalog",
      enabled: true,
      capabilities: ["status", "tools"],
    };
    act(() => {
      root.render(
        <ConnectorConnectionBlock
          manager="assistant"
          connector={legacyAccountless}
          reload={vi.fn(async () => {})}
          hostExtensionSource="installed"
          hostHasAuth={false}
        />,
      );
    });

    expect(host.textContent).toContain(t("settings-hubconnector.connection_via"));
    expect(host.textContent).not.toContain(t("settings-hubconnector.signed_in_via"));
    expect(host.textContent).not.toContain(t("settings-hubconnector.hub_side_note"));
  });

  it("surfaces sign-in steps and the fix guide for an ok payload with a signed-out error (#20212, Integrations v2)", () => {
    // The lark-bridge contradiction: coarse status ok (secondary host CLI), login capability, empty account,
    // signed-out wording in error/guide. The v2 gate must reuse needsSignIn instead of !isSignedIn.
    const contradictory: HubConnector = {
      id: "lark-bridge",
      name: "Lark Bridge",
      status: "ok",
      enabled: true,
      capabilities: ["status", "login"],
      account: "",
      error: "还没登录飞书",
      guide: ["在主机上运行 lark-cli login"],
    };
    act(() => {
      root.render(
        <ConnectorConnectionBlock
          manager="assistant"
          connector={contradictory}
          reload={vi.fn(async () => {})}
        />,
      );
    });
    // The fix-guide group (previously gated on status !== "ok") is now visible with its step.
    expect(host.textContent).toContain(t("settings-hubconnector.fix_title"));
    expect(host.textContent).toContain("在主机上运行 lark-cli login");
    // The sign-in entry point is rendered (SignInSteps start button label).
    expect(host.textContent).toContain(t("settings-hubconnector.sign_in"));
  });

  it("keeps the fix guide visible for a rate_limited connector with a guide (parity with legacy view, #20246 r2 P3)", () => {
    const rateLimited: HubConnector = {
      id: "rl-ext",
      name: "Rate Limited Ext",
      status: "rate_limited",
      enabled: true,
      capabilities: ["status", "login"],
      error: "upstream throttled",
      guide: ["Wait a minute and recheck"],
    };
    act(() => {
      root.render(
        <ConnectorConnectionBlock
          manager="assistant"
          connector={rateLimited}
          reload={vi.fn(async () => {})}
        />,
      );
    });
    // rate_limited is treated as signed-in by isSignedIn, so no SignInSteps; but the recovery guide must remain.
    expect(host.textContent).toContain(t("settings-hubconnector.fix_title"));
    expect(host.textContent).toContain("Wait a minute and recheck");
    expect(host.textContent).not.toContain(t("settings-hubconnector.sign_in_footer"));
  });

  it("renders starting connectors calmly with no alert, guide, or premature sign-in form", () => {
    const startingConnector: HubConnector = {
      id: "extchat",
      name: "Extension Chat",
      status: "starting",
      error: "Preparing runtime environment, may take a couple of minutes.",
      guide: ["Check logs"],
      enabled: true,
      capabilities: ["status", "login"],
    };
    act(() => {
      root.render(
        <ConnectorConnectionBlock
          manager="assistant"
          connector={startingConnector}
          reload={vi.fn(async () => {})}
        />,
      );
    });

    expect(host.textContent).toContain(t("lib-connectors.state_starting"));
    expect(host.textContent).toContain("Preparing runtime environment, may take a couple of minutes.");
    expect(host.querySelector(".bg-line-strong")).not.toBeNull();
    expect(host.querySelector(".bg-red")).toBeNull();
    expect(host.querySelector(".text-red")).toBeNull();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(host.textContent).not.toContain(t("settings-hubconnector.fix_title"));
    expect(host.textContent).not.toContain("Check logs");
    expect(Array.from(host.querySelectorAll("button")).map((b) => b.textContent?.trim())).not.toContain(t("settings-hubconnector.sign_in"));
    expect(host.textContent).not.toContain(t("lib-connectors.sign_in_footer"));
    expect(host.textContent).not.toContain(t("settings-hubconnector.starting", { name: "Extension Chat" }));
  });

  // ── Unified connector status model: a transient error on an already bound account is not a signed-out state ──

  const signInStartLabel = (name: string) => t("settings-hubconnector.sign_in_to", { name });
  const signInTitle = () => t("settings-hubconnector.sign_in");
  const recheckLabel = () => t("settings-hubconnector.recheck");
  const signOutLabel = () => t("settings-hubconnector.sign_out");

  const blockButtons = (): HTMLButtonElement[] => Array.from(host.querySelectorAll("button"));
  const buttonWithExactText = (text: string): HTMLButtonElement | undefined =>
    blockButtons().find((b) => (b.textContent ?? "").trim() === text);
  const groupTitles = (): string[] =>
    Array.from(host.querySelectorAll("h2[data-group-title]")).map((h) => (h.textContent ?? "").trim());
  const renderBlock = (connector: HubConnector, reload: () => Promise<void> = vi.fn(async () => {})) => {
    act(() => {
      root.render(<ConnectorConnectionBlock manager="assistant" connector={connector} reload={reload} />);
    });
  };
  /** A generic, vendor-neutral login-capable chat bridge fixture (no real vendor names in tests). */
  const chatBridge = (status: string, extra: Partial<HubConnector> = {}): HubConnector => ({
    id: "chatbridge",
    name: "Chat Bridge",
    status,
    enabled: true,
    capabilities: ["status", "login"],
    ...extra,
  });

  it("error with a bound account and no guide: no SignInSteps, but a clickable Recheck and Sign out", () => {
    const reload = vi.fn(async () => {});
    renderBlock(chatBridge("error", {
      account: "bridge-user",
      last_sync: "2026-12-05T01:00:00Z",
      error: "Upstream service is restarting; the connector is not ready yet.",
    }), reload);

    expect(host.textContent).toContain(t("lib-connectors.state_error"));
    expect(host.textContent).toContain("bridge-user");
    // The big blue sign-in card (its section title and its start button) must not appear.
    expect(groupTitles()).not.toContain(signInTitle());
    expect(blockButtons().some((b) => (b.textContent ?? "").trim() === signInStartLabel("Chat Bridge"))).toBe(false);
    // The guide-less failure still gets an in-context Recheck that reloads the connector.
    const recheck = buttonWithExactText(recheckLabel());
    expect(recheck).toBeTruthy();
    act(() => recheck!.click());
    expect(reload).toHaveBeenCalledTimes(1);
    // Manual sign-out stays available in the secondary DataGroup for a deliberate re-login.
    expect(buttonWithExactText(signOutLabel())).toBeTruthy();
  });

  it("error with a bound account and a guide: keeps the numbered fix guide and its single Recheck, no SignInSteps", () => {
    const reload = vi.fn(async () => {});
    renderBlock(chatBridge("error", {
      account: "bridge-user",
      error: "Upstream temporarily unavailable.",
      guide: ["Wait for the upstream service to finish restarting.", "Press Check again to verify the status."],
    }), reload);

    expect(groupTitles()).toContain(t("settings-hubconnector.fix_title"));
    expect(host.textContent).toContain("Wait for the upstream service to finish restarting.");
    expect(groupTitles()).not.toContain(signInTitle());
    expect(blockButtons().filter((b) => (b.textContent ?? "").trim() === recheckLabel())).toHaveLength(1);
    act(() => buttonWithExactText(recheckLabel())!.click());
    expect(reload).toHaveBeenCalledTimes(1);
    expect(blockButtons().some((b) => (b.textContent ?? "").trim() === signInStartLabel("Chat Bridge"))).toBe(false);
  });

  it("error with no account and explicit signed-out wording still renders SignInSteps", () => {
    renderBlock(chatBridge("error", {
      account: "",
      error: "The connector is not signed in anymore.",
      guide: ["Start sign-in to reconnect the account."],
    }));

    expect(groupTitles()).toContain(signInTitle());
    expect(buttonWithExactText(signInStartLabel("Chat Bridge"))).toBeTruthy();
    // The recovery guide with its Recheck stays alongside the sign-in flow.
    expect(groupTitles()).toContain(t("settings-hubconnector.fix_title"));
  });

  it("not_signed_in and not_configured login connectors render SignInSteps as before", () => {
    for (const status of ["not_signed_in", "not_configured"] as const) {
      renderBlock(chatBridge(status));
      expect(groupTitles()).toContain(signInTitle());
      expect(buttonWithExactText(signInStartLabel("Chat Bridge"))).toBeTruthy();
    }
  });

  it("no_permission with a bound account stays in recovery: no SignInSteps, Recheck and Sign out remain", () => {
    renderBlock(chatBridge("no_permission", {
      account: "bridge-user",
      error: "Missing required permission: messages.read",
    }));

    expect(host.textContent).toContain(t("lib-connectors.state_no_permission"));
    expect(groupTitles()).not.toContain(signInTitle());
    expect(blockButtons().some((b) => (b.textContent ?? "").trim() === signInStartLabel("Chat Bridge"))).toBe(false);
    expect(buttonWithExactText(recheckLabel())).toBeTruthy();
    expect(buttonWithExactText(signOutLabel())).toBeTruthy();
  });

  it("rate_limited with a guide keeps the recovery guide and never the sign-in block", () => {
    renderBlock(chatBridge("rate_limited", {
      account: "bridge-user",
      error: "upstream throttled the sync",
      guide: ["Wait a minute, then press Check again."],
    }));

    expect(groupTitles()).toContain(t("settings-hubconnector.fix_title"));
    expect(groupTitles()).not.toContain(signInTitle());
    expect(blockButtons().some((b) => (b.textContent ?? "").trim() === signInStartLabel("Chat Bridge"))).toBe(false);
  });

  it("keeps the GitHubInbox CI failures select content-width without a conflicting w-full class", () => {
    act(() => {
      root.render(
        <GitHubInbox
          client={bindScopedAssistant(ownedAssistant("assistant"), { kind: "connector", id: "github" })}
          options={{ ci: "all", muted_repos: [] }}
          onSaved={() => {}}
        />,
      );
    });
    const ciSelect = host.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-hubconnector.ci_failures")}"]`);
    expect(ciSelect).not.toBeNull();
    const classes = ciSelect!.className.split(/\s+/);
    expect(classes).not.toContain("w-full");
    expect(classes).toContain("w-auto");
    expect(classes).toContain("min-w-[140px]");
  });
});
