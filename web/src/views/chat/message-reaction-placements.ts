import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import type { MessageFooterEntryID, ResolvedMessageFooterPlacements } from "./message-footer-placements";

export const MESSAGE_REACT = "core/message.react" satisfies MessageFooterEntryID;
export const messageReactionPlacementBinding = {
  region: "core/message.footer",
  entries: {
    [MESSAGE_REACT]: { defaultVisibility: "hidden" },
  },
} as const;

export function projectMessageReactions(footer: Pick<ResolvedMessageFooterPlacements, "visibility">) {
  const vis = new Map<string, UIPlacementVisibility>([[MESSAGE_REACT, footer.visibility[MESSAGE_REACT] ?? "hidden"]]);
  return {
    visible: vis.get(MESSAGE_REACT) !== "hidden",
  };
}
