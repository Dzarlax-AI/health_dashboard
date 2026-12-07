import { describe, expect, it } from "vitest";
import type { DashboardViewModel } from "./model";
import { sleepNightLabel, sleepNightScore } from "./sleepNight";

const model = (date: string) =>
  ({ date, today: date, sleep: { label: "", status: "", tone: "sleep", night: { date: "2026-12-06", hours: 8.07 } } }) as unknown as DashboardViewModel;

describe("latest sleep night", () => {
  it("gives the hours and a dated label for an earlier night", () => {
    const m = model("2026-12-07");
    expect(sleepNightScore(m.sleep!, "ru").detail).toBe("8,1 ч");
    expect(sleepNightLabel("Сон", m, "ru")).toMatch(/^Сон · 6 дек/);
  });

  it("drops the date for today's night", () => {
    expect(sleepNightLabel("Sleep", model("2026-12-06"), "en")).toBe("Sleep");
  });
});
