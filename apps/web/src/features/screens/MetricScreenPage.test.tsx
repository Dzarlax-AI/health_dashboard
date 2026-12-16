import { fireEvent, render, screen } from "@testing-library/react";
import * as client from "../../api/client";
import { MetricScreenPage } from "./MetricScreenPage";

const series = {
  id: "series", type: "metric_series", metric_series: {
    unit: "steps", kind: "bar", coverage: "2 of 30", from: "2026-05-01", to: "2026-05-30",
    points: [{date: "2026-05-28", value: 0, text: "0 steps"}, {date: "2026-05-30", value: 8150, text: "8,150 steps"}],
    reference: "Usual range",
  },
};
const view = {
  key: "metric", enabled: true, catalog: 6, title: "Steps", lang: "en",
  params: { metric: "step_count", days: "30" }, date: "2026-05-30",
  range: {param:"days", selected:30, options:[7,30,90]},
  blocks: [{ id: "future", type: "future" }, series, { id: "note", type: "text", text: { paragraphs: ["Today’s note"] } }],
};
function show(raw: unknown, status = 200, metric = "step_count") {
  vi.spyOn(client, "getSession").mockResolvedValue({ is_admin: false });
  vi.spyOn(client, "getScreen").mockImplementation(async () => {
    if (status !== 200) throw new client.ClientApiError(status, "Unavailable");
    return raw as Awaited<ReturnType<typeof client.getScreen>>;
  });
  render(<MetricScreenPage metric={metric} locale="en" fallback={() => <p>Legacy</p>} />);
}
afterEach(() => { vi.restoreAllMocks(); });

it.each([
  [404, {}], [200, { ...view, enabled: false }], [200, { ...view, catalog: 5 }],
  [200, { ...view, params: {metric:"step_count",days:"7"} }],
  [200, { ...view, blocks: [series, series] }],
  [200, { ...view, blocks: [{ ...series, metric_series: { ...series.metric_series, points: [] } }] }],
] as const)("falls back safely for unsupported responses (%s)", async (status, data) => {
  show(data, status);
  expect(await screen.findByText("Legacy")).toBeVisible();
});

it("distinguishes missing days from zero and clears the latest reference on selection", async () => {
  show(view);
  const slider = await screen.findByRole("slider");
  expect(slider).toHaveAttribute("aria-valuetext", expect.stringContaining("8,150 steps"));
  expect(screen.getByText("Today’s note")).toBeVisible();
  fireEvent.change(slider, {target: { value: "28" }});
  expect(slider).toHaveAttribute("aria-valuetext", expect.stringContaining("No reading"));
  expect(screen.queryByText("Usual range")).toBeNull();
  expect(screen.queryByText("Today’s note")).toBeNull();
  fireEvent.change(slider, {target: { value: "27" }});
  expect(slider).toHaveAttribute("aria-valuetext", expect.stringContaining("0 steps"));
  fireEvent.click(screen.getByText("Latest reading"));
  expect(screen.getByText("Usual range")).toBeVisible();
  expect(screen.getByText("Advanced analysis")).toHaveAttribute("href","?lang=en&analysis=1&days=30");
});

it("uses the explicit related metric target only from the resting pulse screen", async () => {
  const navigation = { kind:"open_metric", metric:"night_heart_rate", label:"Night pulse" };
  show({...view, params:{metric:"resting_heart_rate", days:"30"}, blocks:[series, {...view.blocks[2], navigation}]}, 200, "resting_heart_rate");
  expect(await screen.findByText("Night pulse")).toHaveAttribute("href","/metrics/night_heart_rate?lang=en");
});

it("does not query unsupported legacy data for the dedicated night series", async () => {
  show({}, 404, "night_heart_rate");
  expect(await screen.findByText("Night heart rate is unavailable")).toBeVisible();
  expect(screen.queryByText("Advanced analysis")).toBeNull();
  expect(screen.getByRole("button", {name:"90 days"})).toBeEnabled();
});

