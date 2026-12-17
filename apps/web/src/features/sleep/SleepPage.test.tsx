import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { sleepFixtureResources } from "./fixtures";
import { SleepComparisonCard } from "./SleepComparisonCard";
import { buildSleepDays } from "./model";
import { SleepReady } from "./SleepPage";
import { translate } from "../../i18n";

describe("SleepPage history periods", () => {
  it("shows transparent balance accounting and the editable manual goal", () => {
    render(<SleepReady resources={sleepFixtureResources("en")} locale="en" />);

    expect(screen.getByRole("heading", { name: "Sleep-duration balance" })).toBeInTheDocument();
    expect(screen.getByText(/goal 8 h/)).toBeInTheDocument();
    expect(screen.queryByText(/Calculated through:/)).not.toBeInTheDocument();
    expect(screen.getByText("Change goal").closest("details")).not.toHaveAttribute("open");
    expect(screen.getByRole("spinbutton", { name: "Hours per sleep period" })).toHaveValue(8);
    expect(screen.getByLabelText("Effective from")).toHaveValue("2026-08-05");
  });

  it("shows partial coverage and the default goal when no manual goal is set", () => {
    const resources = sleepFixtureResources("en");
    resources.goal = { goal: null };
    resources.balance = {
      ...resources.balance!, state: "partial", confidence: "low", balance_hours: -2.5,
      goal_source: "default", measured_periods: 9, required_periods: 14,
    };
    render(<SleepReady resources={resources} locale="en" />);

    expect(screen.getByText(/based on 9 of 14 nights · default goal 7 h/)).toBeInTheDocument();
    expect(screen.getByText(/missing nights add nothing/)).toBeInTheDocument();
  });

  it("formats the Russian coverage line and omits it for older responses", () => {
    const resources = sleepFixtureResources("ru");
    resources.balance = { ...resources.balance!, measured_periods: 8, required_periods: 14 };
    const { unmount } = render(<SleepReady resources={resources} locale="ru" />);
    expect(screen.getByText(/^по 8 ночам из 14/)).toBeInTheDocument();
    unmount();
    resources.balance = { ...resources.balance!, measured_periods: undefined, required_periods: undefined };
    render(<SleepReady resources={resources} locale="ru" />);
    expect(screen.queryByText(/ночам из/)).not.toBeInTheDocument();
  });

  it("shows the complete fixture history when All is selected", async () => {
    const { container } = render(
      <SleepReady resources={sleepFixtureResources("en")} locale="en" />,
    );

    expect(container.querySelectorAll(".sleep-history__night")).toHaveLength(30);
    expect(container.querySelector(".sleep-history__night.is-selected")).toHaveAttribute("aria-pressed", "true");

    fireEvent.click(screen.getByRole("button", { name: "All" }));

    // Long ranges draw lines instead of stacked columns.
    expect(container.querySelectorAll(".sleep-history__night")).toHaveLength(0);
    expect(await screen.findByRole("img", { name: translate("en", "sleepRange") })).toBeInTheDocument();
    expect(screen.queryByText(translate("en", "sleepHistoryWeekly"))).not.toBeInTheDocument();
  });

  it("labels a 30-night history sparsely, newest night included", () => {
    const { container } = render(<SleepReady resources={sleepFixtureResources("en")} locale="en" />);
    const labels = [...container.querySelectorAll(".sleep-history__label")].map((label) => label.textContent);
    expect(container.querySelector(".sleep-history--compact")).not.toBeNull();
    expect(labels.filter(Boolean).length).toBeLessThanOrEqual(8);
    expect(labels[labels.length - 1]).not.toBe("");
  });

  it.each(["en", "ru", "sr"] as const)("keeps the Server Insight visible and explains an absent AI Insight for partial sleep data in %s", (locale) => {
    const resources = sleepFixtureResources(locale, "partial");
    render(<SleepReady resources={resources} locale={locale} />);

    expect(screen.getByText(translate(locale, "serverInsight"))).toBeVisible();
    expect(screen.getByText(translate(locale, "sleepAIInsightUnavailablePartial"))).toBeVisible();
    expect(screen.queryByText(translate(locale, "aiInsight"))).not.toBeInTheDocument();
  });
});

describe("SleepPage explanation entry point", () => {
  const withKey = (explanationKey?: string) => {
    const resources = sleepFixtureResources("en");
    return {
      ...resources,
      briefing: {
        ...resources.briefing,
        sleep_quality: { ...(resources.briefing.sleep_quality ?? { confidence: "final", duration_pct: 80, score_pct: 80 }), score_pct: 80, explanation_key: explanationKey },
      },
    };
  };

  it("shows the Why panel when sleep_quality announces a key", () => {
    render(<SleepReady resources={withKey("sleep_score")} locale="en" />);
    expect(screen.getByRole("button", { name: /Why this score/ })).toBeInTheDocument();
  });

  it("hides the Why panel without a key", () => {
    render(<SleepReady resources={withKey(undefined)} locale="en" />);
    expect(screen.queryByRole("button", { name: /Why this score/ })).not.toBeInTheDocument();
  });
});

describe("SleepPage latest night", () => {
  it("shows the newest night with its day when the briefing-date night is missing", () => {
    const resources = sleepFixtureResources("ru");
    const newest = buildSleepDays(resources)[0];
    const next = new Date(`${newest?.date ?? "2026-08-05"}T12:00:00Z`);
    next.setUTCDate(next.getUTCDate() + 2);
    const today = next.toISOString().slice(0, 10);
    const { container } = render(
      <SleepReady
        resources={{ ...resources, briefing: { ...resources.briefing, date: today, today, sleep_quality: undefined } }}
        locale="ru"
      />,
    );
    const metrics = container.querySelector(".sleep-key-metrics")!;
    expect(metrics.textContent).not.toMatch(/^—/);
    expect(metrics.querySelector("article span")?.textContent).toMatch(/·/);
  });
});

describe("SleepComparisonCard no_night", () => {
  it("shows the latest night's duration with its day", () => {
    const original = sleepFixtureResources("ru").comparison!;
    render(
      <SleepComparisonCard
        value={{ ...original, status: "no_night", duration_minutes: null, wake_date: "2026-12-07" }}
        locale="ru"
        today="2026-12-07"
        latestNight={{ date: "2026-12-06", minutes: 486 }}
      />,
    );
    expect(screen.getByText(/Записано 8 ч 6 мин · 6 дек/)).toBeInTheDocument();
  });
});
