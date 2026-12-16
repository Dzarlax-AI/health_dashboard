import { isMetricDate } from "./metricScreen";
import { useScreenExplanation } from "./useScreenExplanation";
import { Activity, ArrowLeft, Bed, Footprints, HeartPulse, Moon, Timer, Wind } from "lucide-react";
import type { ExplanationView } from "../../api/client";
import { translate, type Locale } from "../../i18n";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import type { PanelScreen } from "./scoreData";
import "./metricPanels.css";

function Panel({view, data, locale}: {view: ExplanationView; data: PanelScreen; locale: Locale}) {
  const load = useScreenExplanation(view,data);
  const blocks = view.blocks ?? [];
  const summary = blocks.find(b => b.type === "summary");
  const context = view.key === "activity" && blocks.find(b => b.type === "text" && b.level === 2)?.text;
  const facts = blocks.find(b => (b.level !== 3 || view.key === "sleep_need") &&
    ["facts","changes","contributions"].includes(b.type) && b.items?.length);
  const need = view.key === "sleep_need";

  const note = blocks.find(b => b.type === "notes" && b.level === 2)?.items?.[0]?.text;
  const title = view.key === "sleep_score" ? translate(locale, "sleepQuality")
    : view.key === "sleep_duration" ? translate(locale, "sleepDuration") : view.title;
  const icons: Record<string,typeof Activity> = {
    sleep_score:Moon, sleep_need:Bed, sleep_duration:Timer, activity:Footprints, cardio:HeartPulse,
    stress:Wind, strain:Activity,
  };
  const Icon = icons[view.key] ?? Activity;
  const format = new Intl.DateTimeFormat(locale === "sr" ? "sr-Latn" : locale,
    {timeZone:"UTC",day:"numeric",month:"long",year:"numeric"});
  const kpis = view.key === "activity" ? data.blocks.find(b => b?.id === "section.kpis" &&
    b.type === "value_cards")?.value_cards?.items : undefined;
  const rows = Array.isArray(kpis) ? kpis.filter(item =>
    typeof item?.title === "string" && item.title && typeof item.value_text === "string" && item.value_text &&
    item.navigation?.metric !== "step_count" && item.title !== data.hero?.ring?.caption &&
    item.value_text !== view.value.text && (!item.as_of || isMetricDate(item.as_of))
  ).map(item => ({
    label:item.title, text:item.value_text,
    detail:[item.as_of && item.as_of !== view.date ? format.format(new Date(item.as_of)) : "",
      typeof item.subtitle === "string" ? item.subtitle : ""].filter(Boolean).join(" · "),
  })) : facts?.items?.filter(item => !need || item.text !== view.value.text).slice(0,need ? 2 : 3);
  return <article className="metric-panel" data-panel={view.key}>
    <div className="mp-heading">
      <Icon size={20} aria-hidden/>
      <h2>{title}</h2>
      <ExplanationPanel locale={locale} compact explanationKey={view.key} date={view.date} subject={title} load={load}/>
    </div>
    <div className="mp-body">
      <div className="mp-value">{view.value.text && <strong>{view.value.text}{view.key === "sleep_score" && <small> {translate(locale,"scoreOutOf")}</small>}</strong>}<time dateTime={view.date}>{format.format(new Date(view.date))}</time></div>
      <div>{(!need || !rows?.length) && <p>{summary?.text}</p>}{context && context !== summary?.text && <p>{context}</p>}</div>
    </div>
    {!!rows?.length && <dl>{rows.map((item,i)=>
      <div key={i}>
        {item.label && <dt>{item.label}</dt>}
        <dd>{item.text}</dd>
        {item.detail && <dd className="mp-detail">{item.detail}</dd>}
      </div>
    )}</dl>}
    {note && <p className="mp-note">{note}</p>}
  </article>;
}

export function MetricPanels({data,locale,heading=true}: {data:PanelScreen;locale:Locale;heading?:boolean}) {
  return <div className="metric-panels" data-domain={data.key}>
    {heading && <div className="mp-header">
      <a href={"/?lang="+locale} aria-label={translate(locale,"healthDetailBack")}><ArrowLeft/></a>
      <h1>{data.title}</h1>
    </div>}
    <div className="mp-grid">{data.panels.map(view=>
      <Panel key={view.key+view.date} view={view} data={data} locale={locale} />
    )}</div>
  </div>;
}
