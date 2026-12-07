import { describe, expect, it } from "vitest";

import type { SleepResources } from "./loader";
import { buildSleepDays, sleepInsight } from "./model";

function resources(): SleepResources {
  return {
    briefing: { date: "2026-08-05" } as SleepResources["briefing"],
    nights: [
      {
        date: "2026-08-04",
        efficiency_eligible: false,
        efficiency_reason: "",
        asleep_hours: 0,
      },
      {
        date: "2026-08-05",
        efficiency_eligible: true,
        efficiency_reason: "",
        asleep_hours: 7.5,
        deep_hours: 1.1,
        rem_hours: 2,
        core_hours: 4,
        unspecified_hours: 0.4,
        awake_hours: 0.3,
        in_bed_hours: 7.8,
        coverage: "partial",
        stage_pct: { deep: 15, rem: 27, core: 53, unspecified: 5 },
      },
    ],
    wake: {
      metric: "wake_time",
      from: "2026-08-05",
      to: "2026-08-05",
      values: [{
        metric_name: "wake_time",
        metric_date: "2026-08-05",
        value_type: "timestamp",
        value_timestamp: "2026-08-05T08:03:00+02:00",
        unit: "timestamp",
        state: "final",
        formula_version: "1",
        calculated_at: "2026-08-05T08:05:00+02:00",
      }],
    },
    missing: [],
  };
}

describe("sleep model", () => {
  it("maps each server night with its stages, coverage and wake time", () => {
    const [day] = buildSleepDays(resources());
    expect(day).toMatchObject({
      date: "2026-08-05",
      total: 7.5,
      deep: 1.125,
      unspecified: 0.375,
      inBed: 7.8,
      coverage: "partial",
      stagePct: { deep: 15, rem: 27, core: 53, unspecified: 5 },
      wake: "2026-08-05T08:03:00+02:00",
    });
  });

  it("skips nights without asleep time and lists the newest first", () => {
    const days = buildSleepDays(resources());
    expect(days.map((day) => day.date)).toEqual(["2026-08-05"]);
  });

  it("shows a core-only night as the server's unspecified stage, not a core bar", () => {
    const input = resources();
    input.nights = [{
      date: "2026-07-20",
      efficiency_eligible: false,
      efficiency_reason: "",
      asleep_hours: 6,
      core_hours: 4.2,
      coverage: "coarse",
      stage_pct: { deep: 0, rem: 0, core: 0, unspecified: 100 },
    }];

    const [day] = buildSleepDays(input);

    expect(day.core).toBe(0);
    expect(day.unspecified).toBeCloseTo(6);
    expect(day.total).toBe(6);
  });

  it("resolves a partial night's stages from the server shares and keeps unmeasured stages empty", () => {
    const input = resources();
    input.nights = [{
      date: "2026-07-21",
      efficiency_eligible: false,
      efficiency_reason: "",
      asleep_hours: 7,
      deep_hours: 0.2,
      rem_hours: 1.4,
      core_hours: 2.8,
      coverage: "partial",
      stage_pct: { deep: 10, rem: 20, core: 40, unspecified: 30 },
    }, {
      date: "2026-07-22",
      efficiency_eligible: false,
      efficiency_reason: "",
      asleep_hours: 7,
      core_hours: 4,
      coverage: "partial",
    }];

    const [, partial] = buildSleepDays(input);

    expect(partial.deep).toBeCloseTo(0.7);
    expect(partial.rem).toBeCloseTo(1.4);
    expect(partial.core).toBeCloseTo(2.8);
    expect(partial.unspecified).toBeCloseTo(2.1);
    expect(partial.coverage).toBe("partial");
  });

  it("keeps the server's coarse coverage instead of re-deriving it", () => {
    const input = resources();
    input.nights = [{
      date: "2026-07-15",
      efficiency_eligible: false,
      efficiency_reason: "",
      asleep_hours: 6.1,
      core_hours: 4.2,
      awake_hours: 1.2,
      coverage: "coarse",
    }];

    const [day] = buildSleepDays(input);

    expect(day.coverage).toBe("coarse");
    expect(day.core).toBe(4.2);
    expect(day.inBed).toBe(6.1);
  });

  it("prefers the scoped SLEEP block and falls back to synthesis", () => {
    expect(sleepInsight({ blocks: { SLEEP: "Scoped" } } as never)).toBe("Scoped");
    expect(sleepInsight({ previous: { text: "Previous opinion", source_date: "2026-08-01" }, blocks: { SLEEP: "Stale block" } } as never)).toBe("Previous opinion");
    expect(sleepInsight({ disabled: true, previous: { text: "Previous opinion" } } as never)).toBe("");
    expect(sleepInsight({ blocks: { SYNTHESIS: "Overview" } } as never)).toBe("Overview");
  });
});
