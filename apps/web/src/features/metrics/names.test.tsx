import { act, render, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import * as ops from "../../api/operations";
import { sleepFixtureResources } from "../sleep/fixtures";
import { SleepReady } from "../sleep/SleepPage";
import {
  indexMetricCatalog,
  loadMetricCatalog,
  metricFullName,
  metricShortName,
  resetMetricCatalogCache,
} from "./names";

const base = { units: "ms", count: 1, min: "2026-01-01", max: "2026-01-02" };

const en: ops.MetricCatalogItem[] = [
  { ...base, name: "heart_rate_variability", display_name: "Heart rate variability", short_name: "HRV" },
  { ...base, name: "sleep_deep", display_name: "Deep sleep", short_name: "Deep" },
  { ...base, name: "sleep_core", display_name: "Core sleep" },
  { ...base, name: "sleep_rem", display_name: "REM sleep", short_name: "REM" },
  { ...base, name: "sleep_awake", display_name: "Awake time", short_name: "Awake" },
];

const ru: ops.MetricCatalogItem[] = [
  { ...base, name: "heart_rate_variability", display_name: "Вариабельность пульса", short_name: "ВСР" },
  { ...base, name: "sleep_deep", display_name: "Глубокий сон", short_name: "Глубокий" },
];

describe("metric names from the API catalog", () => {
  beforeEach(() => resetMetricCatalogCache());
  afterEach(() => vi.restoreAllMocks());

  it("uses display_name for full names and short_name, then display_name, for compact labels", () => {
    const index = indexMetricCatalog(en);
    expect(metricFullName(index, "heart_rate_variability")).toBe("Heart rate variability");
    expect(metricShortName(index, "heart_rate_variability")).toBe("HRV");
    expect(metricShortName(index, "sleep_core")).toBe("Core sleep");
    const index2 = indexMetricCatalog(ru);
    expect(metricShortName(index2, "heart_rate_variability")).toBe("ВСР");
  });

  it("falls back to the machine id when the catalog lacks the metric", () => {
    const index = indexMetricCatalog(en);
    expect(metricFullName(index, "some_new_metric")).toBe("some_new_metric");
    expect(metricShortName(index, "some_new_metric")).toBe("some_new_metric");
    expect(metricShortName(indexMetricCatalog(undefined), "sleep_rem")).toBe("sleep_rem");
  });

  it("loads the catalog once per locale and does not cache failures", async () => {
    const spy = vi
      .spyOn(ops, "listMetrics")
      .mockRejectedValueOnce(new Error("boom"))
      .mockResolvedValue(en);
    await expect(loadMetricCatalog("en")).rejects.toThrow("boom");
    await expect(loadMetricCatalog("en")).resolves.toEqual(en);
    await loadMetricCatalog("en");
    expect(spy).toHaveBeenCalledTimes(2);
  });

  it("renders the sleep stage legend with catalog names, falling back to ids", async () => {
    vi.spyOn(ops, "listMetrics").mockResolvedValue(en);
    const { container } = render(<SleepReady resources={sleepFixtureResources("en")} locale="en" />);
    const legend = container.querySelector(".sleep-phase-legend") as HTMLElement;
    // While the catalog loads no machine ids (or old local strings) are shown.
    expect(container.textContent).not.toMatch(/sleep_(deep|core|rem|unspecified|awake)/);
    await waitFor(() => expect(legend.textContent).toContain("Deep"));
    expect(legend.textContent).toContain("REM");
    expect(legend.textContent).toContain("Core sleep");
    expect(legend.textContent).toContain("Awake");
    // Absent from the catalog (e.g. coarse sources): localized stage label, not the id
    expect(legend.textContent).toContain("Unspecified");
    expect(legend.textContent).not.toMatch(/sleep_/);
  });

  it("renders no machine ids while the catalog is still loading", () => {
    vi.spyOn(ops, "listMetrics").mockReturnValue(new Promise(() => undefined));
    const { container } = render(<SleepReady resources={sleepFixtureResources("en")} locale="en" />);
    expect(container.textContent).not.toMatch(/sleep_(deep|core|rem|unspecified|awake)/);
    expect(container.querySelectorAll(".sleep-phase-legend span")).toHaveLength(5);
  });

  it("falls back to localized stage labels after a failed catalog fetch", async () => {
    vi.spyOn(ops, "listMetrics").mockRejectedValue(new Error("down"));
    const { container } = render(<SleepReady resources={sleepFixtureResources("en")} locale="en" />);
    const legend = container.querySelector(".sleep-phase-legend") as HTMLElement;
    await waitFor(() => expect(legend.textContent).toContain("Deep"));
    expect(legend.textContent).not.toMatch(/sleep_/);
  });

  it("retries with backoff after a failure and picks up catalog names", async () => {
    vi.useFakeTimers();
    try {
      const spy = vi
        .spyOn(ops, "listMetrics")
        .mockRejectedValueOnce(new Error("503"))
        .mockResolvedValue(en);
      const { container } = render(<SleepReady resources={sleepFixtureResources("en")} locale="en" />);
      const legend = container.querySelector(".sleep-phase-legend") as HTMLElement;
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(spy).toHaveBeenCalledTimes(1);
      expect(legend.textContent).toContain("Core"); // i18n fallback
      expect(legend.textContent).not.toContain("Core sleep");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2100);
      });
      expect(spy).toHaveBeenCalledTimes(2);
      expect(legend.textContent).toContain("Core sleep");
    } finally {
      vi.useRealTimers();
    }
  });

  it("retries on window focus after a failure", async () => {
    const spy = vi
      .spyOn(ops, "listMetrics")
      .mockRejectedValueOnce(new Error("503"))
      .mockResolvedValue(en);
    const { container } = render(<SleepReady resources={sleepFixtureResources("en")} locale="en" />);
    const legend = container.querySelector(".sleep-phase-legend") as HTMLElement;
    await waitFor(() => expect(spy).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(legend.textContent).toContain("Deep"));
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(legend.textContent).toContain("Core sleep"));
    expect(spy).toHaveBeenCalledTimes(2);
  });

  it("uses Russian catalog names for the current report language", async () => {
    vi.spyOn(ops, "listMetrics").mockResolvedValue(ru);
    const { container } = render(<SleepReady resources={sleepFixtureResources("ru")} locale="ru" />);
    const legend = container.querySelector(".sleep-phase-legend") as HTMLElement;
    await waitFor(() => expect(legend.textContent).toContain("Глубокий"));
    expect(ops.listMetrics).toHaveBeenCalledWith("ru");
  });
});
