import { fireEvent, render, screen } from "@testing-library/react";

import { ClientApiError } from "./api/client";
import { App } from "./App";
import { sessionRecoveryStorageKey } from "./auth/sessionRecovery";
import { fixtureResources } from "./features/dashboard/fixtures";
import { loadDashboardResources } from "./features/dashboard/loader";

vi.mock("./features/dashboard/loader", async (importOriginal) => {
  const actual =
    await importOriginal<typeof import("./features/dashboard/loader")>();
  return {
    ...actual,
    loadDashboardResources: vi.fn(),
  };
});

const mockedLoadDashboardResources = vi.mocked(loadDashboardResources);

function renderFixture(fixture: string, locale = "en") {
  vi.stubEnv("VITE_ENABLE_FIXTURES", "true");
  window.history.replaceState({}, "", `/?lang=${locale}&fixture=${fixture}`);
  return render(<App />);
}

describe("foundation fixtures", () => {
  afterEach(() => {
    mockedLoadDashboardResources.mockReset();
    window.sessionStorage.clear();
    window.history.replaceState({}, "", "/");
    document.documentElement.lang = "en";
    vi.unstubAllEnvs();
  });

  it.each(["normal", "partial", "stale"])(
    "renders a useful %s readiness state",
    (fixture) => {
      renderFixture(fixture, "ru");
      expect(document.querySelector("[data-readiness-ring]")).toBeInTheDocument();
      if (fixture === "stale") {
        expect(document.querySelector("[data-readiness-ring]")).not.toHaveAttribute("data-score");
      }
      const state = fixture === "normal" ? "ready" : fixture;
      expect(document.querySelector(`[data-resource-state="${state}"]`)).toBeInTheDocument();
    },
  );

  it.each(["loading", "unavailable", "error"])(
    "does not fabricate a gauge for %s",
    (fixture) => {
      renderFixture(fixture);
      expect(document.querySelector("[data-readiness-ring]")).not.toBeInTheDocument();
      expect(document.querySelector(`[data-resource-state="${fixture}"]`)).toBeInTheDocument();
      expect(screen.getByRole("heading", { level: 1 })).toBeInTheDocument();
    },
  );

  it("opens the displayed sleep calculation locally", () => {
    const fetch = vi.spyOn(globalThis, "fetch");
    try {
      renderFixture("normal", "ru");
      expect(screen.getByText("На 50 мин меньше обычного")).toBeVisible();
      const why = screen.getByText("Почему?");
      expect(why.closest("details")).not.toHaveAttribute("open");
      fireEvent.click(why);
      expect(why.closest("details")).toHaveAttribute("open");
      // The usual duration now sits in the summary line next to the recorded one.
      expect(screen.getByText(/обычно 7 ч 20 мин/)).toBeVisible();
      expect(screen.getByText(/Сопоставимых ночей.*18/)).toBeVisible();
      expect(screen.getByText(/с вашим средним за предыдущие 30 дней/)).toBeVisible();
      expect(screen.getByText(/При синхронизации могут добавиться/)).toBeVisible();
      expect(screen.queryByText("sleep_duration_reference_v1")).not.toBeInTheDocument();
      expect(fetch).not.toHaveBeenCalled();
    } finally {
      fetch.mockRestore();
    }
  });

  it("applies Serbian content and document language", () => {
    renderFixture("normal", "sr");

    expect(screen.getByText("Oporavak", { selector: ".score-gauge__label" })).toBeInTheDocument();
    expect(document.querySelector("[data-locale]")).toHaveAttribute("data-locale", "sr");
    expect(document.documentElement).toHaveAttribute("lang", "sr");
    expect(screen.getByRole("navigation", { name: "Jezik" })).toBeInTheDocument();
    expect(screen.getByRole("navigation", { name: "Stanja komponenti" })).toBeInTheDocument();
    expect(
      screen.getByRole("region", { name: "Dodatne zdravstvene ocene" }),
    ).toBeInTheDocument();
  });

  it("ignores fixture query input in an ordinary production build", async () => {
    vi.stubEnv("VITE_ENABLE_FIXTURES", "false");
    window.history.replaceState({}, "", "/?lang=en&fixture=normal");
    mockedLoadDashboardResources.mockResolvedValue(fixtureResources("en", "normal"));
    const view = render(<App />);

    expect(screen.queryByRole("navigation", { name: "Component states" })).not.toBeInTheDocument();
    expect(screen.getByText("Refreshing today")).toBeInTheDocument();
    expect(await screen.findByText("Recovery supports a measured day.")).toBeInTheDocument();
    expect(screen.queryByText("You can move with more confidence today.")).not.toBeInTheDocument();
    view.unmount();
  });

  it("does not request the legacy AI briefing when Today Insights is unavailable", async () => {
    vi.stubEnv("VITE_ENABLE_FIXTURES", "false");
    window.history.replaceState({}, "", "/?lang=en");
    const resources = fixtureResources("en", "normal");
    resources.todayInsights = undefined;
    mockedLoadDashboardResources.mockResolvedValue(resources);

    render(<App />);

    expect(await screen.findByText("Solid recovery supports a controlled effort.")).toBeInTheDocument();
    expect(screen.queryByText("Legacy fallback insight.")).not.toBeInTheDocument();
  });

  it("renders the v2 Today screen when the server sends a verdict and drops the old blocks", async () => {
    vi.stubEnv("VITE_ENABLE_FIXTURES", "false");
    window.history.replaceState({}, "", "/?lang=en");
    mockedLoadDashboardResources.mockResolvedValue(fixtureResources("en", "today_v2"));

    render(<App />);

    expect(await screen.findByRole("heading", { level: 1, name: "Take it easier today" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Health monitor" })).toBeInTheDocument();
    expect(screen.queryByText("Server insight")).not.toBeInTheDocument();
    expect(document.querySelector(".metric-grid")).not.toBeInTheDocument();
  });

  it("shows the sign-in fallback after a failed one-time session recovery", async () => {
    vi.stubEnv("VITE_ENABLE_FIXTURES", "false");
    window.history.replaceState({}, "", "/?lang=en");
    window.sessionStorage.setItem(sessionRecoveryStorageKey, "1");
    mockedLoadDashboardResources.mockRejectedValue(
      new ClientApiError(401, "authentication required"),
    );

    render(<App />);

    expect(await screen.findByRole("link", { name: "Sign in" })).toHaveAttribute(
      "href",
      "/login?next=%2F%3Flang%3Den",
    );
  });

  it("falls back to the English locale for unsupported input", () => {
    renderFixture("normal", "schema=tenant_b");
    expect(screen.getByText("Recovery", { selector: ".score-gauge__label" })).toBeInTheDocument();
    expect(document.querySelector("[data-locale]")).toHaveAttribute("data-locale", "en");
    expect(document.documentElement).toHaveAttribute("lang", "en");
  });

  it.each([
    ["/activity", "Activity"],
    ["/cardio", "Heart & breathing"],
    ["/recovery", "Recovery"],
  ])("routes %s to its React detail page", (path, title) => {
    vi.stubEnv("VITE_ENABLE_FIXTURES", "true");
    window.history.replaceState({}, "", `${path}?lang=en&fixture=normal`);
    render(<App />);

    expect(screen.getByRole("heading", { level: 1, name: title })).toBeInTheDocument();
  });

  it.each([
    ["/metrics", "All metrics"],
    ["/metrics/step_count", ""],
    ["/settings", "Settings"],
    ["/admin", "Administration"],
  ])("routes %s to its migrated React page", (path, heading) => {
    window.history.replaceState({}, "", `${path}?lang=en`);
    render(<App />);

    expect(screen.getByRole("heading", { level: 1, name: heading })).toBeInTheDocument();
  });
});
