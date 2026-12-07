import { describe, expect, it } from "vitest";
import { datedDay, formatDay, isEarlier, withDay } from "./dated";

describe("dated latest value", () => {
  it("formats a server day without time-zone drift", () => {
    expect(formatDay("2026-12-06", "ru")).toMatch(/^6 дек/);
    expect(formatDay("2026-12-06", "en")).toMatch(/Dec/);
    expect(formatDay("nope", "en")).toBe("");
    expect(formatDay(undefined, "en")).toBe("");
  });

  it("prints a day only for an earlier value", () => {
    expect(isEarlier("2026-12-06", "2026-12-07")).toBe(true);
    expect(isEarlier("2026-12-07", "2026-12-07")).toBe(false);
    expect(isEarlier(undefined, "2026-12-07")).toBe(false);
    expect(datedDay("2026-12-07", "2026-12-07", "ru")).toBe("");
  });

  it("composes 'value · day'", () => {
    expect(withDay("8,1 ч", "2026-12-06", "2026-12-07", "ru")).toMatch(/^8,1 ч · 6 дек/);
    expect(withDay("8,1 ч", "2026-12-07", "2026-12-07", "ru")).toBe("8,1 ч");
    expect(withDay("8,1 ч", undefined, "2026-12-07", "ru")).toBe("8,1 ч");
  });
});
