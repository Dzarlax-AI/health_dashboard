import { fireEvent, render, screen } from "@testing-library/react";

import * as client from "../../api/client";
import * as ops from "../../api/operations";
import * as catalog from "./catalog";
import { MetricsPage } from "./MetricsPage";

describe("MetricsPage", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    window.history.replaceState({}, "", "/");
  });

  it("groups metrics by category, displays latest values, and filters by search", async () => {
    window.history.replaceState({}, "", "/metrics?lang=en");
    vi.spyOn(ops, "listMetrics").mockResolvedValue([
      {
        name: "step_count",
        display_name: "Steps",
        units: "count",
        count: 100,
        min: "2026-01-01",
        max: "2026-11-24",
      },
      {
        name: "heart_rate",
        display_name: "Heart Rate",
        units: "bpm",
        count: 500,
        min: "2026-01-01",
        max: "2026-11-24",
      },
      {
        name: "custom_sensor_metric",
        display_name: "Custom Sensor",
        units: "u",
        count: 10,
        min: "2026-11-01",
        max: "2026-11-24",
      },
    ]);
    vi.spyOn(ops, "getLatestMetricValues").mockResolvedValue([
      { metric: "step_count", value: 12450, unit: "count", date: "2026-11-24" },
      { metric: "heart_rate", value: 62, unit: "bpm", date: "2026-11-24" },
    ]);
    vi.spyOn(client, "getSession").mockResolvedValue({
      is_admin: true,
    });

    render(<MetricsPage />);

    expect(await screen.findByText("Steps")).toBeInTheDocument();
    expect(screen.getByText("12.4k")).toBeInTheDocument();
    expect(screen.getByText("Heart Rate")).toBeInTheDocument();
    expect(screen.getByText("Custom Sensor")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Steps/i })).toHaveAttribute(
      "href",
      "/metrics/step_count?lang=en",
    );

    const search = screen.getByRole("searchbox");
    fireEvent.change(search, { target: { value: "heart" } });
    expect(screen.getByText("Heart Rate")).toBeInTheDocument();
    expect(screen.queryByText("Steps")).not.toBeInTheDocument();
  });

  it("prints the day of a value that is not today's and nothing for today's", async () => {
    window.history.replaceState({}, "", "/metrics?lang=ru");
    const today = catalog.todayIso();
    vi.spyOn(ops, "listMetrics").mockResolvedValue([
      { name: "step_count", display_name: "Шаги", units: "count", count: 1, min: "2026-01-01", max: today },
      { name: "heart_rate", display_name: "Пульс", units: "bpm", count: 1, min: "2026-01-01", max: today },
    ]);
    vi.spyOn(ops, "getLatestMetricValues").mockResolvedValue([
      { metric: "step_count", value: 900, unit: "count", date: "2026-12-01" },
      { metric: "heart_rate", value: 62, unit: "bpm", date: today },
    ]);
    vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
    render(<MetricsPage />);
    expect(await screen.findByText("Шаги")).toBeInTheDocument();
    expect(screen.getByText(/· 1 дек/)).toBeInTheDocument();
    expect(screen.getAllByText(/·/)).toHaveLength(1);
  });
});
