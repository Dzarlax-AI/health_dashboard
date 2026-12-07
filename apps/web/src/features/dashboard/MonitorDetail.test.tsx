import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

vi.mock("recharts", async () => {
  const actual = await vi.importActual<typeof import("recharts")>("recharts");
  return {
    ...actual,
    ResponsiveContainer: ({ children }: { children: ReactNode }) => (
      <div style={{ width: 640, height: 320 }}>
        <actual.ResponsiveContainer width={640} height={320}>
          {children}
        </actual.ResponsiveContainer>
      </div>
    ),
  };
});

import { MetricChart } from "../metrics/MetricChart";
import { MonitorDetail } from "./MonitorDetail";
import { TodayScreen } from "./TodayScreen";
import { fixtureResources, todayInsightsV2 } from "./fixtures";
import { buildDashboardViewModel } from "./model";
import { monitorBand, monitorTarget, monitorWindow, type MonitorTile } from "./monitorMetrics";

const tile = (patch: Partial<MonitorTile> = {}): MonitorTile => ({
  key: "resting_hr",
  label: "Resting heart rate",
  value: 64,
  value_text: "64 bpm",
  unit: "bpm",
  usual_low: 52,
  usual_high: 58,
  range_text: "52–58 bpm",
  state: "above",
  state_label: "above usual",
  ...patch,
});

describe("monitor tile mapping", () => {
  it.each([
    ["resting_hr", "resting_heart_rate"],
    ["hrv", "heart_rate_variability"],
    ["respiratory_rate", "respiratory_rate"],
    ["wrist_temp", "wrist_temperature"],
    ["spo2", "blood_oxygen_saturation"],
  ] as const)("opens %s as the %s series", (key, metric) => {
    expect(monitorTarget(key)).toEqual({ kind: "metric", metric });
  });

  it("sends the sleep tile to the sleep page", () => {
    const target = monitorTarget("sleep_duration");
    expect(target.kind === "sleep" && target.href("ru")).toBe("/sleep?lang=ru");
  });

  it("covers the 14 days ending today", () => {
    expect(monitorWindow("2026-12-07")).toEqual({ from: "2026-11-24", to: "2026-12-07" });
  });

  it("has a band for the usual range, but not for the wrist temperature deviation", () => {
    expect(monitorBand(tile())).toEqual({ low: 52, high: 58 });
    expect(monitorBand(tile({ key: "wrist_temp" }))).toBeUndefined();
    expect(monitorBand(tile({ usual_low: undefined }))).toBeUndefined();
  });
});

describe("MetricChart band", () => {
  const points = [
    { date: "2026-12-05", qty: 60 },
    { date: "2026-12-06", qty: 63 },
  ];
  it("draws the usual range behind the line only when given", () => {
    const { container, rerender } = render(
      <MetricChart locale="en" label="RHR" unit="bpm" bucket="day" mode="line" points={points} band={{ low: 52, high: 58 }} />,
    );
    expect(container.querySelector(".metric-chart__band")).toBeInTheDocument();
    rerender(<MetricChart locale="en" label="RHR" unit="bpm" bucket="day" mode="line" points={points} />);
    expect(container.querySelector(".metric-chart__band")).not.toBeInTheDocument();
  });
});

describe("MonitorDetail", () => {
  it("loads the 14-day window, shows the band and the date of an earlier last value", async () => {
    const load = vi.fn().mockResolvedValue({
      metric: "resting_heart_rate", bucket: "day", agg: "avg",
      points: [{ date: "2026-12-05", qty: 60 }, { date: "2026-12-06", qty: 63 }],
    });
    const { container } = render(
      <MonitorDetail id="d" locale="en" tile={tile()} metric="resting_heart_rate" today="2026-12-07" load={load} />,
    );
    await waitFor(() => expect(container.querySelector(".metric-chart__band")).toBeInTheDocument());
    expect(load).toHaveBeenCalledWith(
      "resting_heart_rate", { from: "2026-11-24", to: "2026-12-07", bucket: "day" }, expect.any(AbortSignal),
    );
    expect(screen.getByText(/Shaded band: your usual range, 52–58 bpm/)).toBeInTheDocument();
    expect(screen.getByTestId("monitor-detail-latest")).toHaveTextContent("Latest value: 63 bpm, Dec 6.");
    expect(screen.getByRole("link", { name: "Full history" })).toHaveAttribute("href", "/metrics/resting_heart_rate?lang=en");
  });

  it("omits the date when the last point is today", async () => {
    const load = vi.fn().mockResolvedValue({ metric: "m", bucket: "day", agg: "avg", points: [{ date: "2026-12-07", qty: 61 }] });
    render(<MonitorDetail id="d" locale="en" tile={tile()} metric="m" today="2026-12-07" load={load} />);
    await screen.findByRole("img", { name: "Resting heart rate" });
    expect(screen.queryByTestId("monitor-detail-latest")).not.toBeInTheDocument();
  });

  it("says so when the load fails", async () => {
    const load = vi.fn().mockRejectedValue(new Error("boom"));
    render(<MonitorDetail id="d" locale="en" tile={tile()} metric="m" today="2026-12-07" load={load} />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the last 14 days.");
  });
});

describe("Today monitor tiles", () => {
  function setup() {
    const insights = todayInsightsV2("en")!;
    const model = buildDashboardViewModel(fixtureResources("en", "normal").briefing, [], insights);
    return render(<TodayScreen locale="en" model={model} todayInsights={insights} />);
  }

  it("makes metric tiles buttons that open and close the detail, and the sleep tile a link", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ metric: "m", bucket: "day", agg: "avg", points: [] }), { status: 200 })));
    setup();
    const rhr = screen.getByRole("button", { name: /^Resting heart rate: 64 bpm/ });
    expect(rhr).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(rhr);
    expect(rhr).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByRole("heading", { name: "Resting heart rate: last 14 days" })).toBeInTheDocument();
    fireEvent.click(rhr);
    expect(screen.queryByRole("heading", { name: /last 14 days/ })).not.toBeInTheDocument();
    const sleep = document.querySelector('[data-monitor-key="sleep_duration"] a.monitor-tile__open');
    expect(sleep).toHaveAttribute("href", "/sleep?lang=en");
    vi.unstubAllGlobals();
  });
});
