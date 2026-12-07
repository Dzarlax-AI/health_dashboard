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

  it("has a band for the usual range, the absolute wrist temperature included", () => {
    expect(monitorBand(tile())).toEqual({ low: 52, high: 58 });
    expect(monitorBand(tile({ key: "wrist_temp", usual_low: 35.4, usual_high: 36.2 }))).toEqual({ low: 35.4, high: 36.2 });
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

describe("MetricChart bars", () => {
  it("keeps zero in the axis of a bar chart without a band", () => {
    const points = [{ date: "2026-12-05", qty: 60 }, { date: "2026-12-06", qty: 63 }];
    const { container } = render(<MetricChart locale="en" label="X" unit="" bucket="day" mode="bar" points={points} />);
    const heights = [...container.querySelectorAll(".recharts-bar-rectangle path, .recharts-bar-rectangle rect")]
      .map((n) => Number(n.getAttribute("height")))
      .filter((h) => h > 0);
    expect(heights).toHaveLength(2);
    // from a zero baseline 60 and 63 are nearly equal; an auto-fitted axis would make one bar tiny
    expect(Math.min(...heights) / Math.max(...heights)).toBeGreaterThan(0.9);
  });
});

describe("MonitorDetail", () => {
  it("loads the 14-day window, shows the band and the date of an earlier last value", async () => {
    const load = vi.fn().mockResolvedValue({
      key: "resting_hr", from: "2026-11-24", to: "2026-12-07",
      points: [{ date: "2026-12-05", value: 60 }, { date: "2026-12-06", value: 63 }],
    });
    const { container } = render(
      <MonitorDetail id="d" locale="en" tile={tile()} metric="resting_heart_rate" today="2026-12-07" load={load} />,
    );
    await waitFor(() => expect(container.querySelector(".metric-chart__band")).toBeInTheDocument());
    expect(load).toHaveBeenCalledWith("resting_hr", "2026-11-24", "2026-12-07", expect.any(AbortSignal));
    expect(screen.getByText(/Shaded band: your usual range, 52–58 bpm/)).toBeInTheDocument();
    expect(screen.getByTestId("monitor-detail-latest")).toHaveTextContent("Latest value: 63 bpm, Dec 6.");
    expect(screen.getByRole("link", { name: "Full history" })).toHaveAttribute("href", "/metrics/resting_heart_rate?lang=en");
  });

  it("omits the date when the last point is today", async () => {
    const load = vi.fn().mockResolvedValue({ key: "resting_hr", from: "a", to: "b", points: [{ date: "2026-12-07", value: 61 }] });
    render(<MonitorDetail id="d" locale="en" tile={tile()} metric="m" today="2026-12-07" load={load} />);
    await screen.findByRole("img", { name: "Resting heart rate" });
    expect(screen.queryByTestId("monitor-detail-latest")).not.toBeInTheDocument();
  });

  it("asks the monitor series for the tile key, so breathing and SpO2 keep their overnight basis", async () => {
    const load = vi.fn().mockResolvedValue({ key: "spo2", from: "a", to: "b", points: [] });
    render(<MonitorDetail id="d" locale="en" tile={tile({ key: "spo2" })} metric="blood_oxygen_saturation" today="2026-12-07" load={load} />);
    await waitFor(() => expect(load).toHaveBeenCalledWith("spo2", "2026-11-24", "2026-12-07", expect.any(AbortSignal)));
  });

  it("refetches when the open tile gets a new reading, and rounds the latest value for the locale", async () => {
    const load = vi.fn().mockResolvedValue({
      key: "respiratory_rate", from: "a", to: "b", points: [{ date: "2026-12-06", value: 16.833333333333332 }],
    });
    const rr = (patch: Partial<MonitorTile>) => tile({ key: "respiratory_rate", unit: "br/min", ...patch });
    const { rerender } = render(<MonitorDetail id="d" locale="ru" tile={rr({ value: 16 })} metric="respiratory_rate" today="2026-12-07" load={load} />);
    expect(await screen.findByTestId("monitor-detail-latest")).toHaveTextContent("16,8 br/min");
    rerender(<MonitorDetail id="d" locale="ru" tile={rr({ value: 16 })} metric="respiratory_rate" today="2026-12-07" load={load} />);
    expect(load).toHaveBeenCalledTimes(1);
    rerender(<MonitorDetail id="d" locale="ru" tile={rr({ value: 17 })} metric="respiratory_rate" today="2026-12-07" load={load} />);
    await waitFor(() => expect(load).toHaveBeenCalledTimes(2));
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
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ key: "resting_hr", from: "a", to: "b", points: [] }), { status: 200 })));
    setup();
    const rhr = screen.getByRole("button", { name: /^Resting heart rate: 64 bpm/ });
    expect(rhr).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(rhr);
    expect(rhr).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByRole("heading", { name: "Resting heart rate: last 14 days" })).toBeInTheDocument();
    fireEvent.click(rhr);
    expect(screen.queryByRole("heading", { name: /last 14 days/ })).not.toBeInTheDocument();
    const sleep = document.querySelector('[data-monitor-key="sleep_duration"] a.monitor-tile__open');
    expect(sleep?.getAttribute("aria-label")).not.toMatch(/14/);
    expect(sleep).toHaveAttribute("href", "/sleep?lang=en");
    vi.unstubAllGlobals();
  });
});
