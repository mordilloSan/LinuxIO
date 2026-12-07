import { Icon } from "@iconify/react";
import {
  type ComponentProps,
  type ReactElement,
  type ReactNode,
  createContext,
  isValidElement,
  use,
  useEffect,
  useRef,
  useState,
} from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";

import { languageForFence } from "@/components/editor/languageNames";
import AppButton from "@/components/ui/AppButton";
import {
  AppCopyResultIcon,
  AppCopyResultStatus,
} from "@/components/ui/AppCopyResult";
import AppTooltip from "@/components/ui/AppTooltip";
import {
  COPY_RESULT_LABEL,
  useCopyResult,
} from "@/components/ui/useCopyResult";

import type { HighlightSpan } from "./highlight";

// ponytail: 20k-char ceiling; highlight completed lines only if this bites
const MAX_HIGHLIGHT_CHARS = 20_000;

// Loaded on demand so the CodeMirror stack stays out of the route's initial
// chunk. Module scope because React Compiler skips components with import().
const loadHighlight = () => import("./highlight");

// Fences whose body is a command for a shell, not its output.
const SHELL_FENCES = new Set(["bash", "sh", "shell", "zsh"]);

/**
 * Set by a page that can hand a command to the terminal: shell blocks under
 * it get an "Open in terminal" button. Without it (a plugin pane, a side
 * question) code can only be copied. `newTab` is the user asking for the
 * terminal beside the chat, with the middle button or Ctrl.
 */
export const OpenInTerminalContext = createContext<
  ((command: string, newTab: boolean) => void) | null
>(null);

function CodeBlock({ children }: { children?: ReactNode }) {
  const openInTerminal = use(OpenInTerminalContext);
  const preRef = useRef<HTMLPreElement>(null);
  const { copy, result: copyResult } = useCopyResult();
  const [highlighted, setHighlighted] = useState<{
    spans: HighlightSpan[];
    text: string;
  } | null>(null);
  // react-markdown renders a fence as <pre><code class="language-x">text</code></pre>.
  const codeProps = isValidElement(children)
    ? (children as ReactElement<{ children?: ReactNode; className?: string }>)
        .props
    : undefined;
  const text =
    typeof codeProps?.children === "string" ? codeProps.children : null;
  // The fence's trailing newline is not code; it is re-appended as plain tail.
  const body = text?.replace(/\n$/, "") ?? null;
  const fence = /language-(\S+)/.exec(codeProps?.className ?? "")?.[1] ?? "";
  const lang = languageForFence(fence);

  useEffect(() => {
    if (body === null || !lang || body.length > MAX_HIGHLIGHT_CHARS) return;
    let stale = false;
    loadHighlight()
      .then(({ highlightCode }) => (stale ? null : highlightCode(body, lang)))
      .then((spans) => {
        if (spans && !stale) setHighlighted({ spans, text: body });
      })
      .catch(() => {});
    return () => {
      stale = true;
    };
  }, [body, lang]);
  // While a streamed block grows, keep the last spans and show the new text
  // unclassed, so colours do not drop out until the next highlight lands.
  const shown =
    highlighted && body !== null && body.startsWith(highlighted.text)
      ? highlighted
      : null;
  return (
    <div className="assistant-code">
      <div className="assistant-code__bar">
        <span className="assistant-code__lang">{fence || "code"}</span>
        <div className="assistant-code__actions">
          <AppButton
            aria-label="Copy code"
            className="assistant-code__copy"
            color="inherit"
            data-state={copyResult ?? undefined}
            onClick={() => {
              const code = preRef.current?.textContent ?? "";
              copy(code.replace(/\n$/, ""));
            }}
            size="small"
            startIcon={<AppCopyResultIcon result={copyResult} size={14} />}
          >
            {copyResult ? COPY_RESULT_LABEL[copyResult] : "Copy"}
          </AppButton>
          <AppCopyResultStatus result={copyResult} />
          {openInTerminal && body && SHELL_FENCES.has(fence) ? (
            <AppTooltip title="Middle-click, or Ctrl+click (Cmd on a Mac), for a terminal in a tab of its own">
              <AppButton
                // A button has no "open in new tab" of its own.
                onAuxClick={(event) => {
                  if (event.button === 1) openInTerminal(body, true);
                }}
                onClick={(event) =>
                  openInTerminal(body, event.ctrlKey || event.metaKey)
                }
                // The middle button would start the browser's autoscroll.
                onMouseDown={(event) => {
                  if (event.button === 1) event.preventDefault();
                }}
                // On Linux, Chromium pastes the selected text where the caret
                // is (the composer, which kept the focus) when the middle
                // button comes up off a link; auxclick still follows.
                onMouseUp={(event) => {
                  if (event.button === 1) event.preventDefault();
                }}
                size="small"
                startIcon={<Icon icon="mdi:console" width={14} />}
              >
                Open in terminal
              </AppButton>
            </AppTooltip>
          ) : null}
        </div>
      </div>
      <pre ref={preRef}>
        {shown && text !== null ? (
          <code className={codeProps?.className}>
            {shown.spans.map((span, i) => (
              <span className={span.className} key={i}>
                {span.text}
              </span>
            ))}
            {text.slice(shown.text.length)}
          </code>
        ) : (
          children
        )}
      </pre>
    </div>
  );
}

function ExternalLink({
  node: _node,
  ...props
}: ComponentProps<"a"> & { node?: unknown }) {
  return <a {...props} rel="noopener noreferrer" target="_blank" />;
}

// Images become links: an <img> would fetch a URL the agent chose, with no click.
const components = {
  a: ExternalLink,
  img: ({ src, alt }: ComponentProps<"img">) => (
    <ExternalLink href={typeof src === "string" ? src : undefined}>
      {alt || src}
    </ExternalLink>
  ),
  pre: CodeBlock,
  // A wide table scrolls by itself: a transcript row clips what overflows it.
  table: ({
    node: _node,
    ...props
  }: ComponentProps<"table"> & { node?: unknown }) => (
    <div className="assistant-markdown__table">
      <table {...props} />
    </div>
  ),
};

/** Agent text as GitHub-flavoured Markdown; raw HTML is not rendered. */
export default function MarkdownBlock({ text }: { text: string }) {
  return (
    <div className="assistant-markdown">
      <ReactMarkdown components={components} remarkPlugins={[remarkGfm]}>
        {text}
      </ReactMarkdown>
    </div>
  );
}
