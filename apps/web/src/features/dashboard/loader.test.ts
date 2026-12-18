import type { DashboardLoaders } from "./loader";
import { ClientApiError } from "../../api/client";
import { isTransientRefreshError } from "./aiPolling";
import { refreshedDashboard, loadDashboardResources } from "./loader";

const briefing = {
  date: "2026-08-02",
} as Awaited<ReturnType<DashboardLoaders["briefing"]>>;

function loaders(): DashboardLoaders {
  return {
    briefing: vi.fn<DashboardLoaders["briefing"]>().mockResolvedValue(briefing),
    todayInsights: vi.fn<DashboardLoaders["todayInsights"]>().mockResolvedValue({
      changes: [],
      date: "2026-08-02",
      decision_id: "fixture",
      domains: [],
      evidence: [],
      generation: { fresh_for_snapshot: true, narrative_mode: "disabled", state: "disabled" },
      has_more: false,
      primary: { answer_kind: "factual_context", evidence_ids: [], fallback: true, meaning: "", observation: "", state: "no_material_change", title: "Today" },
      snapshot_version: "fixture",
    }),
    readinessHistory: vi.fn<DashboardLoaders["readinessHistory"]>().mockResolvedValue({
      points: [],
    }),
    energyHistory: vi.fn<DashboardLoaders["energyHistory"]>().mockResolvedValue({
      granularity: "day",
      points: [],
    }),
    session: vi.fn<DashboardLoaders["session"]>().mockResolvedValue({ is_admin: false }),
  };
}

describe("dashboard resource loader", () => {
  it("loads rings and the story from the same capture", async () => {
    const api = loaders();
    const value = await api.todayInsights("en");
    const bundled = { ...briefing, date: value.date, energy_bank_current: 60 };
    vi.mocked(api.todayInsights).mockResolvedValue({ ...value, briefing: bundled });
    const result = await loadDashboardResources("en", undefined, api);
    expect(result.briefing).toBe(bundled);
    expect(api.briefing).not.toHaveBeenCalled();
    expect(api.todayInsights).toHaveBeenLastCalledWith("en", undefined, "catalog5");
  });
  it("keeps the primary briefing usable when optional resources fail", async () => {
    const api = loaders();
    vi.mocked(api.energyHistory).mockRejectedValue(new Error("history unavailable"));
    vi.mocked(api.session).mockRejectedValue(new Error("session unavailable"));

    const result = await loadDashboardResources("en", undefined, api);

    expect(result.briefing).toBe(briefing);
    expect(result.energyHistory).toBeUndefined();
    expect(result.session).toBeUndefined();
    expect(result.missing).toEqual(["energyHistory", "session"]);
  });

  it("rejects when the canonical health briefing cannot load", async () => {
    const api = loaders();
    vi.mocked(api.briefing).mockRejectedValue(new Error("briefing unavailable"));

    await expect(loadDashboardResources("en", undefined, api)).rejects.toThrow(
      "briefing unavailable",
    );
  });
});

it("keeps a coherent dashboard through temporary Today failures only on the same day", async () => {
  const api = loaders();
  const previous = await loadDashboardResources("en", undefined, api);
  vi.mocked(api.todayInsights).mockRejectedValue(new TypeError("offline"));
  const next = await loadDashboardResources("en", undefined, api);
  expect(refreshedDashboard(next, previous)).toEqual(previous);
  expect(refreshedDashboard({ ...next, missing: [] }, previous)).toEqual(previous);
  expect(refreshedDashboard(next)).toBe(next);
  expect(refreshedDashboard({ ...next, briefing: { ...briefing, today: "2026-08-03" } }, previous).todayInsights).toBeUndefined();
  vi.mocked(api.todayInsights).mockRejectedValue(new ClientApiError(403, "denied"));
  await expect(loadDashboardResources("en", undefined, api)).rejects.toMatchObject({ status: 403 });
});

it("preserves ready content only on transient failures", () => {
  expect(isTransientRefreshError(new TypeError("offline"))).toBe(true);
  expect(isTransientRefreshError(new ClientApiError(503, ""))).toBe(true);
  expect(isTransientRefreshError(new ClientApiError(401, ""))).toBe(false);
  expect(isTransientRefreshError(new ClientApiError(403, ""))).toBe(false);
});
