import { tp } from "../../i18n/pages";
import { useEffect, useState, type ReactNode } from "react";
import { ArrowLeft, ArrowUpRight, ChartNoAxesColumn, ChevronDown, HeartPulse, ChartSpline } from "lucide-react";
import { getSession, getScreen } from "../../api/client";
import { AppHeader } from "../../components/AppHeader";
import { translate, type Locale } from "../../i18n";
import { shiftDateIso } from "../metrics/catalog";
import { decodeMetricScreen, type MetricScreen, type Series } from "./metricScreen";
import "./metricScreen.css";

const labels = {
  ru: { observation: "Что изменилось", last: "Последняя запись", empty: "За этот период нет записей", trend: "Динамика за неделю", unavailable: "Пульс во сне пока недоступен", analysis: "Расширенный анализ", readings: "Значения по дням", missing: "Нет записи", latest: "К последней записи", day: "Выбрать день", period: ["7 дней","30 дней","90 дней"] },
  en: { observation: "What changed", last: "Last reading", empty: "No readings in this period", trend: "Weekly change", unavailable: "Night heart rate is unavailable", analysis: "Advanced analysis", readings: "Daily readings", missing: "No reading", latest: "Latest reading", day: "Choose a day", period: ["7 days","30 days","90 days"] },
  sr: { observation: "Šta se promenilo", last: "Poslednji zapis", empty: "Nema zapisa za ovaj period", trend: "Nedeljna promena", unavailable: "Noćni puls nije dostupan", analysis: "Detaljna analiza", readings: "Dnevne vrednosti", missing: "Nema zapisa", latest: "Poslednji zapis", day: "Izaberi dan", period: ["7 dana","30 dana","90 dana"] },
};

const periods = [7, 30, 90] as const;
type Period = typeof periods[number];
type Props = { metric: string; locale: Locale; fallback: (days: Period) => ReactNode };

export function MetricScreenPage({ metric, locale, fallback }: Props) {
  const [days, setDays] = useState<Period>(30);
  const [selection, setSelection] = useState<number>();
  const [admin, setAdmin] = useState<boolean>();
  const [screen, setScreen] = useState<MetricScreen | null>();
  useEffect(() => {
    document.documentElement.lang = locale;
    const controller = new AbortController();
    getSession(controller.signal).then(s => setAdmin(Boolean(s.is_admin))).catch(() => undefined);
    return () => controller.abort();
  }, [locale]);

  useEffect(() => {
    const controller = new AbortController();
    const timer = window.setTimeout(() => { controller.abort(); setScreen(null); }, 3000);
    getScreen({
      path: { key: "metric" },
      query: { catalog: 7, metric, days, lang: locale },
    }, controller.signal)
      .then(raw => {
        if (!controller.signal.aborted) setScreen(decodeMetricScreen(raw, metric, days, locale));
      })
      .catch(() => { if (!controller.signal.aborted) setScreen(null); })
      .finally(() => clearTimeout(timer));
    return () => { controller.abort(); clearTimeout(timer); };
  }, [days, locale, metric]);

  const night = metric === "night_heart_rate";
  if (screen === null && !night) return fallback(days);
  const series = screen?.blocks.find(b => b.type === "metric_series")?.metric_series;
  const copy = labels[locale];
  const Icon = metric.includes("heart_rate") ? HeartPulse : ChartNoAxesColumn;
  return <div className="app-shell" data-locale={locale}>
    <AppHeader locale={locale} isAdmin={admin} />
    <main className="metric-overview" aria-busy={screen === undefined}>
      <a href={`/metrics?lang=${locale}`}><ArrowLeft size={18} />{translate(locale,"metrics")}</a>
      <header>
        <h1><Icon aria-hidden size={25} />{screen === null ? copy.unavailable : screen?.title}</h1>
        <div className="metric-periods">
          {periods.map((n,i) => <button key={n} aria-pressed={n === days}
            onClick={() => { if (n !== days) { setSelection(undefined); setScreen(undefined); setDays(n); } }}>{copy.period[i]}</button>)}
        </div>
      </header>
      {screen === undefined && <p role="status">{tp(locale,"loading")}</p>}
      {screen?.blocks.map(block => block.type === "metric_series"
        ? <CalendarSeries key={block.id} selection={selection} setSelection={setSelection} series={block.metric_series} night={night} catalog={screen.catalog} days={days} locale={locale} />
        : (selection === undefined || block.id === "metric.about") && <section key={block.id} className="metric-story">
          {block.title && <h2>{block.title}</h2>}
          {block.text.paragraphs.map((text,i) => <p key={i}>{text}</p>)}
          {metric === "resting_heart_rate" && block.navigation?.kind === "open_metric" &&
            block.navigation.metric === "night_heart_rate" && typeof block.navigation.label === "string" &&
            block.navigation.label.trim() && <a href={`/metrics/night_heart_rate?lang=${locale}`}>
              {block.navigation.label}<ArrowUpRight size={17} />
            </a>}
        </section>)}
      {!night && !series?.last_available && <a href={`?lang=${locale}&analysis=1&days=${days}`}>{copy.analysis}<ArrowUpRight size={17} /></a>}
    </main>
  </div>;
}

