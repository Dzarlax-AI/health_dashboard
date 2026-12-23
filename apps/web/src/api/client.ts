import { announceAdmin } from "../components/headerMemory";
import createClient from "openapi-fetch";

import type { Locale } from "../i18n";
import type { components, operations, paths } from "./generated/schema";

export type DashboardResponse = components["schemas"]["DashboardResponse"];
export type HealthBriefingResponse = components["schemas"]["HealthBriefingResponse"];
export type AIBriefingResponse = components["schemas"]["AIBriefingResponse"];
export type TodayInsightsResponse = components["schemas"]["TodayInsightsResponse"];
export type DerivedMetricsResponse = components["schemas"]["DerivedMetricsResponse"];
export type MonitorSeriesResponse = components["schemas"]["MonitorSeriesResponse"];
export type MetricDataResponse = components["schemas"]["MetricDataResponse"] | components["schemas"]["MetricQuantityResponse"];
export type MetricRangeResponse = components["schemas"]["MetricRangeResponse"];
export type ReadinessHistoryResponse = components["schemas"]["ReadinessHistoryResponse"];
export type ExplanationView = components["schemas"]["ExplanationView"];
export type ExplanationBlock = NonNullable<ExplanationView["blocks"]>[number];
export type SectionResponse = components["schemas"]["SectionResponse"];
export type EnergyHistoryDayResponse =
  components["schemas"]["EnergyHistoryDayResponse"];
export type SessionResponse = components["schemas"]["SessionResponse"];
export type SleepDurationBalanceResponse = components["schemas"]["SleepDurationBalanceResponse"];
export type SleepNight = NonNullable<components["schemas"]["SleepNightsResponse"]["nights"]>[number];
export type SleepGoalRequest = components["schemas"]["SleepGoalRequest"];
export type SleepGoalResponse = components["schemas"]["SleepGoalResponse"];
export type SleepGoalValue = NonNullable<SleepGoalResponse["goal"]>;
export type InboxFeedResponse = components["schemas"]["InboxFeedResponse"];
export type InboxItemSummary = NonNullable<InboxFeedResponse["items"]>[number];
export type InboxDetailResponse = components["schemas"]["InboxDetailResponse"];
export type InboxPendingResponse = components["schemas"]["InboxPendingResponse"];
export type PendingCheckinPrompt = NonNullable<InboxPendingResponse["prompts"]>[number];
export type InboxPromptOption = NonNullable<PendingCheckinPrompt["options"]>[number];
export type PromptAnswerRequest = components["schemas"]["PromptAnswerRequest"];
export type PromptAnswerResponse = components["schemas"]["PromptAnswerResponse"];
export type InboxReadResponse = components["schemas"]["InboxReadResponse"];
export type InboxReadAllRequest = components["schemas"]["InboxReadAllRequest"];
export type InboxReadAllResponse = components["schemas"]["InboxReadAllResponse"];
export type NotificationPreferencesResponse =
  components["schemas"]["NotificationPreferencesResponse"];
export type NotificationPreferencesRequest =
  components["schemas"]["NotificationPreferencesRequest"];

export type SleepDurationComparison = NonNullable<components["schemas"]["SleepDurationComparisonResponse"]["comparison"]>;

type MetricDataQuery = operations["getMetricData"]["parameters"]["query"];

export interface MetricDataOptions {
  agg?: MetricDataQuery["agg"];
  bucket?: MetricDataQuery["bucket"];
  bySource?: boolean;
}

export class ClientApiError extends Error {
  readonly status: number;
  readonly retryable: boolean;
  /** Machine-readable reason, when the server sends one. */
  readonly code: string | undefined;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.code = code;
    this.name = "ClientApiError";
    this.status = status;
    this.retryable = status >= 500;
  }
}

const client = createClient<paths>({
  baseUrl: "/",
  headers: {
    Accept: "application/json",
  },
});

