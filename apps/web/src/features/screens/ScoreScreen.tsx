import { useEffect, useState, type ReactNode } from "react";
import { ArrowLeft, CalendarDays, HeartPulse, Zap } from "lucide-react";
import { getScreen, type ExplanationBlock, type ExplanationView } from "../../api/client";
import { AppHeader } from "../../components/AppHeader";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import { ExplanationBlocks } from "../explanations/ExplanationBlocks";
import { translate, type Locale } from "../../i18n";
import { isMetricDate } from "./metricScreen";
import "./scoreScreen.css";

import { useScreenExplanation } from "./useScreenExplanation";
import { MetricPanels } from "./MetricPanels";
import { panelScreen, type PanelScreen, supportsScore, type Domain, type ScoreScreenData } from "./scoreData";
export type { ScoreScreenData } from "./scoreData";

type Day = NonNullable<ScoreScreenData["timeline"]>[number];
type Timed = Day["points"][number];

export function ScoreRoute({domain,locale,children}:{
  domain: Domain; locale: Locale; children:(score?: ScoreScreenData, panels?: PanelScreen) => ReactNode;
}) {
  const [data,setData] = useState<Awaited<ReturnType<typeof getScreen>> | null>();
  useEffect(() => {
    const controller = new AbortController();
    const timer = window.setTimeout(() => { controller.abort(); setData(null); }, 3000);
    const energy = domain === "energy";
    const sleep = domain === "sleep";
    getScreen({
      path: { key: energy ? "energy" : sleep ? "sleep" : "section" },
      query: { catalog:domain === "recovery" ? 8 : 9, lang:locale, ...(energy ? {days:14} : sleep ? {} : {section:domain, days:30}) },
    }, controller.signal).then(result => {
      if (!controller.signal.aborted) setData(result ?? null);
    }).catch(() => {
      if (!controller.signal.aborted) setData(null);
    }).finally(() => clearTimeout(timer));
    return () => { controller.abort(); clearTimeout(timer); };
  }, [domain,locale]);
  return data === undefined ? <div className="app-shell" data-locale={locale}>
    <AppHeader locale={locale} inboxUnreadCount={null}/>
    <main className="health-detail-page" role="status">{translate(locale,"loadingTitle")}</main>
  </div>
    : children(data && supportsScore(data, domain, locale) ? data : undefined, data ? panelScreen(data,domain,locale) : undefined);
}

function Switch({ labels, active, select }: { labels: string[]; active: number; select: (index: number) => void }) {
  return <div className="sc-switch">{labels.map((label,i) =>
    <button type="button" key={label} aria-pressed={active===i} onClick={() => select(i)}>{label}</button>
  )}</div>;
}

function minute(time:string) {
  const [h,m]=time.split(":").map(Number);
  return h*60+m;
}

function Timeline({ block }: { block: {title:string; days:Day[]} }) {
  const [index,setIndex]=useState(0);
  const [picked,setPicked]=useState<number>();
  const points: Timed[]=[];
  for (const p of block.days[index]?.points ?? []) {
    if (!p || !/^([01]\d|2[0-3]):[0-5]\d$/.test(p.time) || !Number.isFinite(p.value) || p.value<0 || p.value>100) continue;
    if (!points.length || p.time>points[points.length-1].time) points.push(p);
  }
  const current=picked ?? points.length-1;
  const point=points[current];
  const first=minute(points[0]?.time ?? "00:00");
  const duration=Math.max(1,minute(points.at(-1)?.time ?? "00:00")-first);
  const x=(p:Timed)=>points.length===1 ? 50 : 100*(minute(p.time)-first)/duration;
  const low=Math.max(0,Math.floor(Math.min(...points.map(p=>p.value),100))-6);
  const high=Math.min(100,Math.ceil(Math.max(...points.map(p=>p.value),0))+6);
  const y=(v:number)=>100*(high-v)/(high-low);
  const segments:Timed[][]=[];
  for (const p of points) {
    const prev=segments.at(-1)?.at(-1);
    if (!prev || minute(p.time)-minute(prev.time)>90) segments.push([]);
    segments.at(-1)?.push(p);
  }
  return <section className="sc-card sc-timeline">
    <div className="sc-head"><h2>{block.title}</h2><Switch labels={block.days.map(d=>d.label)} active={index}
      select={i=>{setIndex(i);setPicked(undefined);}} /></div>
    {point && <>
      <div className="sc-readout"><strong>{point.value}</strong><span>{point.time}</span></div>
      <div className="sc-graph">
        {[high,Math.round((high+low)/2),low].map(v=><span key={v} className="sc-rule" style={{top:y(v)+"%"}}><i>{v}</i></span>)}
        <svg aria-hidden="true" width="100%" height="100%" viewBox="0 0 100 100" preserveAspectRatio="none">
          <defs><linearGradient id="sc-fill" x1="0" y1="0" x2="0" y2="1"><stop stopColor="currentColor" stopOpacity=".24"/><stop offset="1" stopColor="currentColor" stopOpacity=".015"/></linearGradient></defs>
          {segments.map(seg=>{
            const path=seg.map(p=>x(p)+","+y(p.value)).join(" ");
            return <g key={seg[0].time}>
              <polygon points={x(seg[0])+",100 "+path+" "+x(seg[seg.length-1])+",100"} fill="url(#sc-fill)"/>
              <polyline points={path} fill="none" stroke="currentColor" strokeWidth="3" vectorEffect="non-scaling-stroke" strokeLinejoin="round"/>
            </g>;
          })}
        </svg>
        <div className="sc-guide" style={{left:x(point)+"%"}}/>
        {points.map((p,i)=><button type="button" className="sc-dot" key={p.time}
          aria-label={p.time+" · "+p.value} aria-pressed={current===i} onClick={()=>setPicked(i)}
          style={{left:x(p)+"%",top:y(p.value)+"%"}}/>)}
        {points.filter((p,i)=>i===0 || i===points.length-1 ||
          (x(p)>22 && x(p)<78 && x(p)-x(points[i-1])>20)).map(p=>
            <small key={p.time} style={points.length > 1 && p === points.at(-1) ? {right:-12,transform:"none"} : {left:x(p)+"%"}}>{p.time}</small>)}
      </div>
    </>}
  </section>;
}

