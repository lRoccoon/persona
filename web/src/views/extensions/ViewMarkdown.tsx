import ReactMarkdown from "react-markdown";
import { isHttps } from "../../lib/extension-ui-presentation";
import { openLink } from "../../lib/links";
import { useLinkManager } from "../../lib/manager-choice";
import { MermaidPre } from "../../ui/Markdown";
import { ReplyQuote } from "../../ui/ReplyBlocks";
import remarkGfm from "../../ui/remark-gfm-parse";

// markdown: only the safe part — headings, paragraphs, lists, emphasis, code, quotes and https links. No HTML, no
// pictures; anything else shows as its text.
// UI version 4 adds GFM's tables and task lists (a pull request's description has them).
// Fenced ```mermaid blocks draw offline via the shared lazy MermaidPre helper and fall back to code on syntax errors.
const MD_ALLOWED = ["p", "h1", "h2", "h3", "ul", "ol", "li", "strong", "em", "del", "code", "pre", "blockquote", "a", "br", "hr", "table", "thead", "tbody", "tr", "th", "td", "input"];

export function ViewMarkdown({ text }: { text: string }) {
  const manager = useLinkManager();
  return (
    <ReactMarkdown
      remarkPlugins={[remarkGfm]}
      allowedElements={MD_ALLOWED}
      unwrapDisallowed
      skipHtml
      urlTransform={(url) => (isHttps(url) ? url : "")}
      components={{
        h1: ({ children }) => <h3>{children}</h3>,
        h2: ({ children }) => <h4>{children}</h4>,
        h3: ({ children }) => <h5>{children}</h5>,
        pre: MermaidPre,
        blockquote: ({ children }) => <ReplyQuote foldable={false}>{children}</ReplyQuote>,
        a: ({ href, children }) =>
          href ? (
            <a
              href={href}
              target="_blank"
              rel="noreferrer noopener"
              onClick={(e) => {
                if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return;
                e.preventDefault();
                openLink(href, undefined, manager);
              }}
            >
              {children}
            </a>
          ) : (
            <span>{children}</span>
          ),
      }}
    >
      {text}
    </ReactMarkdown>
  );
}
