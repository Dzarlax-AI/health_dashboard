import { MetricPanels } from "../screens/MetricPanels";
import type { PanelScreen } from "../screens/scoreData";
import { ScoreScreen, type ScoreScreenData } from "../screens/ScoreScreen";
import { energyAdvice } from "../dashboard/model";
import { withDay } from "../dashboard/dated";
import { useEffect, useRef, useState, type CSSProperties } from "react";

import {
  ClientApiError,
  getEnergyHistory,
  getHealthBriefing,
  type HealthBriefingResponse,
  getSession,
  getTodayInsights,
  type EnergyHistoryDayResponse,
  type SessionResponse,
  type TodayInsightsResponse,
} from "../../api/client";
import { clearSessionRecoveryAttempt, recoverSessionOnUnauthorized } from "../../auth/sessionRecovery";
import { AppHeader } from "../../components/AppHeader";
import { LazyTrendChart } from "../../components/charts/LazyTrendChart";
import { InsightPair } from "../../components/InsightPair";
import { StatusPanel } from "../../components/StatusPanel";
import { fixtureResources } from "../dashboard/fixtures";
import { isTransientRefreshError, isTodayInsightsGenerationPending, todayInsightsPollDelayMs } from "../dashboard/aiPolling";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import { resolveLocale, translate } from "../../i18n";

type EnergyState =
  | { status: "loading" }
  | { status: "ready"; insights: TodayInsightsResponse }
  | { status: "error"; message: string }
  | { status: "unauthenticated" };

