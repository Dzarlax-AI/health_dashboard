import type { Locale } from "../../i18n";
import { translate } from "../../i18n";
import { fixtureResources, type FixtureName } from "../dashboard/fixtures";
import type { SleepResources } from "./loader";

function dateOffset(days: number): string {
  const date = new Date("2026-08-05T12:00:00");
  date.setDate(date.getDate() - days);
  return date.toISOString().slice(0, 10);
}

export function sleepFixtureResources(locale: Locale, fixture: FixtureName = "normal"): SleepResources {
  const values = Array.from({ length: 90 }, (_, index) => ({
    date: dateOffset(index),
    total: 6.7 + ((index * 7) % 16) / 10,
    deep: 0.8 + ((index * 3) % 6) / 10,
    rem: 1.2 + ((index * 5) % 8) / 10,
    core: 3.5 + ((index * 2) % 11) / 10,
    unspecified: index % 6 === 0 ? 0.45 : 0,
    awake: 0.25 + ((index * 2) % 5) / 10,
  }));
  const todayInsights = fixtureResources(locale, fixture).todayInsights;
  const partialTodayInsights = fixture === "partial" && todayInsights
    ? {
      ...todayInsights,
      generation: {
        ...todayInsights.generation,
        narrative_mode: "preview" as const,
        state: "disabled" as const,
        slots: [{ key: "sleep" as const, state: "disabled" as const, fresh_for_snapshot: true }],
      },
    }
    : todayInsights;
  return {
    todayInsights: partialTodayInsights,
    comparison: {
      wake_date: "2026-08-05",
      status: "available",
      duration_minutes: 408,
      source: "Synthetic Watch",
      capture: "complete",
      assessment: "plausible",
      finalization: "provisional",
      window_start: "2026-07-06",
      window_end_exclusive: "2026-08-05",
      eligible_nights: 7,
      reference_minutes: 450,
      delta_minutes: -42,
      rule_version: "sleep_duration_reference_v1",
      fact_version: "fixture-available",
    },
    briefing: {
      date: "2026-08-05",
      sleep_quality: { score_pct: 82, duration_pct: 88, confidence: fixture === "partial" ? "partial" : "final" },
      sleep_regularity_index: 76,
      sleep_regularity_nights: 14,
    } as SleepResources["briefing"],
    section: {
      key: "sleep",
      title: translate(locale, "sleepDetailTitle"),
      summary: "",
      details: [],
      charts: [],
      explains: [
        { title: locale === "ru" ? "Глубокий сон" : locale === "sr" ? "Duboki san" : "Deep sleep", body: locale === "ru" ? "Глубокий сон поддерживает физическое восстановление и чаще встречается в первой половине ночи." : "Deep sleep supports physical recovery and is concentrated in the first half of the night." },
        { title: "REM", body: locale === "ru" ? "REM связан с памятью, обучением и эмоциональной регуляцией." : "REM supports memory, learning, and emotional regulation." },
        { title: translate(locale, "sleepRegularity"), body: locale === "ru" ? "Стабильное время сна и пробуждения важно независимо от общей продолжительности." : "Consistent sleep and wake times matter independently of duration." },
      ],
    },
    ai: {
      date: "2026-08-05",
      lang: locale,
      disabled: false,
      fresh_for_decision: false,
      generating: false,
      insight: "",
      summary: "",
      sleep: "",
      yesterday: "",
      recovery: "",
      recommendation: "",
      sections: [],
      blocks: {
        SLEEP: locale === "ru"
          ? "Сон получился достаточно долгим и цельным. Глубокая и REM-фазы близки к твоему обычному диапазону, а стабильное пробуждение поддерживает хороший ритм."
          : "Sleep was long and fairly continuous. Deep and REM stayed close to your usual range, while the steady wake time supports a healthy rhythm.",
      },
    },
    wake: {
      metric: "wake_time",
      from: dateOffset(89),
      to: "2026-08-05",
      values: values.map((value, index) => ({
        metric_name: "wake_time",
        metric_date: value.date,
        value_type: "timestamp",
        value_timestamp: `${value.date}T0${7 + (index % 2)}:${index % 3}0:00+02:00`,
        unit: "timestamp",
        state: "final",
        formula_version: "1",
        calculated_at: `${value.date}T09:00:00+02:00`,
      })),
    },
    session: { is_admin: true },
    balance: {
      wake_date: "2026-08-05",
      window_start_date: "2026-07-23",
      calculated_through: "2026-08-05T12:00:00+02:00",
      state: "complete",
      confidence: "normal",
      balance_hours: 1.25,
      goal_source: "manual",
      measured_periods: 14,
      required_periods: 14,
      periods: [],
    },
    goal: {
      goal: {
        effective_date: "2026-08-05",
        goal_hours: 8,
        version: "manual-goal-v1",
      },
    },
    nights: values.map((value) => ({
      date: value.date,
      efficiency_eligible: false,
      efficiency_reason: "",
      source: "Synthetic Watch",
      asleep_hours: value.total,
      deep_hours: value.deep,
      rem_hours: value.rem,
      core_hours: value.core,
      unspecified_hours: value.unspecified,
      awake_hours: value.awake,
      in_bed_hours: value.total + value.awake,
      coverage: value.unspecified > 0 ? "partial" as const : "complete" as const,
      stage_pct: {
        deep: Math.round((value.deep / value.total) * 100),
        rem: Math.round((value.rem / value.total) * 100),
        core: Math.round((value.core / value.total) * 100),
        unspecified: Math.round((value.unspecified / value.total) * 100),
      },
    })),
    missing: [],
  };
}
