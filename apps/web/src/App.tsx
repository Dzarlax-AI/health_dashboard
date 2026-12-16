import { useEffect, useMemo, useRef, useState } from "react";

import {
  ClientApiError,
  getPendingInboxPrompts,
  type PendingCheckinPrompt,
} from "./api/client";
import {
  clearSessionRecoveryAttempt,
  recoverSessionOnUnauthorized,
} from "./auth/sessionRecovery";
import { AppHeader } from "./components/AppHeader";
import { StatusPanel } from "./components/StatusPanel";
import { fixtureNames, fixtureResources, resolveFixture } from "./features/dashboard/fixtures";
import { DashboardDetails } from "./features/dashboard/DashboardDetails";
import { DashboardHero } from "./features/dashboard/DashboardHero";
import {
  isTransientRefreshError,
  isTodayInsightsGenerationPending,
  todayInsightsPollDelayMs,
} from "./features/dashboard/aiPolling";
import { refreshedDashboard, loadDashboardResources, type DashboardResources } from "./features/dashboard/loader";
import { buildDashboardViewModel, hasTodayVerdict } from "./features/dashboard/model";
import { ScoreSummaryCard } from "./features/dashboard/ScoreSummaryCard";
import { scoreLabel, sleepNightLabel, sleepNightScore } from "./features/dashboard/sleepNight";
import { SleepComparisonCard } from "./features/sleep/SleepComparisonCard";
import { TodayInsights } from "./features/dashboard/TodayInsights";
import { TodayScreen } from "./features/dashboard/TodayScreen";
import { resolveHealthSection } from "./features/health-detail/config";
import { HealthDetailPage } from "./features/health-detail/HealthDetailPage";
import { InboxPage } from "./features/inbox/InboxPage";
import { PendingCheckinCard } from "./features/inbox/PendingCheckinCard";
import { SleepPage } from "./features/sleep/SleepPage";
import { ScoreRoute } from "./features/screens/ScoreScreen";
import { TrendsScreenPage } from "./features/screens/TrendsScreenPage";
import { EnergyPage } from "./features/energy/EnergyPage";
import { MetricsPage } from "./features/metrics/MetricsPage";
import { MetricDetailPage } from "./features/metrics/MetricDetailPage";
import { SettingsPage } from "./features/settings/SettingsPage";
import { AdminPage } from "./features/admin/AdminPage";
import { resolveLocale, translate, type Locale } from "./i18n";

type AppState =
  | { status: "loading" }
  | { status: "ready"; resources: DashboardResources }
  | { status: "unauthenticated" }
  | { status: "error"; message: string };

const PENDING_INBOX_REFRESH_MS = 5 * 60 * 1000;
const PENDING_INBOX_RETRY_BASE_MS = 30 * 1000;
const PENDING_INBOX_MAX_RETRIES = 3;

function fixtureHref(locale: Locale, fixture: string): string {
  return `/?${new URLSearchParams({ lang: locale, fixture }).toString()}`;
}