const copy = {
  ru:{timeline:"Энергия в течение дня", factors:"Что изменилось", energy:"Расход энергии"},
  en:{timeline:"Energy through the day", factors:"What changed", energy:"Energy used"},
  sr:{timeline:"Energija tokom dana", factors:"Šta se promenilo", energy:"Potrošena energija"},
};

function Factors({view,locale,panels}:{view:ExplanationView;locale:Locale;panels?:PanelScreen}) {
  const [index,set] = useState(0);
  const energy = view.key === "energy";
  const blocks = view.blocks ?? [];
  const byId = (id:string) => blocks.find(b => b.id === id && (b.items?.length || b.text));
  const choices = (energy ? [byId("energy.drain") ?? byId("energy.balance")]
    : [byId("readiness.baseline"),byId("readiness.previous")]).filter((b): b is ExplanationBlock => !!b);
  const choice = choices[index] ?? choices[0];
  const load = useScreenExplanation(view,panels);
  const scale = choice?.scale ?? Math.max(1,...(choice?.items ?? []).map(item => Math.abs(item.value ?? 0)));
  const compact = choice && {...choice, level:2 as const, title:undefined, subtitle:undefined, scale,
    type: !choice.items?.length ? "text" : choice.items.some(item=>item.value !== undefined) ? "contributions" : choice.type};
  return <section className="sc-card sc-explain">
    <h2>{choice ? (energy ? choice.title || copy[locale].energy : copy[locale].factors) : view.title}</h2>
    <ExplanationPanel compact locale={locale} subject={view.title} date={view.date} explanationKey={view.key}
      load={load} preview={open => compact && <>
        {choices.length > 1 && <Switch labels={choices.map(b=>b.tab_label || b.title || "")} active={index} select={set}/>}
        {choice.subtitle && <p>{choice.subtitle}</p>}
        <div className="sc-breakdown" aria-live="polite">
          <ExplanationBlocks locale={locale} view={{blocks:[compact]}} onOpenExplanation={open}/>
        </div>
      </>} />
  </section>;
}

export function ScoreScreen({data,locale,panels}:{data:ScoreScreenData;locale:Locale;panels?:PanelScreen}){
  const energy=data.key==="energy";
  const Icon=energy?Zap:HeartPulse;
  const hero=data.hero.ring;
  const e=data.explanation;
  const fmt=new Intl.DateTimeFormat(locale === "sr" ? "sr-Latn" : locale,{timeZone:"UTC",day:"numeric",month:"long"});
  const date=(day:string)=>fmt.format(new Date(day));
  const summary=e.blocks?.find(b=>b.type==="summary")?.text;
  const verdict=data.blocks.find(b=>b.id==="energy.verdict")?.callout;
  const cards=data.blocks.flatMap(b=>b.type==="value_cards" && !(b.id==="energy.load" && panels?.panels.length===2) && Array.isArray(b.value_cards?.items)
    ? b.value_cards.items.filter(item=>item?.title && item.value_text).map(item=>({...item,as_of:item.as_of || b.as_of})) : []);
  const days=energy && Array.isArray(data.timeline) ? data.timeline.filter(d=>d?.label && isMetricDate(d.date) &&
    Array.isArray(d.points) && d.points.length) : [];
  return <div className="sc-page" data-domain={data.key}>
    <header><a href={"/?lang="+locale} aria-label={translate(locale,"healthDetailBack")}><ArrowLeft/></a>
      <h1>{data.title}</h1><span><CalendarDays size={17}/>{date(e.date)}</span></header>
    <div className="sc-grid">
      <section className="sc-card sc-hero">
        <div className="sc-ring">
          <svg viewBox="0 0 120 120" aria-hidden="true">
            <circle cx="60" cy="60" r="54" fill="none" stroke="var(--border)" strokeWidth="8"/>
            {hero.fraction !== undefined && <circle cx="60" cy="60" r="54" fill="none" stroke="currentColor" strokeWidth="8" pathLength="100" strokeDasharray={hero.fraction*100+" 100"} strokeLinecap="round" transform="rotate(-90 60 60)"/>}
          </svg>
          <div><Icon/><strong>{hero.value_text}</strong><small>{energy ? hero.caption : translate(locale,"scoreOutOf")}</small></div>
        </div>
        <div>{verdict?.title && <h2>{verdict.title}</h2>}<p>{verdict?.body || summary}</p></div>
      </section>
      <Factors panels={panels} key={e.key+e.date+e.rule_version} view={e} locale={locale}/>
      {cards.length>0 && <section className="sc-card sc-values" aria-label={translate(locale,"healthDetailMain")}>
        <div>{cards.map((item,i)=><div key={i}>
          <span>{item.title}</span><strong>{item.value_text}</strong>
          {item.as_of && item.as_of!==e.date && isMetricDate(item.as_of) && <small>{date(item.as_of)}</small>}
          {item.subtitle && <small>{item.subtitle}</small>}
        </div>)}</div>
      </section>}
      {panels && <MetricPanels data={panels} locale={locale} heading={false}/>}
      {!!days.length && <Timeline block={{title:copy[locale].timeline,days}}/>}
    </div>
  </div>;
}
