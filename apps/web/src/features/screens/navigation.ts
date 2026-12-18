import type { components } from "../../api/generated/schema";
import type { Locale } from "../../i18n";

type ScreenView = components["schemas"]["ScreenView"];
export type ScreenNavigation = NonNullable<ScreenView["blocks"][number]["navigation"]>;

const sections = new Set(["cardio", "activity", "recovery", "sleep"]);

/** Maps a server navigation to an existing web route; unknown targets render without a link. */
export function screenHref(nav: ScreenNavigation | undefined, locale: Locale): string | undefined {
  if (nav?.kind === "open_metric") return nav.metric && /^[a-z0-9_]+$/.test(nav.metric) ? `/metrics/${nav.metric}?lang=${locale}` : undefined;
  if (nav?.kind !== "open_screen") return undefined;
  let path: string | undefined;
  if (nav.screen === "sleep") path = "/sleep";
  else if (nav.screen === "energy") path = "/energy";
  else if (nav.screen === "section" && nav.params?.section && sections.has(nav.params.section)) path = `/${nav.params.section}`;
  return path ? `${path}?lang=${locale}` : undefined;
}
