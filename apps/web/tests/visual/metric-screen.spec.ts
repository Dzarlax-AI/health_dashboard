import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import { decodeMetricScreen } from "../../src/features/screens/metricScreen";

const sample = JSON.parse(readFileSync(
  new URL("../../../../internal/api/testdata/screens/v6_steps_ru.json", import.meta.url), "utf8",
));

test("the shared v6 steps screen fits a phone and keeps calendar selection accessible", async ({ page }) => {
  expect(decodeMetricScreen(sample, "step_count", 30, "ru")?.title).toBe(sample.title);
  const requests: string[] = [];
  await page.route(url => url.pathname.startsWith("/api/"), route => {
    const url = new URL(route.request().url());
    if (url.pathname === "/api/session") return route.fulfill({ json: { is_admin: false } });
    requests.push(url.pathname);
    if (url.pathname === "/api/screens/metric" && url.searchParams.get("catalog") === "7" &&
        url.searchParams.get("metric") === "step_count" && url.searchParams.get("days") === "30" &&
        url.searchParams.get("lang") === "ru") return route.fulfill({ json: sample });
    return route.fulfill({ status: 404 });
  });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/metrics/step_count?lang=ru");
  const slider = page.getByRole("slider", { name: "Выбрать день" });
  await expect(slider).toBeInViewport({ ratio: 1 });
  await expect(slider).toHaveAttribute("aria-valuetext", /9\s860 шагов/);
  await expect(page.getByText("Личный ориентир")).toBeVisible();
  await slider.press("ArrowLeft");
  await expect(slider).toHaveAttribute("aria-valuetext", /8\s900 шагов/);
  await expect(page.getByText("Личный ориентир")).toHaveCount(0);
  await page.getByRole("button", { name: "К последней записи" }).click();
  await page.locator("summary").click();
  await expect(page.getByRole("row")).toHaveCount(30);
  await expect(page.getByRole("cell", { name: "Нет записи" })).toHaveCount(2);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  // The shared header reads its own unread count; the screen itself needs one request.
  expect(requests.filter(path => path !== "/api/inbox/pending")).toEqual(["/api/screens/metric"]);
});

test("a non-pilot category opens a labelled v7 history without charting its codes", async ({page}) => {
  const records = {
    ...sample, catalog: 7, title: "События", params: {metric:"recorded_event",days:"30"},
    blocks: [{id:"metric.series",type:"metric_series", metric_series:{
      kind:"records",unit:"event",coverage:"1 из 30 дней",from:sample.blocks[0].metric_series.from,
      to:sample.blocks[0].metric_series.to,points:[{date:sample.date,value:1,text:"Запись за день"}],
    }}],
  };
  await page.route(url => url.pathname.startsWith("/api/"), route => {
    const url = new URL(route.request().url());
    if (url.pathname === "/api/session") return route.fulfill({ json: { is_admin: false } });
    if (url.pathname === "/api/screens/metric" && url.searchParams.get("catalog") === "7" &&
        url.searchParams.get("metric") === "recorded_event") return route.fulfill({json:records});
    return route.fulfill({status:404});
  });
  await page.setViewportSize({width:320,height:800});
  await page.goto("/metrics/recorded_event?lang=ru");
  await expect(page.getByRole("cell", {name:"Запись за день"})).toBeVisible();
  await expect(page.getByRole("slider")).toHaveCount(0);
  await expect(page.getByRole("link", {name:"Расширенный анализ"})).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320);
});
