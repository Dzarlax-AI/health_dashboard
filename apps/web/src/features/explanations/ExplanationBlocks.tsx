import type { ReactNode } from "react";

import type { ExplanationBlock, ExplanationView } from "../../api/client";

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

function Bars({ block }: { block: ExplanationBlock }) {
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
                <span>{item.label}</span>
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
                {item.label}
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

function Rows({ block, withTone }: { block: ExplanationBlock; withTone?: boolean }) {
  const items = block.items ?? [];
  if (!items.length) return null;
  const row = (item: Item, index: number): ReactNode => (
    <li key={`${index}:${item.label ?? ""}:${item.text}`} className={withTone ? `explanation__tone${toneClass(item.tone ?? block.tone)}` : undefined}>
      {item.label ? (
        <span>
          {item.label}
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

const RENDERERS: Record<string, (block: ExplanationBlock) => ReactNode> = {
  equation: (block) => <Equation block={block} />,
  contributions: (block) => <Bars block={block} />,
  changes: (block) => <Rows block={block} withTone />,
  facts: (block) => <Rows block={block} />,
  notes: (block) => <Rows block={block} withTone />,
  text: (block) => (
    <>
      <Title title={block.title} />
      <p className="explanation__line">{block.text}</p>
    </>
  ),
};

/**
 * Renders the blocks of an explanation. Block types this client does not know
 * are skipped, never rendered and never an error: the server may add types in
 * later contract versions. The client shows only server-formatted text.
 */
export function ExplanationBlocks({ view }: { view: Pick<ExplanationView, "blocks"> }) {
  return (
    <>
      {(view.blocks ?? []).map((block, index) => {
        const render = Object.hasOwn(RENDERERS, block.type) ? RENDERERS[block.type] : undefined;
        if (!render) return null;
        return <div key={`${index}:${block.type}`} className="explanation__block" data-block-type={block.type}>{render(block)}</div>;
      })}
    </>
  );
}
