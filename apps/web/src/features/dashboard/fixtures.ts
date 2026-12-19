import type {
  EnergyHistoryDayResponse,
  HealthBriefingResponse,
  ReadinessHistoryResponse,
  TodayInsightsResponse,
} from "../../api/client";
import type { Locale } from "../../i18n";
import type { DashboardResources } from "./loader";

export const fixtureNames = [
  "normal",
  "today_v2",
  "today_screen",
  "partial",
  "stale",
  "loading",
  "unavailable",
  "error",
] as const;

export type FixtureName = (typeof fixtureNames)[number];

const historyDates = [
  "2026-07-27",
  "2026-07-28",
  "2026-07-29",
  "2026-07-30",
  "2026-07-31",
  "2026-08-01",
  "2026-08-02",
] as const;

function localized(
  locale: Locale,
  copy: Record<Locale, string>,
): string {
  return copy[locale];
}

export function resolveFixture(value: string | null): FixtureName | undefined {
  return value !== null && fixtureNames.includes(value as FixtureName)
    ? (value as FixtureName)
    : undefined;
}

function briefing(locale: Locale, fixture: FixtureName): HealthBriefingResponse {
  const partial = fixture === "partial";
  const stale = fixture === "stale";
  const unavailable = fixture === "unavailable";

  return {
    date: unavailable ? "" : "2026-08-02",
    sleep_duration_comparison: fixture === "normal" ? {
      wake_date: "2026-08-02",
      status: "available",
      duration_minutes: 390,
      source: "Synthetic Watch",
      finalization: "final",
      window_start: "2026-07-03",
      window_end_exclusive: "2026-08-02",
      eligible_nights: 18,
      reference_minutes: 440,
      delta_minutes: -50,
      rule_version: "sleep_duration_reference_v1",
      fact_version: "fixture-sleep-comparison",
    } : undefined,
    greeting: localized(locale, {
      en: "Good morning",
      ru: "Доброе утро",
      sr: "Dobro jutro",
    }),
    overall: "fair",
    readiness_score: 62,
    readiness_band: "fair",
    readiness_label: localized(locale, { en: "Fair", ru: "Умеренно", sr: "Umereno" }),
    readiness_tip: localized(locale, {
      en: "Keep the effort controlled and leave some reserve.",
      ru: "Держи нагрузку под контролем и оставь запас.",
      sr: "Drži opterećenje pod kontrolom i ostavi malo rezerve.",
    }),
    readiness_raw_score: 68,
    readiness_display_score: 65,
    readiness_confidence: partial ? "provisional" : stale ? "low" : "final",
    readiness_today: 65,
    readiness_today_band: "fair",
    readiness_today_label: localized(locale, { en: "Fair", ru: "Умеренно", sr: "Umereno" }),
    readiness_serving: {
      status: unavailable
        ? "missing"
        : partial
          ? "data_accruing"
          : stale
            ? "stale"
            : "fresh",
      confidence: partial ? "provisional" : stale || unavailable ? "low" : "final",
      reason: partial
        ? localized(locale, {
            en: "Recovery data is still arriving.",
            ru: "Данные восстановления ещё поступают.",
            sr: "Podaci o oporavku još pristižu.",
          })
        : stale
          ? localized(locale, {
              en: "The last stable pattern is shown.",
              ru: "Показан последний устойчивый паттерн.",
              sr: "Prikazan je poslednji stabilan obrazac.",
            })
          : "",
    },
    recovery_pct: 64,
    correlation: [],
    highlights: [],
    insights: [],
    metric_cards: [
      {
        metric: "heart_rate_variability",
        name: localized(locale, { en: "HRV", ru: "ВСР", sr: "HRV" }),
        trend_30d_pct: 8,
        trend_7d_pct: 5,
        trend_label: localized(locale, {
          en: "above usual",
          ru: "выше обычного",
          sr: "iznad uobičajenog",
        }),
        trend_pct: 5,
        trend_status: "good",
        unit: "ms",
        value: "60.9",
      },
      {
        metric: "resting_heart_rate",
        name: localized(locale, {
          en: "Resting heart rate",
          ru: "Пульс в покое",
          sr: "Puls u mirovanju",
        }),
        trend_30d_pct: -2,
        trend_7d_pct: -1,
        trend_label: localized(locale, { en: "stable", ru: "стабильно", sr: "stabilno" }),
        trend_pct: -1,
        trend_status: "good",
        unit: "bpm",
        value: "58",
      },
    ],
    sections: [
      {
        details: null,
        icon: "☾",
        key: "sleep",
        status: "good",
        summary: localized(locale, {
          en: "9h 40m with a useful reserve.",
          ru: "9 ч 40 мин сна, хороший запас.",
          sr: "9 č 40 min sna, uz dobru rezervu.",
        }),
        title: localized(locale, { en: "Sleep", ru: "Сон", sr: "San" }),
      },
      {
        details: null,
        icon: "♡",
        key: "recovery",
        status: "fair",
        summary: localized(locale, {
          en: "HRV is above your usual range.",
          ru: "ВСР выше обычного.",
          sr: "HRV je iznad tvog uobičajenog raspona.",
        }),
        title: localized(locale, {
          en: "Recovery",
          ru: "Восстановление",
          sr: "Oporavak",
        }),
      },
      {
        details: null,
        icon: "↗",
        key: "activity",
        status: "fair",
        summary: localized(locale, {
          en: "Today’s load is still low.",
          ru: "Сегодня нагрузка пока низкая.",
          sr: "Današnje opterećenje je još nisko.",
        }),
        title: localized(locale, { en: "Activity", ru: "Активность", sr: "Aktivnost" }),
      },
    ],
    sleep: {
      awake_avg: 0.3,
      deep_avg: 1.4,
      efficiency: 95,
      nights: 1,
      rem_avg: 2.4,
      total_avg: 9.67,
    },
    sleep_quality: {
      confidence: partial ? "provisional" : "final",
      duration_pct: 96,
      score_pct: 94,
      structure_pct: 92,
    },
    sleep_tile: partial
      ? { mode: "duration", value: 9.67, date: "2026-08-02" }
      : { mode: "score", value: 94, date: "2026-08-02" },
    energy_bank: {
      action_verdict: "moderate",
      capacity: 94,
      morning_level: 94,
      current: 81,
      fill_pct: 86,
      drain_so_far: 13,
      hrv_z_raw: 0.7,
      strain: 12,
      stress: 10,
      verdict_label: localized(locale, { en: "Charged", ru: "Заряжен", sr: "Napunjeno" }),
      verdict_reason: localized(locale, {
        en: "Your reserve is full enough for a challenge.",
        ru: "Запас полный — сегодня можно бросить себе вызов.",
        sr: "Rezerva je dovoljno puna za današnji izazov.",
      }),
    },
    today_guidance: {
      action: "moderate",
      confidence: partial ? "provisional" : "final",
      label: localized(locale, {
        en: "Measured day",
        ru: "Размеренный день",
        sr: "Odmeren dan",
      }),
      reason: localized(locale, {
        en: "Solid recovery supports a controlled effort.",
        ru: "Хорошее восстановление поддерживает умеренную нагрузку.",
        sr: "Dobar oporavak podržava kontrolisano opterećenje.",
      }),
      summary: localized(locale, {
        en: "You can move with more confidence today.",
        ru: "Сегодня можно двигаться увереннее.",
        sr: "Danas možeš da se krećeš sa više samopouzdanja.",
      }),
    },
  };
}

