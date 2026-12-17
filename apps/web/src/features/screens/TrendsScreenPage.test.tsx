import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import * as client from "../../api/client";
import { DashboardDetails } from "../dashboard/DashboardDetails";
import type { DashboardViewModel } from "../dashboard/model";
import sample from "./fixtures/v10_trends_ru.json";
import { TrendsScreenPage } from "./TrendsScreenPage";

vi.mock("../../components/charts/LazyTrendChart", () => ({
  LazyTrendChart: (props: { ariaLabel: string; data: { value: number | null }[] }) =>
    <div role="img" aria-label={props.ariaLabel} data-points={props.data.filter(p => p.value !== null).length} data-total={props.data.length} />,
}));

const view = sample as unknown as Awaited<ReturnType<typeof client.getScreen>>;

function show(raw: unknown | Error = view, search = "") {
  window.history.replaceState({}, "", `/trends${search}`);
  vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
  const spy = vi.spyOn(client, "getScreen").mockImplementation(async () => {
    if (raw instanceof Error) throw raw;
    return raw as typeof view;
  });
  render(<TrendsScreenPage locale="ru" />);
  return spy;
}
afterEach(() => { vi.restoreAllMocks(); window.history.replaceState({}, "", "/"); });

it("renders the headline, comparison rows, coverage, charts and section links", async () => {
  const spy = show();
  expect(await screen.findByRole("heading", { name: view.blocks[0].callout!.title! })).toBeVisible();
  expect(spy.mock.calls[0][0]).toEqual({ path: { key: "trends" }, query: { catalog: 10, days: 30, lang: "ru" } });
  const table = screen.getByRole("table", { name: "По сравнению с предыдущими 7 днями" });
  expect(screen.getByText("4 декабря – 10 декабря")).toBeVisible();
  expect(screen.getByText("Только завершённые дни; сегодняшний показан отдельно.")).toBeVisible();
  const rows = within(table).getAllByRole("row").slice(1);
  expect(rows).toHaveLength(5);
  for (const t of ["Энергия к концу дня", "41", "42", "−1", "Примерно так же"]) expect(within(rows[2]).getByText(t)).toBeVisible();
  for (const t of ["6 120", "8 431", "−2 311", "Ниже"]) expect(within(rows[3]).getByText(t)).toBeVisible();
  for (const t of ["Минуты упражнений", "Мало данных", "3 из 7 дн."]) expect(within(rows[4]).getByText(t)).toBeVisible();
  expect(rows.slice(2).map((r) => within(r).getByRole("link").getAttribute("href"))).toEqual([
    "/energy?lang=ru", "/metrics/step_count?lang=ru", "/metrics/apple_exercise_time?lang=ru",
  ]);
  for (const t of ["72", "63", "+9", "Лучше", "6 из 7 дн."]) expect(within(rows[0]).getByText(t)).toBeVisible();
  for (const t of ["6 ч 36 мин", "7 ч 24 мин", "−48 мин", "Хуже", "5 из 7 дн."]) expect(within(rows[1]).getByText(t)).toBeVisible();
  // Better is green, worse red, a change within the usual range grey.
  expect(rows[0].querySelector(".trends-change--good")).not.toBeNull();
  expect(rows[1].querySelector(".trends-change--bad")).not.toBeNull();
  expect(rows[2].querySelector(".trends-change--neutral")).not.toBeNull();
  expect(within(rows[0]).getByRole("link", { name: "Восстановление" })).toHaveAttribute("href", "/recovery?lang=ru");
  expect(within(rows[1]).getByRole("link")).toHaveAttribute("href", "/sleep?lang=ru");
  expect(screen.getByText("78")).toBeVisible();
  expect(screen.getByText("Good")).toBeVisible();
  expect(screen.getAllByText("3 из 7 дн.")).toHaveLength(2);
  expect(screen.getByText("2 из 7 дн.")).toBeVisible();
  // Missing days stay gaps, never zeros.
  expect(screen.getByRole("img", { name: "История восстановления" })).toHaveAttribute("data-points", "3");
  expect(screen.getByRole("img", { name: "История восстановления" })).toHaveAttribute("data-total", "30");
  expect(screen.getByRole("link", { name: /Cardio/ })).toHaveAttribute("href", "/cardio?lang=ru");
});

it("keeps the previous content while another period loads and requests days=7", async () => {
  const spy = show(view, "?days=30");
  await screen.findByRole("table");
  let release!: (v: typeof view) => void;
  spy.mockImplementationOnce(() => new Promise(r => { release = r; }));
  fireEvent.click(screen.getByRole("button", { name: "7 дней" }));
  expect(screen.getByRole("table")).toBeVisible();
  expect(screen.getByRole("status")).toBeVisible();
  await waitFor(() => expect(spy.mock.calls.at(-1)![0]).toMatchObject({ query: { days: 7 } }));
  expect(window.location.search).toContain("days=7");
  release(view);
  await waitFor(() => expect(screen.queryByRole("status")).toBeNull());
  expect(screen.getByRole("button", { name: "7 дней" })).toHaveAttribute("aria-pressed", "true");
});

it("reads the period from the URL", async () => {
  const spy = show(view, "?days=90");
  await screen.findByRole("table");
  expect(spy.mock.calls[0][0]).toMatchObject({ query: { days: 90 } });
});

it("shows a notice and a link back when the screen is disabled", async () => {
  show({ ...view, enabled: false, blocks: [] });
  expect(await screen.findByText(/отключён/)).toBeVisible();
  expect(screen.getByRole("link", { name: "Назад к сегодня" })).toHaveAttribute("href", "/?lang=ru");
});

it("shows a visible error with retry", async () => {
  const spy = show(new client.ClientApiError(500, "boom"));
  expect(await screen.findByRole("alert")).toHaveTextContent("Не удалось загрузить");
  spy.mockImplementation(async () => view);
  fireEvent.click(screen.getByRole("button", { name: "Повторить" }));
  expect(await screen.findByRole("table")).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
});

it("skips unknown blocks and still renders the known ones", async () => {
  show({ ...view, blocks: [{ id: "trends.future", type: "hologram", hologram: { x: 1 } }, ...view.blocks, { id: "x", type: "comparison" }] });
  expect(await screen.findByRole("table")).toBeVisible();
  expect(screen.queryByText("hologram")).toBeNull();
});

it("links the dashboard to the trends overview", () => {
  const model = {
    date: "2026-12-11", today: "2026-12-11", state: "ready", title: "", detail: "", alerts: [], sections: [],
    metricCards: [], degradedResources: [],
  } as unknown as DashboardViewModel;
  render(<DashboardDetails locale="ru" model={model} />);
  expect(screen.getByRole("link", { name: "Что изменилось" })).toHaveAttribute("href", "/trends?days=30&lang=ru");
});
