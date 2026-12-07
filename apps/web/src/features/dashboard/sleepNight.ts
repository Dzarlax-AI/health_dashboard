import { translate, type Locale } from "../../i18n";
import { withDay } from "./dated";
import type { DashboardScore, DashboardViewModel } from "./model";

/** The latest night stands in until today's night is scored, as on the sleep screen. */
export function sleepNightScore(score: DashboardScore, locale: Locale): DashboardScore {
  if (!score.night) return score;
  const hours = new Intl.NumberFormat(locale, { maximumFractionDigits: 1 }).format(score.night.hours);
  return { ...score, detail: `${hours} ${translate(locale, "sleepHoursShort")}` };
}

/** The card label, dated when the night shown is not today's. */
export function sleepNightLabel(label: string, model: DashboardViewModel, locale: Locale): string {
  return withDay(label, model.sleep?.night?.date ?? model.sleep?.asOf, model.today, locale);
}

/** A ring label dated when the score shown is an earlier day's. */
export function scoreLabel(label: string, score: DashboardScore | undefined, model: DashboardViewModel, locale: Locale): string {
  return withDay(label, score?.asOf, model.today, locale);
}
