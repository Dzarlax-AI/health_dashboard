import { expect, test } from "@playwright/test";

const date = "2026-12-18";
const panel = (key: string, title: string, text: string) => ({
  key, title, date, lang: "ru", rule_version: "1", value: { text },
  blocks: [{ type: "summary", text: "Сон был примерно как обычно." }],
});
const screen = {
  enabled: true, catalog: 9, lang: "ru", key: "sleep", title: "Сон", hero: { type: "ring", as_of: date }, blocks: [],
  panels: [panel("sleep_duration", "Время сна", "7 ч"), panel("sleep_score", "Качество", "84"), panel("sleep_need", "Сколько сна нужно", "8 ч")],
};

for (const width of [1280, 390]) {
  test(`sleep keeps its heading and cards in place while loading at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    let release = () => {};
    const gate = new Promise<void>((resolve) => { release = resolve; });
    await page.route((url) => url.pathname.startsWith("/api/"), async (route) => {
      const { pathname } = new URL(route.request().url());
      if (pathname !== "/api/screens/sleep") return; // the rest of the page stays pending
      await gate;
      await route.fulfill({ json: screen });
    });
    const top = (selector: string) => page.locator(selector).first().evaluate((node) => {
      const { x, y, width: w } = node.getBoundingClientRect();
      return [x, y, w];
    });

    await page.goto("/sleep?lang=ru");
    await expect(page.locator(".mp-loading")).toHaveCount(3);
    await expect(page.getByRole("heading", { level: 1, name: "Сон" })).toBeVisible();
    const before = { title: await top(".mp-header h1"), card: await top(".metric-panel") };
    release();
    await expect(page.locator(".mp-loading")).toHaveCount(0);
    await expect(page.locator(".sleep-hero--loading")).toBeVisible();
    expect({ title: await top(".mp-header h1"), card: await top(".metric-panel") }).toEqual(before);
    await page.unrouteAll({ behavior: "ignoreErrors" });
  });
}

for (const width of [1280, 390]) {
  test(`every score screen starts at the same height at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.route((url) => url.pathname.startsWith("/api/"), () => {}); // keep them loading
    const heights: number[] = [];
    for (const path of ["sleep", "activity", "recovery", "cardio", "energy"]) {
      await page.goto(`/${path}?lang=ru`);
      heights.push(await page.locator("h1").evaluate((node) => {
        const { y, height } = node.getBoundingClientRect();
        return y + height / 2;
      }));
    }
    expect(Math.max(...heights) - Math.min(...heights), heights.join(" ")).toBeLessThan(1);
    await page.unrouteAll({ behavior: "ignoreErrors" });
  });
}

test("activity keeps a plain empty card under its panels until the details arrive", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.route((url) => url.pathname.startsWith("/api/"), async (route) => {
    const { pathname } = new URL(route.request().url());
    if (pathname !== "/api/screens/section") return; // the rest of the page stays pending
    await route.fulfill({ json: {
      ...screen, key: "section", title: "Активность", params: { section: "activity" }, panels: [panel("activity", "Шаги", "1 366 шагов")],
    } });
  });
  await page.goto("/activity?lang=ru");
  await expect(page.locator(".metric-panel:not(.mp-loading)")).toBeVisible();
  await expect(page.locator(".section-loading")).toBeVisible();
  await expect(page.locator(".standalone-status, .health-detail-partial")).toHaveCount(0);
  await page.unrouteAll({ behavior: "ignoreErrors" });
});