function CalendarSeries({series: s, days, locale, night, catalog, selection, setSelection}: {
  night: boolean; catalog: number;
  series: Series; days: number; locale: Locale;
  selection?: number; setSelection: (value?: number) => void;
}) {
  const copy = labels[locale];
  const fmt = new Intl.DateTimeFormat(locale === "sr" ? "sr-Latn" : locale, { timeZone: "UTC", day: "numeric", month: "short", year: "numeric" });
  const label = (iso: string) => fmt.format(new Date(iso));
  if (s.last_available) {
    const last = <>{copy.last} · <time dateTime={s.last_available}>{label(s.last_available)}</time></>;
    return <section className="metric-readings metric-empty">
      <h2>{copy.empty}</h2>
      <p>{label(s.from)} – {label(s.to)}</p>
      {night ? <p>{last}</p> : <a href={`?lang=${locale}&analysis=1&date=${s.last_available}`}>
        {last}<ArrowUpRight size={17} aria-hidden />
      </a>}
    </section>;
  }
  if (s.kind === "records") {
    return <section className="metric-readings metric-records">
      <p>{s.coverage}</p>
      <table aria-label={copy.readings}><tbody>{s.points.slice().reverse().map(point =>
        <tr key={point.date}>
          <th scope="row"><time dateTime={point.date}>{label(point.date)}</time></th>
          <td>{point.text}</td>
        </tr>
      )}</tbody></table>
    </section>;
  }
  const readings = new Map(s.points.map(p => [p.date,p]));
  const dates = Array.from({length: days}, (_,i) => shiftDateIso(s.from,i));
  const latest = dates.indexOf(s.points[s.points.length - 1].date);
  const selected = selection ?? latest;
  const select = (i: number) => setSelection(i === latest ? undefined : i);
  const date = dates[selected];
  const valueText = readings.get(date)?.text ?? copy.missing;
  const values = s.points.map(p => p.value);
  if (s.kind === "bar") values.push(0);
  const band = s.band;
  if (band) values.push(band.low, band.high);
  const min = Math.min(...values), max = Math.max(...values);
  const x = (i: number) => (i + .5) * 100 / days + "%";
  const y = (v: number) => min === max ? 50 : 94 - 86 * (v-min)/(max-min);
  const number = new Intl.NumberFormat(locale, { maximumFractionDigits: 2 });
  const duration = s.unit === "ч" || s.unit === "hr";
  const tick = (v: number) => duration && v !== 0
    ? s.points.find(p => p.value === v)?.text ?? number.format(v) + " " + s.unit
    : number.format(v);
  return <section className="metric-readings">
    <div className="metric-selection">
      <div><time dateTime={date}>{label(date)}</time><strong>{valueText}</strong></div>
      {selected !== latest && <button onClick={() => select(latest)}>{copy.latest}</button>}
    </div>
    {selected === latest && s.reference && <p className="metric-reference">{s.reference}</p>}
    <div className="metric-chart-area">
      <div className="metric-scale" data-duration={duration} aria-hidden>
        {(max===min ? [min] : [max,min]).map(v => <span style={{top:y(v)+"%"}} key={v}>{tick(v)}</span>)}
      </div>
      <div className="metric-plot">
        <svg width="100%" height="100%" aria-hidden>
          {band && <rect className="metric-band" width="100%" y={y(band.high)+"%"}
            height={(y(band.low)-y(band.high))+"%"} rx={4} />}
          {[8,51,94].map(v => <line key={v} x2="100%" y1={v+"%"} y2={v+"%"} stroke="var(--border)" strokeDasharray="4 4" />)}
          {min < 0 && max > 0 &&
            <line x2="100%" y1={y(0)+"%"} y2={y(0)+"%"} stroke="currentColor" opacity={.5} />}
          <line x1={x(selected)} x2={x(selected)} y1="3%" y2="94%" stroke="currentColor" strokeDasharray="3 4" />
          {dates.map((day,i) => {
            const p = readings.get(day), prev = readings.get(dates[i-1]);
            if (!p) return null;
            const active = selected === i;
            if (s.kind === "bar" && p.value !== 0) return <rect key={day} x={(i+.15)*100/days+"%"}
              width={70/days+"%"} y={Math.min(y(p.value),y(0))+"%"} height={Math.abs(y(p.value)-y(0))+"%"}
              fill="currentColor" opacity={active ? 1 : .52} rx={days===90 ? 1 : 4} />;
            return <g key={day}>
              {s.kind==="line" && prev && <line x1={x(i-1)} x2={x(i)} y1={y(prev.value)+"%"} y2={y(p.value)+"%"} stroke="currentColor" strokeWidth={2}/>}
              <circle cx={x(i)} cy={y(p.value)+"%"} r={active ? 6 : s.points.length <= 7 ? 4 : days===90 ? 2 : 3} fill="currentColor" stroke={active ? "var(--surface)" : "none"} strokeWidth={2}/>
            </g>;
          })}
        </svg>
        <input type="range" min={0} max={days-1} value={selected}
          aria-label={copy.day} aria-valuetext={label(date)+", "+valueText}
          onChange={event => select(event.target.valueAsNumber)} />
      </div>
    </div>
    <div className="metric-dates"><span>{label(s.from)}</span><span>{label(s.to)}</span></div>
    <div className="metric-caption">
      {band && <p className="metric-band-key"><span>{band.label.split(/(\S+\/\S+)/).map((part,i) =>
        i % 2 ? <span className="metric-unit" key={i}>{part}</span> : part
      )}</span></p>}
      <p>{s.coverage}</p>
    </div>
    {s.trend && (catalog === 6 || selection === undefined) && <div className="metric-trend">
      <h2><ChartSpline size={19} aria-hidden />{catalog === 7 ? copy.observation : copy.trend}</h2>
      <p>{s.trend}</p>
    </div>}
    <details>
      <summary>{copy.readings}<ChevronDown size={18} aria-hidden /></summary>
      <table aria-label={copy.readings}><tbody>{dates.slice().reverse().map(day =>
        <tr key={day}><th scope="row">{label(day)}</th><td>{readings.get(day)?.text ?? copy.missing}</td></tr>
      )}</tbody></table>
    </details>
  </section>;
}
