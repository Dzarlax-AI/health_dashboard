import type { HealthBriefingResponse, SleepNight, TodayInsightsResponse } from "../../api/client";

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
  /** Sleep only: the latest night on the server when today's has no score yet. */
  night?: { date: string; hours: number };
}

export interface DashboardViewModel {
  date: string;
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

export function clampPercent(value: number): number {
  if (!Number.isFinite(value)) {
    return 0;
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
  if (status !== "fresh" || confidence !== "final") {
    return "partial";
  }
  return "ready";
}

export function buildDashboardViewModel(
  briefing: HealthBriefingResponse,
  degradedResources: readonly string[] = [],
  todayInsights?: TodayInsightsResponse,
  latestSleepNight?: SleepNight,
): DashboardViewModel {
  const state = classifyBriefing(briefing);
  const guidance = briefing.today_guidance;
  const readiness =
    state === "unavailable"
      ? undefined
      : {
          label: briefing.readiness_today_label || briefing.readiness_label,
          value: clampPercent(briefing.readiness_today),
          status: briefing.readiness_serving?.reason || briefing.readiness_tip,
          tone: "readiness" as const,
        };

  const energy = briefing.energy_bank
    ? {
        label: briefing.energy_bank.verdict_label || "",
        value: clampPercent(briefing.energy_bank.current),
        status: briefing.energy_bank.verdict_reason,
        capacity:
          briefing.energy_bank.morning_level === undefined
            ? undefined
            : Math.round(briefing.energy_bank.morning_level),
        tone: "energy" as const,
        explanationKey: briefing.energy_bank.explanation_key,
      }
    : undefined;

  const quality = briefing.sleep_quality;
  const sleep =
    quality?.score_pct !== undefined && quality.confidence !== "provisional"
      ? {
          label: "",
          value: clampPercent(quality.score_pct),
          status: quality.confidence,
          detail: briefing.sleep
            ? `${briefing.sleep.total_avg.toFixed(1)} h`
            : undefined,
          tone: "sleep" as const,
          explanationKey: quality.explanation_key,
        }
      : // One rule with the sleep screen: until today's night has a score, show
        // the latest night the server has, with its date; never an average.
        latestSleepNight?.asleep_hours !== undefined
        ? {
            label: "",
            status: "",
            tone: "sleep" as const,
            night: { date: latestSleepNight.date, hours: latestSleepNight.asleep_hours },
          }
        : briefing.sleep
          ? { label: "", status: "", detail: "—", tone: "sleep" as const }
          : undefined;

  return {
    date: briefing.date,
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
    readinessExplanationKey: briefing.readiness_explanation_key,
  };
}