const readinessHistory: ReadinessHistoryResponse = {
  points: [58, 61, 60, 66, 63, 65, 65].map((score, index) => ({
    date: historyDates[index],
    score,
  })),
};

const energyHistory: EnergyHistoryDayResponse = {
  granularity: "day",
  points: [42, 55, 47, 68, 62, 75, 81].map((current_eod, index) => ({
    capacity: 94,
    current_eod,
    date: historyDates[index],
    drain: 20,
    verdict: "moderate",
  })),
};

export function fixtureResources(
  locale: Locale,
  fixture: FixtureName,
): DashboardResources {
  return {
    briefing: fixture === "today_v2" || fixture === "today_screen" ? briefingV2(locale) : briefing(locale, fixture),
    todayInsights: fixture === "today_v2" ? todayInsightsV2(locale) : fixture === "today_screen" ? todayInsightsScreen(locale) : todayInsights(locale, fixture),
    readinessHistory,
    energyHistory,
    session: { is_admin: true },
    missing: fixture === "partial" ? ["dashboard"] : [],
  };
}

function todayInsights(locale: Locale, fixture: FixtureName): TodayInsightsResponse | undefined {
  if (fixture === "unavailable") {
    return undefined;
  }
  const partial = fixture === "partial";
  const stale = fixture === "stale";
  const energyDestination = { kind: "section", id: "activity" };
  return {
    changes: [],
    date: "2026-08-02",
    decision_id: `fixture-${fixture}`,
    domains: [
      {
        band: "good",
        confidence: partial ? "provisional" : "final",
        data_state: partial ? "partial" : "fresh",
        destination: { kind: "sleep", id: "sleep" },
        insight: { answer_kind: partial ? "provisional_pattern" : "confirmed_personal", evidence_ids: ["sleep"], fallback: true, meaning: localized(locale, { en: "Sleep context is available.", ru: "Контекст сна доступен.", sr: "Kontekst sna je dostupan." }), narrative: partial ? undefined : { claim_ids: ["recent_sleep_below_reference"], evidence_ids: ["sleep"], text: localized(locale, { en: "The recent pattern is worth noticing today, without defining the whole day.", ru: "Недавний паттерн стоит заметить сегодня, но он не определяет весь день.", sr: "Nedavni obrazac vredi primetiti danas, ali ne određuje ceo dan." }) }, observation: localized(locale, { en: "Your overnight pattern is usable.", ru: "Ночной паттерн можно использовать.", sr: "Noćni obrazac je upotrebljiv." }), state: "insight", title: localized(locale, { en: "Sleep", ru: "Сон", sr: "San" }) },
        key: "sleep",
        ai_insight: partial ? undefined : { text: localized(locale, { en: "The sleep signal matters, but it does not need to define your whole day. If your energy feels steadier than the server's cautious read, a normal walk may be reasonable; keep the effort easy enough to adjust.", ru: "Сон сегодня важен, но он не обязан определять весь день. Если по ощущениям сил больше, чем предполагает осторожная оценка сервера, обычная прогулка вполне уместна — просто оставь себе возможность сбавить темп.", sr: "San je danas važan, ali ne mora da odredi ceo dan. Ako imaš više energije nego što sugeriše oprezna procena servera, obična šetnja je razumna; zadrži tempo koji lako možeš da prilagodiš." }), stance: "qualify", fact_ids: [], evidence_ids: [] },
        summary: localized(locale, { en: "Sleep", ru: "Сон", sr: "San" }),
      },
      {
        band: "fair",
        confidence: partial ? "provisional" : "final",
        data_state: stale ? "stale" : "fresh",
        destination: { kind: "section", id: "recovery" },
        insight: { answer_kind: stale ? "data_guidance" : "factual_context", evidence_ids: ["recovery"], fallback: true, meaning: localized(locale, { en: "Recovery is read directly from the server.", ru: "Восстановление берётся напрямую с сервера.", sr: "Oporavak stiže direktno sa servera." }), observation: localized(locale, { en: "Recovery remains the main context.", ru: "Восстановление остаётся главным контекстом.", sr: "Oporavak ostaje glavni kontekst." }), state: "insight", title: localized(locale, { en: "Recovery", ru: "Восстановление", sr: "Oporavak" }) },
        key: "recovery",
        ai_insight: stale ? undefined : { text: localized(locale, { en: "I would read the recovery signal as one input, not a verdict. A modest plan with room to change course may fit better than a rigid target.", ru: "Я бы читала сигнал восстановления как один из ориентиров, а не как окончательный вердикт. Умеренный план, который можно подстроить по самочувствию, здесь полезнее жёсткой цели.", sr: "Signal oporavka bih čitala kao jedan orijentir, ne kao konačan sud. Umeren plan koji možeš da prilagodiš možda je korisniji od krutog cilja." }), stance: "qualify", fact_ids: [], evidence_ids: [] },
        summary: localized(locale, { en: "Recovery", ru: "Восстановление", sr: "Oporavak" }),
      },
      {
        band: "good",
        confidence: "final",
        data_state: "fresh",
        destination: energyDestination,
        insight: { answer_kind: "factual_context", evidence_ids: ["energy"], fallback: true, meaning: localized(locale, { en: "Energy keeps its existing activity detail.", ru: "Для энергии сохраняется текущая детализация активности.", sr: "Energija zadržava postojeći detalj aktivnosti." }), observation: localized(locale, { en: "Your reserve is available.", ru: "Запас доступен.", sr: "Tvoja rezerva je dostupna." }), state: "insight", title: localized(locale, { en: "Energy", ru: "Энергия", sr: "Energija" }) },
        key: "energy",
        ai_insight: { text: localized(locale, { en: "This reserve is useful context, but it is not a command to spend it. I would leave room for how the day actually feels.", ru: "Запас энергии — полезный контекст, но не команда потратить его. Я бы оставила место для того, как день ощущается на самом деле.", sr: "Rezerva energije je koristan kontekst, ali nije naredba da je potrošiš. Ostavila bih prostor za to kako se dan zaista oseća." }), stance: "qualify", fact_ids: [], evidence_ids: [] },
        summary: localized(locale, { en: "Energy", ru: "Энергия", sr: "Energija" }),
      },
    ],
    evidence: [],
    generation: { fresh_for_snapshot: !stale, narrative_mode: "disabled", state: partial ? "generating" : "disabled" },
    has_more: false,
    primary: {
      answer_kind: "factual_context",
      evidence_ids: ["recovery"],
      fallback: true,
      meaning: localized(locale, { en: "Keep the effort controlled.", ru: "Держи нагрузку под контролем.", sr: "Zadrži opterećenje pod kontrolom." }),
      next_step: { id: "daily-decision-moderate", text: localized(locale, { en: "Measured day", ru: "Размеренный день", sr: "Odmeren dan" }) },
      observation: localized(locale, { en: "Recovery supports a measured day.", ru: "Восстановление поддерживает размеренный день.", sr: "Oporavak podržava odmeren dan." }),
      state: "insight",
      title: localized(locale, { en: "Today", ru: "Сегодня", sr: "Danas" }),
    },
    ai_insight: fixture === "normal" ? { text: localized(locale, { en: "The server recommends a measured day. I see why: recovery is the main signal here. Still, that does not mean cancelling ordinary plans. If you feel steady, a familiar low-pressure activity may be more useful than treating the score as a restriction.", ru: "Сервер советует размеренный день, и я понимаю почему: сейчас главный сигнал — восстановление. Но это не значит, что привычные планы надо отменять. Если чувствуешь себя ровно, знакомая спокойная активность может быть полезнее, чем воспринимать оценку как запрет.", sr: "Server savetuje odmeren dan i razumem zašto: oporavak je glavni signal. To ipak ne znači da treba otkazati obične planove. Ako se osećaš stabilno, poznata lagana aktivnost može biti korisnija nego da ocenu shvatiš kao zabranu." }), stance: "qualify", alternative_action: localized(locale, { en: "Choose one familiar, easy activity and adjust by how it feels.", ru: "Выбери одну привычную спокойную активность и подстрой её по самочувствию.", sr: "Izaberi jednu poznatu laganu aktivnost i prilagodi je osećaju." }), fact_ids: [], evidence_ids: [] } : undefined,
    snapshot_version: "fixture-v1",
  };
}

