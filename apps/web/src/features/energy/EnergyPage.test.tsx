import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { getEnergyHistory, getHealthBriefing, getSession, getTodayInsights } from "../../api/client";
import { fixtureResources } from "../dashboard/fixtures";
import { EnergyPage } from "./EnergyPage";

vi.mock("../../components/charts/LazyTrendChart", () => ({ LazyTrendChart: () => <div /> }));

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, getTodayInsights: vi.fn(), getEnergyHistory: vi.fn(), getHealthBriefing: vi.fn(), getSession: vi.fn() };
});

afterEach(() => {
  vi.mocked(getTodayInsights).mockReset();
    vi.mocked(getEnergyHistory).mockReset();
    vi.mocked(getSession).mockReset();
    vi.mocked(getHealthBriefing).mockReset();
    window.sessionStorage.clear();
    window.history.replaceState({}, "", "/");
});

describe("EnergyPage", () => {
  it("shows the server insight without waiting for optional history and session", async () => {
    window.history.replaceState({}, "", "/energy?lang=ru");
    vi.mocked(getTodayInsights).mockResolvedValue(fixtureResources("ru", "normal").todayInsights!);
    vi.mocked(getEnergyHistory).mockImplementation(() => new Promise(() => undefined));
    vi.mocked(getSession).mockImplementation(() => new Promise(() => undefined));

    vi.mocked(getHealthBriefing).mockImplementation(() => new Promise(() => undefined));
    render(<EnergyPage />);

    expect(await screen.findByText("Запас доступен.")).toBeInTheDocument();
    expect(screen.getByText("Инсайт сервера")).toBeInTheDocument();
  });
});
const resources = fixtureResources("en", "normal");
it("shows reserve while history and insights are still loading", async () => {
  vi.mocked(getHealthBriefing).mockResolvedValue(resources.briefing);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getTodayInsights).mockReturnValue(new Promise(() => {}));
  vi.mocked(getEnergyHistory).mockReturnValue(new Promise(() => {}));
  render(<EnergyPage />);
  expect(await screen.findByText("81")).toBeVisible();
  expect(screen.getByText("Morning level")).toBeVisible();
});

it("keeps history and server insight when current reserve fails", async () => {
  vi.mocked(getHealthBriefing).mockRejectedValue(new Error("offline"));
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getTodayInsights).mockResolvedValue(resources.todayInsights!);
  vi.mocked(getEnergyHistory).mockResolvedValue(resources.energyHistory!);
  render(<EnergyPage />);
  expect(await screen.findByText("Server Insight")).toBeVisible();
  expect(await screen.findByText("Daily values")).toBeVisible();
  expect(screen.getByTestId("energy-reserve")).toHaveTextContent("—");
});

it.each([
  { status: "stale", reserve: "—", bank: 81, standalone: 42 },
  { status: undefined, reserve: "0", bank: 0, standalone: undefined },
  { status: undefined, reserve: "0", bank: 81, standalone: 0 },
] as const)("renders the EnergyBank reserve $reserve (standalone $standalone)", async ({ status, reserve, bank, standalone }) => {
  window.history.replaceState({}, "", "/energy?lang=ru");
  const fixture = fixtureResources("ru", "normal");
  vi.mocked(getHealthBriefing).mockResolvedValue({
    ...fixture.briefing,
    energy_bank_status: status,
    energy_bank: { ...fixture.briefing.energy_bank!, current: bank },
    energy_bank_current: standalone,
  });
  vi.mocked(getTodayInsights).mockResolvedValue(fixture.todayInsights!);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getEnergyHistory).mockResolvedValue(fixture.energyHistory!);
  render(<EnergyPage />);

  if (status === "stale") {
    expect(await screen.findByText("Недостаточно данных")).toBeVisible();
  } else {
    expect(await screen.findByText("0", { exact: true })).toBeVisible();
    expect(screen.queryByText("Недостаточно данных")).not.toBeInTheDocument();
  }
  expect(screen.getByTestId("energy-reserve").textContent).toBe(reserve);
});

