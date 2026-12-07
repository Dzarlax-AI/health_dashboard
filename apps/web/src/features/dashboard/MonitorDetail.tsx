import { useEffect, useState } from "react";

import { getMonitorSeries } from "../../api/client";
import type { MetricPoint } from "../../api/operations";
import { translate, type Locale } from "../../i18n";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import { MetricChart } from "../metrics/MetricChart";
import { formatDay, isEarlier } from "./dated";
import { formatMonitorValue, monitorBand, monitorDigits, monitorWindow, type MonitorTile } from "./monitorMetrics";

type MonitorSeriesKey = Parameters<typeof getMonitorSeries>[0];

type State =
  | { status: "loading" }
  | { status: "error" }
  | { status: "ready"; points: MetricPoint[] };

interface MonitorDetailProps {
  id: string;
  locale: Locale;
  tile: MonitorTile;
  metric: string;
  today: string;
  load?: typeof getMonitorSeries;
}

/** The last 14 days of one monitor measure with the personal usual band and its explanation. */
export function MonitorDetail({ id, locale, tile, metric, today, load = getMonitorSeries }: MonitorDetailProps) {
  const [state, setState] = useState<State>({ status: "loading" });

  useEffect(() => {
    const controller = new AbortController();
    const { from, to } = monitorWindow(today);
    // The monitor-series operation returns what the tile itself reads: breathing and
    // SpO2 over the main sleep window by wake date, not calendar-day averages.
    load(tile.key as MonitorSeriesKey, from, to, controller.signal)
      .then((response) => {
        const points: MetricPoint[] = (response.points ?? [])
          .filter((p) => Number.isFinite(p.value))
          .map((p) => ({ date: p.date, qty: Number(p.value.toFixed(monitorDigits(tile.key))) }));
        setState({ status: "ready", points });
      })
      .catch(() => {
        if (!controller.signal.aborted) setState({ status: "error" });
      });
    return () => controller.abort();
      // A dashboard reload that brings a new reading for this tile refetches the series.
  }, [tile.key, tile.value, tile.as_of, today, load]);

  const band = monitorBand(tile);
  const points = state.status === "ready" ? state.points : [];
  const last = points.length > 0 ? points[points.length - 1] : undefined;
  const lastDay = last?.date.slice(0, 10);
  const title = translate(locale, "todayMonitorTitle").replace("{name}", tile.label);

  return (
    <section id={id} className="monitor-detail" aria-labelledby={`${id}-title`} data-monitor-detail={tile.key}>
      <h3 id={`${id}-title`} className="monitor-detail__title">{title}</h3>
      {state.status === "loading" ? <p className="subpage__muted" role="status">{translate(locale, "todayMonitorLoading")}</p> : null}
      {state.status === "error" ? <p className="subpage__muted" role="alert">{translate(locale, "todayMonitorError")}</p> : null}
      {state.status === "ready" && points.length === 0 ? (
        <p className="subpage__muted">{translate(locale, "todayMonitorNoData")}</p>
      ) : null}
      {state.status === "ready" && points.length > 0 ? (
        <>
          <MetricChart
            locale={locale}
            label={tile.label}
            unit={tile.unit ?? ""}
            bucket="day"
            mode="line"
            points={points}
            band={band}
          />
          {band && tile.range_text ? (
            <p className="monitor-detail__note">{translate(locale, "todayMonitorUsual").replace("{range}", tile.range_text)}</p>
          ) : null}
          {last && isEarlier(lastDay, today) ? (
            <p className="monitor-detail__note" data-testid="monitor-detail-latest">
              {translate(locale, "todayMonitorLatest")
                .replace("{value}", `${formatMonitorValue(last.qty, tile.key, locale)}${tile.unit ? ` ${tile.unit}` : ""}`)
                .replace("{day}", formatDay(lastDay, locale))}
            </p>
          ) : null}
        </>
      ) : null}
      <div className="monitor-detail__footer">
        <ExplanationPanel locale={locale} explanationKey={tile.explanation_key} subject={tile.label} />
        <a className="monitor-detail__history" href={`/metrics/${encodeURIComponent(metric)}?lang=${locale}`}>
          {translate(locale, "todayMonitorHistory")}
        </a>
      </div>
    </section>
  );
}
