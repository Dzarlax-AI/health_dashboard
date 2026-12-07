import { translate, type Locale } from "../../i18n";
import type { DashboardScore, DashboardViewModel } from "./model";

/** The latest night stands in until today's night is scored, as on the sleep screen. */
export function sleepNightScore(score: DashboardScore, locale: Locale): DashboardScore {
  if (!score.night) return score;
  const hours = new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }).format(score.night.hours);
  return { ...score, detail: `${hours} ${translate(locale, "sleepHoursShort")}` };
}

/** The card label, dated when the night shown is not today's. */
export function sleepNightLabel(label: string, model: DashboardViewModel, locale: Locale): string {
  const night = model.sleep?.night;
  if (!night || night.date === model.date) return label;
  const day = new Intl.DateTimeFormat(locale, { day: "numeric", month: "short" }).format(new Date(`${night.date}T12:00:00`));
  return `${label} · ${day}`;
}
