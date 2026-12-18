import { useCallback, useEffect, useState } from "react";
import { ArrowDown, ArrowRight, ArrowUp, ArrowUpRight } from "lucide-react";
import { getScreen, getSession } from "../../api/client";
import type { components } from "../../api/generated/schema";
import { AppHeader } from "../../components/AppHeader";
import { LazyTrendChart } from "../../components/charts/LazyTrendChart";
import type { TrendPoint } from "../../components/charts/TrendChart";
import { type Locale } from "../../i18n";
import { tp } from "../../i18n/pages";
import { shiftDateIso } from "../metrics/catalog";
import "./trendsScreen.css";

type ScreenView = components["schemas"]["ScreenView"];
type Block = ScreenView["blocks"][number];
type Navigation = NonNullable<Block["navigation"]>;

const periods = [7, 30, 90] as const;
type Period = typeof periods[number];
const sections = new Set(["cardio", "activity", "recovery", "sleep"]);

function trendsDaysFromUrl(search: string): Period {
  const n = Number(new URLSearchParams(search).get("days"));
  return (periods as readonly number[]).includes(n) ? n as Period : 30;
}

/** Maps a server navigation to an existing web route; unknown targets render without a link. */
function trendsHref(nav: Navigation | undefined, locale: Locale): string | undefined {
  if (nav?.kind === "open_metric") return nav.metric && /^[a-z0-9_]+$/.test(nav.metric) ? `/metrics/${nav.metric}?lang=${locale}` : undefined;
  if (nav?.kind !== "open_screen") return undefined;
  let path: string | undefined;
  if (nav.screen === "sleep") path = "/sleep";
  else if (nav.screen === "energy") path = "/energy";
  else if (nav.screen === "section" && nav.params?.section && sections.has(nav.params.section)) path = `/${nav.params.section}`;
  return path ? `${path}?lang=${locale}` : undefined;
}

const toneClass = (tone?: string) =>
  tone === "positive" ? "good" : tone === "warning" ? "warn" : tone === "negative" || tone === "danger" ? "danger" : "neutral";

type Props = { locale: Locale };

