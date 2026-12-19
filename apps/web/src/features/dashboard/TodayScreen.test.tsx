import { render, screen, within } from "@testing-library/react";

import type { TodayInsightsResponse } from "../../api/client";
import { TodayInsights } from "./TodayInsights";
import { TodayScreen } from "./TodayScreen";
import { todayInsightsScreen, todayInsightsV2 } from "./fixtures";
import { buildDashboardViewModel, hasTodayVerdict } from "./model";
import { fixtureResources } from "./fixtures";

function setup(mutate?: (value: TodayInsightsResponse) => void, locale: "en" | "ru" | "sr" = "en") {
  const insights = todayInsightsV2(locale)!;
  mutate?.(insights);
  const resources = fixtureResources(locale, "normal");
  const model = buildDashboardViewModel(resources.briefing, [], insights);
  return render(<TodayScreen locale={locale} model={model} todayInsights={insights} />);
}

describe("TodayScreen", () => {
  it("shows the whole conclusion once, with its advice in sight, and the norm card", () => {
    const insights = todayInsightsScreen("en")!;
    const model = buildDashboardViewModel(fixtureResources("en", "normal").briefing, [], insights);
    render(<TodayScreen locale="en" model={model} todayInsights={insights} />);
    expect(screen.getByRole("heading", { level: 1, name: "🍃 Take it easier today" })).toBeVisible();
    expect(screen.getAllByText(/You slept less than usual/)).toHaveLength(1);
    expect(screen.getByText("Leave a hard workout for another day.")).toBeVisible();
    expect(document.querySelector(".day-story-detail, .today-verdict__action, .today-evening")).toBeNull();
    expect(screen.getByRole("heading", { name: "📈 Your usual day has grown" })).toBeVisible();
    expect(screen.getByText("About 8,000 steps a day before, about 10,600 now")).toBeVisible();
  });
  it.each(["\n", "\n\n", "\r\n\r\n  "])("shows one reviewed heading with separator %j", separator => {
    const text = "🌇 Morning walk" + separator + "You moved most this morning. More than half remains.";
    setup(value => {
      value.generation = { narrative_mode: "preview", state: "ready", fresh_for_snapshot: true,
        slots: [{ key: "overall", state: "ready", fresh_for_snapshot: true }] };
      value.ai_insight = { text, stance: "", fact_ids: ["energy"], evidence_ids: [] };
      value.day_story = { title: "Energy now — 58 out of 100", text, ai: true };
    });
    expect(screen.getByRole("heading", { name: "🌇 Morning walk" })).toBeVisible();
    expect(screen.queryByText(/58 out of/)).toBeNull();
    expect(document.querySelector(".day-story-detail")).toBeNull();
    expect(screen.getByText(/You moved most/)).toBeVisible();
  });
  it("uses the reviewed story once and links to the exact session", () => {
    const id = "a".repeat(64);
    const text = "Tennis today. A second sentence.";
    setup(value => {
      value.generation = {
        narrative_mode: "preview", state: "ready", fresh_for_snapshot: true,
        slots: [{ key: "overall", state: "ready", fresh_for_snapshot: true }],
      };
      value.ai_insight = { text, stance: "", fact_ids: ["recent_workout"], evidence_ids: [] };
      value.day_story = { title: "Afternoon recap", text, ai: true,
        workout: { id, date: value.date, label: "See tennis" } };
    });
    expect(screen.getByRole("heading", { name: "Afternoon recap" })).toBeVisible();
    expect(screen.getAllByText(/Tennis today/)).toHaveLength(1);
    expect(screen.getByRole("link", { name: /See tennis/ })).toHaveAttribute("href", "/activity?lang=en#workout-" + id);
  });
  it.each([true, false])("only shows a current reviewed preview (fresh=%s)", (fresh) => {
    setup((value) => {
      value.generation = {
        narrative_mode: "preview", state: "ready", fresh_for_snapshot: true,
        slots: [{ key: "overall", state: "ready", fresh_for_snapshot: fresh }],
      };
      value.ai_insight = { text: "Tennis yesterday. A second sentence.", stance: "", fact_ids: ["recent_workout"], evidence_ids: [] };
    });
    expect(Boolean(screen.queryByText("Tennis yesterday."))).toBe(fresh);
    if (fresh) {
      const detail = screen.getByText("A second sentence.").closest("details")!;
      expect(detail.open).toBe(false);
      detail.querySelector("summary")!.click();
      expect(detail.open).toBe(true);
    }
  });

  it("renders the verdict with title, reason, one action and the assessed caption", () => {
    setup();
    expect(screen.getByRole("heading", { level: 1, name: "Take it easier today" })).toBeInTheDocument();
    expect(screen.getByText("Resting heart rate is up and the night was shorter.")).toBeInTheDocument();
    expect(screen.getByText("Choose an easy activity and go to bed half an hour earlier.")).toBeInTheDocument();
    expect(screen.getByText("Morning assessment · 08:10")).toBeInTheDocument();
    expect(document.querySelector('[data-verdict-state="ready"]')).toBeInTheDocument();
  });

  it.each([
    ["waiting_sleep", "Waiting for sleep data"],
    ["stale_watch", "No recent resting heart rate or HRV data"],
    ["no_measurements", "No measurements yet"],
    ["updating", "Updating"],
  ] as const)("shows %s as a calm status, not an error", (state, label) => {
    setup((value) => {
      value.verdict = { state, day_part: "morning", title: "Waiting for the watch", reason: "No fresh data yet." };
    });
    expect(screen.getByText(label)).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 1, name: "Waiting for the watch" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(document.querySelector(".status-badge--danger, .status-badge--warn")).not.toBeInTheDocument();
  });

  it("shows the night as a calm moon verdict without a badge or action", () => {
    setup((value) => {
      value.verdict = { state: "night", day_part: "evening", title: "🌙 Time to sleep", reason: "Good sleep is the base of tomorrow." };
    });
    expect(screen.getByRole("heading", { level: 1, name: "🌙 Time to sleep" })).toBeInTheDocument();
    expect(document.querySelector(".today-verdict__moon")).toBeInTheDocument();
    expect(document.querySelector(".today-verdict .status-badge")).not.toBeInTheDocument();
    expect(document.querySelector(".today-verdict__action")).not.toBeInTheDocument();
  });

  it("shows a preliminary verdict with a neutral badge and its action", () => {
    setup((value) => {
      value.verdict = {
        state: "preliminary", day_part: "morning", title: "A steady day today", badge: "Preliminary",
        reason: "Sleep data has not arrived yet.", action: { id: "moderate_activity", text: "Keep a steady pace." },
      };
    });
    expect(screen.getByText("Preliminary")).toBeInTheDocument();
    expect(screen.getByText("Keep a steady pace.")).toBeInTheDocument();
    expect(document.querySelector(".status-badge--danger, .status-badge--warn")).not.toBeInTheDocument();
  });

  it("falls back to the local badge for preliminary", () => {
    setup((value) => {
      value.verdict = { state: "preliminary", day_part: "morning", title: "A steady day today" };
    }, "ru");
    expect(screen.getByText("Предварительно")).toBeInTheDocument();
  });

  it("does not crash on a state it does not know", () => {
    setup((value) => {
      value.verdict = { state: "something_new" as never, day_part: "morning", title: "Server title" };
    });
    expect(screen.getByRole("heading", { level: 1, name: "Server title" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("renders the three rings with the new captions and the morning energy level", () => {
    setup();
    expect(screen.getByText("Energy now")).toBeInTheDocument();
    expect(screen.getByText("Recovery this morning")).toBeInTheDocument();
    expect(screen.getByText("Sleep last night")).toBeInTheDocument();
    expect(document.querySelectorAll("[data-score-gauge]")).toHaveLength(3);
  });

  it("renders findings as a fact and the personal norm and links to the destination", () => {
    setup();
    const heading = screen.getByRole("heading", { name: "What to look at" });
    const section = heading.closest("section") as HTMLElement;
    expect(within(section).getByText("2 h 40 min less sleep than usual over 3 nights")).toBeInTheDocument();
    expect(within(section).getByText("Usual: 7 h 30 min a night")).toBeInTheDocument();
    expect(within(section).getByRole("link")).toHaveAttribute("href", "/sleep?lang=en");
  });

  it("renders chronic lines under the finding cards, both present", () => {
    setup((value) => {
      value.lines = [{ ...(value.findings ?? [])[0], key: "hrv_low_chronic", kind: "multiday", text: "HRV below usual for 9 days", detail: undefined }];
    });
    const section = screen.getByRole("heading", { name: "What to look at" }).closest("section") as HTMLElement;
    expect(within(section).getByText("2 h 40 min less sleep than usual over 3 nights")).toBeInTheDocument();
    expect(within(section).getByText("HRV below usual for 9 days")).toBeInTheDocument();
  });

  it("omits the findings block when the server sends none and reads lines when findings are absent", () => {
    const view = setup((value) => {
      value.findings = undefined;
      value.lines = undefined;
    });
    expect(screen.queryByRole("heading", { name: "What to look at" })).not.toBeInTheDocument();
    view.unmount();
    setup((value) => {
      value.lines = value.findings;
      value.findings = undefined;
    });
    expect(screen.getByRole("heading", { name: "What to look at" })).toBeInTheDocument();
  });

  it("renders six monitor tiles with value, range bar and status; only adverse ones are marked", () => {
    setup();
    const tiles = document.querySelectorAll("[data-monitor-key]");
    expect(tiles).toHaveLength(6);
    expect(document.querySelectorAll(".monitor-tile__bar[role='img']")).toHaveLength(6);
    const rhr = document.querySelector('[data-monitor-key="resting_hr"]') as HTMLElement;
    expect(within(rhr).getByText("64 bpm")).toBeInTheDocument();
    expect(within(rhr).getByText("above usual")).toBeInTheDocument();
    expect(rhr).toHaveAttribute("data-adverse", "true");
    expect(document.querySelector('[data-monitor-key="spo2"]')).not.toHaveAttribute("data-adverse");
  });

  it("marks a favourable deviation green and keeps partial and usual tiles neutral", () => {
    setup((value) => {
      const tiles = value.monitor ?? [];
      // HRV above usual is the good direction; the server says favorable.
      tiles[1] = { ...tiles[1], state: "above", state_label: "above usual", adverse: undefined, favorable: true };
      // Today's resting heart rate is still being refined: the number without a verdict.
      tiles[0] = {
        ...tiles[0],
        value: 57,
        value_text: "57 bpm",
        state: "partial",
        state_label: "partial day so far",
        adverse: undefined,
        favorable: undefined,
      };
    });
    const hrv = document.querySelector('[data-monitor-key="hrv"]') as HTMLElement;
    expect(hrv).toHaveAttribute("data-favorable", "true");
    expect(hrv).not.toHaveAttribute("data-adverse");
    const rhr = document.querySelector('[data-monitor-key="resting_hr"]') as HTMLElement;
    expect(rhr).toHaveAttribute("data-state", "partial");
    expect(within(rhr).getByText("57 bpm")).toBeInTheDocument();
    expect(within(rhr).getByText("partial day so far")).toBeInTheDocument();
    expect(rhr).not.toHaveAttribute("data-favorable");
    expect(rhr).not.toHaveAttribute("data-adverse");
    expect(document.querySelector('[data-monitor-key="spo2"]')).not.toHaveAttribute("data-favorable");
  });

  it("shows the note of a tile next to its usual range", () => {
    setup();
    const spo2 = document.querySelector('[data-monitor-key="spo2"]') as HTMLElement;
    expect(within(spo2).getByText(/95.*98.* · overnight · awake 96 % at 14:20$/)).toBeInTheDocument();
    expect(within(spo2).getByRole("button", { name: /awake 96 % at 14:20/ })).toBeInTheDocument();
  });

  it("keeps the monitor visible with no tiles", () => {
    setup((value) => {
      value.monitor = undefined;
    });
    expect(screen.getByRole("heading", { name: "Health monitor" })).toBeInTheDocument();
    expect(screen.getByText("Today’s measurements will appear here as they arrive.")).toBeInTheDocument();
  });

  it("shows the evening line only when present", () => {
    const view = setup((value) => {
      value.evening = undefined;
    });
    expect(screen.queryByTestId("today-evening")).not.toBeInTheDocument();
    view.unmount();
    setup();
    const evening = screen.getByTestId("today-evening");
    expect(evening).toHaveTextContent("To wake at 7:30, aim to fall asleep by 23:15.");
    // The rings and the verdict share the meadow block; the evening line follows it.
    const top = document.querySelector(".today-top") as HTMLElement;
    const verdict = document.querySelector(".today-verdict-wrap") as HTMLElement;
    const rings = document.querySelector(".today-rings") as HTMLElement;
    expect(rings.parentElement).toBe(top);
    expect(rings.nextElementSibling).toBe(verdict);
    expect(top.nextElementSibling).toBe(evening);
    const findings = screen.getByRole("heading", { name: "What to look at" }).closest("section");
    expect(evening.nextElementSibling).toBe(findings);
  });

  it("uses a compact ? for explanations and keeps the sleep ring free of status and duration text", () => {
    setup();
    expect(screen.queryByText("Why this score")).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Why this score" }).length).toBeGreaterThanOrEqual(7);
    const sleepRing = screen.getByText("Sleep last night").closest("figure") as HTMLElement;
    expect(within(sleepRing).queryByText(/\bh\b/)).not.toBeInTheDocument();
    expect(within(sleepRing).queryByText("Updated")).not.toBeInTheDocument();
  });

  it("does not show the removed legacy blocks", () => {
    setup();
    expect(screen.queryByText("Server insight")).not.toBeInTheDocument();
    expect(screen.queryByText("AI insight")).not.toBeInTheDocument();
  });

  it("localises the new captions in Russian", () => {
    setup(undefined, "ru");
    expect(screen.getByText("Энергия сейчас")).toBeInTheDocument();
    expect(screen.getByText("Монитор здоровья")).toBeInTheDocument();
    expect(screen.getByText("На что обратить внимание")).toBeInTheDocument();
  });
});

describe("hasTodayVerdict and fallback", () => {
  it("is false without a verdict, so the current Today view stays", () => {
    const legacy = fixtureResources("en", "normal").todayInsights;
    expect(hasTodayVerdict(legacy)).toBe(false);
    expect(hasTodayVerdict(undefined)).toBe(false);
    expect(hasTodayVerdict(todayInsightsV2("en"))).toBe(true);
    render(<TodayInsights locale="en" todayInsights={legacy} />);
    expect(screen.getByRole("link", { name: /Sleep/ })).toHaveAttribute("href", "/sleep?lang=en");
  });

  it("keeps the briefing freshness badge next to the rings", () => {
    const insights = todayInsightsV2("en")!;
    const resources = fixtureResources("en", "normal");
    const model = { ...buildDashboardViewModel(resources.briefing, [], insights), state: "stale" as const };
    render(<TodayScreen locale="en" model={model} todayInsights={insights} />);
    expect(screen.getByText("Last known data")).toBeInTheDocument();
  });

  it("keeps recovery and energy rings with the latest value and its date when today's is missing", () => {
    const insights = todayInsightsV2("ru")!;
    const resources = fixtureResources("ru", "normal");
    const briefing = {
      ...resources.briefing,
      date: "2026-12-07",
      today: "2026-12-07",
      readiness_serving: { status: "missing", confidence: "low" },
      readiness_latest: { date: "2026-12-05", value: 71 },
      energy_bank: undefined,
      energy_latest: { date: "2026-12-06", value: 44 },
    } as typeof resources.briefing;
    const model = buildDashboardViewModel(briefing, [], insights);
    render(<TodayScreen locale="ru" model={model} todayInsights={insights} />);
    expect(screen.getByText(/· 5 дек/)).toBeInTheDocument();
    expect(screen.getByText(/· 6 дек/)).toBeInTheDocument();
    expect(document.querySelector('[data-score="71"]')).toBeInTheDocument();
    expect(document.querySelector('[data-score="44"]')).toBeInTheDocument();
  });
});

describe("server-composed Today", () => {
  function setupServer(mutate?: (value: TodayInsightsResponse) => void) {
    const insights = todayInsightsScreen("en")!;
    mutate?.(insights);
    const model = buildDashboardViewModel(fixtureResources("en", "normal").briefing, [], insights);
    return render(<TodayScreen locale="en" model={model} todayInsights={insights} />);
  }

  it("draws the server's three rings and shows a load above 100 as it is", () => {
    setupServer();
    expect(document.querySelectorAll("[data-score-gauge]")).toHaveLength(3);
    expect(screen.getByRole("figure", { name: "Sleep quality, 82, of 100" })).toBeInTheDocument();
    const load = document.querySelector('[data-ring="activity"]') as HTMLElement;
    expect(within(load).getByText("146%")).toBeInTheDocument();
    expect(within(load).getByText("more than usual")).toBeInTheDocument();
    expect(within(load).getByRole("figure", { name: "Load today, 146%, more than usual" })).toBeInTheDocument();
    expect(within(load).getByRole("link")).toHaveAttribute("href", "/energy?lang=en");
  });

  it("shows a dash and an empty arc for a missing load, never 0", () => {
    setupServer((value) => {
      const load = value.screen!.hero!.ring_row!.items![1];
      load.value_text = "—";
      delete load.fraction;
    });
    const load = document.querySelector('[data-ring="activity"]') as HTMLElement;
    expect(within(load).getByText("—")).toBeInTheDocument();
    expect(load.querySelector("[data-score]")).toBeNull();
    expect(within(load).queryByText(/^0/)).toBeNull();
  });

  it("shows the stress pill only when the server sends it", () => {
    const { unmount } = setupServer();
    expect(screen.getByRole("link", { name: /Daytime stress/ })).toHaveTextContent("Above usual");
    unmount();
    setupServer((value) => { value.screen!.blocks = value.screen!.blocks.filter((item) => item.id !== "today.stress"); });
    expect(screen.queryByText("Daytime stress")).toBeNull();
  });

  it("shows the night with links, the recovery breakdown and dates of older values", () => {
    setupServer();
    const night = screen.getByRole("heading", { name: "Night" }).closest("section") as HTMLElement;
    expect(within(night).getByText("preliminary")).toBeInTheDocument();
    expect(within(night).getByRole("link", { name: /Sleep/ })).toHaveAttribute("href", "/sleep?lang=en");
    expect(within(night).getByRole("link", { name: /^Recovery/ })).toHaveAttribute("href", "/recovery?lang=en");
    expect(within(night).getByText("To recovery: +5,2")).toBeInTheDocument();
    expect(within(night).getByText("Jul 30")).toBeInTheDocument();
  });

  it("keeps the briefing rings while the server sends no screen", () => {
    setupServer((value) => { delete value.screen; });
    expect(document.querySelectorAll("[data-score-gauge]")).toHaveLength(3);
  });
});
