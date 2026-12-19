import { InsightLabel } from "../../components/InsightLabel";
import { useId, useState, type ReactNode } from "react";
import { ArrowRight, Moon } from "lucide-react";

import type { TodayInsightsResponse } from "../../api/client";
import { StatusBadge } from "../../components/StatusBadge";
import { Surface } from "../../components/Surface";
import { translate, type Locale, type MessageKey } from "../../i18n";
import { MonitorDetail } from "./MonitorDetail";
import { monitorTarget } from "./monitorMetrics";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import { TodayNight, TodayNorm, TodayServerRings, TodayStress } from "./TodayServerBlocks";
import { ScoreSummaryCard } from "./ScoreSummaryCard";
import { scoreLabel, sleepNightLabel, sleepNightScore } from "./sleepNight";
import { todayIso } from "../metrics/catalog";
import { datedDay } from "./dated";
import type { DashboardViewModel } from "./model";

type Verdict = NonNullable<TodayInsightsResponse["verdict"]>;
type Finding = NonNullable<TodayInsightsResponse["findings"]>[number];
type MonitorTile = NonNullable<TodayInsightsResponse["monitor"]>[number];

// Status badges of the non-ready states. Night has no badge: it carries the
// moon instead. A state the server adds later gets no badge and still renders
// the server title calmly.
const verdictStateLabels: Partial<Record<string, MessageKey>> = {
  preliminary: "todayVerdictPreliminary",
  waiting_sleep: "todayVerdictWaitingSleep",
  stale_watch: "todayVerdictStaleWatch",
  no_measurements: "todayVerdictNoMeasurements",
  updating: "todayVerdictUpdating",
};

function findingHref(destination: Finding["destination"], locale: Locale): string | undefined {
  if (!destination.id) return undefined;
  if (destination.kind === "sleep" && destination.id === "sleep") return `/sleep?lang=${locale}`;
  if (destination.kind === "section") return `/${encodeURIComponent(destination.id)}?lang=${locale}`;
  if (destination.kind === "metric") return `/metrics/${encodeURIComponent(destination.id)}?lang=${locale}`;
  return undefined;
}

function TodayVerdict({ locale, verdict, freshness, summary, partial }: { partial?: boolean; locale: Locale; verdict: Verdict; freshness?: string; summary?: TodayInsightsResponse["day_story"] }) {
  // Only split the verified copy for display. Keep the evidence text intact.
  const heading = summary?.ai && !summary.context
    ? /^(\p{Extended_Pictographic}[^\r\n]*)\r?\n\s*(?=\S)/u.exec(summary.text)
    : null;
  const body = heading ? summary?.text.slice(heading[0].length) : summary?.text;
  const sentences = body?.trim().split(/(?<=[.!?…])\s+/u) ?? [];
  const night = verdict.state === "night";
  const labelKey = verdict.state !== "ready" ? verdictStateLabels[verdict.state] : undefined;
  const badge = verdict.badge || (labelKey ? translate(locale, labelKey) : "");
  return (
    <div className="today-verdict-wrap" data-verdict-state={verdict.state} data-day-part={verdict.day_part}>
    <Surface tone="glass" className="today-verdict">
      <div className="today-verdict__meta">
        {night ? <Moon className="today-verdict__moon" aria-hidden="true" size={20} strokeWidth={1.8} /> : null}
        {summary?.ai ? <InsightLabel locale={locale} partial={partial} /> : null}
        {!summary && verdict.assessed_label ? <p className="today-verdict__caption">{verdict.assessed_label}</p> : null}
        {badge ? <StatusBadge tone="neutral">{badge}</StatusBadge> : null}
        {freshness ? <StatusBadge tone="warn">{freshness}</StatusBadge> : null}
      </div>
      <h1 className="today-verdict__title">{heading?.[1] || summary?.title || verdict.title}</h1>
      {summary ? <>
        <p className="today-verdict__reason">{sentences.slice(0, 2).join(" ")}</p>
        {summary.context ? <p className="today-verdict__reason">{summary.context}</p> : null}
        {sentences.length > 2 ? (
          <details className="day-story-detail" key={summary.text}>
            <summary>{translate(locale,"whyMoreDetails")}</summary>
            <p className="today-verdict__reason">{sentences.slice(2).join(" ")}</p>
            {verdict.assessed_label ? <small>{verdict.assessed_label}</small> : null}
          </details>
        ) : verdict.assessed_label ? <small>{verdict.assessed_label}</small> : null}
        {summary.workout && /^[a-f0-9]{64}$/.test(summary.workout.id) ? (
          <a className="day-workout-link" href={`/activity?lang=${locale}#workout-${summary.workout.id}`}>
            {summary.workout.label}<ArrowRight size={18} aria-hidden="true" />
          </a>
        ) : null}
      </> : verdict.reason ? <p className="today-verdict__reason">{verdict.reason}</p> : null}
      {verdict.update_label ? (
        <p className="today-verdict__update" role="status">{verdict.update_label}</p>
      ) : null}
      {verdict.action?.text ? <p className="today-verdict__action">{verdict.action.text}</p> : null}
    </Surface>
    </div>
  );
}

