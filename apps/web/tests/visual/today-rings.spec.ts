import { expect, test } from "@playwright/test";

for (const width of [320, 390, 1280]) {
  test(`keeps the three Today rings in one row and the night rows inside the card at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto("/?lang=ru&fixture=today_screen");
    const rings = page.locator(".today-rings .summary-card");
    await expect(rings).toHaveCount(3);
    const [energy, load, sleep] = await rings.evaluateAll((cards) => cards.map((card) => {
      const { left, right, top, height } = card.getBoundingClientRect();
      return { left, right, top, height };
    }));
    expect(energy.top).toBeCloseTo(load.top, 0);
    expect(energy.height).toBeCloseTo(load.height, 0);
    expect(energy.right).toBeLessThan(load.left);
    expect(sleep.top).toBeCloseTo(load.top, 0);
    expect(load.right).toBeLessThan(sleep.left);
    await expect(page.getByText("146%")).toBeVisible();
    await expect(page.locator(".today-stress")).toBeVisible();
    await expect(page.locator(".today-night__card li")).toHaveCount(4);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
    // Nothing in a card is wider than the card: the number, the title and the notes fit.
    expect(await page.locator(".today-rings .summary-card, .today-night__card").evaluateAll((cards) =>
      cards.filter((card) => card.scrollWidth > card.clientWidth + 1).length)).toBe(0);
  });
}
