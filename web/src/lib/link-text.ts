/** A link's prefilled text (docs/protocol/deep-links.md, "Prefilled text"): `text=` on `/persona`, `/persona/new` or
 *  `/persona/<id>` puts words into that conversation's message box. It only fills the box: nothing is sent and nothing
 *  runs until the person presses Send. The key is read once and then taken off the address. */

/** The most characters (Unicode code points) a link may put in the box. A longer text fills nothing. */
export const LINK_TEXT_MAX = 2000;

/** The pages that read `text`: `/persona`, `/persona/new` and `/persona/<id>` (the desktop app keeps it for the same). */
export const LINK_TEXT_PAGE = /^\/persona(?:\/[^/]+)?$/;

export type LinkText = { readonly text: string } | { readonly tooLong: true };

// C0 and C1 controls except tab and line feed, and the bidirectional overrides and isolates, which could make the words
// read differently from what would be sent. A NUL also keeps a text from posing as a stored inline draft.
const UNSAFE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u200e\u200f\u202a-\u202e\u2066-\u2069]/g;

/** The words a link's `text` value puts in the box; null when it names none; `tooLong` past LINK_TEXT_MAX. */
export function readLinkText(raw: string | null | undefined): LinkText | null {
  if (raw == null) return null;
  const text = raw.replace(/\r\n?|[\u2028\u2029]/g, "\n").replace(UNSAFE, "").trim();
  if (!text) return null;
  return [...text].length > LINK_TEXT_MAX ? { tooLong: true } : { text };
}

/** The `text` value of an address's query, or null. */
export function linkTextParam(search: string): string | null {
  return new URLSearchParams(search).get("text");
}

/** The address without `text` (an app path with its other keys), for replacing the current entry once it is applied. */
export function withoutLinkText(path: string, search: string): string {
  const q = new URLSearchParams(search);
  q.delete("text");
  const rest = q.toString();
  return `${path}${rest ? `?${rest}` : ""}`;
}
