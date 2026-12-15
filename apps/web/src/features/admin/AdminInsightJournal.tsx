import { useEffect, useState } from "react";

import { ClientApiError } from "../../api/client";
import { getInsightJournal } from "../../api/operations";
import type { components } from "../../api/generated/schema";
import type { Locale } from "../../i18n";
import { journalLabel } from "./journalLabels";

type Page = components["schemas"]["InsightJournalPage"];
type Entry = NonNullable<Page["items"]>[number];
type Props = { locale: Locale };
const slots = ["overall", "sleep", "recovery", "energy", "workout"] as const;
const outcomes = ["saved", "rejected", "failed", "superseded", "empty", "pending"] as const;

function money(cost?: number | null) {
  return cost == null ? "—" : "$" + cost.toFixed(6);
}

function JournalData({ locale, query, children }: Props & {
  query: string;
  children: (page: Page) => React.ReactNode;
}) {
  const [state, setState] = useState<Page | "loading" | "error" | "unavailable">("loading");
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    async function read() {
      try {
        const page = await getInsightJournal(query, signal);
        if (!signal.aborted) setState(page);
      } catch (error) {
        if (!signal.aborted) setState(error instanceof ClientApiError && error.status === 403 ? "unavailable" : "error");
      }
    }
    void read();
    return () => controller.abort();
  }, [query]);
  if (typeof state === "string") {
    return <div role="status" className="notice">{journalLabel(locale, state)}</div>;
  }
  return state.items?.length ? children(state) :
    <div className="notice">{journalLabel(locale, "none")}</div>;
}

function Attempt({ entry, locale }: Props & { entry: Entry }) {
  const [open, setOpen] = useState(false);
  const [now] = useState(Date.now);
  const outcome = entry.outcome === "pending" && now - Date.parse(entry.started_at) > 600000
    ? "interrupted"
    : outcomes.find(key => key === entry.outcome);
  const rejected = outcome === "rejected";
  return (
    <div className="field">
      <div className="panel__header">
        <div className="btn-row">
          <strong>{journalLabel(locale, "attempt")} {entry.number}</strong>
          <time dateTime={entry.started_at}>
            {new Date(entry.started_at).toLocaleString(locale)}
          </time>
          <span className="pill">{outcome ? journalLabel(locale, outcome) : entry.outcome}</span>
          {entry.author.model}
        </div>
        <button className="btn btn--small" type="button" aria-expanded={open}
          onClick={() => setOpen(!open)}>
          {journalLabel(locale, open ? "hide" : "details")}
        </button>
      </div>
      {entry.reason && <small>{journalLabel(locale, "reason")} · <code>{entry.reason}</code></small>}
      {open && <JournalData locale={locale} query={new URLSearchParams({ id: entry.id }).toString()}>
        {page => {
          const item = page.items?.find(row => row.id === entry.id);
          if (!item) return <div role="alert">{journalLabel(locale, "error")}</div>;
          return <>
            {(rejected || item.outcome === "rejected") &&
              <div className="notice notice--warn">{journalLabel(locale, "warning")}</div>}
            {item.title && <strong>{item.title}</strong>}
            <div style={{ whiteSpace: "pre-wrap" }}>{item.text || journalLabel(locale, "empty")}</div>
            {item.excerpt && <blockquote>{item.excerpt}</blockquote>}
            {item.action && <div>{item.action}</div>}
            {item.workout_id && <small>{journalLabel(locale, "workout")} · {item.workout_id}</small>}
            {!!item.facts?.length && <div>
              <strong>{journalLabel(locale, "facts")}</strong>
              {item.facts.map(fact => <div key={fact.id}><code>{fact.id}</code> · {fact.value}</div>)}
            </div>}
            <div className="field-grid field-grid--two">
              {(["author", "review"] as const).map(key => {
                const stage = item[key];
                const revision = key === "author" ? item.prompt_revision : item.review_revision;
                return <div key={key} className="notice">
                  <strong>{journalLabel(locale, key)}</strong>
                  <div>{[stage.provider, stage.model, stage.effort].filter(Boolean).join(" · ") || "—"}</div>
                  <div>{journalLabel(locale, "calls")} · {stage.calls} · {stage.ms} ms</div>
                  <div>{journalLabel(locale, "tokens")} · {stage.input_tokens} / {stage.cached_tokens} / {stage.output_tokens}</div>
                  <div>{journalLabel(locale, "cost")} · {money(stage.cost_usd)} {stage.tariff}</div>
                  <div>{journalLabel(locale, "prompt")} · {revision || "—"}</div>
                </div>;
              })}
            </div>
          </>;
        }}
      </JournalData>}
    </div>
  );
}