export function EnergyPage({ score, panels }: {score?: ScoreScreenData; panels?: PanelScreen}) {
  const params = new URLSearchParams(window.location.search);
  const locale = resolveLocale(params.get("lang"));
  const fixture = import.meta.env.VITE_ENABLE_FIXTURES === "true" && params.get("fixture") === "normal";
  const resources = fixture ? fixtureResources(locale, "normal") : undefined;
  const fixtureInsights = resources?.todayInsights;
  const [briefing, setBriefing] = useState<HealthBriefingResponse | undefined>(resources?.briefing);
  const [history, setHistory] = useState<EnergyHistoryDayResponse | undefined>(resources?.energyHistory);
  const [session, setSession] = useState<SessionResponse | undefined>(resources?.session);
  const [briefingFailed, setBriefingFailed] = useState(false);
  const [historyFailed, setHistoryFailed] = useState(false);
  const [state, setState] = useState<EnergyState>(() => fixtureInsights
    ? { status: "ready", insights: fixtureInsights }
    : { status: "loading" });
  const [reloadKey, setReloadKey] = useState(0);
  const pollAttempts = useRef(0);

  useEffect(() => {
    document.documentElement.lang = locale;
    if (fixture) return;
    const controller = new AbortController();
    getTodayInsights(locale, controller.signal)
      .then((insights) => {
        if (controller.signal.aborted) return;
        if (!insights?.generation || (insights.domains && !Array.isArray(insights.domains))) throw new Error(translate(locale, "errorDetail"));
        clearSessionRecoveryAttempt(window.sessionStorage);
        setState({ status: "ready", insights });
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return;
        if (recoverSessionOnUnauthorized(error, window.location, window.sessionStorage,
          (target) => window.location.assign(target))) return;
        if (error instanceof ClientApiError && error.status === 401) {
          setState({ status: "unauthenticated" });
        } else {
          setState(current => current.status === "ready" && isTransientRefreshError(error)
            ? { ...current }
            : { status: "error", message: error instanceof Error ? error.message : translate(locale, "errorDetail") });
        }
      });
    return () => controller.abort();
  }, [fixture, locale, reloadKey]);

  useEffect(() => {
    if (fixture) return;
    const controller = new AbortController();
    const handleError = (error: unknown, setFailed: (failed: boolean) => void) => {
      if (controller.signal.aborted) return;
      if (recoverSessionOnUnauthorized(error, window.location, window.sessionStorage,
        (target) => window.location.assign(target))) return;
      setFailed(true);
    };
    // Current reserve, history, session and opinions load independently.
    void getSession(controller.signal).then((value) => {
      if (!controller.signal.aborted) setSession(value);
    }).catch(() => undefined);
    if (!score) void getHealthBriefing(locale, controller.signal).then((value) => {
      if (!controller.signal.aborted) {
        setBriefing(value);
        setBriefingFailed(false);
      }
    }).catch((error: unknown) => handleError(error, setBriefingFailed));
    void getEnergyHistory(14, controller.signal).then((value) => {
      if (!controller.signal.aborted) {
        setHistory(value);
        setHistoryFailed(false);
      }
    }).catch((error: unknown) => handleError(error, setHistoryFailed));
    return () => controller.abort();
  }, [fixture, locale, reloadKey, score]);

  useEffect(() => {
    if (state.status === "ready" && ["disabled", "ready"].includes(state.insights.generation.state)) {
      pollAttempts.current = 0;
    }
  }, [state]);

  useEffect(() => {
    const delay = state.status === "ready" ? todayInsightsPollDelayMs(state.insights, pollAttempts.current) : undefined;
    if (fixture || delay === undefined) return;
    let timer: number | undefined;
    const schedule = () => {
      if (timer !== undefined) window.clearTimeout(timer);
      timer = document.visibilityState === "visible" ? window.setTimeout(() => {
        if (state.status === "ready" && isTodayInsightsGenerationPending(state.insights)) {
          pollAttempts.current += 1;
        }
        setReloadKey((value) => value + 1);
      }, delay) : undefined;
    };
    schedule();
    document.addEventListener("visibilitychange", schedule);
    return () => {
      document.removeEventListener("visibilitychange", schedule);
      if (timer !== undefined) window.clearTimeout(timer);
    };
  }, [fixture, state]);

  const domain = state.status === "ready" ? state.insights.domains?.find((item) => item.key === "energy") : undefined;
  const energyStale = briefing?.energy_bank_status === "stale";
  const bank = energyStale ? undefined : briefing?.energy_bank;
  const todayReserve = energyStale
    ? undefined
    : bank?.value_date ? bank.current : briefing?.energy_bank_current ?? bank?.current;
  // Today's bank has not arrived (or is stale): the newest known value stands in with its day.
  const latest = todayReserve === undefined ? briefing?.energy_latest : undefined;
  const reserve = todayReserve ?? latest?.value;
  const reserveLabel = withDay(translate(locale, "energyReserve"), latest?.date ?? bank?.value_date ?? briefing?.date, briefing?.today || briefing?.date, locale);
  const advice = energyAdvice(briefing);
  const reserveMessage = latest ? "" : energyStale ? translate(locale, "energyInsufficientData") : advice.reason ||
    (reserve === undefined ? translate(locale, briefingFailed ? "errorDetail" : briefing ? "unavailableDetail" : "loadingDetail") : "");
  const points = history?.points;
  const energyToday = score?.date || briefing?.today || briefing?.date;
  const number = new Intl.NumberFormat(locale);
  return (
    <div className="app-shell health-detail-shell energy-shell" data-locale={locale}>
      <AppHeader locale={locale} isAdmin={Boolean(session?.is_admin)} />
      <main className="health-detail-page energy-page" data-section="energy">
        {score ? <ScoreScreen panels={panels} data={score} locale={locale}/> : <section className="health-detail-hero">
          <div className="health-detail-hero__heading">
            <a className="health-detail-back" href={`/?lang=${locale}`} aria-label={translate(locale, "healthDetailBack")}>←</a>
            <div><p>{briefing?.date || translate(locale, "today")}</p><h1>{translate(locale, "energyDetailTitle")}</h1></div>
          </div>
          <div className="health-detail-hero__body">
            <div className={`health-detail-gauge${reserve === undefined ? " is-neutral" : ""}`}
              style={{ "--detail-progress": reserve === undefined ? 0 : Math.min(100, Math.max(0, bank?.fill_pct ?? reserve)) } as CSSProperties}>
              <div className="health-detail-gauge__inner">
                <strong data-testid="energy-reserve">{reserve === undefined ? "—" : number.format(reserve)}</strong>
                <span>{reserveLabel}</span>
              </div>
            </div>
            <div className="health-detail-hero__copy">
              {advice.label ? <span className="health-detail-status">{advice.label}</span> : null}
              <h2>{translate(locale, "energyReserve")}</h2>
              {briefing?.readiness_serving?.status === "stale" ? <p>{translate(locale, "state_stale")}</p> : null}
              {briefing?.readiness_serving && briefing.readiness_serving.status !== "stale" && briefing.readiness_serving.confidence !== "final" ? <p>{translate(locale, "state_partial")}</p> : null}
              {reserveMessage ? <p>{reserveMessage}</p> : null}
              <ExplanationPanel locale={locale} explanationKey={bank?.explanation_key} subject={translate(locale, "energy")} />
            </div>
          </div>
        </section>}
        {!score && panels && <MetricPanels data={panels} locale={locale} heading={false}/>}
        {bank ? <section className="health-detail-kpis" aria-label={translate(locale, "healthDetailMain")}>
          {([
            ...(bank.morning_level === undefined ? [] : [["energyCapacity", bank.morning_level] as const]),
            ["energyDrain", bank.drain_so_far],
            ["energyStrain", bank.strain], ["energyStress", bank.stress],
          ] as const).filter(([key]) => !panels?.panels.some(p => "energy" + p.key === key.toLowerCase())).map(([key, value]) => <article key={key}><span>{translate(locale, key)}</span><strong>{number.format(value)}</strong></article>)}
        </section> : null}
        {points?.length ? (
          <section className="health-detail-section surface">
            <div className="health-detail-section__header"><h2>{translate(locale, "energyTrend")}</h2></div>
            <LazyTrendChart ariaLabel={translate(locale, "energyTrend")} tone="energy" kind="bar"
              valueLabel={translate(locale, "energySeriesEndOfDay")}
              secondaryLabel={translate(locale, "energySeriesMorning")}
              data={[...points].sort((a, b) => a.date.localeCompare(b.date)).slice(-14).map((point) => ({
                label: point.date === energyToday
                  ? translate(locale, "today")
                  : new Intl.DateTimeFormat(locale, { day: "numeric", month: "short" }).format(new Date(`${point.date}T12:00:00`)),
                value: point.current_eod,
                secondary: point.capacity,
              }))} />
            {points.length >= 2 && points.some((point) => point.date === energyToday) ? (
              <p className="trend-chart__note">{translate(locale, "energyTodaySoFar")}</p>
            ) : null}
            <details className="energy-history-details" open={points.length === 1}>
              <summary>{translate(locale, "energyDailyValues")}</summary>
            <div className="energy-history-list">
              {[...points].sort((a, b) => b.date.localeCompare(a.date)).slice(0, 14).map((point) => (
                <div key={point.date} className="energy-history-list__row">
                  <span>{new Intl.DateTimeFormat(locale, { day: "numeric", month: "short" }).format(new Date(`${point.date}T12:00:00`))}</span>
                  <meter min={Math.min(-50, ...points.map((p) => p.current_eod))} max={Math.max(100, ...points.map((p) => p.current_eod))} value={point.current_eod} aria-label={point.date} />
                  <strong>{point.capacity} → {point.current_eod}</strong>
                </div>
              ))}
            </div>
            </details>
          </section>
        ) : (score || panels) && historyFailed ? null : <section className="health-detail-section surface"><h2>{translate(locale, "energyTrend")}</h2><p className="empty-note">{translate(locale, historyFailed ? "errorDetail" : history ? "historyAccruing" : "loadingDetail")}</p></section>}
        <section className="health-detail-section surface energy-insights">
          {domain ? (
            <InsightPair
              locale={locale}
              observation={domain.insight.observation}
              meaning={domain.insight.meaning}
              action={domain.insight.next_step?.text}
              ai={domain.ai_insight}
              state={state.status === "ready" ? state.insights.generation.slots?.find((slot) => slot.key === "energy")?.state : undefined}
              reasonCode={state.status === "ready" ? state.insights.generation.slots?.find((slot) => slot.key === "energy")?.reason_code : undefined}
              preview={state.status === "ready" && state.insights.generation.narrative_mode === "preview"}
            />
          ) : state.status === "loading" ? (
            <StatusPanel state="loading" title={translate(locale, "loadingTitle")} detail={translate(locale, "loadingDetail")} />
          ) : state.status === "unauthenticated" ? (
            <div className="standalone-status">
              <StatusPanel state="error" title={translate(locale, "signInTitle")} detail={translate(locale, "signInDetail")} />
              <a className="primary-action" href={`/login?next=${encodeURIComponent(`/energy?lang=${locale}`)}`}>{translate(locale, "signIn")}</a>
            </div>
          ) : state.status === "error" ? (
            <div className="standalone-status">
              {score || panels ? <p className="health-detail-partial">{translate(locale,"healthDetailPartial")}</p>
                : <StatusPanel state="error" title={translate(locale, "errorTitle")} detail={state.message} />}
              <button
                type="button"
                className="primary-action"
                onClick={() => {
                  setState({ status: "loading" });
                  setBriefingFailed(false);
                  setHistoryFailed(false);
                  setReloadKey((value) => value + 1);
                }}
              >
                {translate(locale, "retry")}
              </button>
            </div>
          ) : <p className="empty-note">{translate(locale, "historyAccruing")}</p>}
        </section>
      </main>
    </div>
  );
}
