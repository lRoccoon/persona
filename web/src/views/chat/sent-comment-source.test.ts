// @vitest-environment jsdom
// Jumping to a sent comment's source (#25410): the transcript scrolls the way every scripted scroll does
// (`scrollBehavior()`), and the source's tint fades only when motion is allowed; under reduced motion it holds.
import { afterEach, describe, expect, it, vi } from "vitest";
const motion = vi.hoisted(() => ({ reduced: false }));
vi.mock("../../ui/stream/motion", () => ({
  prefersReducedMotion: () => motion.reduced,
  scrollBehavior: () => (motion.reduced ? "auto" : "smooth"),
}));
import { jumpToSentComment } from "./sent-comment-source";

function transcript() {
  const scroller = document.createElement("div");
  scroller.setAttribute("data-chat-scroll", "");
  const answer = document.createElement("div");
  answer.setAttribute("data-answer", "");
  const p = document.createElement("p");
  p.textContent = "The release goes out on Friday after the checks.";
  answer.append(p);
  const origin = document.createElement("div");
  scroller.append(answer, origin);
  document.body.append(scroller);
  const scrollTo = vi.fn();
  scroller.scrollTo = scrollTo as typeof scroller.scrollTo;
  const animate = vi.fn(() => ({ addEventListener() {}, cancel() {} }) as unknown as Animation);
  p.animate = animate as typeof p.animate;
  return { scroller, origin, scrollTo, animate };
}

afterEach(() => {
  document.body.replaceChildren();
  motion.reduced = false;
});

describe("jumpToSentComment", () => {
  it.each([
    { reduced: false, behavior: "smooth", fades: true },
    { reduced: true, behavior: "auto", fades: false },
  ])("scrolls with scrollBehavior() and fades the tint only with motion (reduced: $reduced)", ({ reduced, behavior, fades }) => {
    motion.reduced = reduced;
    const { origin, scrollTo, animate } = transcript();
    Range.prototype.getClientRects ??= (() => []) as unknown as typeof Range.prototype.getClientRects;
    expect(jumpToSentComment(origin, "out on Friday")).toBe(true);
    expect(scrollTo).toHaveBeenCalledWith(expect.objectContaining({ behavior }));
    const frames = animate.mock.calls[0]![0] as Keyframe[];
    const tint = frames[0]!.backgroundColor;
    expect(frames.at(-1)!.backgroundColor === tint).toBe(!fades);
  });
});