function Runs({ items, locale }: Props & {items: Entry[]}) {
  const runs = new Map<string, Entry[]>();
  for (const entry of items) {
    const group = runs.get(entry.run_id) ?? [];
    group.push(entry);
    runs.set(entry.run_id, group);
  }
  const stages = items.flatMap(item => [item.author, item.review]);
  const costs = stages.flatMap(stage => stage.cost_usd == null ? [] : [stage.cost_usd]);
  const partial = stages.some(stage => stage.calls > 0 && stage.cost_usd == null);
  const ms = stages.reduce((sum, stage) => sum + stage.ms, 0);
  return <>
    <div className="kpi-strip">
      <div className="kpi-box"><span>{journalLabel(locale, "attempts")}</span><strong>{items.length}</strong></div>
      <div className="kpi-box"><span>{journalLabel(locale, "time")}</span><strong>{(ms / 1000).toFixed(2)}</strong></div>
      <div className="kpi-box">
        <span>{journalLabel(locale, "cost")}</span>
        <strong>{money(costs.length ? costs.reduce((a,b) => a+b) : undefined)}</strong>
        {partial && <small>{journalLabel(locale, "partial")}</small>}
      </div>
    </div>
    {Array.from(runs, ([id, entries]) => {
      const first = entries[0];
      const slot = slots.find(key => key === first.slot);
      return <article key={id} className="panel" style={{ overflowWrap: "anywhere" }}>
        <h3 className="panel__title">{first.date} · {slot ? journalLabel(locale, slot) : first.slot} · {first.lang}</h3>
        {entries.sort((a,b) => a.number - b.number).map(entry =>
          <Attempt entry={entry} key={entry.id} locale={locale} />)}
      </article>;
    })}
  </>;
}

export function AdminInsightJournal({ locale }: Props) {
  const [filters, setFilters] = useState("");
  const [pages, setPages] = useState([""]);
  const [reload, setReload] = useState(0);
  const query = new URLSearchParams(filters);
  const cursor = pages[pages.length - 1];
  if (cursor) query.set("cursor", cursor);
  return <>
    <section className="panel">
      <div className="panel__header">
        <h2 className="panel__title">{journalLabel(locale, "journal")}</h2>
        <span>{journalLabel(locale, "scope")}</span>
      </div>
      <form className="btn-row" onSubmit={event => {
        event.preventDefault();
        const params = new URLSearchParams();
        new FormData(event.currentTarget).forEach((value, key) => {
          if (value) params.set(key, String(value));
        });
        setFilters(params.toString());
        setPages([""]);
        setReload(n => n + 1);
      }}>
        {(["from","to"] as const).map(key => <label className="field" key={key}>
          {journalLabel(locale, key)}
          <input name={key} type="date" className="field__input" />
        </label>)}
        {(["slot","outcome"] as const).map(key => <label className="field" key={key}>
          {journalLabel(locale, key)}
          <select name={key} className="field__select">
            <option value="">{journalLabel(locale, "all")}</option>
            {(key === "slot" ? slots : outcomes).map(value =>
              <option key={value} value={value}>{journalLabel(locale, value)}</option>)}
          </select>
        </label>)}
        <button type="submit" className="btn">{journalLabel(locale, "apply")}</button>
      </form>
    </section>
    {pages.length > 1 && <button type="button" className="btn" onClick={() => setPages(pages.slice(0,-1))}>
      {journalLabel(locale, "previous")}
    </button>}
    <JournalData locale={locale} query={query.toString()} key={JSON.stringify([query.toString(), reload])}>
      {page => <>
        <Runs locale={locale} items={page.items ?? []} />
        {page.next_cursor && <button type="button" className="btn"
          onClick={() => setPages([...pages, page.next_cursor!])}>{journalLabel(locale, "next")}</button>}
      </>}
    </JournalData>
  </>;
}
