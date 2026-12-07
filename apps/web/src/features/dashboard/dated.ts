import type { Locale } from "../../i18n";

/**
 * One rule for every metric: when today's value has not arrived, the latest
 * known value is shown with its date. Dates come from the server; the client
 * only formats them.
 */

/** "6 дек" for a YYYY-MM-DD day; empty for anything that is not a date. */
export function formatDay(date: string | undefined, locale: Locale): string {
  if (!date) return "";
  const parsed = new Date(`${date}T12:00:00`);
  if (Number.isNaN(parsed.valueOf())) return "";
  return new Intl.DateTimeFormat(locale, { day: "numeric", month: "short" }).format(parsed);
}

/** True when the value belongs to an earlier day than today. Unknown days count as today. */
export function isEarlier(date: string | undefined, today: string | undefined): boolean {
  return Boolean(date && today && date !== today);
}

/** The day to print next to a value: empty when it is today's (or the day is unknown). */
export function datedDay(date: string | undefined, today: string | undefined, locale: Locale): string {
  return isEarlier(date, today) ? formatDay(date, locale) : "";
}

/** "8,1 ч · 6 дек": the text with its day when the value is not today's. */
export function withDay(text: string, date: string | undefined, today: string | undefined, locale: Locale): string {
  const day = datedDay(date, today, locale);
  return day ? `${text} · ${day}` : text;
}
