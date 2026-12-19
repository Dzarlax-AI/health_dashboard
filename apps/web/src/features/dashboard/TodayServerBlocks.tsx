import { Activity, ArrowRight, Heart, Leaf, Moon, type LucideIcon } from "lucide-react";

import type { components } from "../../api/generated/schema";
import { ReadinessRing, type ScoreTone } from "../../components/ReadinessRing";
import { StatusBadge } from "../../components/StatusBadge";
import { Surface } from "../../components/Surface";
import { translate, type Locale } from "../../i18n";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import { screenHref } from "../screens/navigation";
import { datedDay } from "./dated";

type ScreenView = components["schemas"]["ScreenView"];
type Block = ScreenView["blocks"][number];

const ringTones: Partial<Record<string, ScoreTone>> = {
  energy: "energy",
  activity: "activity",
  sleep: "sleep",
  recovery: "readiness",
};

const rowIcons: Partial<Record<string, LucideIcon>> = { moon: Moon, leaf: Leaf, waveform: Activity, heart: Heart };

/** The rings the server chose for the day; a dated title already names the day. */
export function TodayServerRings({ locale, view }: { locale: Locale; view: ScreenView }) {
  const items = view.hero?.ring_row?.items ?? [];
  return (
    <section className="today-rings" data-rings={items.length} aria-label={translate(locale, "supportingScores")}>
      {items.map((item) => {
        const href = screenHref(item.navigation, locale);
        const card = (
          <Surface as="article" className="summary-card">
            <ReadinessRing
              value={item.fraction === undefined ? Number.NaN : item.fraction * 100}
              valueText={item.value_text}
              label={item.title}
              status={item.caption}
              tone={ringTones[item.id] ?? "readiness"}
              size="card"
            />
          </Surface>
        );
        return (
          <div className="summary-card-wrap" key={item.id} data-ring={item.id}>
            {href ? <a className="summary-card-link" href={href}>{card}</a> : card}
            <ExplanationPanel locale={locale} explanationKey={item.action?.key} date={item.action?.date} subject={item.title} compact />
          </div>
        );
      })}
    </section>
  );
}

/** One quiet pill under the rings, sent only when daytime stress is above usual. */
export function TodayStress({ locale, block }: { locale: Locale; block?: Block }) {
  const callout = block?.callout;
  if (!callout) return null;
  const href = screenHref(callout.navigation, locale);
  const body = (
    <>
      <Activity aria-hidden="true" size={18} strokeWidth={1.8} />
      <span>{callout.title}</span>
      {callout.badge ? <StatusBadge tone="warn">{callout.badge.text}</StatusBadge> : null}
    </>
  );
  return href
    ? <a className="today-stress" href={href}>{body}</a>
    : <div className="today-stress">{body}</div>;
}

/** Says for a few days that the usual activity has moved. */
export function TodayNorm({ block }: { block?: Block }) {
  const callout = block?.callout;
  if (!callout) return null;
  return (
    <Surface className="today-norm">
      <h2 className="today-section-title">{callout.title}</h2>
      {callout.body ? <p>{callout.body}</p> : null}
      {callout.lines?.map((line) => <small key={line}>{line}</small>)}
    </Surface>
  );
}

/** The morning card: recovery and the night values it is made of. */
export function TodayNight({ locale, view, block }: { locale: Locale; view: ScreenView; block?: Block }) {
  const rows = block?.list?.rows ?? [];
  if (!block || rows.length === 0) return null;
  const preliminary = block.state === "preliminary" ? view.labels?.preliminary : undefined;
  return (
    <section className="today-night" aria-labelledby="today-night-title">
      <div className="today-night__head">
        <h2 id="today-night-title" className="today-section-title">{block.title}</h2>
        {preliminary ? <span>{preliminary}</span> : null}
      </div>
      <Surface className="today-night__card">
        <ul>
          {rows.map((row) => {
            const href = screenHref(row.navigation, locale);
            const Icon = row.icon ? rowIcons[row.icon] : undefined;
            const note = [datedDay(row.as_of, view.date, locale), row.subtitle].filter(Boolean).join(" · ");
            const body = (
              <>
                {Icon ? <Icon aria-hidden="true" size={20} strokeWidth={1.8} /> : null}
                <span className="today-night__text">
                  <span>{row.title}</span>
                  {note ? <small>{note}</small> : null}
                </span>
                <strong>{row.value_text}</strong>
                {href ? <ArrowRight aria-hidden="true" size={18} strokeWidth={1.8} /> : null}
              </>
            );
            return (
              <li key={row.title}>
                {href ? <a className="today-night__row" href={href}>{body}</a> : <div className="today-night__row">{body}</div>}
                <ExplanationPanel locale={locale} explanationKey={row.action?.key} date={row.action?.date} subject={row.title} compact />
              </li>
            );
          })}
        </ul>
      </Surface>
    </section>
  );
}
