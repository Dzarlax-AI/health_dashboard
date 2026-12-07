import {
  getAIBriefing,
  getDerivedMetrics,
  getHealthBriefing,
  getMetricRange,
  getSleepDurationBalance,
  getSleepDurationComparison,
  getSleepGoal,
  getSleepNights,
  getSection,
  getSession,
  getTodayInsights,
  type AIBriefingResponse,
  type DerivedMetricsResponse,
  type HealthBriefingResponse,
  type MetricRangeResponse,
  type SectionResponse,
  type SessionResponse,
  type SleepDurationBalanceResponse,
  type SleepDurationComparison,
  type SleepGoalResponse,
  type SleepNight,
  type TodayInsightsResponse,
} from "../../api/client";
import type { Locale } from "../../i18n";

export interface SleepResources {
  briefing: HealthBriefingResponse;
  section?: SectionResponse;
  ai?: AIBriefingResponse;
  wake?: DerivedMetricsResponse;
  range?: MetricRangeResponse;
  session?: SessionResponse;
  balance?: SleepDurationBalanceResponse;
  comparison?: SleepDurationComparison | null;
  goal?: SleepGoalResponse;
  todayInsights?: TodayInsightsResponse;
  /** Per-night stages and efficiency from /api/sleep/nights, newest last. */
  nights?: SleepNight[];
  missing: string[];
}

export interface SleepLoaders {
  briefing: typeof getHealthBriefing;
  section: typeof getSection;
  ai: typeof getAIBriefing;
  range: typeof getMetricRange;
  wake: typeof getDerivedMetrics;
  session: typeof getSession;
  balance: typeof getSleepDurationBalance;
  comparison?: typeof getSleepDurationComparison;
  goal: typeof getSleepGoal;
  todayInsights?: typeof getTodayInsights;
  nights: typeof getSleepNights;
}

const defaultLoaders: SleepLoaders = {
  briefing: getHealthBriefing,
  section: getSection,
  ai: getAIBriefing,
  range: getMetricRange,
  wake: getDerivedMetrics,
  session: getSession,
  balance: getSleepDurationBalance,
  comparison: getSleepDurationComparison,
  goal: getSleepGoal,
  todayInsights: getTodayInsights,
  nights: getSleepNights,
};

function normalizedDate(value: string): string | undefined {
  const candidate = value.slice(0, 10);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(candidate)) return undefined;
  const parsed = new Date(`${candidate}T12:00:00`);
  return Number.isNaN(parsed.getTime()) || parsed.toISOString().slice(0, 10) !== candidate
    ? undefined
    : candidate;
}

function dateOffset(date: string, days: number): string {
  const value = new Date(`${date}T12:00:00`);
  value.setDate(value.getDate() + days);
  return value.toISOString().slice(0, 10);
}

function throwIfAborted(signal?: AbortSignal): void {
  if (signal?.aborted) {
    throw signal.reason ?? new DOMException("The request was aborted", "AbortError");
  }
}

function fulfilled<T>(result: PromiseSettledResult<T>): T | undefined {
  return result.status === "fulfilled" ? result.value : undefined;
}

export async function loadSleepResources(
  locale: Locale,
  signal?: AbortSignal,
  loaders: SleepLoaders = defaultLoaders,
  onCharts?: (resources: SleepResources) => void,
): Promise<SleepResources> {
  const rawBriefing = await loaders.briefing(locale, signal);
  const briefingDate = normalizedDate(rawBriefing.date);
  const briefing = briefingDate ? { ...rawBriefing, date: briefingDate } : rawBriefing;
  const embeddedComparison = briefing.sleep_duration_comparison;
  const supporting = Promise.allSettled([
    loaders.section("sleep", locale, signal),
    loaders.ai(locale, signal),
    loaders.session(signal),
    loaders.balance(signal, briefingDate),
    loaders.goal(signal, briefingDate),
    loaders.todayInsights?.(locale, signal) ?? Promise.resolve(undefined),
    embeddedComparison && embeddedComparison.wake_date === briefingDate
      ? embeddedComparison
      : loaders.comparison?.(signal, briefingDate),
  ] as const);
  const rangeAndWake = Promise.allSettled([loaders.range("sleep_total", signal)]).then(async ([range]) => {
    if (!briefingDate || signal?.aborted) return { range, wake: undefined, nights: undefined };
    const earliest = normalizedDate(fulfilled(range)?.min ?? "");
    const from = earliest && earliest <= briefingDate ? earliest : dateOffset(briefingDate, -89);
    const [wake, nights] = await Promise.allSettled([
      loaders.wake("wake_time", from, briefingDate, signal),
      loaders.nights(signal, from, briefingDate),
    ]);
    throwIfAborted(signal);
    if (nights.status === "fulfilled") {
      onCharts?.({ briefing, nights: nights.value, missing: [] });
    }
    return { range, wake, nights };
  });
  const [[section, ai, session, balance, goal, insights, comparison], { range, wake, nights }] = await Promise.all([supporting, rangeAndWake]);
  throwIfAborted(signal);
  const sleepNights = nights?.status === "fulfilled" ? nights.value : undefined;
  return {
    briefing, nights: sleepNights, section: fulfilled(section), ai: fulfilled(ai), session: fulfilled(session),
    range: fulfilled(range), wake: wake && fulfilled(wake), balance: fulfilled(balance),
    goal: fulfilled(goal), comparison: fulfilled(comparison), todayInsights: fulfilled(insights),
    missing: [...(nights?.status === "rejected" ? ["nights"] : []), ...[
      section.status === "rejected" ? "section" : undefined,
      ai.status === "rejected" ? "ai" : undefined,
      session.status === "rejected" ? "session" : undefined,
      range.status === "rejected" ? "range" : undefined,
      wake?.status === "rejected" ? "wake" : undefined,
      balance.status === "rejected" ? "balance" : undefined,
      goal.status === "rejected" ? "goal" : undefined,
      insights.status === "rejected" ? "todayInsights" : undefined,
    ].filter((name): name is string => Boolean(name))],
  };
}
