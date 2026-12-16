import { MetricPanels } from "../screens/MetricPanels";
import type { PanelScreen } from "../screens/scoreData";
import { datedDay, withDay } from "../dashboard/dated";
import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";

import {
  ClientApiError,
  getAIBriefing,
  getSleepDurationBalance,
  getSleepDurationComparison,
  getSleepGoal,
  getTodayInsights,
  putSleepGoal,
  type AIBriefingResponse,
  type SleepDurationBalanceResponse,
  type SleepDurationComparison,
  type SleepGoalValue,
  type TodayInsightsResponse,
} from "../../api/client";
import {
  clearSessionRecoveryAttempt,
  recoverSessionOnUnauthorized,
} from "../../auth/sessionRecovery";
import { AppHeader } from "../../components/AppHeader";
import { InsightPair } from "../../components/InsightPair";
import { StatusPanel } from "../../components/StatusPanel";
import { isTodayInsightsGenerationPending, shouldPollAI, todayInsightsPollDelayMs } from "../dashboard/aiPolling";
import { resolveLocale, translate, type Locale } from "../../i18n";
import { resolveFixture } from "../dashboard/fixtures";
import { sleepFixtureResources } from "./fixtures";
import { loadSleepResources, type SleepResources } from "./loader";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import { dateLabel } from "./dateLabel";
import { sleepStageName, useMetricCatalogIndex } from "../metrics/names";
import { SleepComparisonCard } from "./SleepComparisonCard";
import { buildSleepDays, sleepInsight, type SleepDay } from "./model";

type SleepState =
  | { status: "loading" }
  | { status: "ready"; resources: SleepResources }
  | { status: "unauthenticated" }
  | { status: "error"; message: string };

const asleepPhaseKeys = ["deep", "rem", "core", "unspecified"] as const;
const phaseKeys = [...asleepPhaseKeys, "awake"] as const;

const PHASE_CATALOG_ID = {
  deep: "sleep_deep",
  rem: "sleep_rem",
  core: "sleep_core",
  unspecified: "sleep_unspecified",
  awake: "sleep_awake",
} as const;

function hours(value: number, locale: Locale): string {
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }).format(value)} ${translate(locale, "sleepHoursShort")}`;
}

function time(value: string | undefined, locale: Locale): string {
  if (!value) return "—";
  const parsed = new Date(value);
  if (Number.isNaN(parsed.getTime())) return "—";
  return new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit" }).format(parsed);
}

function dateTime(value: string | undefined, locale: Locale): string {
  if (!value) return "—";
  const parsed = new Date(value);
  if (Number.isNaN(parsed.getTime())) return "—";
  return new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(parsed);
}

function percentage(value: number | undefined, locale: Locale): string {
  if (value === undefined || !Number.isFinite(value)) return "—";
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }).format(value)}%`;
}

function NightColumn({
  day,
  label,
  locale,
  selected,
  onSelect,
}: {
  day: SleepDay;
  label: string;
  locale: Locale;
  selected: boolean;
  onSelect: () => void;
}) {
  const total = Math.max(day.inBed, 0.01);
  return (
    <button
      className={`sleep-history__night${selected ? " is-selected" : ""}`}
      type="button"
      aria-pressed={selected}
      aria-label={`${label}: ${hours(day.total, locale)}`}
      onClick={onSelect}
    >
      <span
        className="sleep-history__column"
        aria-hidden="true"
        style={{ height: `${Math.min((day.inBed / 10) * 100, 100)}%` }}
      >
        {phaseKeys.map((key) =>
          day[key] > 0 ? (
            <span
              key={key}
              className={`sleep-phase-bar__segment sleep-phase-bar__segment--${key}`}
              style={{ height: `${Math.max((day[key] / total) * 100, 1)}%` }}
            />
          ) : null,
        )}
      </span>
      <strong>{new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }).format(day.total)}</strong>
      <span className="sleep-history__label">{label}</span>
    </button>
  );
}