it("keeps a negative reserve and a zero capacity without fabricating a positive score", async () => {
  vi.mocked(getHealthBriefing).mockResolvedValue({ ...resources.briefing,
    energy_bank: { ...resources.briefing.energy_bank!, current: -12, capacity: 0, fill_pct: undefined } });
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getTodayInsights).mockRejectedValue(new Error("unavailable"));
  vi.mocked(getEnergyHistory).mockResolvedValue(resources.energyHistory!);
  const { container } = render(<EnergyPage />);
  expect(await screen.findByText("-12")).toBeVisible();
  expect(container.querySelector(".health-detail-gauge")).toHaveStyle("--detail-progress: 0");
});

it("fills the ring with the server's fill_pct instead of the reserve", async () => {
  vi.mocked(getHealthBriefing).mockResolvedValue({ ...resources.briefing,
    energy_bank: { ...resources.briefing.energy_bank!, current: 10, capacity: 20, fill_pct: 50 } });
  vi.mocked(getTodayInsights).mockResolvedValue(resources.todayInsights!);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getEnergyHistory).mockResolvedValue(resources.energyHistory!);
  const { container } = render(<EnergyPage />);
  expect(await screen.findByTestId("energy-reserve")).toHaveTextContent("10");
  expect(container.querySelector(".health-detail-gauge")).toHaveStyle("--detail-progress: 50");
});

it("uses the absolute bank scale when the daily capacity is low", async () => {
  vi.mocked(getHealthBriefing).mockResolvedValue({ ...resources.briefing,
    energy_bank: { ...resources.briefing.energy_bank!, current: 10, capacity: 20, fill_pct: undefined } });
  vi.mocked(getTodayInsights).mockResolvedValue(resources.todayInsights!);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getEnergyHistory).mockResolvedValue(resources.energyHistory!);
  const { container } = render(<EnergyPage />);
  await screen.findByTestId("energy-reserve");
  expect(await screen.findByTestId("energy-reserve")).toHaveTextContent("10");
  expect(container.querySelector(".health-detail-gauge")).toHaveStyle("--detail-progress: 10");
});

it("shows the briefing date and stale state instead of calling old data current", async () => {
  vi.mocked(getHealthBriefing).mockResolvedValue({ ...resources.briefing, date: "2026-09-01",
    readiness_serving: { ...resources.briefing.readiness_serving!, status: "stale" } });
  vi.mocked(getTodayInsights).mockResolvedValue(resources.todayInsights!);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getEnergyHistory).mockResolvedValue(resources.energyHistory!);
  render(<EnergyPage />);
  expect(await screen.findByText("2026-09-01")).toBeVisible();
  expect(screen.getByText("Last known data")).toBeVisible();
  expect(screen.queryByText("Current reserve")).not.toBeInTheDocument();
});

it("exposes a single history day without opening the disclosure", async () => {
  vi.mocked(getHealthBriefing).mockResolvedValue(resources.briefing);
  vi.mocked(getTodayInsights).mockResolvedValue(resources.todayInsights!);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getEnergyHistory).mockResolvedValue({ ...resources.energyHistory!, points: [resources.energyHistory!.points![0]] });
  const { container } = render(<EnergyPage />);
  await screen.findByText("Daily values");
  expect(container.querySelector(".energy-history-details")).toHaveAttribute("open");
  expect(container.querySelector(".energy-history-list__row")).toBeVisible();
});

it("keeps Admin navigation visible and offers Retry when Today Insights fails", async () => {
  vi.mocked(getHealthBriefing).mockResolvedValue(resources.briefing);
  vi.mocked(getSession).mockResolvedValue({ is_admin: true });
  vi.mocked(getTodayInsights).mockRejectedValue(new Error("temporary outage"));
  vi.mocked(getEnergyHistory).mockResolvedValue(resources.energyHistory!);

  render(<EnergyPage />);
  expect(await screen.findByRole("link", { name: "Admin" })).toBeInTheDocument();
  expect(await screen.findByRole("button", { name: "Try again" })).toBeInTheDocument();
});

