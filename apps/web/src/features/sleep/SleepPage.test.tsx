import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { sleepFixtureResources } from "./fixtures";
import { SleepReady } from "./SleepPage";
import { translate } from "../../i18n";

describe("SleepPage history periods", () => {
  it("shows transparent balance accounting and the editable manual goal", () => {
    render(<SleepReady resources={sleepFixtureResources("en")} locale="en" />);

    expect(screen.getByRole("heading", { name: "Sleep-duration balance" })).toBeInTheDocument();
    expect(screen.getByText("Your selected goal: 8 h")).toBeInTheDocument();
    expect(screen.getByText(/Calculated through:/)).toBeInTheDocument();
    expect(screen.getByRole("spinbutton", { name: "Hours per sleep period" })).toHaveValue(8);
    expect(screen.getByLabelText("Effective from")).toHaveValue("2026-08-05");
  });

  it("shows the complete fixture history when All is selected", () => {
    const { container } = render(
      <SleepReady resources={sleepFixtureResources("en")} locale="en" />,
    );

    expect(container.querySelectorAll(".sleep-history__night")).toHaveLength(30);
    expect(container.querySelector(".sleep-history__night.is-selected")).toHaveAttribute("aria-pressed", "true");

    fireEvent.click(screen.getByRole("button", { name: "All" }));

    expect(container.querySelectorAll(".sleep-history__night")).toHaveLength(90);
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