it("fits the personal band into the scale and keeps the weekly context on earlier dates", async () => {
  const band = { low: 7200, high: 9000, label: "Usually 7,200–9,000 steps" };
  const trend = "The last seven days were quieter than the previous seven.";
  show({...view, blocks: [
    {...series, metric_series: {...series.metric_series, band, trend}},
    {id: "metric.about", type: "text", text: {paragraphs: ["How steps are measured"]}},
  ]});
  const slider = await screen.findByRole("slider");
  expect(screen.getByText("9,000")).toBeInTheDocument();
  expect(document.querySelector(".metric-band")).toHaveAttribute("y", "8%");
  fireEvent.change(slider, {target: { value: "27" }});
  expect(screen.getByText(band.label)).toBeVisible();
  expect(screen.getByText(trend)).toBeVisible();
  expect(screen.getByText("How steps are measured")).toBeVisible();
  expect(screen.queryByText("Usual range")).toBeNull();
});

it.each([
  {band: {low: 50, high: 20, label: "Invalid interval"}},
  {band: {low: 50, high: 60, label: " "}},
  {trend: {}},
])("falls back for malformed optional context %j", async fields => {
  show({...view, blocks: [{...series, metric_series: {...series.metric_series, ...fields}}]});
  expect(await screen.findByText("Legacy")).toBeVisible();
});

const v7 = (fields: Record<string, unknown>, date = view.date, catalog = 7) => ({
  ...view, date, catalog, blocks: [{...series, metric_series: {
    ...series.metric_series, reference: undefined, ...fields,
  }}],
});
const signedPoints = [
  { date: "2026-05-29", value: -0.4, text: "−0.4 °C" },
  { date: "2026-05-30", value: 0.2, text: "+0.2 °C" },
];

it("accepts signed measurements and negative personal ranges only with explicit support", async () => {
  show(v7({ signed: true, kind: "line", unit: "°C", points: signedPoints,
    band: {low: -0.3, high: 0.1, label: "Personal interval"} }));
  const slider = await screen.findByRole("slider");
  fireEvent.change(slider, {target: {value:"28"}});
  expect(slider).toHaveAttribute("aria-valuetext", expect.stringContaining("−0.4 °C"));
  expect(screen.getByText("Personal interval")).toBeVisible();
});

it("renders only observed, labelled records without a numerical chart", async () => {
  show(v7({ kind: "records", points: [
    { date: "2026-05-10", value: 0, text: "Recorded event" },
    { date: "2026-05-30", value: 1, text: "Recent event" },
  ] }));
  expect((await screen.findAllByRole("row"))[0]).toHaveTextContent("Recent event");
  expect(screen.getAllByRole("row")).toHaveLength(2);
  expect(screen.queryByRole("slider")).toBeNull();
  expect(screen.queryByText("No reading")).toBeNull();
});

it("offers the last available date when the period has no samples", async () => {
  show(v7({points: [], last_available: "2026-04-15"}, "2026-04-15"));
  expect(await screen.findByRole("link", {name:/Last reading/})).toHaveAttribute("href","?lang=en&analysis=1&date=2026-04-15");
  expect(screen.queryByRole("slider")).toBeNull();
  expect(screen.getByRole("button", {name:"90 days"})).toBeEnabled();
});

it.each([
  v7({points:signedPoints}),
  v7({points:signedPoints, signed:true}, view.date, 6),
  v7({kind:"records"}, view.date, 6),
  v7({points:[], last_available:view.date}),
  v7({points:[], last_available:"2026-04-31"}, "2026-04-31"),
  v7({points:[], last_available:"2026-04-16"}, "2026-04-15"),
])("retains legacy analysis for unsafe numeric or date metadata %#", async raw => {
  show(raw);
  expect(await screen.findByText("Legacy")).toBeVisible();
});

it("keeps the v7 observation scoped to the latest reading", async () => {
  show(v7({ trend: "Latest comparison" }));
  const slider = await screen.findByRole("slider");
  expect(screen.getByText("Latest comparison")).toBeVisible();
  fireEvent.change(slider, {target: {value: "27"}});
  expect(screen.queryByText("Latest comparison")).toBeNull();
  fireEvent.change(slider, {target: {value: "29"}});
  expect(screen.getByText("Latest comparison")).toBeVisible();
});
