import { isMetricDate } from "../screens/metricScreen";
import { MetricScreenPage } from "../screens/MetricScreenPage";
import { formatDay } from "../dashboard/dated";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import {
  ClientApiError,
  getReadinessHistory,
  getSession,
  getSleepNights,
  type SessionResponse,
} from "../../api/client";
import {
  queryMetricData,
  queryMetricRange,
  type MetricAgg,
  type MetricBucket,
  type MetricDataSummary,
  type MetricPoint,
  type MetricSourceSeries,
  type UnifiedMetricRangeResponse,
} from "../../api/operations";
import {
  clearSessionRecoveryAttempt,
  recoverSessionOnUnauthorized,
} from "../../auth/sessionRecovery";
import { AppHeader } from "../../components/AppHeader";
import { StatusPanel } from "../../components/StatusPanel";
import { resolveLocale, translate } from "../../i18n";
import { tp } from "../../i18n/pages";
import {
  buildMetricCsv,
  buildSleepPhaseRows,
  sleepNightPoints,
  computeSeriesStats,
  type SeriesStats,
  daysBetweenInclusive,
  formatCompactValue,
  isBarChartMetric,
  isSleepChartMetric,
  READINESS_MAX_DAYS,
  shiftDateIso,
  supportedMetricAggregations,
  todayIso,
  type SleepPhaseMetric,
  type SleepPhaseRow,
} from "./catalog";
import { MetricChart } from "./MetricChart";
import { metricShortName, sleepStageName, useMetricCatalog } from "./names";

type PresetId = "1" | "7" | "30" | "90" | "365" | "all" | "custom";

const PRESETS: readonly { id: Exclude<PresetId, "custom">; label?: string; days?: number }[] = [
  { id: "1", label: "1d", days: 1 },
  { id: "7", label: "7d", days: 7 },
  { id: "30", label: "30d", days: 30 },
  { id: "90", label: "90d", days: 90 },
  { id: "365", label: "1y", days: 365 },
  { id: "all" },
];

type ChartState =
  | { status: "loading" }
  | { status: "unauthenticated" }
  | { status: "error"; message: string }
  | {
      status: "ready";
      mode: "line" | "bar" | "readiness" | "by_source" | "sleep";
      bucket: string;
      agg: string;
      points: MetricPoint[];
      comparePoints: MetricPoint[];
      compareShiftDays: number;
      sources: MetricSourceSeries[];
      sleepRows: SleepPhaseRow[];
      /** The server's summaries; by source there is one per device and none across them. */
      summary?: MetricDataSummary | null;
      sourceSummaries?: Record<string, MetricDataSummary>;
    };

interface StatBlock {
  source?: string;
  stats: Omit<SeriesStats, "sum"> & { sum?: number };
  latest: MetricPoint | null;
}

function summaryStats(summary?: MetricDataSummary | null): StatBlock["stats"] | null {
  if (!summary) return null;
  const { avg, min, max, sum, points: count } = summary;
  return { avg, min, max, sum, count };
}

function latestPoint(points: MetricPoint[]): MetricPoint | null {
  return points.reduce<MetricPoint | null>(
    (latest, point) => (Number.isFinite(point.qty) && (!latest || point.date > latest.date) ? point : latest),
    null,
  );
}

export function MetricDetailPage({ metricName }: { metricName: string }) {
  const params = new URLSearchParams(window.location.search);
  const locale = resolveLocale(params.get("lang"));
  const legacy = (days: 7 | 30 | 90) => (
    <MetricAnalysis key={metricName} metricName={metricName} initialDays={days} />
  );
  if (metricName !== "night_heart_rate" && params.get("analysis") === "1") {
    const days = Number(params.get("days"));
    return legacy(days === 7 || days === 90 ? days : 30);
  }
  return <MetricScreenPage key={metricName + locale} metric={metricName} locale={locale} fallback={legacy} />;
}

