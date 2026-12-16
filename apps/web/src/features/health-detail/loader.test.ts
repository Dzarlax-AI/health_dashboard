import { describe, expect, it, vi } from "vitest";

import type {
  AIBriefingResponse,
  HealthBriefingResponse,
  MetricDataResponse,
  ReadinessHistoryResponse,
  SectionResponse,
  SessionResponse,
} from "../../api/client";
import { healthSectionConfigs } from "./config";
import { loadHealthDetailResources, type HealthDetailLoaders } from "./loader";

function loaders(section: SectionResponse): HealthDetailLoaders {
  return {
    briefing: vi.fn(async () => ({ date: "2026-08-06" }) as HealthBriefingResponse),
    section: vi.fn(async () => section),
    ai: vi.fn(async () => ({
      blocks: { RECOVERY: "Saved recovery insight" },
    }) as unknown as AIBriefingResponse),
    session: vi.fn(async () => ({ is_admin: true }) as SessionResponse),
    readiness: vi.fn(async () => ({ points: [] }) as ReadinessHistoryResponse),
    metric: vi.fn(async (metric, _from, _to, _signal, options) => ({
      metric,
      agg: options?.agg ?? "AVG",
      bucket: "day",
      points: metric === "step_count" ? [{ date: "2026-08-06", qty: 0 }] : [],
    }) as MetricDataResponse),
  };
}

describe("health detail resource loader", () => {
  it("preserves SUM aggregation for activity metrics", async () => {
    const testLoaders = loaders({
      key: "activity",
      title: "Activity",
      summary: "",
      details: [],
      explains: [],
      charts: [
        { metric: "step_count", agg: "SUM", label: "Steps", type: "bar" },
        { metric: "active_energy", agg: "SUM", label: "Energy", type: "bar" },
      ],
    });

    const result = await loadHealthDetailResources(healthSectionConfigs.activity, "en", undefined, testLoaders);

    expect(result.metrics.step_count.points).toEqual([{ date: "2026-08-06", qty: 0 }]);
    expect(testLoaders.metric).toHaveBeenCalledWith(
      "step_count",
      undefined,
      "2026-08-06",
      undefined,
      { agg: "SUM", bucket: "day" },
    );
    expect(testLoaders.metric).toHaveBeenCalledWith(
      "active_energy",
      undefined,
      "2026-08-06",
      undefined,
      { agg: "SUM", bucket: "day" },
    );
    expect(testLoaders.ai).not.toHaveBeenCalled();
  });

  it("loads recovery AI and readiness without blocking on a failed metric", async () => {
    const testLoaders = loaders({
      key: "recovery",
      title: "Recovery",
      summary: "",
      details: [],
      explains: [],
      charts: [
        { metric: "heart_rate_variability", agg: "AVG", label: "HRV" },
        { label: "Readiness", virtual: true },
      ],
    });
    testLoaders.metric = vi.fn(async () => {
      throw new Error("metric unavailable");
    });

    const result = await loadHealthDetailResources(
      healthSectionConfigs.recovery,
      "en",
      undefined,
      testLoaders,
    );

    expect(testLoaders.ai).toHaveBeenCalledWith("en", undefined);
    expect(testLoaders.readiness).toHaveBeenCalledWith(365, undefined);
    expect(result.ai?.blocks.RECOVERY).toBe("Saved recovery insight");
    expect(result.missing).toContain("heart_rate_variability");
  });

  it("shows chart points while optional session metadata is pending", async () => {
    const deps = loaders({ key: "activity", title: "Activity", summary: "", details: [], explains: [],
      charts: [{ metric: "step_count", agg: "SUM", label: "Steps" }] });
    let release!: (value: SessionResponse) => void;
    deps.session = () => new Promise((resolve) => { release = resolve; });
    const chartsReady = vi.fn(() => release({ is_admin: true }));
    const result = await loadHealthDetailResources(healthSectionConfigs.activity, "en", undefined, deps, chartsReady);
    expect(chartsReady).toHaveBeenCalledWith(expect.objectContaining({ metrics: {
      step_count: expect.objectContaining({ points: [{ date: "2026-08-06", qty: 0 }] }),
    } }));
    expect(result.session?.is_admin).toBe(true);
  });

  it("rejects an aborted load instead of publishing partial resources", async () => {
    const controller = new AbortController();
    const testLoaders = loaders({
      key: "cardio",
      title: "Cardio",
      summary: "",
      details: [],
      explains: [],
      charts: [{ metric: "vo2_max", agg: "AVG", label: "VO2" }],
    });
    testLoaders.metric = vi.fn(async () => {
      controller.abort(new DOMException("Superseded", "AbortError"));
      return { metric: "vo2_max", agg: "AVG", bucket: "day", points: [] };
    });

    await expect(
      loadHealthDetailResources(
        healthSectionConfigs.cardio,
        "en",
        controller.signal,
        testLoaders,
      ),
    ).rejects.toMatchObject({ name: "AbortError" });
  });

  it("uses a local-calendar 90-day fallback when metric ranges are unavailable", async () => {
    const testLoaders = loaders({
      key: "activity",
      title: "Activity",
      summary: "",
      details: [],
      explains: [],
      charts: [],
    });
    testLoaders.briefing = vi.fn(async () => ({
      date: "2026-01-01",
    }) as HealthBriefingResponse);

    const result = await loadHealthDetailResources(
      healthSectionConfigs.activity,
      "en",
      undefined,
      testLoaders,
    );

    expect(result.from).toBe("2025-10-04");
    expect(result.to).toBe("2026-01-01");
  });
});

it("isolates malformed history from the other metrics", async () => {
  const testLoaders = loaders({key:"activity", title:"Activity", summary:"", details:[], explains:[],
    charts:[{metric:"active_energy", label:"Energy", type:"bar"}, {metric:"step_count", label:"Steps", type:"bar"}],
  });
  vi.mocked(testLoaders.metric).mockResolvedValueOnce({points:"bad data"} as unknown as MetricDataResponse);
  const result = await loadHealthDetailResources(healthSectionConfigs.activity, "en", undefined, testLoaders);
  expect(result.metrics.active_energy).toBeUndefined();
  expect(result.metrics.step_count?.points).toEqual([{date:"2026-08-06",qty:0}]);
});
