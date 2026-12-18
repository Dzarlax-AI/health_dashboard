import { expect, test, type Page } from "@playwright/test";

const routes = [
  "/", "/inbox", "/inbox/item-1", "/sleep", "/energy", "/recovery", "/activity", "/cardio",
  "/metrics", "/metrics/step_count", "/trends", "/settings", "/admin",
];
const labels = {
  en: ["Inbox", "Metrics", "Trends", "Settings", "Admin"],
  ru: ["Входящие", "Метрики", "Тренды", "Настройки", "Админ"],
  sr: ["Prijemno", "Metrike", "Trendovi", "Podešavanja", "Admin"],
};

/** Where every header item sits, and what it says. */
function layout(page: Page) {
  return page.locator(".app-header").evaluate((header) => {
    const box = (node: Element) => {
      const r = node.getBoundingClientRect();
      return [r.x, r.y, r.width, r.height].map((n) => Math.round(n * 10) / 10);
    };
    return {
      header: box(header),
      items: [...header.querySelectorAll("a, button")].map((node) => ({
        text: node.firstElementChild?.matches("svg") ? node.getAttribute("title") : node.childNodes[0]?.textContent,
        box: box(node),
      })),
    };
  });
}

for (const [width, height] of [[1280, 56], [901, 56], [900, 92], [390, 92], [320, 92]] as const) {
  test(`one header on every screen, before and after data, at ${width}px`, async ({ page }) => {
    test.slow();
    await page.setViewportSize({ width, height: 800 });
    let release = () => {};
    let gate = Promise.resolve();
    await page.route((url) => url.pathname.startsWith("/api/"), async (route) => {
      await gate;
      const { pathname } = new URL(route.request().url());
      const body = pathname === "/api/session" ? { is_admin: true }
        : pathname === "/api/inbox/pending" ? { prompts: [], unread_count: 120 }
          : pathname === "/api/inbox" ? { items: [], unread_count: 120 } : undefined;
      await route.fulfill(body ? { json: body } : { status: 500, json: { error: "unavailable" } }).catch(() => {});
    });

    for (const lang of ["en", "ru", "sr"] as const) {
      let expected: Awaited<ReturnType<typeof layout>> | undefined;
      for (const route of routes) {
        gate = new Promise<void>((resolve) => { release = resolve; });
        await page.goto(`${route}?lang=${lang}`);
        await expect(page.locator(".app-header")).toBeVisible();
        const before = await layout(page);
        release();
        if (!expected) {
          // First page of the tab: the admin link joins, nothing else moves.
          await expect(page.getByRole("link", { name: labels[lang][4], exact: true })).toBeVisible();
          await expect(page.locator(".nav-unread-badge")).toHaveText("99+");
          expected = await layout(page);
          const known = before.items.map((item) => item.text);
          expect(expected.items.filter((item) => known.includes(item.text))).toEqual(before.items);
          expect(expected.header).toEqual(before.header);
          expect(expected.header[3]).toBe(height);
          expect(expected.items.slice(1, 6).map((item) => item.text)).toEqual(labels[lang]);
          for (const { text, box: [x, , w] } of expected.items) {
            if (!labels[lang].includes(text ?? "")) expect(x + w, `${text} fits`).toBeLessThanOrEqual(width);
          }
          // Brand, theme, language and log out share one row.
          const middles = expected.items.filter(({ text }) => !labels[lang].includes(text ?? ""))
            .map(({ box: [, y, , h] }) => y + h / 2);
          expect(Math.max(...middles) - Math.min(...middles), `${lang} top row`).toBeLessThan(4);
          // Fonts differ between systems: where the links do not fit, the row scrolls to the last one.
          const row = page.locator(".app-header__links");
          const reach = await row.evaluate((node) => {
            node.scrollLeft = node.scrollWidth;
            const end = node.lastElementChild!.getBoundingClientRect().right - node.getBoundingClientRect().right;
            node.scrollLeft = 0;
            return end;
          });
          expect(reach, `${lang} last link`).toBeLessThanOrEqual(1);
          expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
          continue;
        }
        expect(before, `${route} while loading`).toEqual(expected);
        await page.waitForLoadState("networkidle");
        expect(await layout(page), `${route} after data`).toEqual(expected);
      }
    }
  });
}