function TodayRings({ locale, model }: { locale: Locale; model: DashboardViewModel }) {
  if (!model.readiness && !model.energy && !model.sleep) return null;
  return (
    <section className="today-rings" aria-label={translate(locale, "supportingScores")}>
      {model.energy ? (
        <ScoreSummaryCard
          score={model.energy}
          locale={locale}
          fallbackLabel={scoreLabel(translate(locale, "todayRingEnergy"), model.energy, model, locale)}
          href={`/energy?lang=${locale}`}
          compactExplanation
        />
      ) : null}
      {model.readiness ? (
        <ScoreSummaryCard
          score={{ ...model.readiness, explanationKey: model.readinessExplanationKey }}
          locale={locale}
          fallbackLabel={scoreLabel(translate(locale, "todayRingRecovery"), model.readiness, model, locale)}
          href={`/recovery?lang=${locale}`}
          displayStatus={model.readiness.label}
          compactExplanation
        />
      ) : null}
      {model.sleep ? (
        <ScoreSummaryCard
          // The night's duration lives in the monitor tile and the status word is not the ring's own label.
          score={model.sleep.value !== undefined ? { ...model.sleep, detail: undefined, status: "" } : sleepNightScore(model.sleep, locale)}
          locale={locale}
          fallbackLabel={sleepNightLabel(translate(locale, "todayRingSleep"), model, locale)}
          href={`/sleep?lang=${locale}`}
          compactExplanation
        />
      ) : null}
    </section>
  );
}

function TodayFindings({ locale, findings, lines }: { locale: Locale; findings: readonly Finding[]; lines: readonly Finding[] }) {
  if (findings.length === 0 && lines.length === 0) return null;
  return (
    <section className="today-findings" aria-labelledby="today-findings-title">
      <h2 id="today-findings-title" className="today-section-title">{translate(locale, "todayAttention")}</h2>
      <ul className="today-findings__list">
        {findings.map((finding) => {
          const href = findingHref(finding.destination, locale);
          const body: ReactNode = (
            <>
              <strong>{finding.text}</strong>
              {finding.detail ? <p>{finding.detail}</p> : null}
              {href ? <ArrowRight aria-hidden="true" size={18} strokeWidth={1.8} /> : null}
            </>
          );
          return (
            <li key={finding.key} data-finding-kind={finding.kind} data-novelty={finding.novelty}>
              <Surface className="today-finding">
                {href ? (
                  <a className="today-finding__body" href={href}>{body}</a>
                ) : (
                  <div className="today-finding__body">{body}</div>
                )}
                <ExplanationPanel locale={locale} explanationKey={finding.explanation_key} subject={finding.text} compact />
              </Surface>
            </li>
          );
        })}
      </ul>
      {lines.length > 0 ? (
        // Chronic lines are published outside the card limit: compact rows under the cards.
        <ul className="today-findings__lines">
          {lines.map((line) => {
            const href = findingHref(line.destination, locale);
            return (
              <li key={line.key} data-finding-kind={line.kind} data-line="chronic">
                {href ? <a href={href}>{line.text}</a> : <span>{line.text}</span>}
              </li>
            );
          })}
        </ul>
      ) : null}
    </section>
  );
}

