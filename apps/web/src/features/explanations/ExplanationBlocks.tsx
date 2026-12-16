import type { ReactNode } from "react";

import type { ExplanationBlock, ExplanationView } from "../../api/client";
import { translate, type Locale } from "../../i18n";

type Item = NonNullable<ExplanationBlock["items"]>[number];

function toneClass(tone: string | undefined): string {
  return tone ? ` explanation__tone--${tone}` : "";
}

function Title({ title }: { title?: string }) {
  return title ? <h4 className="explanation__subtitle">{title}</h4> : null;
}

function Equation({ block }: { block: ExplanationBlock }) {
  const terms = block.terms ?? [];
  if (!terms.length) return null;
  return (
    <ol className="explanation__equation">
      {terms.map((term, index) => (
        <li key={`${index}:${term.label}`} className={term.result ? "explanation__term--result" : undefined}>
          <span className="explanation__muted">{term.label}</span>{" "}
          <strong className={`explanation__tone${toneClass(term.tone)}`}>{term.text}</strong>
        </li>
      ))}
    </ol>
  );
}

type OpenExplanation = (key: string) => void;

/** The row label; a button when the item links to another explanation and the host can open it. */
function ItemLabel({ item, onOpen }: { item: Item; onOpen?: OpenExplanation }) {
  const link = item.explanation_key;
  const text = item.label ?? "";
  if (!link || !onOpen) return <>{text}</>;
  return (
    <button type="button" className="explanation__link" onClick={() => onOpen(link)}>
      {text}
    </button>
  );
}

function Bars({ block, onOpen }: { block: ExplanationBlock; onOpen?: OpenExplanation }) {
  const items = block.items ?? [];
  const scale = block.scale && block.scale > 0 ? block.scale : 1;
  return (
    <>
      <Title title={block.title} />
      <ul className="explanation__list" aria-label={block.title}>
        {items.map((item, index) => {
          if (item.value === undefined) {
            return (
              <li key={`${index}:${item.label}`} className="explanation__row explanation__row--muted">
                <span><ItemLabel item={item} onOpen={onOpen} />
                  {item.detail && <span className="explanation__muted"> ({item.detail})</span>}
                </span>
                <span className="explanation__muted">{item.text}</span>
              </li>
            );
          }
          // Bar length only: the shown number is always item.text.
          const share = Math.min(Math.abs(item.value) / scale, 1) * 50;
          const negative = item.value < 0;
          return (
            <li key={`${index}:${item.label}`} className="explanation__row">
              <span>
                <ItemLabel item={item} onOpen={onOpen} />
                {item.detail ? <span className="explanation__muted"> ({item.detail})</span> : null}
              </span>
              <span className="explanation__bar" aria-hidden="true">
                <span
                  className={`explanation__fill${negative ? " explanation__fill--neg" : ""}`}
                  style={negative ? { right: "50%", width: `${share}%` } : { left: "50%", width: `${share}%` }}
                />
              </span>
              <strong>{item.text}</strong>
            </li>
          );
        })}
      </ul>
    </>
  );
}

function Rows({ block, withTone, onOpen }: { block: ExplanationBlock; withTone?: boolean; onOpen?: OpenExplanation }) {
  const items = block.items ?? [];
  if (!items.length) return null;
  const row = (item: Item, index: number): ReactNode => (
    <li key={`${index}:${item.label ?? ""}:${item.text}`} className={withTone ? `explanation__tone${toneClass(item.tone ?? block.tone)}` : undefined}>
      {item.label ? (
        <span>
          <ItemLabel item={item} onOpen={onOpen} />
          {item.detail ? <span className="explanation__muted"> ({item.detail})</span> : null}
        </span>
      ) : null}
      {item.label ? <strong>{item.text}</strong> : <span>{item.text}</span>}
    </li>
  );
  return (
    <>
      <Title title={block.title} />
      <ul className="explanation__list" aria-label={block.title}>
        {items.map(row)}
      </ul>
    </>
  );
}

function Summary({ block }: { block: ExplanationBlock }) {
  if (!block.text) return null;
  return (
    <>
      <p className={`explanation__lead${block.tone ? ` explanation__tone--${block.tone}` : ""}`}>{block.text}</p>
      {block.action ? <p className={`explanation__action${toneClass(block.tone)}`}>{block.action}</p> : null}
    </>
  );
}

const RENDERERS: Record<string, (block: ExplanationBlock, onOpen?: OpenExplanation) => ReactNode> = {
  summary: (block) => <Summary block={block} />,
  equation: (block) => <Equation block={block} />,
  contributions: (block, onOpen) => <Bars block={block} onOpen={onOpen} />,
  changes: (block, onOpen) => <Rows block={block} withTone onOpen={onOpen} />,
  facts: (block, onOpen) => <Rows block={block} onOpen={onOpen} />,
  notes: (block, onOpen) => <Rows block={block} withTone onOpen={onOpen} />,
  text: (block) => (
    <>
      <Title title={block.title} />
      <p className="explanation__line">{block.text}</p>
    </>
  ),
};

function renderBlock(block: ExplanationBlock, index: number, onOpen?: OpenExplanation): ReactNode {
  const render = Object.hasOwn(RENDERERS, block.type) ? RENDERERS[block.type] : undefined;
  if (!render) return null;
  return (
    <div key={`${index}:${block.type}`} className="explanation__block" data-block-type={block.type}>
      {block.subtitle && block.subtitle !== block.title && <p className="explanation__line">{block.subtitle}</p>}
      {render(block, onOpen)}
    </div>
  );
}

/**
 * Renders the blocks of an explanation. Block types this client does not know
 * are skipped, never rendered and never an error: the server may add types in
 * later contract versions. The client shows only server-formatted text.
 *
 * Levels: 1 (summary) and 2 (main details) are always visible; a missing level
 * counts as 2, so an older server renders exactly as before. Level 3
 * (technical detail) sits inside one collapsed native <details>.
 */
export function ExplanationBlocks({
  view,
  locale = "en",
  onOpenExplanation,
}: {
  view: Pick<ExplanationView, "blocks">;
  locale?: Locale;
  /** When given, rows carrying an explanation_key become buttons that call it with that key. */
  onOpenExplanation?: (key: string) => void;
}) {
  const blocks = view.blocks ?? [];
  const technical = blocks
    .map((block, index) => ({ block, index }))
    .filter(({ block }) => block.level === 3)
    .map(({ block, index }) => renderBlock(block, index, onOpenExplanation))
    .filter((node) => node !== null);
  return (
    <>
      {blocks.map((block, index) => (block.level === 3 ? null : renderBlock(block, index, onOpenExplanation)))}
      {technical.length ? (
        <details className="explanation__more" data-testid="explanation-more">
          <summary className="explanation__more-toggle">{translate(locale, "whyMoreDetails")}</summary>
          <div className="explanation__more-body">{technical}</div>
        </details>
      ) : null}
    </>
  );
}
