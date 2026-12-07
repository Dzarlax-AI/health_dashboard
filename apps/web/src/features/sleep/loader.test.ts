import { describe, expect, it, vi } from "vitest";

import type {
  AIBriefingResponse,
  DerivedMetricsResponse,
  HealthBriefingResponse,
  MetricRangeResponse,
  SectionResponse,
  SessionResponse,
  SleepDurationBalanceResponse,
  SleepGoalResponse,
  SleepNight,
} from "../../api/client";
import { fixtureResources } from "../dashboard/fixtures";
import { loadSleepResources, type SleepLoaders } from "./loader";

function night(date: string): SleepNight {
  return { date, efficiency_eligible: false, efficiency_reason: "", asleep_hours: 7 };
}

function loaders(overrides: Partial<SleepLoaders> = {}): SleepLoaders {
  return {
    briefing: vi.fn(async () => ({ date: "2026-08-05" }) as HealthBriefingResponse),
    section: vi.fn(async () => ({}) as SectionResponse),
    ai: vi.fn(async () => ({}) as AIBriefingResponse),
    range: vi.fn(async () => ({ min: "2020-01-01", max: "2026-08-05" }) as MetricRangeResponse),
    wake: vi.fn(async () => ({}) as DerivedMetricsResponse),
    session: vi.fn(async () => ({}) as SessionResponse),
    balance: vi.fn(async () => ({ state: "incomplete", confidence: "normal", wake_date: "2026-08-05", window_start_date: "2026-07-23", calculated_through: "2026-08-05T12:00:00Z", balance_hours: null, periods: [] }) as SleepDurationBalanceResponse),
    goal: vi.fn(async () => ({ goal: null }) as SleepGoalResponse),
    nights: vi.fn(async () => [night("2026-08-05")]),
    ...overrides,
  };
}

describe("sleep resource loader", () => {
  it("keeps useful resources and skips date-dependent requests when briefing date is empty", async () => {
    const testLoaders = loaders({
      briefing: vi.fn(async () => ({ date: "" }) as HealthBriefingResponse),
    });

    const result = await loadSleepResources("en", undefined, testLoaders);

    expect(result.briefing.date).toBe("");
    expect(result.nights).toBeUndefined();
    expect(testLoaders.wake).not.toHaveBeenCalled();
    expect(testLoaders.nights).not.toHaveBeenCalled();
  });

  it("reuses the Today comparison only for the matching wake date", async () => {
    const briefing = fixtureResources("en", "normal").briefing;
    const testLoaders = loaders({
      briefing: vi.fn(async () => briefing),
      comparison: vi.fn(async () => null),
    });
    const current = await loadSleepResources("en", undefined, testLoaders);
    expect(current.comparison).toEqual(briefing.sleep_duration_comparison);
    expect(testLoaders.comparison).not.toHaveBeenCalled();

    const previousDate = "2026-08-01";
    testLoaders.briefing = vi.fn(async () => ({ ...briefing, date: previousDate }));
    const previous = await loadSleepResources("en", undefined, testLoaders);
    expect(previous.comparison).toBeNull();
    expect(testLoaders.comparison).toHaveBeenCalledWith(undefined, previousDate);
  });

  it("loads the nights for the complete available range for the All period", async () => {
    const testLoaders = loaders();

    const result = await loadSleepResources("en", undefined, testLoaders);

    expect(testLoaders.range).toHaveBeenCalledWith("sleep_total", undefined);
    expect(testLoaders.balance).toHaveBeenCalledWith(undefined, "2026-08-05");
    expect(testLoaders.goal).toHaveBeenCalledWith(undefined, "2026-08-05");
    expect(testLoaders.wake).toHaveBeenCalledWith(
      "wake_time",
      "2020-01-01",
      "2026-08-05",
      undefined,
    );
    expect(testLoaders.nights).toHaveBeenCalledWith(undefined, "2020-01-01", "2026-08-05");
    expect(result.nights).toEqual([night("2026-08-05")]);
  });

  it("publishes night history before the supporting requests finish", async () => {
    const charts = vi.fn();
    const testLoaders = loaders({ ai: () => new Promise(() => undefined) });
    void loadSleepResources("en", undefined, testLoaders, charts);
    await vi.waitFor(() => expect(charts).toHaveBeenCalled());
    expect(charts).toHaveBeenCalledWith(expect.objectContaining({ nights: [night("2026-08-05")] }));
  });

  it("reports nights as missing when only that request fails", async () => {
    const testLoaders = loaders({
      nights: vi.fn(async () => {
        throw new Error("temporary failure");
      }),
    });

    const result = await loadSleepResources("en", undefined, testLoaders);

    expect(result.nights).toBeUndefined();
    expect(result.missing).toContain("nights");
  });

  it("rejects an aborted load instead of publishing partial settled results", async () => {
    const controller = new AbortController();
    const testLoaders = loaders({
      nights: vi.fn(async () => {
        controller.abort(new DOMException("Superseded", "AbortError"));
        return [night("2026-08-05")];
      }),
    });

    await expect(loadSleepResources("en", controller.signal, testLoaders)).rejects.toMatchObject({
      name: "AbortError",
    });
  });
});