/** Marker and usual band as shares of an axis the server values are only placed on. */
function rangeGeometry(tile: MonitorTile): { band: [number, number]; marker: number } | undefined {
  const { usual_low: low, usual_high: high, value } = tile;
  if (low === undefined || high === undefined || value === undefined) return undefined;
  const span = high - low;
  const pad = (span > 0 ? span : Math.abs(value - low) || 1) * 0.75;
  const min = Math.min(low, value) - pad;
  const max = Math.max(high, value) + pad;
  const share = (x: number) => ((x - min) / (max - min)) * 100;
  return { band: [share(low), share(high)], marker: share(value) };
}

function MonitorTileView({
  locale,
  tile,
  today,
  open,
  detailId,
  onToggle,
}: {
  locale: Locale;
  tile: MonitorTile;
  today?: string;
  open: boolean;
  detailId: string;
  onToggle: () => void;
}) {
  const geometry = rangeGeometry(tile);
  const target = monitorTarget(tile.key);
  const day = datedDay(tile.as_of, today, locale);
  const valueText = tile.value_text || "—";
  const body = (
    <>
      <strong className="monitor-tile__value">{day ? `${valueText} · ${day}` : valueText}</strong>
      {geometry ? (
        <div
          className="monitor-tile__bar"
          role="img"
          aria-label={[tile.range_text, tile.state_label].filter(Boolean).join(", ")}
        >
          <span
            className="monitor-tile__band"
            style={{ left: `${geometry.band[0]}%`, width: `${geometry.band[1] - geometry.band[0]}%` }}
          />
          <span className="monitor-tile__marker" style={{ left: `${geometry.marker}%` }} />
        </div>
      ) : (
        <div className="monitor-tile__bar monitor-tile__bar--empty" aria-hidden="true" />
      )}
      <span className="monitor-tile__state">{tile.state_label}</span>
      <span className="monitor-tile__range">{[tile.range_text, tile.note].filter(Boolean).join(" · ")}</span>
    </>
  );
  const datedValue = day ? `${valueText} · ${day}` : valueText;
  const described = `${tile.label}: ${[datedValue, tile.state_label, tile.note].filter(Boolean).join(", ")}`;
  // Only metric tiles open the 14-day panel; the sleep link goes to the sleep page.
  const accessibleName = target.kind === "sleep" ? described : `${described}. ${translate(locale, "todayMonitorOpen")}`;
  return (
    <li
      className="monitor-tile"
      data-monitor-key={tile.key}
      data-state={tile.state}
      data-adverse={tile.adverse ? "true" : undefined}
      data-favorable={tile.favorable && !tile.adverse ? "true" : undefined}
      data-open={open ? "true" : undefined}
    >
      <div className="monitor-tile__head">
        <span className="monitor-tile__label">{tile.label}</span>
        <ExplanationPanel locale={locale} explanationKey={tile.explanation_key} subject={tile.label} compact />
      </div>
      {target.kind === "sleep" ? (
        <a className="monitor-tile__open" href={target.href(locale)} aria-label={accessibleName}>
          {body}
        </a>
      ) : (
        <button
          type="button"
          className="monitor-tile__open"
          aria-expanded={open}
          aria-controls={open ? detailId : undefined}
          aria-label={accessibleName}
          onClick={onToggle}
        >
          {body}
        </button>
      )}
    </li>
  );
}

