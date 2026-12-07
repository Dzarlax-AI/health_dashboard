import type { AIBriefingResponse, SleepNight } from "../../api/client";
import type { SleepResources } from "./loader";

export type SleepPhaseCoverage = "complete" | "partial" | "coarse";

/** One night as the server computed it; hours are server values, never recomposed here. */
export interface SleepDay {
  date: string;
  /** Asleep hours. */
  total: number;
  deep: number;
  rem: number;
  core: number;
  unspecified: number;
  awake: number;
  /** Time in bed, from the server; asleep time when the server omits it. */
  inBed: number;
  coverage: SleepPhaseCoverage;
  /** Share of asleep time per stage, computed on the server. */
  stagePct?: Partial<Record<"deep" | "rem" | "core" | "unspecified", number>>;
  wake?: string;
}

function hoursOf(value: number | undefined): number {
  return value !== undefined && Number.isFinite(value) ? Math.max(value, 0) : 0;
}

/**
 * A stage's hours as the server resolved them: its share of asleep time when
 * `stage_pct` is sent (so an unclassified core-only night shows as unspecified),
 * else the raw stage hours.
 */
function resolvedStageHours(total: number, pct: number | undefined, raw: number | undefined): number {
  return pct !== undefined && Number.isFinite(pct) ? (Math.max(pct, 0) / 100) * total : hoursOf(raw);
}

export function sleepDayFromNight(night: SleepNight): SleepDay {
  const total = hoursOf(night.asleep_hours);
  const pct = night.stage_pct;
  return {
    date: night.date.slice(0, 10),
    total,
    deep: resolvedStageHours(total, pct?.deep, night.deep_hours),
    rem: resolvedStageHours(total, pct?.rem, night.rem_hours),
    core: resolvedStageHours(total, pct?.core, night.core_hours),
    unspecified: resolvedStageHours(total, pct?.unspecified, night.unspecified_hours),
    awake: hoursOf(night.awake_hours),
    inBed: night.in_bed_hours === undefined ? total : hoursOf(night.in_bed_hours),
    coverage: night.coverage ?? "partial",
    stagePct: night.stage_pct,
  };
}

export function buildSleepDays(resources: SleepResources): SleepDay[] {
  const wakeByDate = new Map<string, string>();
  for (const point of resources.wake?.values ?? []) {
    if (point.value_timestamp) wakeByDate.set(point.metric_date, point.value_timestamp);
  }
  return (resources.nights ?? [])
    .map(sleepDayFromNight)
    .filter((day) => day.total > 0)
    .map((day) => ({ ...day, wake: wakeByDate.get(day.date) }))
    .sort((a, b) => b.date.localeCompare(a.date));
}

export function sleepInsight(ai?: AIBriefingResponse): string {
  if (ai?.disabled) return "";
  return ai?.previous?.text || ai?.blocks?.SLEEP || ai?.sleep || ai?.blocks?.SYNTHESIS || ai?.summary || "";
}