function ScoreRing({ score, duration, locale, day }: { score?: number; duration?: number; locale: Locale; day?: string }) {
  const value = Math.max(0, Math.min(100, score ?? ((duration ?? 0) / 9) * 100));
  return (
    <div className="sleep-score" style={{ "--sleep-score": value } as React.CSSProperties}>
      <div className="sleep-score__inner">
        <strong>{score !== undefined ? `${score}` : duration !== undefined ? hours(duration, locale) : "—"}</strong>
        {score !== undefined ? <small>{translate(locale, "scoreOutOf")}</small> : null}
        <span>{score !== undefined ? translate(locale, "sleepQuality") : duration !== undefined ? `${translate(locale, "sleepDuration")}${day ? ` · ${day}` : ""}` : ""}</span>
      </div>
    </div>
  );
}

export function SleepReady({ resources, locale, panels }: { resources: SleepResources; locale: Locale; panels?: PanelScreen }) {
  const { index: catalog, loaded: catalogLoaded } = useMetricCatalogIndex(locale);
  // Empty until the catalog fetch finishes so machine ids never flash.
  const phaseName = (key: keyof typeof PHASE_CATALOG_ID) =>
    catalogLoaded ? sleepStageName(catalog, PHASE_CATALOG_ID[key], locale) : "";
  const days = useMemo(() => buildSleepDays(resources), [resources]);
  const [range, setRange] = useState<7 | 30 | 90 | "all">(30);
  const [selectedDate, setSelectedDate] = useState(resources.briefing.date || days[0]?.date || "");
  const [historicComparison, setHistoricComparison] = useState<SleepDurationComparison | null>();
  const [historicAI, setHistoricAI] = useState<AIBriefingResponse>();
  const [polledAI, setTodayAI] = useState<AIBriefingResponse>();
  const [polledInsights, setTodayInsights] = useState<TodayInsightsResponse>();
  const [updatedBalance, setBalance] = useState<SleepDurationBalanceResponse>();
  const [savedGoal, setGoal] = useState<SleepGoalValue | null>();
  const [draftGoalHours, setGoalHours] = useState<string>();
  const [draftEffectiveDate, setGoalEffectiveDate] = useState<string>();
  const todayAI = polledAI ?? resources.ai;
  const todayInsights = polledInsights ?? resources.todayInsights;
  const balance = updatedBalance ?? resources.balance;
  const goal = savedGoal === undefined ? resources.goal?.goal : savedGoal;
  const goalHours = draftGoalHours ?? goal?.goal_hours?.toString() ?? "7";
  const goalEffectiveDate = draftEffectiveDate ?? goal?.effective_date ?? resources.briefing.date;
  const [savingGoal, setSavingGoal] = useState(false);
  const [goalSaveError, setGoalSaveError] = useState(false);
  const aiPollAttempts = useRef(0);
  const insightPollAttempts = useRef(0);
  const selected = days.find((day) => day.date === selectedDate) ?? days[0];
  const current = days.find((day) => day.date === resources.briefing.date);
  const visible = (range === "all" ? days : days.slice(0, range)).reverse();
  const score = resources.briefing.sleep_quality?.score_pct;
  // The briefing-date night when it exists, else the newest night with its day.
  const heroNight = current ?? days[0];
  const heroDay = datedDay(heroNight?.date, resources.briefing.today || resources.briefing.date, locale);

  useEffect(() => {
    if (!selectedDate || selectedDate === resources.comparison?.wake_date || resources.comparison == null) return;
    const controller = new AbortController();
    getSleepDurationComparison(controller.signal, selectedDate)
      .then((comparison) => { if (!controller.signal.aborted) setHistoricComparison(comparison); })
      .catch(() => { if (!controller.signal.aborted) setHistoricComparison(undefined); });
    return () => controller.abort();
  }, [resources.comparison, selectedDate]);

  const comparison = resources.comparison?.wake_date === selectedDate ? resources.comparison
    : historicComparison?.wake_date === selectedDate ? historicComparison : undefined;

  useEffect(() => {
    if (!selectedDate || selectedDate === resources.briefing.date) {
      return;
    }
    const controller = new AbortController();
    getAIBriefing(locale, controller.signal, selectedDate)
      .then((result) => { if (!controller.signal.aborted) setHistoricAI(result); })
      .catch(() => { if (!controller.signal.aborted) setHistoricAI(undefined); });
    return () => controller.abort();
  }, [locale, resources.briefing.date, selectedDate]);

  useEffect(() => {
    if (todayInsights) return;
    if (!shouldPollAI(todayAI, aiPollAttempts.current)) {
      return;
    }
    let timer: number | undefined;
    const controller = new AbortController();
    const schedule = () => {
      if (timer !== undefined) {
        window.clearTimeout(timer);
      }
      timer =
        document.visibilityState === "visible"
          ? window.setTimeout(() => {
              aiPollAttempts.current += 1;
              getAIBriefing(locale, controller.signal)
                .then((result) => { if (!controller.signal.aborted) setTodayAI(result); })
                .catch(() => undefined);
            }, aiPollAttempts.current >= 10 ? 300_000 : 60_000)
          : undefined;
    };
    schedule();
    document.addEventListener("visibilitychange", schedule);
    return () => {
      document.removeEventListener("visibilitychange", schedule);
      controller.abort();
      if (timer !== undefined) {
        window.clearTimeout(timer);
      }
    };
  }, [locale, todayAI, todayInsights]);

  useEffect(() => {
    if (todayInsightsPollDelayMs(todayInsights, insightPollAttempts.current) === undefined) return;
    let timer: number | undefined;
    const controller = new AbortController();
    const schedule = () => {
      if (timer !== undefined) window.clearTimeout(timer);
      const delay = todayInsightsPollDelayMs(todayInsights, insightPollAttempts.current);
      timer = document.visibilityState === "visible" && delay !== undefined ? window.setTimeout(() => {
        if (isTodayInsightsGenerationPending(todayInsights)) insightPollAttempts.current += 1;
        getTodayInsights(locale, controller.signal)
          .then((result) => { if (!controller.signal.aborted) setTodayInsights(result); })
          .catch(() => { if (!controller.signal.aborted) schedule(); });
      }, delay) : undefined;
    };
    schedule();
    document.addEventListener("visibilitychange", schedule);
    return () => {
      document.removeEventListener("visibilitychange", schedule);
      controller.abort();
      if (timer !== undefined) window.clearTimeout(timer);
    };
  }, [locale, todayInsights]);

  const currentInsight = current ? sleepInsight(todayAI) : "";
  const sleepDomain = todayInsights?.domains?.find((domain) => domain.key === "sleep");
  const historicInsight =
    historicAI?.date === selectedDate ? sleepInsight(historicAI) : "";
  const balanceHours = balance?.balance_hours ?? undefined;

  async function saveGoal(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const goalValue = Number(goalHours);
    if (
      !Number.isFinite(goalValue) || goalValue < 5 || goalValue > 11 ||
      !/^\d{4}-\d{2}-\d{2}$/.test(goalEffectiveDate)
    ) {
      setGoalSaveError(true);
      return;
    }
    setSavingGoal(true);
    setGoalSaveError(false);
    try {
      await putSleepGoal({
        effective_date: goalEffectiveDate,
        goal_hours: goalValue,
      });
      const displayDate = resources.briefing.date;
      const [effectiveGoal, refreshedBalance] = await Promise.all([
        getSleepGoal(undefined, displayDate),
        getSleepDurationBalance(undefined, displayDate),
      ]);
      setGoal(effectiveGoal.goal);
      setBalance(refreshedBalance);
    } catch {
      setGoalSaveError(true);
    } finally {
      setSavingGoal(false);
    }
  }

  return (
    <main className="sleep-page">
      <section className="sleep-hero">
        {!panels && <div className="sleep-hero__heading">
          <a className="sleep-back" href={`/?lang=${locale}`} aria-label={translate(locale, "sleepBack")}>←</a>
          <div>
            <p>{translate(locale, "today")}</p>
            <h1>{translate(locale, "sleepDetailTitle")}</h1>
          </div>
        </div>}
        <div className="sleep-hero__grid">
          {!panels?.panels.some(p => p.key === "sleep_score") && <div className="sleep-hero__score">
            <ScoreRing
              score={current ? score : undefined}
              duration={current && score !== undefined ? undefined : heroNight?.total}
              day={heroDay}
              locale={locale}
            />
            {current && score !== undefined ? (
              <ExplanationPanel
                locale={locale}
                explanationKey={resources.briefing.sleep_quality?.explanation_key}
                subject={translate(locale, "sleepQuality")}
              />
            ) : null}
          </div>}
          <div className="sleep-key-metrics">
            {!panels?.panels.some(p => p.key === "sleep_duration") && <article><span>{withDay(translate(locale, "sleepDuration"), heroNight?.date, resources.briefing.today || resources.briefing.date, locale)}</span><strong>{heroNight ? hours(heroNight.total, locale) : "—"}</strong></article>}
            <article><span>{withDay(translate(locale, "sleepWake"), heroNight?.date, resources.briefing.today || resources.briefing.date, locale)}</span><strong>{time(heroNight?.wake, locale)}</strong></article>
            <article><span>{translate(locale, "sleepRegularity")}</span><strong>{resources.briefing.sleep_regularity_index !== undefined ? `${resources.briefing.sleep_regularity_index.toFixed(0)} / 100` : "—"}</strong></article>
          </div>
        </div>
        {sleepDomain ? (
          <InsightPair
            locale={locale}
            observation={sleepDomain.insight.observation}
            meaning={sleepDomain.insight.meaning}
            action={sleepDomain.insight.next_step?.text}
            ai={sleepDomain.ai_insight}
            state={todayInsights?.generation.slots?.find((slot) => slot.key === "sleep")?.state}
            reasonCode={todayInsights?.generation.slots?.find((slot) => slot.key === "sleep")?.reason_code}
            aiUnavailableReason={todayInsights?.generation.narrative_mode === "preview" && sleepDomain.data_state === "partial" && !sleepDomain.ai_insight && todayInsights?.generation.slots?.find((slot) => slot.key === "sleep")?.state === "disabled" ? translate(locale, "sleepAIInsightUnavailablePartial") : undefined}
            preview={todayInsights?.generation.narrative_mode === "preview"}
          />
        ) : currentInsight ? (
          <article className="sleep-ai-card">
            <span>✦ {translate(locale, "sleepInsight")}</span>
            {todayAI?.previous ? <p role="status">{translate(locale, "aiInsightPrevious")} · {todayAI.previous.source_date} · {translate(locale, todayAI.generating ? "updating" : "aiInsightPreviousContext")}</p> : null}
            <p>{currentInsight}</p>
          </article>
        ) : current && todayAI?.generating ? (
          <p className="sleep-ai-pending">{translate(locale, "sleepInsightPending")}</p>
        ) : null}
      </section>

      {balance ? (
        <section className="sleep-section surface sleep-balance">
          <div className="sleep-section__title">
            <div><p>{translate(locale, "sleepBalanceEyebrow")}</p><h2>{translate(locale, "sleepBalanceTitle")}</h2></div>
            <strong>{balanceHours === undefined ? "—" : `${balanceHours >= 0 ? "+" : ""}${hours(balanceHours, locale)}`}</strong>
          </div>
          {balanceHours === undefined ? (
            <p>{translate(locale, "sleepBalanceIncomplete")}</p>
          ) : balance.state === "partial" ? (
            <p>{translate(locale, "sleepBalancePartial")}</p>
          ) : (
            <p>{translate(locale, balance.confidence === "low" ? "sleepBalanceLowConfidence" : "sleepBalanceComplete")}</p>
          )}
          {balance.measured_periods !== undefined && balance.required_periods !== undefined ? (
            <p className="sleep-balance__coverage">{sleepBalanceCoverage(locale, balance.measured_periods, balance.required_periods)}</p>
          ) : null}
          {goal ? (
            <p className="sleep-balance__goal">{translate(locale, "sleepBalanceGoal")} {hours(goal.goal_hours, locale)}</p>
          ) : balance.goal_source === "default" ? (
            <p className="sleep-balance__goal">{translate(locale, "sleepBalanceDefaultGoal")}</p>
          ) : (
            <p className="sleep-balance__goal">{translate(locale, "sleepBalanceNoGoal")}</p>
          )}
          <small>{translate(locale, "sleepBalanceCalculatedThrough")} {dateTime(balance.calculated_through, locale)}</small>
          {balance.last_complete_date ? <small>{translate(locale, "sleepBalanceThrough")} {dateLabel(balance.last_complete_date, locale, true)}</small> : null}
          <form className="sleep-balance__form" onSubmit={saveGoal}>
            <label>
              <span>{translate(locale, "sleepBalanceGoalLabel")}</span>
              <input
                aria-label={translate(locale, "sleepBalanceGoalLabel")}
                type="number"
                min="5"
                max="11"
                step="0.25"
                inputMode="decimal"
                value={goalHours}
                onChange={(event) => setGoalHours(event.target.value)}
                disabled={savingGoal}
              />
            </label>
            <label>
              <span>{translate(locale, "sleepBalanceEffectiveDate")}</span>
              <input
                aria-label={translate(locale, "sleepBalanceEffectiveDate")}
                type="date"
                value={goalEffectiveDate}
                onChange={(event) => setGoalEffectiveDate(event.target.value)}
                disabled={savingGoal}
              />
            </label>
            <button type="submit" disabled={savingGoal}>
              {translate(locale, savingGoal ? "sleepBalanceSaving" : "sleepBalanceSave")}
            </button>
            {goalSaveError ? <p role="alert">{translate(locale, "sleepBalanceSaveError")}</p> : null}
          </form>
        </section>
      ) : null}

      {comparison && (
        <SleepComparisonCard
          value={comparison}
          locale={locale}
          today={resources.briefing.today || resources.briefing.date}
          latestNight={days[0] ? { date: days[0].date, minutes: days[0].total * 60 } : undefined}
        />
      )}

      <section className="sleep-section surface">
        <div className="sleep-section__title">
          <div><p>{dateLabel(selected?.date ?? selectedDate, locale)}</p><h2>{translate(locale, "sleepPhases")}</h2></div>
          <strong>{selected ? hours(selected.total, locale) : "—"}</strong>
        </div>
        {selected ? (
          <>
            <div className="sleep-phase-overview">
              <div
                className="sleep-phase-composition"
                role="img"
                aria-label={`${translate(locale, "sleepPhases")}: ${hours(selected.total, locale)}`}
              >
                {asleepPhaseKeys.map((key) =>
                  selected && selected[key] > 0 ? (
                    <span
                      key={key}
                      className={`sleep-phase-bar__segment sleep-phase-bar__segment--${key}`}
                      style={{ width: `${(selected[key] / Math.max(selected.total, 0.01)) * 100}%` }}
                    />
                  ) : null,
                )}
              </div>
              <div className="sleep-phase-breakdown">
                {asleepPhaseKeys.map((key) => (
                  <div key={key}>
                    <span className="sleep-phase-breakdown__label">
                      <i className={`sleep-phase-dot sleep-phase-dot--${key}`} />
                      {phaseName(key)}
                    </span>
                    <span className="sleep-phase-breakdown__percentage">
                      {percentage(selected?.stagePct?.[key], locale)}
                    </span>
                    <strong>{hours(selected?.[key] ?? 0, locale)}</strong>
                  </div>
                ))}
              </div>
              <div className="sleep-awake-summary">
                <span className="sleep-phase-breakdown__label">
                  <i className="sleep-phase-dot sleep-phase-dot--awake" />
                  {phaseName("awake")}
                </span>
                <strong>{hours(selected?.awake ?? 0, locale)}</strong>
              </div>
            </div>
            {selected && selected.coverage !== "complete" ? (
              <p className={`sleep-coverage sleep-coverage--${selected.coverage}`}>
                {translate(locale, selected.coverage === "coarse" ? "sleepCoverageCoarse" : "sleepCoveragePartial")}
              </p>
            ) : null}
            {selectedDate !== resources.briefing.date ? (
              historicInsight ? (
                <article className="sleep-selected-insight">
                  <span>✦ {translate(locale, "sleepInsight")}</span>
                  <p>{historicInsight}</p>
                </article>
              ) : (
                <p className="empty-note">{translate(locale, "sleepNoSavedInsight")}</p>
              )
            ) : null}
          </>
        ) : <p className="empty-note">{translate(locale, "sleepNoData")}</p>}
      </section>

      <section className="sleep-section surface">
        <div className="sleep-history__header">
          <div><p>{translate(locale, "sleepHistoryEyebrow")}</p><h2>{translate(locale, "sleepHistory")}</h2></div>
          <div className="sleep-range" role="group" aria-label={translate(locale, "sleepRange")}>
            {([7, 30, 90, "all"] as const).map((daysCount) => (
              <button key={daysCount} type="button" aria-pressed={range === daysCount} onClick={() => setRange(daysCount)}>
                {daysCount === "all" ? translate(locale, "sleepRangeAll") : daysCount}
              </button>
            ))}
          </div>
        </div>
        <div className="sleep-phase-legend">
          {phaseKeys.map((key) => <span key={key}><i className={`sleep-phase-dot sleep-phase-dot--${key}`} />{phaseName(key)}</span>)}
        </div>
        <div className="sleep-history-chart">
          <div className="sleep-history__axis" aria-hidden="true">
            <span>10</span><span>8</span><span>6</span><span>4</span><span>2</span><span>0</span>
          </div>
          <div className="sleep-history">
            <span className="sleep-history__target" aria-hidden="true" />
            {visible.map((day) => (
              <NightColumn
                key={day.date}
                day={day}
                label={dateLabel(day.date, locale, true)}
                locale={locale}
                selected={day.date === selectedDate}
                onSelect={() => setSelectedDate(day.date)}
              />
            ))}
          </div>
        </div>
      </section>

      {resources.section?.explains?.length ? (
        <section className="sleep-section">
          <p className="sleep-section__eyebrow">{translate(locale, "sleepLearn")}</p>
          <div className="sleep-explainers">
            {resources.section.explains.map((item) => (
              <details className="surface" key={item.title}>
                <summary>{item.title}</summary>
                <p>{item.body}</p>
              </details>
            ))}
          </div>
        </section>
      ) : null}
    </main>
  );
}