function DashboardApp() {
  const params = new URLSearchParams(window.location.search);
  const locale = resolveLocale(params.get("lang"));
  const fixtureEnabled = import.meta.env.VITE_ENABLE_FIXTURES === "true";
  const fixture = fixtureEnabled ? resolveFixture(params.get("fixture")) : undefined;
  const [reloadKey, setReloadKey] = useState(0);
  const [liveState, setLiveState] = useState<AppState>({ status: "loading" });
  const [pendingPrompts, setPendingPrompts] = useState<PendingCheckinPrompt[]>([]);
  const [inboxSupported, setInboxSupported] = useState(false);
  const [inboxUnreadCount, setInboxUnreadCount] = useState(0);
  const [pendingReloadKey, setPendingReloadKey] = useState(0);
  const inboxDisabledRef = useRef(false);
  const pendingRetryAttemptsRef = useRef(0);
  const aiPollAttempts = useRef(0);
  const fixtureState: AppState | undefined = fixture
    ? fixture === "loading"
      ? { status: "loading" }
      : fixture === "error"
        ? { status: "error", message: translate(locale, "errorDetail") }
        : { status: "ready", resources: fixtureResources(locale, fixture) }
    : undefined;
  const state = fixtureState ?? liveState;

  useEffect(() => {
    document.documentElement.lang = locale;
    aiPollAttempts.current = 0;
  }, [locale]);

  useEffect(() => {
    if (fixture) {
      return;
    }
    const controller = new AbortController();
    loadDashboardResources(locale, controller.signal)
      .then((resources) => {
        if (controller.signal.aborted) return;
        clearSessionRecoveryAttempt(window.sessionStorage);
        setLiveState(current => ({
          status: "ready",
          resources: refreshedDashboard(resources, current.status === "ready" ? current.resources : undefined),
        }));
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) {
          return;
        }
        if (recoverSessionOnUnauthorized(
          error,
          window.location,
          window.sessionStorage,
          (target) => window.location.assign(target),
        )) {
          return;
        }
        if (error instanceof ClientApiError && error.status === 401) {
          setLiveState({ status: "unauthenticated" });
          return;
        }
        setLiveState(current => current.status === "ready" && isTransientRefreshError(error)
          ? { ...current }
          : {
              status: "error",
              message: error instanceof Error ? error.message : translate(locale, "errorDetail"),
            });
      });
    return () => controller.abort();
  }, [fixture, locale, reloadKey]);

  useEffect(() => {
    if (fixture || inboxDisabledRef.current) {
      return;
    }
    const controller = new AbortController();
    let retryTimer: number | undefined;
    getPendingInboxPrompts(locale, controller.signal)
      .then((res) => {
        pendingRetryAttemptsRef.current = 0;
        setInboxSupported(true);
        setPendingPrompts(res.prompts ?? []);
        setInboxUnreadCount(res.unread_count ?? 0);
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) {
          return;
        }
        if (error instanceof ClientApiError && error.status === 404) {
          inboxDisabledRef.current = true;
          setInboxSupported(false);
          setPendingPrompts([]);
          setInboxUnreadCount(0);
          return;
        }
        if (error instanceof ClientApiError && error.status === 401) {
          return;
        }
        if (
          document.visibilityState === "visible" &&
          pendingRetryAttemptsRef.current < PENDING_INBOX_MAX_RETRIES
        ) {
          pendingRetryAttemptsRef.current += 1;
          retryTimer = window.setTimeout(
            () => setPendingReloadKey((value) => value + 1),
            PENDING_INBOX_RETRY_BASE_MS * pendingRetryAttemptsRef.current,
          );
        }
      });
    return () => {
      controller.abort();
      if (retryTimer !== undefined) {
        window.clearTimeout(retryTimer);
      }
    };
  }, [fixture, locale, reloadKey, pendingReloadKey]);

  useEffect(() => {
    if (fixture) {
      return;
    }
    let intervalId: number | undefined;
    const stopInterval = () => {
      if (intervalId !== undefined) {
        window.clearInterval(intervalId);
        intervalId = undefined;
      }
    };
    const startInterval = () => {
      stopInterval();
      if (document.visibilityState === "visible" && !inboxDisabledRef.current) {
        intervalId = window.setInterval(() => {
          if (inboxDisabledRef.current) {
            stopInterval();
            return;
          }
          setPendingReloadKey((value) => value + 1);
        }, PENDING_INBOX_REFRESH_MS);
      }
    };
    const handleVisibilityChange = () => {
      if (document.visibilityState === "visible" && !inboxDisabledRef.current) {
        pendingRetryAttemptsRef.current = 0;
        setPendingReloadKey((value) => value + 1);
      }
      startInterval();
    };
    startInterval();
    document.addEventListener("visibilitychange", handleVisibilityChange);
    return () => {
      document.removeEventListener("visibilitychange", handleVisibilityChange);
      stopInterval();
    };
  }, [fixture]);

  useEffect(() => {
    const currentTodayInsights =
      state.status === "ready" ? state.resources.todayInsights : undefined;
    const pollDelay =
      state.status === "ready"
        ? todayInsightsPollDelayMs(currentTodayInsights, aiPollAttempts.current)
        : undefined;
    if (pollDelay === undefined || fixture) {
      return;
    }
    let timer: number | undefined;
    const schedule = () => {
      if (timer !== undefined) {
        window.clearTimeout(timer);
      }
      timer =
        document.visibilityState === "visible"
          ? window.setTimeout(() => {
              if (isTodayInsightsGenerationPending(currentTodayInsights)) {
                aiPollAttempts.current += 1;
              }
              setReloadKey((value) => value + 1);
            }, pollDelay)
          : undefined;
    };
    schedule();
    document.addEventListener("visibilitychange", schedule);
    return () => {
      document.removeEventListener("visibilitychange", schedule);
      if (timer !== undefined) {
        window.clearTimeout(timer);
      }
    };
  }, [fixture, state]);

  const model = useMemo(
    () =>
      state.status === "ready"
        ? buildDashboardViewModel(
            state.resources.briefing,
            state.resources.missing,
            state.resources.todayInsights,
          )
        : undefined,
    [state],
  );

  return (
    <div className="app-shell" data-locale={locale} data-fixture={fixture}>
      <AppHeader
        locale={locale}
        isAdmin={state.status === "ready" && state.resources.session?.is_admin}
        showInbox={inboxSupported}
        inboxUnreadCount={inboxUnreadCount}
      />
      <main className="page">
        {fixtureEnabled ? (
          <nav className="fixture-switcher" aria-label={translate(locale, "fixtureNav")}>
            {fixtureNames.map((candidate) => (
              <a
                key={candidate}
                href={fixtureHref(locale, candidate)}
                aria-current={candidate === fixture ? "page" : undefined}
              >
                {candidate}
              </a>
            ))}
          </nav>
        ) : null}

        {state.status === "loading" ? (
          <div className="standalone-status">
            <StatusPanel
              state="loading"
              title={translate(locale, "loadingTitle")}
              detail={translate(locale, "loadingDetail")}
            />
          </div>
        ) : state.status === "unauthenticated" ? (
          <div className="standalone-status">
            <StatusPanel
              state="error"
              title={translate(locale, "signInTitle")}
              detail={translate(locale, "signInDetail")}
            />
            <a
              className="primary-action"
              href={`/login?next=${encodeURIComponent(`/?lang=${locale}`)}`}
            >
              {translate(locale, "signIn")}
            </a>
          </div>
        ) : state.status === "error" ? (
          <div className="standalone-status">
            <StatusPanel
              state="error"
              title={translate(locale, "errorTitle")}
              detail={state.message}
            />
            <button
              className="primary-action"
              onClick={() => {
                setLiveState({ status: "loading" });
                setReloadKey((value) => value + 1);
              }}
            >
              {translate(locale, "retry")}
            </button>
          </div>
        ) : model ? (
          <>
            {inboxSupported && pendingPrompts.length > 0 ? (
              <PendingCheckinCard
                locale={locale}
                prompts={pendingPrompts}
                onAnswered={(_promptId, res) => {
                  if (typeof res.unread_count === "number") {
                    setInboxUnreadCount(res.unread_count);
                  }
                  setPendingReloadKey((k) => k + 1);
                  setReloadKey((k) => k + 1);
                }}
                onExpired={() => {
                  setPendingReloadKey((k) => k + 1);
                }}
              />
            ) : null}
            {model.todayInsights && hasTodayVerdict(model.todayInsights) ? (
              <TodayScreen locale={locale} model={model} todayInsights={model.todayInsights} />
            ) : (
              <>
                <DashboardHero locale={locale} model={model} />
                <TodayInsights locale={locale} todayInsights={model.todayInsights} />
                {model.energy || model.sleep ? (
                  <section
                    className="supporting-scores"
                    aria-label={translate(locale, "supportingScores")}
                  >
                    {model.energy ? (
                      <ScoreSummaryCard
                        score={model.energy}
                        locale={locale}
                        fallbackLabel={scoreLabel(translate(locale, "energy"), model.energy, model, locale)}
                        href={`/energy?lang=${locale}`}
                      />
                    ) : null}
                    {model.sleep ? (
                      <ScoreSummaryCard
                        score={sleepNightScore(model.sleep, locale)}
                        locale={locale}
                        fallbackLabel={sleepNightLabel(translate(locale, "sleep"), model, locale)}
                        href={`/sleep?lang=${locale}`}
                        displayStatus={
                          model.sleep.night ? undefined : model.sleep.status === "final"
                            ? translate(locale, "statusFinal")
                            : translate(locale, "statusPartial")
                        }
                      />
                    ) : null}
                  </section>
                ) : null}
              </>
            )}
            {!hasTodayVerdict(model.todayInsights) && state.resources.briefing.sleep_duration_comparison && (
              <SleepComparisonCard
                value={state.resources.briefing.sleep_duration_comparison}
                locale={locale}
                onToday
                today={model.today}
                latestNight={model.sleep?.night ? { date: model.sleep.night.date, minutes: model.sleep.night.hours * 60 } : undefined}
              />
            )}
            <DashboardDetails
              locale={locale}
              model={model}
              ai={undefined}
              hideLegacyAI={Boolean(model.todayInsights)}
              hideTodayMetrics={hasTodayVerdict(model.todayInsights)}
              readinessHistory={state.resources.readinessHistory}
              energyHistory={state.resources.energyHistory}
            />
          </>
        ) : null}
      </main>
    </div>
  );
}