function TodayMonitor({ locale, tiles, today }: { locale: Locale; tiles: readonly MonitorTile[]; today?: string }) {
  const [openKey, setOpenKey] = useState<string>();
  const detailId = useId();
  const opened = tiles.find((tile) => tile.key === openKey);
  const target = opened ? monitorTarget(opened.key) : undefined;
  return (
    <section className="today-monitor" aria-labelledby="today-monitor-title">
      <h2 id="today-monitor-title" className="today-section-title">{translate(locale, "todayMonitor")}</h2>
      {tiles.length > 0 ? (
        <ul className="today-monitor__grid">
          {tiles.map((tile) => (
            <MonitorTileView
              key={tile.key}
              locale={locale}
              tile={tile}
              today={today}
              open={tile.key === openKey}
              detailId={detailId}
              onToggle={() => setOpenKey((current) => (current === tile.key ? undefined : tile.key))}
            />
          ))}
        </ul>
      ) : (
        <p className="empty-note">{translate(locale, "todayMonitorEmpty")}</p>
      )}
      {opened && target?.kind === "metric" ? (
        <MonitorDetail
          key={opened.key}
          id={detailId}
          locale={locale}
          tile={opened}
          metric={target.metric}
          today={today || todayIso()}
        />
      ) : null}
    </section>
  );
}

interface TodayScreenProps {
  locale: Locale;
  model: DashboardViewModel;
  todayInsights: TodayInsightsResponse;
}

export function TodayScreen({ locale, model, todayInsights }: TodayScreenProps) {
  const { verdict, evening } = todayInsights;
  if (!verdict) return null;
  const { generation, ai_insight: ai } = todayInsights;
  const story = verdict.state === "ready" && generation.narrative_mode === "preview" &&
    generation.fresh_for_snapshot && generation.state === "ready" &&
    generation.slots?.some(slot => slot.key === "overall" && slot.state === "ready" && slot.fresh_for_snapshot) &&
    !ai?.stale && (!ai?.source_date || ai.source_date === todayInsights.date) ? ai?.text : undefined;
  const summary = verdict.state === "ready" && generation.fresh_for_snapshot &&
    (!todayInsights.day_story?.ai || (story && story === todayInsights.day_story.text))
    ? todayInsights.day_story : undefined;
  const [lead, ...tail] = (story ?? "").split(/(?<=[.!?…])\s+/u);
  const rest = tail.join(" ");
  const findings = todayInsights.findings ?? [];
  const lines = todayInsights.lines ?? [];
  // The server composes the rings and the night card; without its screen the
  // rings of the briefing stay.
  const view = todayInsights.screen?.enabled && todayInsights.screen.hero?.ring_row?.items?.length ? todayInsights.screen : undefined;
  const block = (id: string) => view?.blocks.find((item) => item.id === id);
  return (
    <div className="today-screen">
      {/* The meadow sits behind the rings and the verdict together. */}
      <div className="today-top" data-day-part={verdict.day_part} data-verdict-state={verdict.state}>
        {view ? <TodayServerRings locale={locale} view={view} /> : <TodayRings locale={locale} model={model} />}
        <TodayStress locale={locale} block={block("today.stress")} />
        {/* The verdict being ready says nothing about the briefing behind the rings: its freshness rides in the verdict's meta row. */}
        <TodayVerdict
          locale={locale}
          verdict={verdict}
          summary={summary}
          partial={ai?.partial_evidence}
          freshness={model.state === "partial" || model.state === "stale"
            ? translate(locale, model.state === "partial" ? "state_partial" : "state_stale")
            : undefined}
        />
      </div>
      {story && !summary ? (
        <Surface className="today-verdict" tone="glass" key={story}>
          <InsightLabel locale={locale} partial={ai?.partial_evidence} />
          <p className="today-verdict__reason">{lead}</p>
          {rest ? (
            <details>
              <summary>{translate(locale, "whyMoreDetails")}</summary>
              <p className="today-verdict__reason">{rest}</p>
            </details>
          ) : null}
        </Surface>
      ) : null}
      {evening?.text ? (
        <div className="today-evening-wrap" data-testid="today-evening">
          <Surface className="today-evening">
            <Moon aria-hidden="true" size={20} strokeWidth={1.8} />
            <p>{evening.text}</p>
          </Surface>
        </div>
      ) : null}
      <TodayNorm block={block("today.norm")} />
      {view ? <TodayNight locale={locale} view={view} block={block("today.night")} /> : null}
      <TodayFindings locale={locale} findings={findings} lines={lines} />
      <TodayMonitor locale={locale} tiles={todayInsights.monitor ?? []} today={model.today} />
    </div>
  );
}