type MonitorTile = NonNullable<TodayInsightsResponse["monitor"]>[number];

/** Insights v2 payload (verdict, monitor, findings, evening) on top of the normal snapshot. */
export function todayInsightsV2(locale: Locale): TodayInsightsResponse | undefined {
  const base = todayInsights(locale, "normal");
  if (!base) return undefined;
  const t = (en: string, ru: string, sr: string) => localized(locale, { en, ru, sr });
  const tile = (
    key: MonitorTile["key"],
    label: string,
    value: number,
    valueText: string,
    low: number,
    high: number,
    state: MonitorTile["state"],
    stateLabel: string,
    adverse = false,
  ): MonitorTile => ({
    key,
    label,
    value,
    value_text: valueText,
    usual_low: low,
    usual_high: high,
    range_text: t(`Usual ${low}–${high}`, `Обычно ${low}–${high}`, `Uobičajeno ${low}–${high}`),
    state,
    state_label: stateLabel,
    adverse: adverse || undefined,
    explanation_key: `fixture.${key}`,
  });
  const usual = t("as usual", "как обычно", "kao i obično");
  return {
    ...base,
    generation: { fresh_for_snapshot: true, narrative_mode: "disabled", state: "disabled" },
    verdict: {
      state: "ready",
      day_part: "morning",
      title: t("Take it easier today", "Сегодня лучше полегче", "Danas bolje lakše"),
      reason: t(
        "Resting heart rate is up and the night was shorter.",
        "Пульс покоя вырос, а ночь была короче.",
        "Puls u mirovanju je porastao, a noć je bila kraća.",
      ),
      action: {
        id: "easy_activity",
        text: t(
          "Choose an easy activity and go to bed half an hour earlier.",
          "Выбери лёгкую активность и ляг на полчаса раньше.",
          "Izaberi laganu aktivnost i lezi pola sata ranije.",
        ),
      },
      assessed_at: "2026-08-02T08:10:00Z",
      assessed_label: t("Morning assessment · 08:10", "Утренняя оценка · 08:10", "Jutarnja procena · 08:10"),
    },
    findings: [
      {
        key: "sleep_debt_3n",
        kind: "multiday",
        novelty: "new",
        text: t(
          "2 h 40 min less sleep than usual over 3 nights",
          "За 3 ночи на 2 ч 40 мин меньше обычного",
          "Za 3 noći 2 h 40 min manje sna nego obično",
        ),
        detail: t("Usual: 7 h 30 min a night", "Обычно: 7 ч 30 мин за ночь", "Obično: 7 h 30 min po noći"),
        destination: { kind: "sleep", id: "sleep" },
        explanation_key: "fixture.sleep_debt_3n",
      },
    ],
    monitor: [
      tile("resting_hr", t("Resting heart rate", "Пульс покоя", "Puls u mirovanju"), 64, t("64 bpm", "64 уд/мин", "64 otk/min"), 52, 60, "above", t("above usual", "выше обычного", "iznad uobičajenog"), true),
      tile("hrv", "HRV", 31, t("31 ms", "31 мс", "31 ms"), 38, 52, "below", t("below usual", "ниже обычного", "ispod uobičajenog"), true),
      tile("respiratory_rate", t("Breathing", "Дыхание", "Disanje"), 16.8, "16,8", 15.5, 17.5, "usual", usual),
      tile("wrist_temp", t("Wrist temperature", "Температура запястья", "Temperatura ručnog zgloba"), 35.8, "35,8 °C", 35.4, 36.2, "usual", usual),
      { ...tile("spo2", "SpO₂", 97, "97 %", 95, 98, "usual", usual),
        note: t("overnight · awake 96 % at 14:20", "за ночь · вне сна 96 % в 14:20", "preko noći · van sna 96 % u 14:20") },
      tile("sleep_duration", t("Sleep", "Сон", "San"), 5.6, t("5 h 36 min", "5 ч 36 мин", "5 h 36 min"), 6.8, 8.2, "below", t("below usual", "ниже обычного", "ispod uobičajenog")),
    ],
    evening: {
      wake: "07:30",
      bedtime: "23:15",
      text: t(
        "To wake at 7:30, aim to fall asleep by 23:15.",
        "Если хочешь встать в 7:30, ориентир для сна — 23:15.",
        "Ako želiš da ustaneš u 7:30, cilj za spavanje je 23:15.",
      ),
    },
  };
}