function requireData<T>(
  data: T | undefined,
  error: unknown,
  response: Response,
): T {
  if (response.redirected || response.headers.get("content-type")?.includes("text/html")) {
    throw new ClientApiError(401, "Interactive authentication is required");
  }
  if (data === undefined) {
    const detail = typeof error === "string" ? error : response.statusText;
    throw new ClientApiError(response.status, detail || "Client API request failed");
  }
  return data;
}

export async function getDashboard(signal?: AbortSignal): Promise<DashboardResponse> {
  const { data, error, response } = await client.GET("/api/dashboard", { signal });
  return requireData(data, error, response);
}

export async function getHealthBriefing(
  locale: Locale,
  signal?: AbortSignal,
): Promise<HealthBriefingResponse> {
  const { data, error, response } = await client.GET("/api/health-briefing", {
    params: { query: { lang: locale } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getAIBriefing(
  locale: Locale,
  signal?: AbortSignal,
  date?: string,
): Promise<AIBriefingResponse> {
  const { data, error, response } = await client.GET("/api/ai-briefing", {
    params: { query: { lang: locale, date } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getTodayInsights(
  locale: Locale,
  signal?: AbortSignal,
  includeToday?: "briefing" | "catalog5",
): Promise<TodayInsightsResponse> {
  const { data, error, response } = await client.GET("/api/today-insights", {
    params: { query: { lang: locale, include_today: includeToday } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getScreen(
  params: operations["getScreen"]["parameters"],
  signal?: AbortSignal,
): Promise<components["schemas"]["ScreenView"]> {
  const { data, error, response } = await client.GET("/api/screens/{key}", {
    params, signal, cache: "no-store",
  });
  return requireData(data, error, response);
}

export async function getSection(
  key: "sleep" | "cardio" | "activity" | "recovery",
  locale: Locale,
  signal?: AbortSignal,
): Promise<SectionResponse> {
  const { data, error, response } = await client.GET("/api/section/{key}", {
    params: { path: { key }, query: { lang: locale } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getMetricData(
  metric: string,
  from: string | undefined,
  to: string,
  signal?: AbortSignal,
  options: MetricDataOptions = {},
): Promise<MetricDataResponse> {
  const { data, error, response } = await client.GET("/api/metrics/data", {
    headers: { "X-Health-Metrics-Contract": "2" },
    params: {
      query: {
        metric,
        from,
        to,
        bucket: options.bucket ?? "day",
        agg: options.agg,
        by_source: options.bySource ? "1" : "0",
        view: options.bySource ? "full" : "quantity",
        range: from === undefined ? "all" : undefined,
      },
    },
    signal,
  });
  const result = requireData(data, error, response);
  if ("samples" in result) throw new ClientApiError(500, "Unexpected metric history representation");
  return result;
}

export async function getCatalogMetricData(
  metric: string,
  options: Pick<MetricDataQuery, "from" | "to" | "date_field" | "limit" | "cursor"> = {},
  signal?: AbortSignal,
): Promise<components["schemas"]["CatalogSeriesResponse"]> {
  const { data, error, response } = await client.GET("/api/metrics/data", {
    headers: { "X-Health-Metrics-Contract": "2" },
    params: { query: { ...options, metric, view: "catalog" } },
    signal,
  });
  const result = requireData(data, error, response);
  if (!("samples" in result)) throw new ClientApiError(500, "Unexpected catalog representation");
  return result;
}

export interface MetricPlotSeries {
  bucket: string;
  points?: { date: string; qty: number }[] | null;
}

export async function getMetricRange(
  metric: string,
  signal?: AbortSignal,
): Promise<MetricRangeResponse> {
  const { data, error, response } = await client.GET("/api/metrics/range", {
    headers: { "X-Health-Metrics-Contract": "2" },
    params: { query: { metric } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getDerivedMetrics(
  metric: "wake_time",
  from: string,
  to: string,
  signal?: AbortSignal,
): Promise<DerivedMetricsResponse> {
  const { data, error, response } = await client.GET("/api/derived-metrics", {
    params: { query: { metric, from, to } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getMonitorSeries(
  key: "resting_hr" | "hrv" | "respiratory_rate" | "wrist_temp" | "spo2",
  from: string,
  to: string,
  signal?: AbortSignal,
): Promise<MonitorSeriesResponse> {
  const { data, error, response } = await client.GET("/api/monitor-series", {
    params: { query: { key, from, to } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getReadinessHistory(
  days = 30,
  signal?: AbortSignal,
): Promise<ReadinessHistoryResponse> {
  const { data, error, response } = await client.GET("/api/readiness-history", {
    params: { query: { days } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getEnergyHistory(
  days = 14,
  signal?: AbortSignal,
): Promise<EnergyHistoryDayResponse> {
  const { data, error, response } = await client.GET("/api/energy-history", {
    params: { query: { granularity: "day", days } },
    signal,
  });
  const history = requireData(data, error, response);
  if (history.granularity !== "day") {
    throw new ClientApiError(500, "Expected daily energy history");
  }
  return history;
}

export async function getSession(signal?: AbortSignal): Promise<SessionResponse> {
  const { data, error, response } = await client.GET("/api/session", { signal });
  const session = requireData(data, error, response);
  announceAdmin(Boolean(session.is_admin));
  return session;
}

/** The server accepts at most 366 days between `from` and `to`. */
const maxSleepNightsSpanDays = 366;
const dayMs = 24 * 60 * 60 * 1000;

function dayIndex(date: string): number {
  return Date.parse(`${date}T00:00:00Z`) / dayMs;
}

function addDays(date: string, days: number): string {
  return new Date((dayIndex(date) + days) * dayMs).toISOString().slice(0, 10);
}

/**
 * Splits an inclusive YYYY-MM-DD range into consecutive windows the server accepts.
 * Windows do not overlap and together cover every day in the range.
 */
export function sleepNightWindows(from: string, to: string): [string, string][] {
  if (dayIndex(to) - dayIndex(from) < 0) return [[from, to]];
  const windows: [string, string][] = [];
  let start = from;
  for (;;) {
    const end = addDays(start, maxSleepNightsSpanDays) < to ? addDays(start, maxSleepNightsSpanDays) : to;
    windows.push([start, end]);
    if (end >= to) return windows;
    start = addDays(end, 1);
  }
}

/** One night per date, oldest first; a later copy of the same date wins. */
export function mergeSleepNights(nights: readonly SleepNight[]): SleepNight[] {
  const byDate = new Map<string, SleepNight>();
  for (const night of nights) byDate.set(night.date.slice(0, 10), night);
  return [...byDate.values()].sort((a, b) => a.date.localeCompare(b.date));
}

async function fetchSleepNights(signal: AbortSignal | undefined, from?: string, to?: string): Promise<SleepNight[]> {
  const { data, error, response } = await client.GET("/api/sleep/nights", {
    params: { query: { from, to } },
    signal,
  });
  return requireData(data, error, response).nights ?? [];
}

/**
 * Nights in an inclusive range, oldest first. A range longer than the server
 * limit is requested in windows and merged; without both bounds the server
 * applies its own default window.
 */
export async function getSleepNights(
  signal?: AbortSignal,
  from?: string,
  to?: string,
): Promise<SleepNight[]> {
  if (from === undefined || to === undefined) {
    return mergeSleepNights(await fetchSleepNights(signal, from, to));
  }
  const batches = await Promise.all(
    sleepNightWindows(from, to).map(([start, end]) => fetchSleepNights(signal, start, end)),
  );
  return mergeSleepNights(batches.flat());
}

export async function getSleepDurationComparison(
  signal?: AbortSignal,
  date?: string,
): Promise<SleepDurationComparison | null> {
  const { data, error, response } = await client.GET("/api/sleep/comparison", {
    params: { query: { date } },
    signal,
  });
  return requireData(data, error, response).comparison;
}

export async function getSleepDurationBalance(
  signal?: AbortSignal,
  date?: string,
): Promise<SleepDurationBalanceResponse> {
  const { data, error, response } = await client.GET("/api/sleep/balance", {
    params: { query: { date } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getSleepGoal(
  signal?: AbortSignal,
  date?: string,
): Promise<SleepGoalResponse> {
  const { data, error, response } = await client.GET("/api/sleep/goal", {
    params: { query: { date } },
    signal,
  });
  return requireData(data, error, response);
}

export async function putSleepGoal(
  body: SleepGoalRequest,
  signal?: AbortSignal,
): Promise<SleepGoalResponse> {
  const { data, error, response } = await client.PUT("/api/sleep/goal", { body, signal });
  return requireData(data, error, response);
}

const INBOX_CONTRACT_HEADERS = {
  "X-Health-Inbox-Contract": "2",
} as const;

export async function getInbox(
  locale: Locale,
  options: { limit?: number; cursor?: string; filter?: "all" | "unread"; kind?: string } = {},
  signal?: AbortSignal,
): Promise<InboxFeedResponse> {
  const { data, error, response } = await client.GET("/api/inbox", {
    headers: INBOX_CONTRACT_HEADERS,
    params: {
      query: {
        lang: locale,
        limit: options.limit,
        cursor: options.cursor,
        filter: options.filter,
        kind: options.kind,
      },
    },
    signal,
  });
  return requireData(data, error, response);
}

export async function getPendingInboxPrompts(
  locale: Locale,
  signal?: AbortSignal,
): Promise<InboxPendingResponse> {
  const { data, error, response } = await client.GET("/api/inbox/pending", {
    headers: INBOX_CONTRACT_HEADERS,
    params: { query: { lang: locale } },
    signal,
  });
  return requireData(data, error, response);
}

export async function getInboxItem(
  id: string,
  locale: Locale,
  signal?: AbortSignal,
): Promise<InboxDetailResponse> {
  const { data, error, response } = await client.GET("/api/inbox/{id}", {
    headers: INBOX_CONTRACT_HEADERS,
    params: { path: { id }, query: { lang: locale } },
    signal,
  });
  return requireData(data, error, response);
}

export async function answerInboxPrompt(
  promptId: string,
  body: PromptAnswerRequest,
  signal?: AbortSignal,
): Promise<PromptAnswerResponse> {
  const { data, error, response } = await client.POST("/api/prompts/{prompt_id}/answer", {
    headers: INBOX_CONTRACT_HEADERS,
    params: { path: { prompt_id: promptId } },
    body,
    signal,
  });
  return requireData(data, error, response);
}

export async function markInboxItemRead(
  id: string,
  signal?: AbortSignal,
): Promise<InboxReadResponse> {
  const { data, error, response } = await client.POST("/api/inbox/{id}/read", {
    headers: INBOX_CONTRACT_HEADERS,
    params: { path: { id } },
    signal,
  });
  return requireData(data, error, response);
}

export async function markAllInboxRead(
  body: InboxReadAllRequest = {},
  signal?: AbortSignal,
): Promise<InboxReadAllResponse> {
  const { data, error, response } = await client.POST("/api/inbox/read-all", {
    headers: INBOX_CONTRACT_HEADERS,
    body,
    signal,
  });
  return requireData(data, error, response);
}

export async function getNotificationPreferences(
  locale: Locale,
  signal?: AbortSignal,
): Promise<NotificationPreferencesResponse> {
  const { data, error, response } = await client.GET("/api/notifications/preferences", {
    params: { query: { lang: locale } },
    signal,
  });
  return requireData(data, error, response);
}

export async function putNotificationPreferences(
  body: NotificationPreferencesRequest,
  locale: Locale,
  signal?: AbortSignal,
): Promise<NotificationPreferencesResponse> {
  const { data, error, response } = await client.PUT("/api/notifications/preferences", {
    params: { query: { lang: locale } },
    body,
    signal,
  });
  return requireData(data, error, response);
}

export async function getExplanation(
  key: string,
  locale: Locale,
  signal?: AbortSignal,
  date?: string,
): Promise<ExplanationView> {
  const { data, error, response } = await client.GET("/api/explanations/{key}", {
    // The path key is an enum in the contract; unknown keys are answered 404 by the server.
    params: { path: { key: key as "readiness" | "sleep_duration" }, query: { lang: locale, date } },
    signal,
  });
  return requireData(data, error, response);
}
