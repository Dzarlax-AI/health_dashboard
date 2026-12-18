import { ArrowLeft, CalendarDays } from "lucide-react";
import { AppHeader } from "../../components/AppHeader";
import { translate, type Locale } from "../../i18n";
import type { Domain } from "./scoreData";
import "./metricPanels.css";
import "./scoreScreen.css";

const titles = {
  sleep: "sleepDetailTitle", energy: "energyDetailTitle", recovery: "healthDetailRecovery",
  activity: "healthDetailActivity", cardio: "healthDetailCardio",
} as const;

/** The screen's own heading and empty cards, placed where its content will appear. */
export function ScreenLoading({domain,locale}: {domain:Domain;locale:Locale}) {
  const sleep = domain === "sleep";
  const score = domain === "energy" || domain === "recovery";
  const back = <a href={"/?lang="+locale} aria-label={translate(locale,"healthDetailBack")}><ArrowLeft/></a>;
  const title = <h1>{translate(locale,titles[domain])}</h1>;
  // Holds the line the date will take, so a narrow header does not grow later.
  const date = new Intl.DateTimeFormat(locale === "sr" ? "sr-Latn" : locale,{day:"numeric",month:"long"}).format(new Date());
  return <div className={`app-shell ${sleep ? "sleep-shell" : "health-detail-shell"}${domain === "energy" ? " energy-shell" : ""}`} data-locale={locale}>
    <AppHeader locale={locale} inboxUnreadCount={null}/>
    <main className={sleep ? "sleep-page" : "health-detail-page"} data-section={domain} aria-busy="true">
      {score ? <div className="sc-page" data-domain={domain}>
        <header>{back}{title}<span className="sc-date-space" aria-hidden="true"><CalendarDays size={17}/>{date}</span></header>
        <div className="sc-grid"><div className="sc-card sc-loading"/><div className="sc-card sc-loading"/></div>
      </div> : <div className="metric-panels" data-domain={domain}>
        <div className="mp-header">{back}{title}</div>
        <div className="mp-grid">{Array.from({length:sleep ? 3 : 1},(_,i) =>
          <div className="metric-panel mp-loading" key={i}/>)}</div>
      </div>}
      <p className="loading-label" role="status">{translate(locale,"loadingTitle")}</p>
    </main>
  </div>;
}