/** The normal briefing with a short night, so the rings, the sleep tile and the findings agree. */
function briefingV2(locale: Locale): HealthBriefingResponse {
  const base = briefing(locale, "normal");
  return {
    ...base,
    sleep: base.sleep ? { ...base.sleep, total_avg: 5.6, efficiency: 88 } : base.sleep,
    sleep_quality: base.sleep_quality
      ? { ...base.sleep_quality, duration_pct: 62, score_pct: 58, structure_pct: 71 }
      : base.sleep_quality,
    sleep_tile: { mode: "score", value: 58, date: "2026-08-02" },
    energy_bank: base.energy_bank
      ? {
          ...base.energy_bank,
          morning_level: 60,
          capacity: 60,
          current: 48,
          fill_pct: 80,
          verdict_label: localized(locale, { en: "Moderate", ru: "Умеренный", sr: "Umeren" }),
          verdict_reason: localized(locale, { en: "Keep the effort easy.", ru: "Держи нагрузку лёгкой.", sr: "Drži opterećenje lakim." }),
        }
      : base.energy_bank,
    sections: base.sections?.map((section) =>
      section.key === "sleep"
        ? { ...section, summary: localized(locale, { en: "5 h 36 min of sleep, below usual.", ru: "5 ч 36 мин сна, ниже обычного.", sr: "5 h 36 min sna, ispod uobičajenog." }) }
        : section,
    ) ?? null,
  };
}

