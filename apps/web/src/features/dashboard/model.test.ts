import type { HealthBriefingResponse } from "../../api/client";
import {
  buildDashboardViewModel,
  classifyBriefing,
  clampPercent,
} from "./model";

function briefing(
  overrides: Partial<HealthBriefingResponse> = {},
): HealthBriefingResponse {
  const base: HealthBriefingResponse = {
    date: "2026-08-02",
    greeting: "Good morning",
    overall: "fair",
    readiness_score: 61,
    readiness_band: "fair",
    readiness_label: "Fair",
    readiness_tip: "Keep the effort measured.",
    readiness_raw_score: 66,
    readiness_display_score: 65,
    recovery_pct: 63,
    readiness_today: 65,
    readiness_today_band: "fair",
    readiness_today_label: "Fair",
    readiness_serving: { status: "fresh", confidence: "final" },
    correlation: [],
    highlights: [],
    insights: [],
    metric_cards: [],
    sections: [],
    sleep: null,
  };
  return Object.assign(base, overrides);
}

describe("dashboard model", () => {
  it.each([
    [{ date: "" }, "unavailable"],
    [{ readiness_serving: { status: "missing", confidence: "low" } }, "unavailable"],
    [{ readiness_serving: { status: "stale", confidence: "low" } }, "stale"],
    [{ readiness_serving: { status: "low_coverage", confidence: "final" } }, "partial"],
    // A rule-capped score (sleep debt, stress, illness) is complete data, not data still arriving.
    [{ readiness_serving: { status: "capped", confidence: "final" } }, "ready"],
    [{ readiness_serving: { status: "capped", confidence: "provisional" } }, "ready"],
    [
      { readiness_serving: { status: "data_accruing", confidence: "provisional" } },
      "partial",
    ],
    [{ readiness_serving: { status: "fresh", confidence: "final" } }, "ready"],
  ] satisfies [Partial<HealthBriefingResponse>, ReturnType<typeof classifyBriefing>][])(
    "classifies canonical readiness serving state",
    (overrides, expected) => {
      expect(classifyBriefing(briefing(overrides))).toBe(expected);
    },
  );

  it("uses readiness_today once and keeps raw EnergyBank semantics", () => {
    const model = buildDashboardViewModel(
      briefing({
        readiness_today: 65,
        readiness_score: 41,
        energy_bank: {
          action_verdict: "moderate",
          capacity: 96,
          morning_level: 96,
          current: -18,
          drain_so_far: 49,
          hrv_z_raw: -0.4,
          strain: 12,
          stress: 8,
          verdict_label: "Take it easy",
          verdict_reason: "The bank is below reserve.",
        },
      }),
    );

    expect(model.readiness?.value).toBe(65);
    expect(model.energy).toMatchObject({
      value: 0,
      capacity: 96,
      status: "The bank is below reserve.",
    });
  });

  it("shows the server's sleep score tile with its day", () => {
    const model = buildDashboardViewModel(
      briefing({
        date: "2026-12-07",
        today: "2026-12-07",
        sleep_quality: { confidence: "final", duration_pct: 91, score_pct: 84 },
        sleep_tile: { mode: "score", value: 84, date: "2026-12-06" },
      }),
    );

    expect(model.sleep).toMatchObject({ value: 84, asOf: "2026-12-06" });
    expect(model.sleep?.night).toBeUndefined();
  });

  it("shows the latest night's duration with its date when no score exists", () => {
    const model = buildDashboardViewModel(
      briefing({
        sleep_quality: { confidence: "provisional", duration_pct: 91, score_pct: 84 },
        sleep_tile: { mode: "duration", value: 8.07, date: "2026-12-06" },
      }),
    );

    expect(model.sleep?.value).toBeUndefined();
    expect(model.sleep?.night).toEqual({ date: "2026-12-06", hours: 8.07 });
  });

  it("shows a dash when the server sends no sleep value", () => {
    const model = buildDashboardViewModel(
      briefing({ sleep_tile: { mode: "none" } }),
    );

    expect(model.sleep?.value).toBeUndefined();
    expect(model.sleep?.detail).toBe("—");
  });

  it("passes the server energy fill through and keeps the reserve as the value", () => {
    const model = buildDashboardViewModel(
      briefing({
        energy_bank: {
          action_verdict: "moderate",
          capacity: 80,
          current: 40,
          fill_pct: 50,
          drain_so_far: 10,
          hrv_z_raw: 0,
          strain: 5,
          stress: 3,
          verdict_reason: "",
        },
      }),
    );

    expect(model.energy).toMatchObject({ value: 40, fillPct: 50 });
  });

  it("shows only substantive illness suspicion and preserves optional failures", () => {
    const model = buildDashboardViewModel(
      briefing({
        illness_suspicion: {
          confidence: "high",
          date: "2026-08-02",
          experimental: false,
          pattern: "Elevated overnight signals",
          reason: "Several recovery signals moved together.",
        },
      }),
      ["energyHistory"],
    );

    expect(model.illness).toEqual({
      confidence: "high",
      pattern: "Elevated overnight signals",
      reason: "Several recovery signals moved together.",
    });
    expect(model.degradedResources).toEqual(["energyHistory"]);
  });

  it("does not promote low-confidence illness suspicion", () => {
    const model = buildDashboardViewModel(
      briefing({
        illness_suspicion: {
          confidence: "low",
          date: "2026-08-02",
          experimental: false,
          reason: "Weak signal",
        },
      }),
    );

    expect(model.illness).toBeUndefined();
  });

  it("leaves the Energy Bank label empty for the localized card fallback", () => {
    const model = buildDashboardViewModel(
      briefing({
        energy_bank: {
          action_verdict: "moderate",
          capacity: 80,
          current: 40,
          drain_so_far: 20,
          hrv_z_raw: 0,
          strain: 10,
          stress: 10,
          verdict_label: "",
          verdict_reason: "Measured reserve.",
        },
      }),
    );

    expect(model.energy?.label).toBe("");
  });

  it.each([
    [-20, 0],
    [52.6, 53],
    [130, 100],
  ])("clamps visual percent %s to %s", (value, expected) => {
    expect(clampPercent(value)).toBe(expected);
  });

  it("keeps a missing value missing instead of drawing 0", () => {
    expect(clampPercent(Number.NaN)).toBeNaN();
  });

  it("dates a held reserve and uses the last scored zero while readiness is stale", () => {
    const model = buildDashboardViewModel(briefing({
      date: "2026-12-07", today: "2026-12-07",
      readiness_serving: { status: "stale", confidence: "low" },
      readiness_latest: { date: "2026-12-06", value: 0 },
      energy_bank: {
        value_date: "2026-12-05", hrv_z_raw: 0, current: 44, capacity: 80, drain_so_far: 0,
        strain: 0, stress: 0, action_verdict: "insufficient_data", verdict_reason: "",
      },
    }));
    expect(model.energy).toMatchObject({ value: 44, asOf: "2026-12-05" });
    expect(model.readiness).toMatchObject({ value: 0, asOf: "2026-12-06" });
    expect(buildDashboardViewModel(briefing({
      readiness_serving: { status: "stale", confidence: "low" },
    })).readiness?.value).toBeUndefined();
  });

  it("falls back to the latest readiness and energy with their day", () => {
    const model = buildDashboardViewModel(
      briefing({
        date: "2026-12-07",
        today: "2026-12-07",
        readiness_serving: { status: "missing", confidence: "low" },
        readiness_latest: { date: "2026-12-05", value: 71 },
        energy_bank: undefined,
        energy_latest: { date: "2026-12-06", value: 44 },
      }),
    );
    expect(model.today).toBe("2026-12-07");
    expect(model.readiness).toMatchObject({ value: 71, asOf: "2026-12-05" });
    expect(model.energy).toMatchObject({ value: 44, asOf: "2026-12-06" });
  });

  it("keeps today's values undated and never turns a missing one into 0", () => {
    const model = buildDashboardViewModel(
      briefing({ readiness_today: Number.NaN, readiness_latest: { date: "2026-08-02", value: 60 } }),
    );
    expect(model.today).toBe("2026-08-02");
    expect(model.readiness?.asOf).toBeUndefined();
    expect(model.readiness?.value).toBeUndefined();
  });
  // Readiness formula 5 adds optional night fields. The released clients decode a response with and
  // without them to the same dashboard, and an HRV from three samples is no data-quality state.
  it("decodes the optional night-window fields without changing the dashboard", () => {
    const without = briefing({ readiness_components: [{ metric: "heart_rate_variability", present: true, freshness: "ok", sample_count: 3 }] });
    const withFields = briefing({
      readiness_components: [
        {
          metric: "heart_rate_variability",
          present: true,
          freshness: "ok",
          sample_count: 3,
          window: "night",
          night_date: "2026-08-02",
          coverage_h: 4.5,
          device: "Apple Watch",
          quality: "limited",
        },
      ],
      readiness_components_used: 2,
      readiness_components_total: 3,
      readiness_components_basis: "partial",
      readiness_baseline_warming: ["hrv"],
      latest_night_hr: { value: 51, night_date: "2026-08-02", n: 90, source: "Apple Watch" },
      latest_night_hrv: { value: 49, night_date: "2026-07-31", n: 4 },
    });
    expect(classifyBriefing(withFields)).toBe("ready");
    expect(classifyBriefing(without)).toBe("ready");
    expect(buildDashboardViewModel(withFields).readiness).toEqual(buildDashboardViewModel(without).readiness);
  });
});

it("uses the final cap for partial sleep without changing Energy", () => {
  const model = buildDashboardViewModel(briefing({
    energy_bank: { current: 84, capacity: 90, hrv_z_raw: 0, drain_so_far: 6, strain: 0, stress: 0, action_verdict: "push_hard", verdict_reason: "uncapped" },
    today_guidance: { action: "moderate", label: "Moderate", summary: "Moderate", reason: "Partial sleep", confidence: "provisional" },
  }));
  expect(model.energy).toMatchObject({ value: 84, label: "Moderate", status: "Partial sleep" });
  expect(buildDashboardViewModel(briefing({ energy_bank_current: 0, energy_latest: { date: "2026-08-01", value: 44 } })).energy?.value).toBe(0);
});
