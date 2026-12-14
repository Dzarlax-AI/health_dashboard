import type { AIBriefingResponse, TodayInsightsResponse } from "../../api/client";
import {
  isTodayInsightsGenerationPending,
  maxAIPollAttempts,
  shouldPollAI,
  shouldPollTodayInsights,
  todayInsightsPollDelayMs,
} from "./aiPolling";

function briefing(
  overrides: Partial<AIBriefingResponse> = {},
): AIBriefingResponse {
  return {
    blocks: {},
    date: "2026-08-02",
    disabled: false,
    fresh_for_decision: false,
    generating: false,
    insight: "",
    lang: "en",
    recommendation: "",
    recovery: "",
    sections: [],
    sleep: "",
    summary: "",
    yesterday: "",
    ...overrides,
  };
}

describe("AI polling policy", () => {
  it("polls a cold cache even before generation is reported", () => {
    expect(shouldPollAI(briefing(), 0)).toBe(true);
  });

  it("polls while generation is active", () => {
    expect(shouldPollAI(briefing({ generating: true, insight: "cached" }), 0)).toBe(true);
  });

  it("stops for a populated or disabled cache", () => {
    expect(shouldPollAI(briefing({ insight: "Ready" }), 0)).toBe(false);
    expect(shouldPollAI(briefing({ disabled: true }), 0)).toBe(false);
  });

  it("keeps a retained response polling slowly after the initial budget", () => {
    expect(shouldPollAI(briefing({ previous: { text: "Old insight", source_date: "2026-08-01" } }), maxAIPollAttempts)).toBe(true);
  });

  it("caps cold-cache polling attempts", () => {
    expect(shouldPollAI(briefing(), maxAIPollAttempts)).toBe(false);
  });
});

function todayInsights(
  state: TodayInsightsResponse["generation"]["state"],
  freshForSnapshot = true,
): TodayInsightsResponse {
  return {
    changes: [],
    date: "2026-08-02",
    decision_id: "fixture",
    domains: [],
    evidence: [],
    generation: { fresh_for_snapshot: freshForSnapshot, narrative_mode: "disabled", state },
    has_more: false,
    primary: { answer_kind: "factual_context", evidence_ids: [], fallback: true, meaning: "", observation: "", state: "insight", title: "Today" },
    snapshot_version: "fixture",
  };
}

describe("Today Insights polling policy", () => {
  it("polls only while the factual snapshot needs a provider acknowledgement", () => {
    expect(shouldPollTodayInsights(todayInsights("cold"), 0)).toBe(true);
    expect(shouldPollTodayInsights(todayInsights("generating"), 0)).toBe(true);
    expect(shouldPollTodayInsights(todayInsights("ready", false), 0)).toBe(true);
  });

  it("keeps revalidating a disabled narrative so a rollout becomes visible", () => {
    expect(shouldPollTodayInsights(todayInsights("disabled"), 0)).toBe(true);
    expect(todayInsightsPollDelayMs(todayInsights("disabled"), 0)).toBe(60_000);
    expect(shouldPollTodayInsights(todayInsights("disabled"), maxAIPollAttempts)).toBe(true);
    expect(isTodayInsightsGenerationPending(todayInsights("disabled"))).toBe(false);
  });

  it("spends the bounded retry budget only on provider generation states", () => {
    expect(isTodayInsightsGenerationPending(todayInsights("cold"))).toBe(true);
    expect(isTodayInsightsGenerationPending(todayInsights("generating"))).toBe(true);
    expect(isTodayInsightsGenerationPending(todayInsights("failed"))).toBe(true);
    expect(isTodayInsightsGenerationPending(todayInsights("ready"))).toBe(false);
  });

  it("stops for ready and unavailable, but rechecks capped active states slowly", () => {
    expect(shouldPollTodayInsights(todayInsights("ready"), 0)).toBe(false);
    expect(shouldPollTodayInsights(undefined, 0)).toBe(false);
    expect(shouldPollTodayInsights(todayInsights("cold"), maxAIPollAttempts)).toBe(true);
    expect(todayInsightsPollDelayMs(todayInsights("cold"), maxAIPollAttempts)).toBe(300_000);
  });

  it("waits for the server backoff before retrying a failed acknowledgement", () => {
    const failed = todayInsights("failed");
    failed.generation.retry_after_seconds = 300;

    expect(shouldPollTodayInsights(failed, 0)).toBe(true);
    expect(todayInsightsPollDelayMs(failed, 0)).toBe(300_000);
  });
});

it("rechecks visible preview stories after a workout even after the retry budget", () => {
  const response = todayInsights("ready");
  response.generation.narrative_mode = "preview";
  expect(todayInsightsPollDelayMs(response, 20)).toBe(120_000);
});
