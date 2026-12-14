import type { HealthBriefingResponse, TodayInsightsResponse } from "../../api/client";

export type DashboardDataState = "ready" | "partial" | "stale" | "unavailable";
export type ScoreTone = "readiness" | "energy" | "sleep";

export interface DashboardScore {
  label: string;
  value?: number;
  status: string;
  detail?: string;
  /** Morning energy level, shown on its own line; the score itself is always out of 100. */
  capacity?: number;
  tone: ScoreTone;
  explanationKey?: string;
  /** Energy only: ring fill from the server (`energy_bank.fill_pct`); absent on the legacy path. */
  fillPct?: number;
  /** Sleep only: the latest night's duration when the server shows a duration tile. */
  night?: { date: string; hours: number };
  /** Day of a value that is not today's: the latest known one stands in with its date. */
  asOf?: string;
}

export interface DashboardViewModel {
  date: string;
  /** "Today" on the server; `date` only when the server did not send it. */
  today: string;
  state: DashboardDataState;
  readiness?: DashboardScore;
  energy?: DashboardScore;
  sleep?: DashboardScore;
  title: string;
  detail: string;
  alerts: HealthBriefingResponse["alerts"];
  sections: HealthBriefingResponse["sections"];
  metricCards: HealthBriefingResponse["metric_cards"];
  illness?: {
    confidence: string;
    reason: string;
    pattern?: string;
  };
  degradedResources: readonly string[];
  checkinAnswer?: string;
  todayInsights?: TodayInsightsResponse;
  readinessExplanationKey?: string;
}

/** The v2 Today screen is used only when the server sent a verdict. */
export function hasTodayVerdict(todayInsights?: TodayInsightsResponse): boolean {
  return Boolean(todayInsights?.verdict);
}

/** NaN or a missing value stays NaN: callers must not turn it into a shown 0. */
function finiteOrUndefined(value: number): number | undefined {
  return Number.isFinite(value) ? value : undefined;
}

export function clampPercent(value: number): number {
  if (!Number.isFinite(value)) {
    return Number.NaN;
  }
  return Math.min(100, Math.max(0, Math.round(value)));
}

export function classifyBriefing(
  briefing: HealthBriefingResponse,
): DashboardDataState {
  if (!briefing.date || !briefing.readiness_serving) {
    return "unavailable";
  }

  const { status, confidence } = briefing.readiness_serving;
  if (status === "missing") {
    return "unavailable";
  }
  if (status === "stale") {
    return "stale";
  }
  // "capped" is complete data whose score a rule limits (sleep debt, stress,
  // illness): nothing is still arriving, so it is not a partial state.
  if (status === "capped") {
    return "ready";
  }
  if (status !== "fresh" || confidence !== "final") {
    return "partial";
  }
  return "ready";
}

