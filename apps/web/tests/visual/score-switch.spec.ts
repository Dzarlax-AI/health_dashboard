import { expect, test } from "@playwright/test";

const date = "2026-12-18";
const points = [{ time: "07:00", value: 80 }, { time: "11:00", value: 60 }, { time: "15:00", value: 50 }];
const labels = { ru: ["Сегодня", "Вчера", "16.12"], en: ["Today", "Yesterday", "16 Dec"], sr: ["Danas", "Juče", "16.12."] };

for (const width of [1280, 390, 320]) {
  for (const lang of ["ru", "en", "sr"] as const) {
    test(`every day of the energy switch fits its button at ${width}px in ${lang}`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await page.route((url) => url.pathname.startsWith("/api/"), async (route) => {
        if (new URL(route.request().url()).pathname !== "/api/screens/energy") return; // the rest stays pending
        await route.fulfill({ json: {
          catalog: 8, enabled: true, key: "energy", lang, title: "Energy", date, blocks: [],
          hero: { id: "energy.hero", type: "ring", as_of: date, ring: { value_text: "50", fraction: 0.5, caption: "100" } },
          explanation: {
            key: "energy", date, lang, rule_version: "v3", status: "ok", title: "Energy", value: { text: "50" },
            blocks: [{ id: "energy.balance", type: "contributions", items: [{ label: "Total", value: -20, text: "−20" }] }],
          },
          timeline: labels[lang].map((label, i) => ({ label, date: `2026-12-${18 - i}`, points })),
        } });
      });
      await page.goto(`/energy?lang=${lang}`);
      const buttons = page.locator(".sc-timeline .sc-switch button");
      await expect(buttons).toHaveText(labels[lang]);
      // The words stay inside the padding of their button, on one line.
      const cramped = await buttons.evaluateAll((nodes) => nodes.filter((node) => {
        const range = document.createRange();
        range.selectNodeContents(node);
        const text = range.getBoundingClientRect();
        const box = node.getBoundingClientRect();
        const { paddingLeft, paddingRight, fontSize } = getComputedStyle(node);
        return text.left < box.left + parseFloat(paddingLeft) - 0.5 || text.right > box.right - parseFloat(paddingRight) + 0.5
          || text.height > parseFloat(fontSize) * 2;
      }).map((node) => node.textContent));
      expect(cramped).toEqual([]);
      await page.unrouteAll({ behavior: "ignoreErrors" });
    });
  }
}