export function SleepPage({panels}: {panels?: PanelScreen}) {
  const params = new URLSearchParams(window.location.search);
  const locale = resolveLocale(params.get("lang"));
  const fixture = import.meta.env.VITE_ENABLE_FIXTURES === "true" ? resolveFixture(params.get("fixture")) : undefined;
  const [state, setState] = useState<SleepState>(() =>
    fixture ? { status: "ready", resources: sleepFixtureResources(locale, fixture) } : { status: "loading" },
  );
  const [reloadKey, setReloadKey] = useState(0);

  useEffect(() => {
    document.documentElement.lang = locale;
    if (fixture) return;
    const controller = new AbortController();
    loadSleepResources(locale, controller.signal, undefined, (resources) => {
      if (!controller.signal.aborted) setState({ status: "ready", resources });
    })
      .then((resources) => {
        if (controller.signal.aborted) return;
        clearSessionRecoveryAttempt(window.sessionStorage);
        setState({ status: "ready", resources });
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return;
        if (recoverSessionOnUnauthorized(
          error,
          window.location,
          window.sessionStorage,
          (target) => window.location.assign(target),
        )) {
          return;
        }
        if (error instanceof ClientApiError && error.status === 401) {
          setState({ status: "unauthenticated" });
        } else {
          setState({ status: "error", message: error instanceof Error ? error.message : translate(locale, "errorDetail") });
        }
      });
    return () => controller.abort();
  }, [fixture, locale, reloadKey]);

  return (
    <div className="app-shell sleep-shell">
      <AppHeader locale={locale} isAdmin={state.status === "ready" && state.resources.session?.is_admin} />
      {panels && state.status !== "unauthenticated" && <div className="sleep-page"><MetricPanels data={panels} locale={locale}/></div>}
      {state.status === "ready" ? <SleepReady panels={panels} resources={state.resources} locale={locale} /> : (
        <div className="page standalone-status">
          {panels && state.status !== "unauthenticated" ? (
            <p className="health-detail-partial">{translate(locale, state.status === "loading" ? "loadingTitle" : "healthDetailPartial")}</p>
          ) : <StatusPanel
            state={state.status === "loading" ? "loading" : "error"}
            title={translate(locale, state.status === "loading" ? "loadingTitle" : state.status === "unauthenticated" ? "signInTitle" : "errorTitle")}
            detail={state.status === "error" ? state.message : translate(locale, state.status === "loading" ? "loadingDetail" : "signInDetail")}
          />}
          {state.status === "unauthenticated" ? <a className="primary-action" href={`/login?next=${encodeURIComponent(`/sleep?lang=${locale}`)}`}>{translate(locale, "signIn")}</a> : null}
          {state.status === "error" ? <button className="primary-action" onClick={() => { setState({ status: "loading" }); setReloadKey((value) => value + 1); }}>{translate(locale, "retry")}</button> : null}
        </div>
      )}
    </div>
  );
}

function sleepBalanceCoverage(locale: Locale, measured: number, required: number): string {
  if (locale === "ru") return `по ${measured} ${measured === 1 ? "ночи" : "ночам"} из ${required}`;
  if (locale === "sr") return `na osnovu ${measured} od ${required} noći`;
  return `based on ${measured} of ${required} nights`;
}