it("offers the Why panel only when the energy bank announces an explanation key", async () => {
  const bank = resources.briefing.energy_bank!;
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getTodayInsights).mockReturnValue(new Promise(() => {}));
  vi.mocked(getEnergyHistory).mockReturnValue(new Promise(() => {}));
  vi.mocked(getHealthBriefing).mockResolvedValue({ ...resources.briefing, energy_bank: { ...bank, explanation_key: "energy" } });
  const { unmount } = render(<EnergyPage />);
  expect(await screen.findByRole("button", { name: /Why this score/ })).toBeVisible();
  unmount();

  vi.mocked(getHealthBriefing).mockResolvedValue({ ...resources.briefing, energy_bank: { ...bank, explanation_key: undefined } });
  render(<EnergyPage />);
  expect(await screen.findByText("81")).toBeVisible();
  expect(screen.queryByRole("button", { name: /Why this score/ })).not.toBeInTheDocument();
});

it("shows the latest reserve with its day when today's bank is stale", async () => {
  window.history.replaceState({}, "", "/energy?lang=ru");
  const fixture = fixtureResources("ru", "normal");
  vi.mocked(getHealthBriefing).mockResolvedValue({
    ...fixture.briefing,
    date: "2026-12-07",
    today: "2026-12-07",
    energy_bank_status: "stale",
    energy_latest: { date: "2026-12-06", value: 57 },
  });
  vi.mocked(getTodayInsights).mockResolvedValue(fixture.todayInsights!);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getEnergyHistory).mockResolvedValue(fixture.energyHistory!);
  render(<EnergyPage />);
  expect(await screen.findByText(/· 6 дек/)).toBeVisible();
  expect(screen.getByTestId("energy-reserve").textContent).toBe("57");
  expect(screen.queryByText("Недостаточно данных")).not.toBeInTheDocument();
});

it("dates a held bank with the day its value comes from", async () => {
  window.history.replaceState({}, "", "/energy?lang=ru");
  const fixture = fixtureResources("ru", "normal");
  vi.mocked(getHealthBriefing).mockResolvedValue({
    ...fixture.briefing,
    date: "2026-12-08",
    today: "2026-12-08",
    energy_bank: { ...fixture.briefing.energy_bank!, current: 64, value_date: "2026-12-06" },
  });
  vi.mocked(getTodayInsights).mockResolvedValue(fixture.todayInsights!);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getEnergyHistory).mockResolvedValue(fixture.energyHistory!);
  render(<EnergyPage />);
  expect(await screen.findByText(/· 6 дек/)).toBeVisible();
  expect(screen.getByTestId("energy-reserve").textContent).toBe("64");
});

it("keeps the measured reserve and uses the dashboard limit for partial sleep", async () => {
  window.history.replaceState({}, "", "/energy?lang=en");
  const fixture = fixtureResources("en", "normal");
  vi.mocked(getHealthBriefing).mockResolvedValue({
    ...fixture.briefing,
    energy_bank: { ...fixture.briefing.energy_bank!, current: 84, action_verdict: "push_hard", verdict_reason: "uncapped" },
    today_guidance: { action: "moderate", label: "Moderate", summary: "Moderate", confidence: "provisional", reason: "Partial sleep" },
  });
  vi.mocked(getTodayInsights).mockResolvedValue(fixture.todayInsights!);
  vi.mocked(getSession).mockResolvedValue({ is_admin: false });
  vi.mocked(getEnergyHistory).mockResolvedValue(fixture.energyHistory!);
  render(<EnergyPage />);
  expect(await screen.findByText("Partial sleep")).toBeVisible();
  expect(screen.getByTestId("energy-reserve")).toHaveTextContent("84");
  expect(screen.queryByText("uncapped")).not.toBeInTheDocument();
});
