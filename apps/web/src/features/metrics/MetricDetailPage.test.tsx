import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import * as client from "../../api/client";
import * as ops from "../../api/operations";
import {
  alignComparisonSeries,
  buildMetricCsv,
  buildSleepPhaseRows,
  computeSeriesStats,
  shiftDateIso,
  supportedMetricAggregations,
  todayIso,
} from "./catalog";
import { MetricDetailPage } from "./MetricDetailPage";
import { resetMetricCatalogCache } from "./names";

describe("MetricDetailPage", () => {
  afterEach(() => {
    resetMetricCatalogCache();
    vi.restoreAllMocks();
    window.history.replaceState({}, "", "/");
  });

  it("shows the server's statistics, one block per source and none across sources", async () => {
    window.history.replaceState({}, "", "/metrics/step_count?analysis=1&lang=en");
    vi.spyOn(ops, "listMetrics").mockResolvedValue([]);
    vi.spyOn(ops, "queryMetricRange").mockResolvedValue({ min: "2026-11-22", max: "2026-11-23" });
    const points = [{ date: "2026-11-22", qty: 8000 }, { date: "2026-11-23", qty: 10000 }];
    const summary = { last: 10000, sum: 18000, avg: 9000, min: 8000, max: 10000, points: 2, aggregation: "SUM", rule: "unweighted_mean_of_bucket_values" as const };
    vi.spyOn(ops, "queryMetricData").mockImplementation(async (_metric, options) =>
      options.bySource
        ? {
            metric: "step_count", bucket: "day", agg: "SUM", by_source: true,
            points_by_source: [{ source: "Watch", points }, { source: "Phone", points }],
            summary_by_source: { Watch: summary, Phone: { ...summary, sum: 7000, avg: 3500 } },
          }
        : { metric: "step_count", bucket: "day", agg: "SUM", points, summary: { ...summary, sum: 18500 } },
    );

    render(<MetricDetailPage metricName="step_count" />);
    const sums = () => screen.queryAllByText("Total").map((label) => label.parentElement?.querySelector("strong")?.textContent);
    await waitFor(() => expect(sums()).toHaveLength(1));
    const whole = sums()[0];

    fireEvent.click(screen.getByRole("button", { name: "By source" }));
    await waitFor(() => expect(sums()).toHaveLength(2));
    expect(screen.getByRole("group", { name: "Watch" })).toBeVisible();
    expect(screen.getByRole("group", { name: "Phone" })).toBeVisible();
    // Neither the whole series' sum nor the two sources added up.
    expect(sums()).not.toContain(whole);
  });

  it("sends explicit earliest from date on All preset and supports by_source", async () => {
    window.history.replaceState({}, "", "/metrics/step_count?lang=en");
    vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
    vi.spyOn(ops, "listMetrics").mockResolvedValue([
      {
        name: "step_count",
        display_name: "Steps",
        plain: "How many steps you took.",
        units: "count",
        count: 100,
        min: "2024-01-01",
        max: "2026-11-24",
      },
    ]);
    vi.spyOn(ops, "queryMetricRange").mockResolvedValue({
      min: "2024-01-01",
      max: "2026-11-24",
    });
    const querySpy = vi.spyOn(ops, "queryMetricData").mockResolvedValue({
      metric: "step_count",
      bucket: "day",
      agg: "SUM",
      points: [
        { date: "2026-11-22", qty: 8000 },
        { date: "2026-11-23", qty: 10000 },
      ],
    });

    render(<MetricDetailPage metricName="step_count" />);

    expect(await screen.findByRole("heading", { level: 1, name: "Steps" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "What does this measure?" })).toBeVisible();
    expect(await screen.findByText("How many steps you took.")).toBeInTheDocument();
    expect(querySpy).toHaveBeenCalledWith(
      "step_count",
      expect.objectContaining({ view: "quantity", bySource: false }),
      expect.any(AbortSignal),
    );

    fireEvent.click(screen.getByRole("button", { name: "All" }));
    await waitFor(() => {
      expect(querySpy).toHaveBeenCalledWith(
        "step_count",
        expect.objectContaining({ from: "2024-01-01" }),
        expect.any(AbortSignal),
      );
    });

    fireEvent.click(screen.getByRole("button", { name: "By source" }));
    await waitFor(() => {
      expect(querySpy).toHaveBeenCalledWith(
        "step_count",
        expect.objectContaining({ bySource: true, view: "full" }),
        expect.any(AbortSignal),
      );
    });
  });

  it("loads /metrics/readiness using getReadinessHistory points[].score", async () => {
    window.history.replaceState({}, "", "/metrics/readiness?lang=en");
    vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
    const readinessSpy = vi.spyOn(client, "getReadinessHistory").mockResolvedValue({
      points: [
        { date: shiftDateIso(todayIso(), -2), score: 74, band: "fair" },
        { date: shiftDateIso(todayIso(), -1), score: 86, band: "optimal" },
      ],
    });

    render(<MetricDetailPage metricName="readiness" />);

    expect(await screen.findByRole("heading", { level: 1, name: "Recovery" })).toBeInTheDocument();
    await waitFor(() => {
      expect(readinessSpy).toHaveBeenCalled();
    });
    expect(await screen.findByText("80 of 100")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "All" })).not.toBeInTheDocument();
    expect(
      screen.getByText(/Recovery history is available for the last 365 days/i),
    ).toBeInTheDocument();

    const today = todayIso();
    const minDate = shiftDateIso(today, -364);
    const fromInput = screen.getByLabelText("From date") as HTMLInputElement;
    expect(fromInput.min).toBe(minDate);
    expect(fromInput.max).toBe(today);

    fireEvent.change(fromInput, { target: { value: "2020-01-01" } });
    expect(fromInput.value).toBe(minDate);
  });

  it("fetches stored sleep_total directly, preserves total-only nights, and uses stored totals for stats", async () => {
    window.history.replaceState({}, "", "/metrics/sleep_total?lang=en");
    vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
    vi.spyOn(ops, "listMetrics").mockResolvedValue([
      {
        name: "sleep_total",
        display_name: "Sleep total",
        units: "hr",
        count: 2,
        min: "2026-11-21",
        max: "2026-11-22",
      },
    ]);
    vi.spyOn(ops, "queryMetricRange").mockResolvedValue({
      min: "2026-11-21",
      max: "2026-11-22",
    });
    const nights: client.SleepNight[] = [
      // Night with ONLY stored sleep_total (no stage values)
      { date: "2026-11-21", efficiency_eligible: false, efficiency_reason: "", asleep_hours: 7.4 },
      // Night where stored sleep_total (8.2) differs from the stages (7.0)
      {
        date: "2026-11-22",
        efficiency_eligible: false,
        efficiency_reason: "",
        asleep_hours: 8.2,
        deep_hours: 1.5,
        core_hours: 4.0,
        rem_hours: 1.5,
      },
    ];
    const nightsSpy = vi.spyOn(client, "getSleepNights").mockResolvedValue(nights);

    render(<MetricDetailPage metricName="sleep_total" />);

    expect(await screen.findByRole("heading", { level: 1, name: "Sleep total" })).toBeInTheDocument();
    expect(nightsSpy).toHaveBeenCalledWith(expect.any(AbortSignal), expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/), expect.any(String));
    // Stats must reflect stored sleep_total [7.4, 8.2] -> avg 7.8, min 7.4, max 8.2, sum 15.6 -> "16"
    expect(await screen.findByText("7.8 hr")).toBeInTheDocument();
    expect(screen.getByText("7.4 hr")).toBeInTheDocument();
    expect(screen.getAllByText("8.2 hr").length).toBeGreaterThan(0);
    expect(screen.getByText(/^Latest · /)).toBeInTheDocument();
    expect(screen.queryByText("No measurements recorded in this period.")).not.toBeInTheDocument();

    const rows = buildSleepPhaseRows(nights, true);
    expect(rows).toEqual([
      { date: "2026-11-21", sleep_total: 7.4 },
      {
        date: "2026-11-22",
        sleep_deep: 1.5,
        sleep_core: 4,
        sleep_rem: 1.5,
        sleep_total: 8.2,
      },
    ]);  });

  it("restricts aggregation selector to supported aggregations for SUM and AVG metrics", async () => {
    expect(supportedMetricAggregations("step_count")).toEqual(["", "SUM", "MAX", "MIN"]);
    expect(supportedMetricAggregations("sleep_total")).toEqual(["", "SUM", "MAX", "MIN"]);
    expect(supportedMetricAggregations("heart_rate")).toEqual(["", "AVG", "MAX", "MIN"]);
    expect(supportedMetricAggregations("dietary_energy")).toEqual(["", "AVG", "MAX", "MIN"]);

    vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
    vi.spyOn(ops, "listMetrics").mockResolvedValue([]);
    vi.spyOn(ops, "queryMetricRange").mockResolvedValue({
      min: "2026-11-01",
      max: "2026-11-24",
    });
    vi.spyOn(ops, "queryMetricData").mockResolvedValue({
      metric: "step_count",
      bucket: "day",
      agg: "SUM",
      points: [{ date: "2026-11-23", qty: 9000 }],
    });

    window.history.replaceState({}, "", "/metrics/step_count?lang=en");
    const { unmount } = render(<MetricDetailPage metricName="step_count" />);
    await screen.findByRole("heading", { level: 1, name: "step_count" });
    const stepAggSelect = screen.getByLabelText("Aggregation") as HTMLSelectElement;
    expect(Array.from(stepAggSelect.options).map((o) => o.value)).toEqual([
      "",
      "SUM",
      "MAX",
      "MIN",
    ]);
    unmount();

    window.history.replaceState({}, "", "/metrics/heart_rate?lang=en");
    render(<MetricDetailPage metricName="heart_rate" />);
    await screen.findByRole("heading", { level: 1, name: "heart_rate" });
    const hrAggSelect = screen.getByLabelText("Aggregation") as HTMLSelectElement;
    expect(Array.from(hrAggSelect.options).map((o) => o.value)).toEqual([
      "",
      "AVG",
      "MAX",
      "MIN",
    ]);
  });

  it("keeps sleep_deep statistics specific to sleep_deep and surfaces phase errors", async () => {
    window.history.replaceState({}, "", "/metrics/sleep_deep?lang=en");
    vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
    vi.spyOn(ops, "listMetrics").mockResolvedValue([]);
    vi.spyOn(ops, "queryMetricRange").mockResolvedValue({
      min: "2026-11-01",
      max: "2026-11-24",
    });
    vi.spyOn(client, "getSleepNights").mockResolvedValue([
      { date: "2026-11-23", efficiency_eligible: false, efficiency_reason: "", asleep_hours: 3, deep_hours: 1.5 },
    ]);

    const { unmount } = render(<MetricDetailPage metricName="sleep_deep" />);
    expect(await screen.findAllByText("1.5")).not.toHaveLength(0);
    unmount();

    vi.spyOn(client, "getSleepNights").mockRejectedValue(
      new client.ClientApiError(500, "phase load failed"),
    );
    render(<MetricDetailPage metricName="sleep_deep" />);
    expect(await screen.findByText("phase load failed")).toBeInTheDocument();
  });

  it("aligns comparison points by shifted bucket offset rather than array index", () => {
    const aligned = alignComparisonSeries(
      [
        { date: "2026-11-11", qty: 10 },
        { date: "2026-11-12", qty: 20 },
        { date: "2026-11-13", qty: 30 },
      ],
      [
        { date: "2026-11-08", qty: 100 },
        // missing 2026-11-09
        { date: "2026-11-10", qty: 300 },
      ],
      3,
      "day",
    );
    expect(aligned.map((row) => ({ d: row.rawDate, v: row.value, c: row.compare }))).toEqual([
      { d: "2026-11-11", v: 10, c: 100 },
      { d: "2026-11-12", v: 20, c: undefined },
      { d: "2026-11-13", v: 30, c: 300 },
    ]);
  });

  it("computes UTC date shifts, series stats, and CSV output cleanly", () => {
    expect(shiftDateIso("2026-11-24", 0)).toBe("2026-11-24");
    expect(shiftDateIso("2026-11-24", -1)).toBe("2026-11-23");

    const stats = computeSeriesStats([
      { date: "2026-11-22", qty: 10, min: 8, max: 12 },
      { date: "2026-11-23", qty: 20, min: 15, max: 25 },
    ]);
    expect(stats).toEqual({ count: 2, avg: 15, min: 8, max: 25, sum: 30 });

    const csv = buildMetricCsv("heart_rate", [
      { date: "2026-11-22", qty: 62, min: 55, max: 70 },
    ]);
    expect(csv).toBe("metric,date,value,min,max\nheart_rate,2026-11-22,62,55,70");
  });

  it("opens analysis on the exact last available day without reloading the constructor", async () => {
    window.history.replaceState({}, "", "/metrics/weight?lang=en&analysis=1&date=2025-04-12");
    const screenSpy = vi.spyOn(client, "getScreen");
    vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
    vi.spyOn(ops, "listMetrics").mockResolvedValue([]);
    vi.spyOn(ops, "queryMetricRange").mockResolvedValue({min:"2025-04-12",max:"2025-04-12"});
    const data = vi.spyOn(ops, "queryMetricData").mockResolvedValue({
      metric: "weight", bucket:"day", agg:"AVG", points:[{date:"2025-04-12",qty:71}],
    });
    render(<MetricDetailPage metricName="weight" />);
    await waitFor(() => expect(data).toHaveBeenCalledWith("weight",
      expect.objectContaining({from:"2025-04-12",to:"2025-04-12"}), expect.any(AbortSignal)));
    expect(screenSpy).not.toHaveBeenCalled();
  });
});
