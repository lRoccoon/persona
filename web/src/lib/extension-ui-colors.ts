/** The named colors (schema Color): each is a token of the web's (--hue-<name>, light and dark), never a hex. */
export const COLORS = ["red", "orange", "amber", "yellow", "green", "teal", "blue", "indigo", "purple", "pink", "gray"] as const;
export type UIColor = (typeof COLORS)[number];

/** A color the web knows; undefined (the quiet ink) for any other. */
export const colorOf = (name?: string): UIColor | undefined => ((COLORS as readonly string[]).includes(name ?? "") ? (name as UIColor) : undefined);

/** The CSS color of a named color; `fallback` for an unknown one. */
export const hue = (name?: string, fallback = "var(--ink-3)"): string => {
  const c = colorOf(name);
  return c ? `var(--hue-${c})` : fallback;
};

/** A named color's tint behind something that is on (a tile, a badge): the color at 14% over the surface. */
export const hueTint = (name?: string, fallback = "var(--hover)"): string => {
  const c = colorOf(name);
  return c ? `color-mix(in srgb, var(--hue-${c}) 14%, transparent)` : fallback;
};

export const tagGroupCapsuleStyle = (color: string) => ({
  background: `color-mix(in srgb, ${hue(color)} 18%, transparent)`,
});
