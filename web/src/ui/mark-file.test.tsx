// @vitest-environment jsdom
// Agent and connector marks are files of their own (#18057): drawn in their box at once, and replaced by their stand-in
// (the agent's letter, the connector's generic icon) when the file cannot load, never left empty.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AgentMark } from "./AgentMark";
import { BrandMark } from "./BrandMark";
import { avatarParts, CodingAgentAvatar } from "./CodingAgentAvatar";
import { ProviderBrandMark } from "./ProviderBrandMark";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const probes: { src: string; onerror: (() => void) | null }[] = [];
class FakeImage {
  onerror: (() => void) | null = null;
  set src(value: string) {
    probes.push(this as unknown as { src: string; onerror: (() => void) | null });
    (this as unknown as { value: string }).value = value;
  }
  get src() {
    return (this as unknown as { value: string }).value;
  }
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("Image", FakeImage);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const fail = (part: string) => act(() => probes.filter((p) => p.src.includes(part)).forEach((p) => p.onerror?.()));

describe("mark files", () => {
  it("draws an Agent's mark in its box, and its letter when the file cannot load", () => {
    act(() => root.render(<AgentMark agent="codex" size={18} />));
    const mark = () => host.querySelector<HTMLElement>("[data-agent-mark]")!;
    expect(mark().dataset.agentMark).toBe("codex");
    expect(mark().style.width).toBe("18px");
    fail("codex.svg");
    expect(mark().dataset.agentMark).toBe("letter");
    expect(mark().style.width).toBe("18px");
    expect(mark().textContent).toBe("C");
  });

  it("draws an avatar's letter, and its engine badge's, when their files cannot load", async () => {
    await avatarParts.load();
    act(() => root.render(<CodingAgentAvatar session={{ agent: "claude", model: "claude-opus-5-5", host: "herdr" }} size={24} markSize={14} />));
    const avatar = () => host.querySelector<HTMLElement>("[data-coding-agent-avatar]")!;
    const badge = () => host.querySelector<HTMLElement>("[data-engine-badge]")!;
    expect(avatar().dataset.codingAgentAvatar).toBe("claude");
    expect(badge().textContent).toBe("");
    fail("claude.svg");
    fail("herdr.svg");
    expect(avatar().dataset.codingAgentAvatar).toBe("letter");
    expect(avatar().style.width).toBe("24px");
    expect(badge().textContent).toBe("H");
  });

  it("draws a connector's mark, and the generic link icon in the same box when the file cannot load", () => {
    act(() => root.render(<BrandMark brand="telegram" size={32} fit="tile" />));
    expect(host.querySelector("img")).not.toBeNull();
    fail("telegram.svg");
    const fallback = host.querySelector<HTMLElement>("[data-brand-fallback]")!;
    expect(fallback).not.toBeNull();
    expect(fallback.style.width).toBe("25px");
    expect(fallback.querySelector("svg")).not.toBeNull();
  });

  it("draws a model provider's mark, and its fallback icon in the same box when the file cannot load", () => {
    act(() => root.render(<ProviderBrandMark brand="zhipu" size={18} />));
    expect(host.querySelector('[data-provider-brand="zhipu"] img')).not.toBeNull();
    fail("zhipu.svg");
    const fallback = host.querySelector<HTMLElement>('[data-provider-brand-fallback="zhipu"]')!;
    expect(fallback).not.toBeNull();
    expect(fallback.style.width).toBe("18px");
    expect(fallback.querySelector("svg")).not.toBeNull();
  });
});
