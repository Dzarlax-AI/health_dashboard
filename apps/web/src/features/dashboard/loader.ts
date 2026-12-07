import {
  getEnergyHistory,
  getHealthBriefing,
  getLatestSleepNight,
  getReadinessHistory,
  getSession,
  getTodayInsights,
  type EnergyHistoryDayResponse,
  type HealthBriefingResponse,
  type ReadinessHistoryResponse,
  type SessionResponse,
  type SleepNight,
  type TodayInsightsResponse,
} from "../../api/client";
import type { Locale } from "../../i18n";

export interface DashboardResources {
  briefing: HealthBriefingResponse;
  todayInsights?: TodayInsightsResponse;
  readinessHistory?: ReadinessHistoryResponse;
  energyHistory?: EnergyHistoryDayResponse;
  session?: SessionResponse;
  latestSleepNight?: SleepNight;
  missing: string[];
}

export interface DashboardLoaders {
  briefing: typeof getHealthBriefing;
  todayInsights: typeof getTodayInsights;
  readinessHistory: typeof getReadinessHistory;
  energyHistory: typeof getEnergyHistory;
  session: typeof getSession;
  latestSleepNight: typeof getLatestSleepNight;
}

const defaultLoaders: DashboardLoaders = {
  briefing: getHealthBriefing,
  todayInsights: getTodayInsights,
  readinessHistory: getReadinessHistory,
  energyHistory: getEnergyHistory,
  session: getSession,
  latestSleepNight: getLatestSleepNight,
};

export async function loadDashboardResources(
  locale: Locale,
  signal?: AbortSignal,
  loaders: DashboardLoaders = defaultLoaders,
): Promise<DashboardResources> {
  const [briefing, todayInsights, readinessHistory, energyHistory, session, latestSleepNight] =
    await Promise.allSettled([
      loaders.briefing(locale, signal),
      loaders.todayInsights(locale, signal),
      loaders.readinessHistory(30, signal),
      loaders.energyHistory(14, signal),
      loaders.session(signal),
      loaders.latestSleepNight(signal),
    ]);

  if (briefing.status === "rejected") {
    throw briefing.reason;
  }

  const optional = { todayInsights, readinessHistory, energyHistory, session, latestSleepNight };
  const missing = Object.entries(optional)
    .filter(([, result]) => result.status === "rejected")
    .map(([name]) => name);

  return {
    briefing: briefing.value,
    todayInsights: fulfilled(todayInsights),
    readinessHistory: fulfilled(readinessHistory),
    energyHistory: fulfilled(energyHistory),
    session: fulfilled(session),
    latestSleepNight: fulfilled(latestSleepNight),
    missing,
  };
}

function fulfilled<T>(result: PromiseSettledResult<T>): T | undefined {
  return result.status === "fulfilled" ? result.value : undefined;
}
