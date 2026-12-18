import {
  ClientApiError,
  getEnergyHistory,
  getHealthBriefing,
  getReadinessHistory,
  getSession,
  getTodayInsights,
  type EnergyHistoryDayResponse,
  type HealthBriefingResponse,
  type ReadinessHistoryResponse,
  type SessionResponse,
  type TodayInsightsResponse,
} from "../../api/client";
import type { Locale } from "../../i18n";

export interface DashboardResources {
  briefing: HealthBriefingResponse;
  todayInsights?: TodayInsightsResponse;
  readinessHistory?: ReadinessHistoryResponse;
  energyHistory?: EnergyHistoryDayResponse;
  session?: SessionResponse;
  missing: string[];
}

export interface DashboardLoaders {
  briefing: typeof getHealthBriefing;
  todayInsights: typeof getTodayInsights;
  readinessHistory: typeof getReadinessHistory;
  energyHistory: typeof getEnergyHistory;
  session: typeof getSession;
}

const defaultLoaders: DashboardLoaders = {
  briefing: getHealthBriefing,
  todayInsights: getTodayInsights,
  readinessHistory: getReadinessHistory,
  energyHistory: getEnergyHistory,
  session: getSession,
};

export async function loadDashboardResources(
  locale: Locale,
  signal?: AbortSignal,
  loaders: DashboardLoaders = defaultLoaders,
): Promise<DashboardResources> {
  const insights = loaders.todayInsights(locale, signal, "catalog5");
  // Older servers omit the bundle. A missing Today snapshot must not
  // prevent the dated fallback from loading on a sparse day.
  const capture = insights.then(
    value => value.briefing?.date === value.date ? value.briefing : loaders.briefing(locale, signal),
    (error: unknown) => {
      if (signal?.aborted || (error instanceof ClientApiError && [401, 403].includes(error.status))) throw error;
      return loaders.briefing(locale, signal);
    },
  );
  const [briefing, todayInsights, readinessHistory, energyHistory, session] =
    await Promise.allSettled([
      capture,
      insights,
      loaders.readinessHistory(30, signal),
      loaders.energyHistory(14, signal),
      loaders.session(signal),
    ]);

  if (briefing.status === "rejected") {
    throw briefing.reason;
  }

  // Never reuse a previous snapshot after an access failure.
  for (const result of [todayInsights, session]) {
    if (result.status === "rejected" && result.reason instanceof ClientApiError &&
        [401, 403].includes(result.reason.status)) throw result.reason;
  }

  const optional = { todayInsights, readinessHistory, energyHistory, session };
  const missing = Object.entries(optional)
    .filter(([, result]) => result.status === "rejected")
    .map(([name]) => name);

  return {
    briefing: briefing.value,
    todayInsights: fulfilled(todayInsights),
    readinessHistory: fulfilled(readinessHistory),
    energyHistory: fulfilled(energyHistory),
    session: fulfilled(session),
    missing,
  };
}

export function refreshedDashboard(next: DashboardResources, previous?: DashboardResources): DashboardResources {
  if (next.todayInsights || !previous?.todayInsights ||
      previous.todayInsights.date !== (next.briefing.today || next.briefing.date) ||
      previous.session?.is_admin !== next.session?.is_admin) return next;
  // Keep the last coherent response together until the next scheduled attempt.
  return { ...previous };
}

function fulfilled<T>(result: PromiseSettledResult<T>): T | undefined {
  return result.status === "fulfilled" ? result.value : undefined;
}