function MetricAnalysis({ metricName, initialDays }: { metricName: string; initialDays: 7 | 30 | 90 }) {
  const params = new URLSearchParams(window.location.search);
  const locale = resolveLocale(params.get("lang"));
  const today = useMemo(() => todayIso(), []);
  const requestedDate = params.get("analysis") === "1" ? params.get("date") : null;
  const initialDate = isMetricDate(requestedDate) && requestedDate <= today ? requestedDate : undefined;
  const isReadiness = metricName === "readiness";
  const readinessMinDate = useMemo(
    () => shiftDateIso(today, -(READINESS_MAX_DAYS - 1)),
    [today],
  );
  const visiblePresets = useMemo(
    () => (isReadiness ? PRESETS.filter((item) => item.id !== "all") : PRESETS),
    [isReadiness],
  );
  const supportedAggs = useMemo(
    () => supportedMetricAggregations(metricName),
    [metricName],
  );

  const [preset, setPreset] = useState<PresetId>(initialDate ? "custom" : `${initialDays}`);
  const [from, setFrom] = useState(() => initialDate ?? shiftDateIso(today, 1 - initialDays));
  const [to, setTo] = useState(() => initialDate ?? today);
  const [bucket, setBucket] = useState<MetricBucket>("");
  const [agg, setAgg] = useState<MetricAgg>("");
  const [bySource, setBySource] = useState(false);
  const [compare, setCompare] = useState(false);
  const [reloadKey, setReloadKey] = useState(0);

  const effectivePreset: PresetId = isReadiness && preset === "all" ? "365" : preset;
  const effectiveFrom = isReadiness
    ? from < readinessMinDate
      ? readinessMinDate
      : from > today
        ? today
        : from
    : from;
  const effectiveTo = isReadiness
    ? to > today
      ? today
      : to < effectiveFrom
        ? effectiveFrom
        : to
    : to;
  const effectiveAgg: MetricAgg = supportedAggs.includes(agg) ? agg : "";

  const [session, setSession] = useState<SessionResponse | undefined>();
  const [rangeBounds, setRangeBounds] = useState<UnifiedMetricRangeResponse | null>(null);
  const rangeBoundsRef = useRef<UnifiedMetricRangeResponse | null>(null);
  const [chartState, setChartState] = useState<ChartState>({ status: "loading" });
  const [loadedRequestKey, setLoadedRequestKey] = useState("");
  const requestSeq = useRef(0);

  const {
    index: catalogIndex,
    items: catalogItems,
    loaded: catalogLoaded,
  } = useMetricCatalog(locale, !isReadiness);
  const catalogMatch = catalogItems.find((item) => item.name === metricName);
  // Empty until the catalog fetch finishes so machine ids never flash.
  const displayName = isReadiness
    ? translate(locale, "readiness")
    : catalogLoaded
      ? catalogMatch?.display_name || metricName
      : "";
  const unit = isReadiness ? translate(locale, "scoreOutOf") : catalogMatch?.units || "";
  const plainText = typeof catalogMatch?.plain === "string" ? catalogMatch.plain.trim() : "";
  const chartLabel =
    metricName === "readiness" || !catalogLoaded ? displayName : metricShortName(catalogIndex, metricName);
  const phaseNames = useMemo(() => {
    const stageName = (id: SleepPhaseMetric) =>
      catalogLoaded ? sleepStageName(catalogIndex, id, locale) : "";
    return {
      sleep_deep: stageName("sleep_deep"),
      sleep_core: stageName("sleep_core"),
      sleep_rem: stageName("sleep_rem"),
      sleep_unspecified: stageName("sleep_unspecified"),
      sleep_awake: stageName("sleep_awake"),
    };
  }, [catalogIndex, catalogLoaded, locale]);

  useEffect(() => {
    document.documentElement.lang = locale;
  }, [locale]);

  // Fetch metadata (display name, units, session, available min/max range)
  // independently so chart points render immediately without waiting on bounds.
  useEffect(() => {
    const controller = new AbortController();
    getSession(controller.signal)
      .then((data) => setSession(data))
      .catch(() => undefined);

    if (metricName !== "readiness") {
      queryMetricRange(metricName, controller.signal)
        .then((bounds) => {
          if (!controller.signal.aborted) {
            rangeBoundsRef.current = bounds;
            setRangeBounds(bounds);
          }
        })
        .catch(() => undefined);
    }

    return () => controller.abort();
  }, [locale, metricName]);

  const applyPreset = useCallback(
    (id: Exclude<PresetId, "custom">) => {
      const targetId = isReadiness && id === "all" ? "365" : id;
      setPreset(targetId);
      const nowStr = todayIso();
      setTo(nowStr);
      if (targetId === "all") {
        if (rangeBounds?.min) {
          setFrom(rangeBounds.min.slice(0, 10));
        }
        return;
      }
      const days = Number(targetId);
      setFrom(shiftDateIso(nowStr, -(days - 1)));
    },
    [isReadiness, rangeBounds],
  );

  const shiftRange = useCallback(
    (direction: -1 | 1) => {
      setPreset("custom");
      const span = daysBetweenInclusive(effectiveFrom, effectiveTo);
      const step = Math.max(1, Math.round(span * 0.5)) * direction;
      let nextFrom = shiftDateIso(effectiveFrom, step);
      let nextTo = shiftDateIso(effectiveTo, step);
      if (isReadiness) {
        if (nextFrom < readinessMinDate) {
          nextFrom = readinessMinDate;
          const shiftedEnd = shiftDateIso(readinessMinDate, span - 1);
          nextTo = shiftedEnd > today ? today : shiftedEnd;
        }
        if (nextTo > today) {
          nextTo = today;
          const shiftedStart = shiftDateIso(today, -(span - 1));
          nextFrom = shiftedStart < readinessMinDate ? readinessMinDate : shiftedStart;
        }
      }
      setFrom(nextFrom);
      setTo(nextTo);
    },
    [effectiveFrom, effectiveTo, isReadiness, readinessMinDate, today],
  );

  // Keyboard shortcuts: Left/Right arrows shift window, 1-5 select presets.
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      const target = event.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === "INPUT" ||
          target.tagName === "SELECT" ||
          target.tagName === "TEXTAREA")
      ) {
        return;
      }
      if (event.key === "ArrowLeft") {
        shiftRange(-1);
      } else if (event.key === "ArrowRight") {
        shiftRange(1);
      } else if (event.key >= "1" && event.key <= "5") {
        const ids: Exclude<PresetId, "custom" | "all">[] = ["1", "7", "30", "90", "365"];
        applyPreset(ids[Number(event.key) - 1]);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [applyPreset, shiftRange]);

  // Main series loader using Unified Health API v2 (no legacy /fragments/*).
  const queryFrom = effectivePreset === "all" ? undefined : effectiveFrom;
  const currentRequestKey = `${metricName}|${effectivePreset}|${queryFrom ?? ""}|${effectiveTo}|${bucket}|${effectiveAgg}|${bySource}|${compare}|${reloadKey}`;

  useEffect(() => {
    const seq = ++requestSeq.current;
    const controller = new AbortController();

    const isCurrent = () => seq === requestSeq.current && !controller.signal.aborted;

    const handleError = (error: unknown) => {
      if (!isCurrent()) return;
      if (
        recoverSessionOnUnauthorized(
          error,
          window.location,
          window.sessionStorage,
          (target) => window.location.assign(target),
        )
      ) {
        return;
      }
      if (error instanceof ClientApiError && error.status === 401) {
        setChartState({ status: "unauthenticated" });
        setLoadedRequestKey(currentRequestKey);
        return;
      }
      setChartState({
        status: "error",
        message:
          error instanceof Error ? error.message : tp(locale, "metricLoadError"),
      });
      setLoadedRequestKey(currentRequestKey);
    };

    const run = async () => {
      if (isReadiness) {
        const requestedDays = Math.min(
          READINESS_MAX_DAYS,
          Math.max(daysBetweenInclusive(effectiveFrom, today), 1),
        );
        const res = await getReadinessHistory(requestedDays, controller.signal);
        if (!isCurrent()) return;
        clearSessionRecoveryAttempt(window.sessionStorage);
        const allPoints: MetricPoint[] = (res.points ?? []).map((entry) => ({
          date: entry.date,
          qty: entry.score,
        }));
        const points = allPoints.filter(
          (p) => p.date >= effectiveFrom && p.date <= effectiveTo,
        );
        setChartState({
          status: "ready",
          mode: "readiness",
          bucket: "day",
          agg: "AVG",
          points,
          comparePoints: [],
          compareShiftDays: 0,
          sources: [],
          sleepRows: [],
        });
        setLoadedRequestKey(currentRequestKey);
        return;
      }

      let resolvedFrom = queryFrom;
      if (effectivePreset === "all") {
        let earliest = rangeBoundsRef.current?.min?.slice(0, 10);
        if (!earliest) {
          const bounds = await queryMetricRange(metricName, controller.signal);
          if (!isCurrent()) return;
          rangeBoundsRef.current = bounds;
          setRangeBounds(bounds);
          earliest = bounds.min?.slice(0, 10);
        }
        if (earliest && /^\d{4}-\d{2}-\d{2}$/.test(earliest)) {
          resolvedFrom = earliest;
          setFrom(earliest);
        }
      }

      if (isSleepChartMetric(metricName) && !bucket && !effectiveAgg && !bySource && !compare) {
        // One request for all stages: the server's nights, with unmeasured stages left empty.
        const nights = await getSleepNights(controller.signal, resolvedFrom, effectiveTo);
        if (!isCurrent()) return;
        clearSessionRecoveryAttempt(window.sessionStorage);

        const sleepRows = buildSleepPhaseRows(nights, metricName === "sleep_total");
        if (effectivePreset === "all" && !resolvedFrom && sleepRows.length > 0) {
          setFrom(sleepRows[0].date);
        }
        setChartState({
          status: "ready",
          mode: "sleep",
          bucket: "day",
          agg: "SUM",
          points: sleepNightPoints(nights, metricName as SleepPhaseMetric | "sleep_total"),
          comparePoints: [],
          compareShiftDays: 0,
          sources: [],
          sleepRows,
        });
        setLoadedRequestKey(currentRequestKey);
        return;
      }

      const mainPromise = queryMetricData(
        metricName,
        {
          from: resolvedFrom,
          to: effectiveTo,
          bucket,
          agg: effectiveAgg,
          bySource,
          view: bySource ? "full" : "quantity",
        },
        controller.signal,
      );

      let compareShiftDays = 0;
      let comparePromise: Promise<MetricPoint[]> = Promise.resolve([]);
      if (compare && !bySource && resolvedFrom && effectivePreset !== "all") {
        const span = daysBetweenInclusive(resolvedFrom, effectiveTo);
        compareShiftDays = span;
        const prevTo = shiftDateIso(resolvedFrom, -1);
        const prevFrom = shiftDateIso(prevTo, -(span - 1));
        comparePromise = queryMetricData(
          metricName,
          {
            from: prevFrom,
            to: prevTo,
            bucket,
            agg: effectiveAgg,
            bySource: false,
            view: "quantity",
          },
          controller.signal,
        )
          .then((res) => res.points ?? [])
          .catch(() => []);
      }

      const [main, comparePoints] = await Promise.all([mainPromise, comparePromise]);
      if (!isCurrent()) return;
      clearSessionRecoveryAttempt(window.sessionStorage);

      const points = main.points ?? [];
      const sources = main.points_by_source ?? [];
      if (effectivePreset === "all" && !resolvedFrom && points.length > 0) {
        const firstDate = points[0].date.slice(0, 10);
        if (/^\d{4}-\d{2}-\d{2}$/.test(firstDate)) {
          setFrom(firstDate);
        }
      }

      const mode = bySource
        ? "by_source"
        : isBarChartMetric(metricName, main.agg || effectiveAgg)
          ? "bar"
          : "line";

      setChartState({
        status: "ready",
        mode,
        bucket: main.bucket || bucket || "day",
        agg: main.agg || effectiveAgg,
        points,
        comparePoints,
        compareShiftDays,
        sources,
        sleepRows: [],
        summary: main.summary,
        sourceSummaries: main.summary_by_source ?? undefined,
      });
      setLoadedRequestKey(currentRequestKey);
    };

    run().catch(handleError);
    return () => controller.abort();
  }, [
    bucket,
    bySource,
    compare,
    currentRequestKey,
    effectiveAgg,
    effectiveFrom,
    effectivePreset,
    effectiveTo,
    isReadiness,
    locale,
    metricName,
    queryFrom,
    reloadKey,
    today,
  ]);

  const effectiveChartState = useMemo<ChartState>(
    () =>
      loadedRequestKey !== currentRequestKey
        ? { status: "loading" }
        : chartState,
    [chartState, currentRequestKey, loadedRequestKey],
  );

  // One block of statistics per series: the whole one, or one per device.
  const statBlocks = useMemo<StatBlock[]>(() => {
    if (effectiveChartState.status !== "ready") return [];
    const { mode, points, sources, summary, sourceSummaries } = effectiveChartState;
    if (mode === "by_source") {
      return sources.flatMap((s) => {
        const stats = summaryStats(sourceSummaries?.[s.source]);
        return stats ? [{ source: s.source, stats, latest: latestPoint(s.points ?? []) }] : [];
      });
    }
    // Sleep nights and readiness are one series each and arrive without a summary.
    const stats = mode === "line" || mode === "bar" ? summaryStats(summary) : computeSeriesStats(points);
    return stats ? [{ stats, latest: latestPoint(points) }] : [];
  }, [effectiveChartState]);

  const handleDownloadCsv = () => {
    if (effectiveChartState.status !== "ready") return;
    const csv = buildMetricCsv(
      metricName,
      effectiveChartState.points,
      effectiveChartState.mode === "by_source" ? effectiveChartState.sources : null,
    );
    const blob = new Blob([csv], { type: "text/csv;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = `${metricName}-${effectiveFrom}-${effectiveTo}.csv`;
    link.click();
    URL.revokeObjectURL(url);
  };

  const aggOptionLabels: Record<MetricAgg, string> = {
    "": tp(locale, "autoOption"),
    AVG: tp(locale, "aggAvg"),
    SUM: tp(locale, "aggSum"),
    MAX: tp(locale, "aggMax"),
    MIN: tp(locale, "aggMin"),
  };

  const availableRangeLabel = isReadiness
    ? `${readinessMinDate} → ${today}`
    : rangeBounds?.min && rangeBounds?.max
      ? `${rangeBounds.min.slice(0, 10)} → ${rangeBounds.max.slice(0, 10)}`
      : null;

  return (
    <div className="app-shell" data-locale={locale}>
      <AppHeader locale={locale} isAdmin={session?.is_admin} />
      <main className="subpage">
        <header className="subpage__header">
          <div className="subpage__heading">
            <a className="subpage__back" href={`/metrics?lang=${locale}`}>
              ← {tp(locale, "backToMetrics")}
            </a>
            <h1>{displayName}</h1>
            {unit ? <span className="pill">{unit}</span> : null}
          </div>
          <span className="subpage__muted">
            {effectiveFrom} — {effectiveTo}
          </span>
        </header>

        <section className="panel">
          <div className="metric-toolbar">
            <div className="metric-presets" role="group" aria-label="Date presets">
              {visiblePresets.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className={effectivePreset === item.id ? "is-active" : ""}
                  aria-pressed={effectivePreset === item.id}
                  onClick={() => applyPreset(item.id)}
                >
                  {item.label ?? tp(locale, "presetAll")}
                </button>
              ))}
            </div>

            <div className="btn-row">
              <input
                type="date"
                className="field__input"
                value={effectiveFrom}
                min={isReadiness ? readinessMinDate : undefined}
                max={isReadiness ? today : undefined}
                aria-label="From date"
                onChange={(event) => {
                  const raw = event.target.value;
                  setPreset("custom");
                  if (!isReadiness || !raw) {
                    setFrom(raw);
                    return;
                  }
                  const clamped =
                    raw < readinessMinDate
                      ? readinessMinDate
                      : raw > today
                        ? today
                        : raw;
                  setFrom(clamped);
                  if (clamped > effectiveTo) {
                    setTo(clamped);
                  }
                }}
              />
              <span className="subpage__muted">—</span>
              <input
                type="date"
                className="field__input"
                value={effectiveTo}
                min={isReadiness ? readinessMinDate : undefined}
                max={isReadiness ? today : undefined}
                aria-label="To date"
                onChange={(event) => {
                  const raw = event.target.value;
                  setPreset("custom");
                  if (!isReadiness || !raw) {
                    setTo(raw);
                    return;
                  }
                  const clamped =
                    raw < readinessMinDate
                      ? readinessMinDate
                      : raw > today
                        ? today
                        : raw;
                  setTo(clamped);
                  if (clamped < effectiveFrom) {
                    setFrom(clamped);
                  }
                }}
              />
              <button
                type="button"
                className="btn btn--small"
                aria-label={tp(locale, "prevShift")}
                disabled={isReadiness && effectiveFrom <= readinessMinDate}
                onClick={() => shiftRange(-1)}
              >
                ‹
              </button>
              <button
                type="button"
                className="btn btn--small"
                aria-label={tp(locale, "nextShift")}
                disabled={isReadiness && effectiveTo >= today}
                onClick={() => shiftRange(1)}
              >
                ›
              </button>
            </div>

            {!isReadiness ? (
              <div className="btn-row">
                <label className="field__label">
                  {tp(locale, "bucketLabel")}
                  <select
                    className="field__select"
                    value={bucket}
                    onChange={(event) =>
                      setBucket(event.target.value as MetricBucket)
                    }
                  >
                    <option value="">{tp(locale, "autoOption")}</option>
                    <option value="minute">{tp(locale, "bucketMinute")}</option>
                    <option value="hour">{tp(locale, "bucketHour")}</option>
                    <option value="day">{tp(locale, "bucketDay")}</option>
                  </select>
                </label>

                <label className="field__label">
                  {tp(locale, "aggLabel")}
                  <select
                    className="field__select"
                    value={effectiveAgg}
                    onChange={(event) => setAgg(event.target.value as MetricAgg)}
                  >
                    {supportedAggs.map((option) => (
                      <option key={option || "auto"} value={option}>
                        {aggOptionLabels[option]}
                      </option>
                    ))}
                  </select>
                </label>

                <button
                  type="button"
                  className={`btn btn--small${bySource ? " is-active" : ""}`}
                  aria-pressed={bySource}
                  onClick={() => {
                    setBySource((prev) => !prev);
                    if (!bySource) setCompare(false);
                  }}
                >
                  {tp(locale, "bySource")}
                </button>

                <button
                  type="button"
                  className={`btn btn--small${compare ? " is-active" : ""}`}
                  aria-pressed={compare}
                  disabled={bySource || effectivePreset === "all"}
                  onClick={() => setCompare((prev) => !prev)}
                >
                  {tp(locale, "compare")}
                </button>

                <button
                  type="button"
                  className="btn btn--small"
                  disabled={effectiveChartState.status !== "ready"}
                  onClick={handleDownloadCsv}
                >
                  {tp(locale, "exportCsv")}
                </button>
              </div>
            ) : null}
          </div>

          {statBlocks.map(({ source, stats, latest }, index) => (
            <div className="metric-stats" key={source ?? ""} role="group" aria-label={source}>
              {source !== undefined ? (
                <div className="metric-stat">
                  <span>{tp(locale, "statSource")}</span>
                  <strong>{source}</strong>
                </div>
              ) : null}
              {latest ? (
                <div className="metric-stat">
                  <span>{tp(locale, "statLatest")} · {formatDay(latest.date.slice(0, 10), locale)}</span>
                  <strong>
                    {formatCompactValue(latest.qty)}
                    {unit ? ` ${unit}` : ""}
                  </strong>
                </div>
              ) : null}
              <div className="metric-stat">
                <span>{tp(locale, "statAvg")}</span>
                <strong>
                  {formatCompactValue(stats.avg)}
                  {unit ? ` ${unit}` : ""}
                </strong>
              </div>
              <div className="metric-stat">
                <span>{tp(locale, "statMin")}</span>
                <strong>
                  {formatCompactValue(stats.min)}
                  {unit ? ` ${unit}` : ""}
                </strong>
              </div>
              <div className="metric-stat">
                <span>{tp(locale, "statMax")}</span>
                <strong>
                  {formatCompactValue(stats.max)}
                  {unit ? ` ${unit}` : ""}
                </strong>
              </div>
              {stats.sum !== undefined &&
              effectiveChartState.status === "ready" &&
              isBarChartMetric(metricName, effectiveChartState.agg) ? (
                <div className="metric-stat">
                  <span>{tp(locale, "statSum")}</span>
                  <strong>
                    {formatCompactValue(stats.sum)}
                    {unit ? ` ${unit}` : ""}
                  </strong>
                </div>
              ) : null}
              <div className="metric-stat">
                <span>{tp(locale, "statPoints")}</span>
                <strong>{stats.count}</strong>
              </div>
              {index === 0 && availableRangeLabel ? (
                <div className="metric-stat">
                  <span>{tp(locale, "statRange")}</span>
                  <strong>{availableRangeLabel}</strong>
                </div>
              ) : null}
            </div>
          ))}

          {effectiveChartState.status === "loading" ? (
            <StatusPanel
              state="loading"
              title={tp(locale, "loading")}
              detail={translate(locale, "loadingDetail")}
            />
          ) : effectiveChartState.status === "unauthenticated" ? (
            <div className="standalone-status">
              <StatusPanel
                state="error"
                title={translate(locale, "signInTitle")}
                detail={translate(locale, "signInDetail")}
              />
              <a
                className="primary-action"
                href={`/login?next=${encodeURIComponent(
                  `/metrics/${encodeURIComponent(metricName)}?lang=${locale}`,
                )}`}
              >
                {translate(locale, "signIn")}
              </a>
            </div>
          ) : effectiveChartState.status === "error" ? (
            <div className="standalone-status">
              <StatusPanel
                state="error"
                title={tp(locale, "metricLoadError")}
                detail={effectiveChartState.message}
              />
              <button
                type="button"
                className="primary-action"
                onClick={() => setReloadKey((n) => n + 1)}
              >
                {tp(locale, "retry")}
              </button>
            </div>
          ) : (
            <>
              {effectiveChartState.mode === "sleep" ? (
                <p className="subpage__muted">{tp(locale, "metricSleepHint")}</p>
              ) : effectiveChartState.mode === "readiness" ? (
                <p className="subpage__muted">
                  {tp(locale, "metricReadinessHint", {
                    from: readinessMinDate,
                    to: today,
                  })}
                </p>
              ) : null}
              <MetricChart
                locale={locale}
                label={chartLabel}
                phaseNames={phaseNames}
                unit={unit}
                bucket={effectiveChartState.bucket}
                mode={effectiveChartState.mode}
                points={effectiveChartState.points}
                comparePoints={effectiveChartState.comparePoints}
                compareShiftDays={effectiveChartState.compareShiftDays}
                sources={effectiveChartState.sources}
                sleepRows={effectiveChartState.sleepRows}
              />
            </>
          )}
        </section>
        {plainText && (
          <section className="panel metric-story">
            <h2 className="panel__title">{tp(locale, "metricAbout")}</h2>
            <p>{plainText}</p>
          </section>
        )}
      </main>
    </div>
  );
}
