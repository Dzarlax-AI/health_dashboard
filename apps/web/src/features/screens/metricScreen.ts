import type { components } from "../../api/generated/schema";
import type { Locale } from "../../i18n";
import { shiftDateIso } from "../metrics/catalog";

type WireBlock = components["schemas"]["ScreenView"]["blocks"][number];
export type Series = NonNullable<WireBlock["metric_series"]>;
type Block =
  | { id: string; type: "metric_series"; metric_series: Series }
  | { id: string; type: "text"; title?: string; navigation?: WireBlock["navigation"]; text: { paragraphs: string[] } };
export type MetricScreen = { catalog: number; title: string; blocks: Block[] };

const nonempty = (v: unknown): v is string => typeof v === "string" && v.trim() !== "";
export const isMetricDate = (v: unknown): v is string =>
  nonempty(v) && /^\d{4}-\d\d-\d\d$/.test(v) && Number.isFinite(Date.parse(v)) &&
  new Date(v).toISOString().slice(0, 10) === v;

function validSeries(s: Series, days: number, catalog: number) {
  const kinds = catalog === 7 ? ["bar","line","points","records"] : ["bar","line","points"];
  if (!s || !isMetricDate(s.from) || !isMetricDate(s.to) || shiftDateIso(s.from, days - 1) !== s.to ||
      !nonempty(s.unit) || !nonempty(s.coverage) || !kinds.includes(s.kind) ||
      (s.signed !== undefined && (catalog !== 7 || typeof s.signed !== "boolean")) ||
      (s.kind === "records" && (s.signed || s.band !== undefined || s.trend !== undefined || s.reference !== undefined)) ||
      (s.trend !== undefined && !nonempty(s.trend)) ||
      (s.band !== undefined && (!s.band || !Number.isFinite(s.band.low) || !Number.isFinite(s.band.high) ||
        (!s.signed && s.band.low < 0) || s.band.high <= s.band.low || !nonempty(s.band.label))) ||
      (s.reference !== undefined && !nonempty(s.reference))) return false;
  if (!Array.isArray(s.points)) return false;
  if (s.last_available !== undefined) {
    return catalog === 7 && !s.points.length && isMetricDate(s.last_available) &&
      s.last_available < s.from && !s.band && !s.reference && !s.trend;
  }
  return s.points.length > 0 && s.points.length <= days &&
    s.points.every((p, i) => p && isMetricDate(p.date) && p.date >= s.from && p.date <= s.to &&
      (!i || s.points[i-1].date < p.date) && Number.isFinite(p.value) && (s.signed || p.value >= 0) && nonempty(p.text));
}

// Older servers can negotiate a lower catalog, or disable a screen per profile.
export function decodeMetricScreen(raw: unknown, metric: string, days: number, locale: Locale): MetricScreen | null {
  const view = raw as MetricScreen & {
    date: string; range?: { param:string; selected:number; options:number[] };
    key: string; catalog: number; lang: string; enabled: boolean;
    params?: { metric: string; days: string };
  };
  if (view?.enabled !== true || view.key !== "metric" || (view.catalog !== 6 && view.catalog !== 7) ||
      view.lang !== locale || view.params?.metric !== metric || view.params.days !== String(days) ||
      view.range?.param !== "days" || view.range.selected !== days ||
      !Array.isArray(view.range.options) || view.range.options.join(",") !== "7,30,90" ||
      !nonempty(view.title) || !Array.isArray(view.blocks)) return null;
  const blocks = view.blocks.filter(b => b && nonempty(b.id) && (
    b.type === "metric_series" || (b.type === "text" && (b.title === undefined || nonempty(b.title)) &&
      Array.isArray(b.text?.paragraphs) && b.text.paragraphs.length > 0 && b.text.paragraphs.every(nonempty))
  ));
  const series = blocks.filter(b => b.type === "metric_series");
  if (series.length !== 1 || !validSeries(series[0].metric_series, days, view.catalog) ||
      (series[0].metric_series.points.at(-1)?.date ?? series[0].metric_series.last_available) !== view.date ||
      new Set(blocks.map(b => b.id)).size !== blocks.length) return null;
  return { catalog: view.catalog, title: view.title, blocks };
}