export function TrendsScreenPage({ locale }: Props) {
  const [days, setDaysState] = useState<Period>(() => trendsDaysFromUrl(window.location.search));
  const [admin, setAdmin] = useState<boolean>();
  const [view, setView] = useState<ScreenView>();
  const [failed, setFailed] = useState(false);
  const [loading, setLoading] = useState(true);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    document.documentElement.lang = locale;
    const controller = new AbortController();
    getSession(controller.signal).then(s => setAdmin(Boolean(s.is_admin))).catch(() => undefined);
    return () => controller.abort();
  }, [locale]);

  useEffect(() => {
    const controller = new AbortController();
    getScreen({ path: { key: "trends" }, query: { catalog: 10, days, lang: locale } }, controller.signal)
      .then(raw => {
        if (controller.signal.aborted) return;
        if (raw && typeof raw === "object" && Array.isArray(raw.blocks)) setView(raw);
        else setFailed(true);
      })
      .catch(() => { if (!controller.signal.aborted) setFailed(true); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [days, locale, attempt]);

  const setDays = useCallback((n: Period) => {
    const url = new URL(window.location.href);
    url.searchParams.set("days", String(n));
    window.history.replaceState({}, "", url);
    setLoading(true);
    setFailed(false);
    setDaysState(n);
  }, []);

  const disabled = view?.enabled === false;
  const blocks = (view?.blocks ?? []).filter(b => b && typeof b.id === "string" && typeof b.type === "string");
  const find = (id: string, type: string) => blocks.find(b => b.id === id && b.type === type);
  const headline = find("trends.headline", "callout")?.callout;
  const compare = find("trends.compare", "comparison");
  const readiness = find("trends.readiness", "stat");
  const history = find("trends.history", "chart_line");
  const sleep = find("trends.sleep_history", "chart_line");
  const list = find("trends.sections", "list");
  const hasContent = Boolean(headline || compare?.comparison || readiness?.stat || history || sleep || list);
  const title = view?.title || tp(locale, "trendsWhatChanged");

  return <div className="app-shell" data-locale={locale}>
    <AppHeader locale={locale} isAdmin={admin} />
    <main className="trends-screen" aria-busy={loading}>
      <header className="trends-screen__head">
        <h1>{title}</h1>
        <div className="trends-screen__periods" role="group" aria-label={tp(locale, "trendsPeriod")}>
          {periods.map(n => <button key={n} type="button" aria-pressed={n === days}
            onClick={() => { if (n !== days) setDays(n); }}>
            {tp(locale, n === 7 ? "trendsDays7" : n === 30 ? "trendsDays30" : "trendsDays90")}
          </button>)}
        </div>
      </header>

      {loading && <p role="status" className="trends-screen__status">{tp(locale, "loading")}</p>}
      {failed && !loading && <div className="notice notice--danger trends-screen__error" role="alert">
        <p>{tp(locale, "trendsLoadError")}</p>
        <button type="button" className="btn" onClick={() => { setLoading(true); setFailed(false); setAttempt(a => a + 1); }}>{tp(locale, "retry")}</button>
      </div>}
      {disabled && <div className="notice trends-screen__disabled" role="status">
        <p>{tp(locale, "trendsDisabled")}</p>
        <a className="btn" href={`/?lang=${locale}`}>{tp(locale, "backToToday")}</a>
      </div>}

      {!disabled && view && <>
        {headline && <section className={`trends-card trends-headline trends-tone--${toneClass(headline.tone)}`}>
          <h2>{headline.title}</h2>
          {headline.body && <p>{headline.body}</p>}
          <NavLink nav={headline.navigation} locale={locale} />
        </section>}

        {compare?.comparison && <section className="trends-card">
          <Comparison block={compare} locale={locale} />
        </section>}

        {readiness?.stat && <section className="trends-card trends-stat" aria-label={readiness.stat.label}>
          <p className="trends-stat__label">{readiness.stat.label}</p>
          <p className="trends-stat__value">
            <strong>{readiness.stat.value_text}</strong>
            {readiness.stat.badge?.text && <span className={`pill pill--${toneClass(readiness.stat.badge.tone)}`}>{readiness.stat.badge.text}</span>}
          </p>
          {readiness.as_of && <time dateTime={readiness.as_of}>{readiness.as_of}</time>}
        </section>}

        {history?.chart_line && <ChartCard block={history} locale={locale} days={days} date={view.date} tone="readiness" />}
        {sleep?.chart_line && <ChartCard block={sleep} locale={locale} days={days} date={view.date} tone="energy" color="var(--today-sleep)" />}

        {list?.list?.rows && list.list.rows.length > 0 && <section className="trends-card">
          {list.title && <h2>{list.title}</h2>}
          <ul className="trends-sections">
            {list.list.rows.map((row, i) => {
              const href = trendsHref(row.navigation, locale);
              const body = <><span><strong>{row.title}</strong>{row.subtitle && <small>{row.subtitle}</small>}</span>{href && <ArrowUpRight size={17} aria-hidden />}</>;
              return <li key={i}>{href ? <a href={href}>{body}</a> : <div>{body}</div>}</li>;
            })}
          </ul>
        </section>}

        {!hasContent && !loading && <p className="trends-screen__status">{tp(locale, "noData")}</p>}
      </>}
    </main>
  </div>;
}

function NavLink({ nav, locale }: { nav?: Navigation; locale: Locale }) {
  const href = trendsHref(nav, locale);
  return href && nav?.label ? <a className="trends-link" href={href}>{nav.label}<ArrowUpRight size={17} aria-hidden /></a> : null;
}

function Comparison({ block, locale }: { block: Block; locale: Locale }) {
  const c = block.comparison!;
  const rows = c.rows ?? [];
  return <>
    {c.period_text && <p className="trends-period">{c.period_text}</p>}
    {rows.length > 0 && <table className="trends-table">
      <caption>{block.title}</caption>
      <thead><tr>
        <th scope="col">{tp(locale, "trendsMetric")}</th>
        <th scope="col">{tp(locale, "trendsNow")}</th>
        <th scope="col">{tp(locale, "trendsBefore")}</th>
        <th scope="col">{tp(locale, "trendsChange")}</th>
        <th scope="col">{tp(locale, "trendsCoverage")}</th>
      </tr></thead>
      <tbody>{rows.map(row => {
        const href = trendsHref(row.navigation, locale);
        return <tr key={row.id}>
          <th scope="row">{href ? <a href={href}>{row.label}</a> : row.label}</th>
          <td data-label={tp(locale, "trendsNow")}>{row.value_text || <span aria-label={tp(locale, "trendsNoValue")}>—</span>}</td>
          <td data-label={tp(locale, "trendsBefore")}>{row.baseline_text || <span aria-label={tp(locale, "trendsNoValue")}>—</span>}</td>
          <td data-label={tp(locale, "trendsChange")}><Change row={row} locale={locale} /></td>
          <td data-label={tp(locale, "trendsCoverage")}>{row.coverage_text}</td>
        </tr>;
      })}</tbody>
    </table>}
    {c.note && <p className="trends-note">{c.note}</p>}
  </>;
}

type ComparisonRow = NonNullable<NonNullable<Block["comparison"]>["rows"]>[number];

/**
 * The change with an arrow for its direction and the colour of the server's
 * verdict: green when better, red when worse, grey when the direction has no
 * good side or the change is within the usual range.
 */
function Change({ row, locale }: { row: ComparisonRow; locale: Locale }) {
  const Arrow = row.trend === "up" ? ArrowUp : row.trend === "down" ? ArrowDown : row.trend === "flat" ? ArrowRight : undefined;
  const tone = row.tone === "positive" ? "good" : row.tone === "warning" || row.tone === "negative" ? "bad" : "neutral";
  return <span className={`trends-change trends-change--${tone}`}>
    <span className="trends-change__value">
      {Arrow && <Arrow size={16} strokeWidth={2.5} aria-hidden />}
      {row.change_text || <span aria-label={tp(locale, "trendsNoValue")}>—</span>}
    </span>
    <small className="trends-change__status">{row.status_text}</small>
  </span>;
}

function ChartCard({ block, locale, days, date, tone, color }: {
  block: Block; locale: Locale; days: number; date?: string; tone: "readiness" | "energy"; color?: string;
}) {
  const chart = block.chart_line!;
  const key = chart.series?.[0]?.id;
  const label = chart.accessibility_label || block.title || "";
  const fmt = new Intl.DateTimeFormat(locale === "sr" ? "sr-Latn" : locale, { timeZone: "UTC", day: "numeric", month: "short" });
  const byDate = new Map((chart.points ?? []).map(p => [p.date, p]));
  const last = [...byDate.keys()].sort().at(-1);
  const end = date && (!last || date >= last) ? date : last;
  const data: TrendPoint[] = [];
  if (key && end) {
    for (let i = days - 1; i >= 0; i--) {
      const d = shiftDateIso(end, -i);
      const p = byDate.get(d);
      const v = p?.values?.[key];
      data.push({ label: fmt.format(new Date(d)), value: typeof v === "number" ? v : null, text: p?.text });
    }
  }
  return <section className="trends-card">
    {block.title && <h2>{block.title}</h2>}
    {chart.caption && <p className="trends-note">{chart.caption}</p>}
    <LazyTrendChart ariaLabel={label} data={data} tone={tone} color={color}
      {...(chart.unit === "hours" ? { axisMin: 0, tickSuffix: ` ${tp(locale, "trendsHoursShort")}` } : {})} />
    {chart.coverage_text && <p className="trends-coverage">{chart.coverage_text}</p>}
  </section>;
}
