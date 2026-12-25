// Pure projection for `core/message.footer` (#28869 Phase 3-a2).
// Aligns strictly with server/internal/assistant/uiplacements/uiplacementshttp/recommendation.go.
// Falls back to legacy behavior when no snapshot is available or the region has not been adopted yet.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements, orderPlacementGroup } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { MessageActionID, MessageActionRegion } from "../shell/chat/message-action-model";
import { uIPlacementRegionID, type UIPlacementVisibility } from "../../lib/ui-placements-wire";

export type TurnUsageVariant = "summary" | "compact";

export function normalizeTurnUsageVariant(variant?: string): TurnUsageVariant {
  return variant === "compact" ? "compact" : "summary";
}

export const MESSAGE_FOOTER_REGION = uIPlacementRegionID("core/message.footer" satisfies MessageActionRegion);

export type MessageFooterEntryID = MessageActionID<"core/message.footer">;

// Declaration order is the shipped order for entries the hub has not adopted.
export const MESSAGE_FOOTER_DEFAULTS: Readonly<Record<MessageFooterEntryID, UIPlacementVisibility>> = {
  "core/message.copy": "pinned",
  "core/message.fork": "pinned",
  "core/message.quote": "pinned",
  "core/message.translate": "pinned",
  "core/message.turn-usage": "pinned",
  "core/message.pin": "more",
  "core/message.forward": "more",
  "core/message.share-image": "more",
  "core/message.star": "more",
  "core/message.save-as-prompt": "more",
  "core/message.edit": "pinned",
  "core/message.select-text": "more",
  "core/message.scroll-to-top": "pinned",
  "core/message.use-as-context": "more",
  "core/message.rewind-conversation": "more",
  "core/message.rewind-code": "more",
  "core/message.rewind-fork": "hidden",
  "core/message.add-to-outline": "hidden",
  "core/message.react": "hidden",
  "core/message.delete": "more",
};

export const MESSAGE_FOOTER_ENTRY_IDS = Object.keys(MESSAGE_FOOTER_DEFAULTS) as readonly MessageFooterEntryID[];

export const messageFooterPlacementBinding = {
  region: "core/message.footer" satisfies MessageActionRegion,
  entries: MESSAGE_FOOTER_DEFAULTS,
} as const;

// The recommendation is opt-in. Before adoption, these five released actions keep
// their existing menu and inline locations independently of footer adoption.
export const messageMorePlacementBinding = {
  region: "core/message.more" satisfies MessageActionRegion,
  entries: {
    "core/message.read-side-threads": "hidden",
    "core/message.send-to-parent": "hidden",
    "core/message.promote-side-question": "hidden",
    "core/message.publish-review": "hidden",
    "core/message.pick-for-forward": "hidden",
  } satisfies Record<MessageActionID<"core/message.more">, UIPlacementVisibility>,
} as const;

type MessageMoreID = keyof typeof messageMorePlacementBinding.entries;

// A user choice applies on every menu surface. Without a choice, only show
// the released locations (including the desktop side-chat shortcuts).
export function messageMoreVisibility(
  placements: ResolvedMessageFooterPlacements | undefined,
  id: MessageMoreID,
  surface: "desktop" | "context" | "side",
): UIPlacementVisibility {
  const choice = placements?.overflow.get(id);
  if (choice) return choice;
  switch (id) {
    case "core/message.send-to-parent": return surface === "desktop" ? "pinned" : "more";
    case "core/message.promote-side-question": return surface === "desktop" ? "pinned" : "hidden";
    case "core/message.pick-for-forward": return surface === "context" ? "more" : "hidden";
    case "core/message.read-side-threads":
    case "core/message.publish-review": return "more";
    default: return "hidden";
  }
}

