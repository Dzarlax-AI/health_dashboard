import type { TodayInsightsResponse } from "../../api/client";
import { shiftDateIso } from "../metrics/catalog";

export type MonitorTile = NonNullable<TodayInsightsResponse["monitor"]>[number];
export type MonitorKey = MonitorTile["key"];

/** Days shown by the monitor detail, today included. */
export const MONITOR_WINDOW_DAYS = 14;

// Mirrors tileEntry in internal/insight/present.go: tile key -> /api/metrics name.
const METRIC_BY_TILE: Record<Exclude<MonitorKey, "sleep_duration">, string> = {
  resting_hr: "resting_heart_rate",
  hrv: "heart_rate_variability",
  respiratory_rate: "respiratory_rate",
  wrist_temp: "wrist_temperature",
  spo2: "blood_oxygen_saturation",
};

/** Where a tile leads: the sleep page for the night, an inline 14-day view for the rest. */
export type MonitorTarget =
  | { kind: "sleep"; href: (locale: string) => string }
  | { kind: "metric"; metric: string };

export function monitorTarget(key: MonitorKey): MonitorTarget {
  if (key === "sleep_duration") return { kind: "sleep", href: (locale) => `/sleep?lang=${locale}` };
  return { kind: "metric", metric: METRIC_BY_TILE[key] };
}

/**
 * The usual band is drawn only where it is in the series' own units. The wrist
 * temperature tile reports a deviation from the baseline while the series holds
 * absolute temperatures, so the two cannot share an axis.
 */
export function monitorBand(tile: MonitorTile): { low: number; high: number } | undefined {
  if (tile.key === "wrist_temp") return undefined;
  const { usual_low: low, usual_high: high } = tile;
  if (low === undefined || high === undefined || high < low) return undefined;
  return { low, high };
}

export function monitorWindow(today: string): { from: string; to: string } {
  return { from: shiftDateIso(today, -(MONITOR_WINDOW_DAYS - 1)), to: today };
}

/** Decimals shown for each monitor measure; the series endpoint returns unrounded means. */
const DISPLAY_DIGITS: Record<MonitorKey, number> = {
  resting_hr: 0, hrv: 0, respiratory_rate: 1, wrist_temp: 2, spo2: 1, sleep_duration: 1,
};

export function monitorDigits(key: MonitorKey): number {
  return DISPLAY_DIGITS[key];
}

export function formatMonitorValue(value: number, key: MonitorKey, locale: string): string {
  const digits = monitorDigits(key);
  return new Intl.NumberFormat(locale, { maximumFractionDigits: digits }).format(value);
}
