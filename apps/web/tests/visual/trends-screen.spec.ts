import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";

const sample = JSON.parse(readFileSync(
  new URL("../../../../internal/api/testdata/screens/v10_trends_ru.json", import.meta.url), "utf8",
));

for (const width of [320, 390, 1180]) {
  for (const scheme of ["light", "dark"] as const) {
    test(`trends overview fits ${width}px (${scheme})`, async ({ page }) => {
      const requests: string[] = [];
      await page.route(url => url.pathname.startsWith("/api/"), route => {
        const url = new URL(route.request().url());
        if (url.pathname === "/api/session") return route.fulfill({ json: { is_admin: false } });
        if (url.pathname === "/api/screens/trends") {
          requests.push(`${url.searchParams.get("catalog")}:${url.searchParams.get("days")}`);
          return route.fulfill({ json: { ...sample, params: { days: url.searchParams.get("days") } } });
        }
        return route.fulfill({ status: 404 });
      });
      await page.emulateMedia({ colorScheme: scheme });
      await page.setViewportSize({ width, height: 900 });
      await page.goto("/trends?days=7&lang=ru");
      await expect(page.getByText("Восстановление: выше, чем в предыдущие 7 дн.")).toBeVisible();
      await expect(page.getByText("−48 мин")).toBeVisible();
      await expect(page.getByText("6 из 7 дн.").first()).toBeVisible();
      await expect(page.locator(".recharts-surface")).toHaveCount(2);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
      expect(requests[0]).toBe("10:7");
      await page.screenshot({ path: `test-results/trends-${width}-${scheme}.png`, fullPage: true });
    });
  }
}
