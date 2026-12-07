// Sent comment previews load with the first message that carries them.
import { COMMENT_IMAGE_POSITIONS, parseCommentBlock } from "../../lib/comments";
import { openSpot } from "../../lib/open-comment-spot";
import { getSession } from "../../lib/store";
import type { Item } from "../../lib/types";
import { fileCommentPanel, goToComment, SentCommentsChip, type SentComment } from "./CommentCard";
import { QuoteBlock } from "./Quote";
import { jumpToSentComment } from "./sent-comment-source";

export function SentQuoteComments({ blocks, mid, sid, images, imageOwner }: {
  blocks: readonly string[]; mid?: string; sid?: string; images?: readonly Item[]; imageOwner?: string;
}) {
  const parsed = blocks.map(parseCommentBlock);
  const first = parsed.findIndex((q) => q?.comment);
  const comments: SentComment[] = [];
  const cwd = mid && sid ? getSession(mid, sid)?.cwd : undefined;
  // Positions in a merged bubble are relative to the comment's own input record.
  const owner = imageOwner?.split("#")[0];
  const inputImages = owner ? images?.filter((image) => image.id.split("#")[0] === owner) : images;
  for (const [i, q] of parsed.entries()) {
    if (!q?.comment) continue;
    const { spot, file, image, element: el } = q.comment;
    // the path the agent read is relative to the session's folder; with the folder known it opens again
    let open: SentComment["open"];
    if (spot && mid && cwd) {
      open = () => { openSpot({ ...spot, mid, sid, cwd, path: spot.diff || spot.file.startsWith("/") ? spot.path : `${cwd.replace(/\/+$/, "")}/${spot.file}` }); };
    } else if ((image && mid && sid) || fileCommentPanel(file, mid, sid)) {
      open = () => { goToComment(q, { mid, sid }); };
    } else if (el && mid && sid && cwd && URL.canParse(el.url, "http://localhost")) {
      const port = Number(new URL(el.url, "http://localhost").port);
      if (port) open = () => { goToComment({ ...q, comment: { ...q.comment!, element: { ...el, mid, sid, cwd, port } } }); };
    } else if (!spot && !file && !image && !el && q.text.trim()) {
      open = (origin) => jumpToSentComment(origin, q.text);
    }
    const positions = inputImages?.length ? COMMENT_IMAGE_POSITIONS.exec(blocks[i].split("\n", 2)[1] ?? "")?.[1] : undefined;
    const attachments = positions && inputImages
      ? [...new Set(positions.split(", ").map(Number))].flatMap((position) => inputImages[position - 1] ?? [])
      : undefined;
    comments.push({ quote: q, n: comments.length + 1, open, images: attachments });
  }
  return parsed.map((q, i) => q?.comment
    ? i === first && <SentCommentsChip key={i} comments={comments} mid={mid} sid={sid} />
    : <QuoteBlock key={i} text={blocks[i]} />);
}
