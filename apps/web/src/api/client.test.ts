import { describe, expect, it } from "vitest";

import { mergeSleepNights, sleepNightWindows, type SleepNight } from "./client";

function night(date: string, asleep = 7): SleepNight {
  return { date, efficiency_eligible: false, efficiency_reason: "", asleep_hours: asleep };
}

describe("sleep nights windows", () => {
  it("keeps a 366-day span in one request", () => {
    expect(sleepNightWindows("2024-01-01", "2025-01-01")).toEqual([["2024-01-01", "2025-01-01"]]);
  });

  it("splits a longer span into consecutive windows of at most 366 days", () => {
    expect(sleepNightWindows("2024-01-01", "2025-01-02")).toEqual([
      ["2024-01-01", "2025-01-01"],
      ["2025-01-02", "2025-01-02"],
    ]);
  });

  it("covers every day once across a multi-year range", () => {
    const windows = sleepNightWindows("2020-01-01", "2026-08-05");
    expect(windows.length).toBeGreaterThan(1);
    let previousEnd = "";
    for (const [start, end] of windows) {
      const span = (Date.parse(`${end}T00:00:00Z`) - Date.parse(`${start}T00:00:00Z`)) / 86_400_000;
      expect(span).toBeLessThanOrEqual(366);
      if (previousEnd) {
        expect(start).toBe(new Date(Date.parse(`${previousEnd}T00:00:00Z`) + 86_400_000).toISOString().slice(0, 10));
      }
      previousEnd = end;
    }
    expect(windows[0][0]).toBe("2020-01-01");
    expect(previousEnd).toBe("2026-08-05");
  });
});

describe("sleep nights merge", () => {
  it("orders nights by date and keeps one copy per date", () => {
    const merged = mergeSleepNights([
      night("2025-01-03", 6),
      night("2025-01-01"),
      night("2025-01-03", 8),
    ]);
    expect(merged.map((item) => item.date)).toEqual(["2025-01-01", "2025-01-03"]);
    expect(merged[1].asleep_hours).toBe(8);
  });
});