/** The v2 payload with the screen the server composes: two rings, the stress pill and the night card. */
export function todayInsightsScreen(locale: Locale): TodayInsightsResponse | undefined {
  const base = todayInsightsV2(locale);
  if (!base) return undefined;
  const t = (en: string, ru: string, sr: string) => localized(locale, { en, ru, sr });
  const why = (key: string) => ({ kind: "open_explanation", key, date: base.date, label: t("Why?", "Почему так?", "Zašto?") });
  const open = (screen: string, label: string, section?: string) =>
    ({ kind: "open_screen", screen, label, ...(section ? { params: { section } } : {}) });
  const load = t("Load today", "Нагрузка сегодня", "Opterećenje danas");
  const energy = t("Energy now", "Энергия сейчас", "Energija sada");
  const stress = t("Daytime stress", "Дневной стресс", "Dnevni stres");
  const sleep = t("Sleep", "Сон", "San");
  const recovery = t("Recovery", "Восстановление", "Oporavak");
  const points = (value: string) => t(`To recovery: ${value}`, `К восстановлению: ${value}`, `Za oporavak: ${value}`);
  const conclusion = {
    title: t("🍃 Take it easier today", "🍃 Сегодня лучше полегче", "🍃 Danas je bolje lakše"),
    text: t("You slept less than usual last night. Walking and everyday things are fine.", "Этой ночью сна было меньше обычного. Прогулка и обычные дела подойдут.", "Noćas je bilo manje sna nego obično. Šetnja i obične obaveze su u redu."),
    context: t("Leave a hard workout for another day.", "Тяжёлую тренировку лучше перенести на другой день.", "Težak trening je bolje prebaciti za drugi dan."),
  };
  return {
    ...base,
    verdict: { state: "ready", day_part: "day", title: conclusion.title, reason: `${conclusion.text} ${conclusion.context}`, conclusion: "easy",
      update_label: t("Updated at 11:40: last night's sleep arrived", "Уточнили в 11:40: пришли данные о ночи", "Ažurirano u 11:40: stigli su podaci o noći") },
    evening: undefined,
    generation: { narrative_mode: "preview", state: "ready", fresh_for_snapshot: true, slots: [{ key: "overall", state: "ready", fresh_for_snapshot: true }] },
    ai_insight: { text: conclusion.text, stance: "", fact_ids: [], evidence_ids: [], source_date: base.date },
    day_story: { ...conclusion, ai: true },
    screen: {
      key: "today",
      enabled: true,
      catalog: 5,
      lang: locale,
      title: t("Today", "Сегодня", "Danas"),
      date: base.date,
      generated_at: `${base.date}T08:10:00Z`,
      refresh_after_seconds: 120,
      labels: { preliminary: t("preliminary", "предварительно", "preliminarno") },
      hero: {
        id: "today.hero",
        type: "ring_row",
        ring_row: {
          items: [
            { id: "energy", title: energy, value_text: "62", fraction: 0.62, caption: t("of 100 · Morning: 77", "из 100 · Утром: 77", "od 100 · Ujutru: 77"), as_of: base.date, navigation: open("energy", energy), action: why("energy") },
            { id: "activity", title: load, value_text: "146%", fraction: 1, caption: t("more than usual", "больше обычного", "više nego obično"), as_of: base.date, navigation: open("energy", load) },
            { id: "sleep", title: t("Sleep quality", "Качество сна", "Kvalitet sna"), value_text: "82", fraction: 0.82, caption: t("of 100", "из 100", "od 100"), as_of: base.date, navigation: open("sleep", sleep), action: why("sleep_score") },
          ],
        },
      },
      blocks: [
        { id: "today.stress", type: "callout", callout: { title: stress, tone: "warning", badge: { text: t("Above usual", "Выше обычного", "Iznad uobičajenog"), tone: "warning" }, navigation: open("energy", stress) } },
        { id: "today.norm", type: "callout", as_of: base.date, callout: { tone: "neutral",
          title: t("📈 Your usual day has grown", "📈 Твоя норма выросла", "📈 Tvoja norma je porasla"),
          body: t("Over the last month you have been moving noticeably more, and for you this is now an ordinary day. We now compare with the new norm, so the ring will fill more slowly.", "Последний месяц ты двигаешься заметно больше, и для тебя это уже обычный день. Теперь сравниваем с новой нормой, поэтому кольцо будет заполняться медленнее.", "Poslednjih mesec dana krećeš se primetno više i to je sada tvoj običan dan. Sada poredimo sa novom normom, pa će se prsten sporije puniti."),
          lines: [t("About 8,000 steps a day before, about 10,600 now", "Было около 8 000 шагов в день, стало около 10 600", "Ranije oko 8.000 koraka dnevno, sada oko 10.600")] } },
        {
          id: "today.night",
          type: "list",
          title: t("Night", "Ночь", "Noć"),
          state: "preliminary",
          list: {
            rows: [
              { title: recovery, icon: "leaf", value_text: t("72 of 100", "72 из 100", "72 od 100"), as_of: base.date, navigation: open("section", recovery, "recovery"), action: why("readiness") },
              { title: sleep, icon: "moon", value_text: t("7 h 12 min", "7 ч 12 мин", "7 h 12 min"), subtitle: points("+1,0"), as_of: base.date, navigation: open("sleep", sleep), action: why("sleep_duration") },
              { title: t("HRV in sleep", "ВСР во сне", "HRV u snu"), icon: "waveform", value_text: t("45 ms", "45 мс", "45 ms"), subtitle: points("+5,2"), as_of: base.date, action: why("hrv") },
              { title: t("Heart rate in sleep", "Пульс во сне", "Puls u snu"), icon: "heart", value_text: t("52 bpm", "52 уд/мин", "52 otk/min"), as_of: "2026-07-30" },
            ],
          },
        },
      ],
    },
  };
}