function resolveMetricName(pathname: string): string | undefined {
  const match = /^\/metrics\/([^/]+)$/.exec(pathname);
  if (!match) return undefined;
  try {
    return decodeURIComponent(match[1]);
  } catch {
    return match[1];
  }
}

function resolveInboxItemId(pathname: string): string | undefined {
  const match = /^\/inbox\/([^/]+)$/.exec(pathname);
  if (!match) return undefined;
  try {
    return decodeURIComponent(match[1]);
  } catch {
    return match[1];
  }
}

export function App() {
  const { pathname } = window.location;
  const params = new URLSearchParams(window.location.search);
  const fixture = import.meta.env.VITE_ENABLE_FIXTURES === "true" && params.has("fixture");
  const section = resolveHealthSection(pathname);
  if (!fixture && (section || pathname === "/energy" || pathname === "/sleep")) {
    const locale = resolveLocale(params.get("lang"));
    const domain = section?.key ?? (pathname === "/sleep" ? "sleep" : "energy");
    return <ScoreRoute key={pathname + locale} domain={domain} locale={locale}>
      {(score, panels) => section ? <HealthDetailPage config={section} score={score} panels={panels} />
        : domain === "sleep" ? <SleepPage panels={panels}/> : <EnergyPage score={score} panels={panels}/>}
    </ScoreRoute>;
  }
  if (pathname === "/trends" && !fixture) return <TrendsScreenPage key={resolveLocale(params.get("lang"))} locale={resolveLocale(params.get("lang"))} />;
  if (pathname === "/inbox") return <InboxPage />;
  const inboxItemId = resolveInboxItemId(pathname);
  if (inboxItemId) return <InboxPage itemId={inboxItemId} />;
  if (pathname === "/sleep") return <SleepPage />;
  if (pathname === "/energy") return <EnergyPage />;
  if (pathname === "/metrics") return <MetricsPage />;
  const metricName = resolveMetricName(pathname);
  if (metricName) return <MetricDetailPage metricName={metricName} />;
  if (pathname === "/settings") return <SettingsPage />;
  if (pathname === "/admin") return <AdminPage />;
  return section ? <HealthDetailPage config={section} /> : <DashboardApp />;
}