export interface ResolvedMessageFooterPlacements {
  /** True when `core/message.footer` has live adopted Web placements; false preserves legacy defaults 1:1. */
  live: boolean;
  overflow: ReadonlyMap<MessageMoreID, UIPlacementVisibility>;
  /** Entry IDs explicitly adopted in the projected Web bucket (absent entries keep bundled pre-Phase-4 defaults). */
  adopted: ReadonlySet<MessageFooterEntryID>;
  visibility: Readonly<Record<MessageFooterEntryID, UIPlacementVisibility>>;
  order: readonly MessageFooterEntryID[];
  pinned: readonly MessageFooterEntryID[];
  more: readonly MessageFooterEntryID[];
  turnUsageVariant: TurnUsageVariant;
}

const EMPTY_ADOPTED: ReadonlySet<MessageFooterEntryID> = new Set();

const BUNDLED_FALLBACK: ResolvedMessageFooterPlacements = {
  live: false,
  overflow: new Map(),
  adopted: EMPTY_ADOPTED,
  visibility: MESSAGE_FOOTER_DEFAULTS,
  order: MESSAGE_FOOTER_ENTRY_IDS,
  pinned: MESSAGE_FOOTER_ENTRY_IDS.filter((id) => MESSAGE_FOOTER_DEFAULTS[id] === "pinned"),
  more: MESSAGE_FOOTER_ENTRY_IDS.filter((id) => MESSAGE_FOOTER_DEFAULTS[id] === "more"),
  turnUsageVariant: "summary",
};

/** Resolve `core/message.footer` for the active Web form factor (`web:regular` / `web:compact`). */
export function resolveMessageFooterPlacements(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ResolvedMessageFooterPlacements {
  if (!placements) return BUNDLED_FALLBACK;
  const buckets = effectiveUIPlacements(placements, webUIPlacementScope(formFactor));
  const menu = buckets.find(item => item.region_id === messageMorePlacementBinding.region);
  const overflow = new Map<MessageMoreID, UIPlacementVisibility>();
  for (const entry of menu?.entries ?? []) {
    if (entry.binding?.hosts.includes("web") && entry.visibility && entry.id in messageMorePlacementBinding.entries) {
      overflow.set(entry.id as MessageMoreID, entry.visibility);
    }
  }
  const bucket = buckets.find(item => item.region_id === MESSAGE_FOOTER_REGION);
  const liveById = new Map<MessageFooterEntryID, UIPlacementVisibility>();
  let turnUsageVariant: TurnUsageVariant = "summary";
  for (const entry of bucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    if (!Object.hasOwn(MESSAGE_FOOTER_DEFAULTS, entry.id)) continue;
    const id = entry.id as MessageFooterEntryID;
    liveById.set(id, entry.visibility);
    if (id === "core/message.turn-usage") turnUsageVariant = normalizeTurnUsageVariant(entry.variant);
  }
  if (!liveById.size) return overflow.size ? { ...BUNDLED_FALLBACK, overflow } : BUNDLED_FALLBACK;

  const order = orderPlacementGroup(MESSAGE_FOOTER_ENTRY_IDS, liveById);
  const visibility = { ...MESSAGE_FOOTER_DEFAULTS };
  for (const [id, vis] of liveById) visibility[id] = vis;

  const adopted = new Set(liveById.keys());
  const limit = bucket?.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const pinned: MessageFooterEntryID[] = [];
  const overflowedPinned: MessageFooterEntryID[] = [];
  const explicitMore: MessageFooterEntryID[] = [];
  let adoptedPinnedCount = 0;

  for (const id of order) {
    const vis = visibility[id];
    if (vis === "pinned") {
      if (!adopted.has(id) || limit === undefined || adoptedPinnedCount < limit) {
        pinned.push(id);
        if (adopted.has(id)) adoptedPinnedCount += 1;
      } else {
        visibility[id] = "more";
        overflowedPinned.push(id);
      }
    } else if (vis === "more") {
      explicitMore.push(id);
    }
  }

  return {
    live: true,
    overflow,
    adopted,
    visibility,
    order,
    pinned,
    more: [...overflowedPinned, ...explicitMore],
    turnUsageVariant,
  };
}
