import type { getScreen, ExplanationView } from "../../api/client";
import type { Locale } from "../../i18n";
import { isMetricDate } from "./metricScreen";

type Screen = Awaited<ReturnType<typeof getScreen>>;
export type Domain = "energy" | "recovery" | "sleep" | "activity" | "cardio";
export type PanelScreen = Screen & { panels: NonNullable<Screen["panels"]> };

const panelKeys: Record<Domain, string[]> = {
  energy: ["stress", "strain"], recovery: [], sleep: ["sleep_score", "sleep_need", "sleep_duration"],
  activity: ["activity"], cardio: ["cardio"],
};

export function panelScreen(data: Screen, domain: Domain, locale: Locale): PanelScreen | undefined {
  const section = domain === "activity" || domain === "cardio";
  if (data?.enabled !== true || data.catalog !== 9 || data.lang !== locale || !data.title ||
      data.key !== (section ? "section" : domain) || (section && data.params?.section !== domain) ||
      !Array.isArray(data.panels) || !Array.isArray(data.blocks)) return;
  const panels = data.panels.filter((e,i,all) => e && panelKeys[domain].includes(e.key) &&
    all.filter(other => other?.key === e.key).length === 1 &&
    (section || e.date === data.hero?.as_of) && validExplanation(e, locale) &&
    e.blocks?.some(block => block.type === "summary" && block.text));
  if (panels.length) return {...data,panels};
}

function validExplanation(e: ExplanationView, locale: Locale) {
  return e.lang === locale && isMetricDate(e.date) && !!e.title && typeof e.title === "string" &&
    typeof e.value?.text === "string" && (!!e.value.text || e.key === "cardio") && Array.isArray(e.blocks) && e.blocks.length > 0 &&
    e.blocks.every(b => b && typeof b.type === "string" &&
      [b.title,b.text,b.subtitle,b.action].every(v => v === undefined || typeof v === "string") &&
      (b.items == null || Array.isArray(b.items) && b.items.every(item => item && typeof item.text === "string" &&
        [item.label,item.detail,item.explanation_key].every(v=>v===undefined || typeof v==="string"))) &&
      (b.terms == null || Array.isArray(b.terms) && b.terms.every(term => term && typeof term.text === "string" && typeof term.label === "string")));
}
export type ScoreScreenData = Screen & {
  explanation: ExplanationView;
  hero: NonNullable<Screen["hero"]> & {ring: NonNullable<NonNullable<Screen["hero"]>["ring"]>};
};

export function supportsScore(data: Screen, domain: Domain, locale: Locale): data is ScoreScreenData {
  const energy = domain === "energy";
  const hero = data?.hero;
  const e = data?.explanation;
  return data?.enabled === true && (domain === "recovery" || energy) && (data.catalog === 8 || (energy && data.catalog === 9)) && data.lang === locale && !!data.title &&
    data.key === (energy ? "energy" : "section") && (energy || data.params?.section === "recovery") &&
    hero?.type === "ring" && !!hero.ring?.value_text && !!hero.ring.caption &&
    (hero.ring.fraction === undefined || Number.isFinite(hero.ring.fraction) && hero.ring.fraction >= 0 && hero.ring.fraction <= 1) &&
    e?.key === (energy ? "energy" : "readiness") && e.lang === locale && !!e.title &&
    isMetricDate(e.date) && e.date === hero.as_of && e.value?.text === hero.ring.value_text &&
    validExplanation(e, locale) &&
    Array.isArray(data.blocks) && data.blocks.every(b => b && typeof b.type === "string");
}