export function buildDashboardViewModel(
  briefing: HealthBriefingResponse,
  degradedResources: readonly string[] = [],
  todayInsights?: TodayInsightsResponse,
): DashboardViewModel {
  const state = classifyBriefing(briefing);
  const guidance = briefing.today_guidance;
  const today = briefing.today || briefing.date;
  const latestReadiness = briefing.readiness_latest;
  const servedToday = state === "ready" || state === "partial";
  const readinessFromLatest =
    latestReadiness !== undefined &&
    Number.isFinite(latestReadiness.value) &&
    (!servedToday || (briefing.readiness_today === undefined && latestReadiness.date === briefing.date));
  const readiness: DashboardScore | undefined = readinessFromLatest
    ? {
        label: "",
        value: clampPercent(latestReadiness.value),
        status: "",
        tone: "readiness" as const,
        asOf: latestReadiness.date,
      }
    : state === "unavailable"
      ? undefined
      : {
          label: servedToday ? briefing.readiness_today_label || briefing.readiness_label : "",
          value: servedToday ? finiteOrUndefined(clampPercent(briefing.readiness_today ?? Number.NaN)) : undefined,
          status: briefing.readiness_serving?.reason || (servedToday ? briefing.readiness_tip : ""),
          tone: "readiness" as const,
          asOf: briefing.date !== today ? briefing.date : undefined,
        };

  const latestEnergy = briefing.energy_bank_status !== "stale" && briefing.energy_bank_current !== undefined
    ? { date: briefing.date, value: briefing.energy_bank_current }
    : briefing.energy_latest;
  const advice = energyAdvice(briefing);
  const bankAvailable = briefing.energy_bank !== undefined && briefing.energy_bank_status !== "stale";
  const energy: DashboardScore | undefined =
    briefing.energy_bank && bankAvailable
      ? {
          label: advice.label,
          value: finiteOrUndefined(clampPercent(briefing.energy_bank.current)),
          status: advice.reason,
          capacity:
            briefing.energy_bank.morning_level === undefined
              ? undefined
              : Math.round(briefing.energy_bank.morning_level),
          fillPct: briefing.energy_bank.fill_pct === undefined
            ? undefined
            : finiteOrUndefined(clampPercent(briefing.energy_bank.fill_pct)),
          tone: "energy" as const,
          explanationKey: briefing.energy_bank.explanation_key,
          // A held day shows the last value with the day it comes from.
          asOf: briefing.energy_bank.value_date || (briefing.date !== today ? briefing.date : undefined),
        }
      : latestEnergy !== undefined && Number.isFinite(latestEnergy.value)
        ? {
            label: "",
            value: clampPercent(latestEnergy.value),
            status: "",
            tone: "energy" as const,
            asOf: latestEnergy.date,
          }
        : undefined;

  // The server picks the sleep tile: a score, the latest night's duration, or none.
  const tile = briefing.sleep_tile;
  const quality = briefing.sleep_quality;
  const sleep: DashboardScore | undefined =
    tile?.mode === "score" && tile.value !== undefined
      ? {
          label: "",
          value: finiteOrUndefined(clampPercent(tile.value)),
          status: quality?.confidence ?? "",
          tone: "sleep" as const,
          explanationKey: quality?.explanation_key,
          asOf: tile.date,
        }
      : tile?.mode === "duration" && tile.value !== undefined && tile.date
        ? {
            label: "",
            status: "",
            tone: "sleep" as const,
            night: { date: tile.date, hours: tile.value },
          }
        : tile || briefing.sleep
          ? { label: "", status: "", detail: "—", tone: "sleep" as const }
          : undefined;

  return {
    date: briefing.date,
    today,
    state,
    readiness,
    energy,
    sleep,
    title: guidance?.summary || briefing.greeting,
    detail: guidance?.reason || briefing.readiness_tip,
    alerts: briefing.alerts ?? [],
    sections: briefing.sections ?? [],
    metricCards: briefing.metric_cards ?? [],
    illness:
      briefing.illness_suspicion &&
      ["moderate", "high"].includes(briefing.illness_suspicion.confidence)
        ? {
            confidence: briefing.illness_suspicion.confidence,
            reason: briefing.illness_suspicion.reason,
            pattern: briefing.illness_suspicion.pattern,
          }
        : undefined,
    degradedResources,
    checkinAnswer:
      briefing.subjective_checkin?.status === "answered"
        ? briefing.subjective_checkin.answer
        : undefined,
    todayInsights,
    readinessExplanationKey: servedToday ? briefing.readiness_explanation_key : undefined,
  };
}

export function energyAdvice(briefing?: HealthBriefingResponse) {
  const bank = briefing?.energy_bank;
  const guidance = briefing?.today_guidance;
  if (!bank || briefing?.energy_bank_status === "stale") return { label: "", reason: "" };
  if (guidance?.action && bank.action_verdict !== "insufficient_data" && guidance.action !== bank.action_verdict) {
    return { label: guidance.label, reason: guidance.reason };
  }
  return { label: bank.verdict_label || "", reason: bank.verdict_reason };
}
