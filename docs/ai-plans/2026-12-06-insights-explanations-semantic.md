# План: понятные инсайты и объяснения на семантическом слое

**Статус:** Draft · **Revision 1** · одобрение владельца: **ожидается**
**База кода:** `health_processing` `origin/main` @ `5bfa4b0` (2026-12-06), `health-sync` `origin/main` @ `999c1b3`.
**Входы:** аудит инсайтов и аудит терминологии (2026-12-06, scratchpad сессии), iOS-ревью 2026-11-09 (`health-sync/docs/reviews/2026-11-09-*`), программа [`2026-12-04-fast-full-recompute-implementation.md`](2026-12-04-fast-full-recompute-implementation.md).

Пометки: **[есть]** — проверено в коде `origin/main`; **[новое]** — предложение этого плана; **[проверить]** — решение, которое закрывает проектный гейт I0.

---

## 1. Цель, рамки, приёмка

### 1.1 Зачем

Сейчас человек получает за день больше 25 утверждений из пяти независимых генераторов. В них до трёх разных вердиктов и до трёх разных значений «готовности». Тексты полны жаргона, технических состояний и повторов. Одна и та же метрика называется по-разному на каждой поверхности: у сна без фаз четыре названия, у пульса покоя три. Семантический слой dbt знает о метриках всё, кроме того, как о них говорить с человеком.

Цель этапа:
1. **Одна метрика — одно имя и одно объяснение на всех поверхностях.** Их источник — семантический каталог.
2. **Объяснение по слоям.** Сначала одна фраза простым языком и действие, потом вклад факторов, а формулы и сырые факты свёрнуты.
3. **Один голос инсайтов.** Один вердикт дня и одна готовность везде. До трёх находок в день, отобранных по значимости и новизне в dbt. Go только отдаёт. LLM только формулирует выбранное, а при сбое работает детерминированный текст.

### 1.2 Рамки

- Шаг 1 (быстрые текстовые правки) идёт отдельно и здесь **не планируется**. Он входит как зависимость: фраза про резерв энергии, отказ от «второго мнения» AI, технические состояния не в заголовке, округление, AI раз в утро, защита от неправдоподобных изменений, дайджест качества данных только админу, чистка жаргона, «ты», тест запрещённых слов.
- Масштаб: около 5 профилей семьи и друзей. Переключение одним флагом, без поэтапной раскатки по тенантам. Старые пути удаляются после переключения.
- Telegram удалён (#346, #348). Поверхности: Today (web, iOS), Inbox (утренний и вечерний отчёты, sleep_update, guidance_change), push, explanations.
- Push остаётся нейтральным: только вид и ID, текст собирает relay (`internal/apnspush/worker.go:90-116`). Push не несёт вердикт. «Один голос» для push значит одно: карточка Inbox, которую он открывает, говорит то же, что Today.

### 1.3 Приёмка (наблюдаемая)

| # | Критерий | Как проверяем |
|---|---|---|
| A1 | **Рубрика полезности** (6 пунктов по 0–2: понятно без терминов; ясно «что это значит для меня»; есть действие или явное «ничего не менять»; новое относительно 3 прошлых дней; верно и согласовано с другими поверхностями; короче 40 слов). Оцениваем 14 дней «до» (текущий прод) и 14 дней «после» переключения по admin и одному-двум согласным профилям. | `cmd/insight_rubric` (юнит Q1) + ручная калибровка 30 пунктов. **Цель:** среднее ≥ 1,5 по каждому пункту, ни одного 0 в пункте «верно и согласовано», общий балл «после» ≥ 1,5× «до». |
| A2 | Не больше 1 главной и 2 дополнительных находок в день. Ровно 1 вердикт и 1 значение готовности на всех поверхностях за день. | Метрики той же команды: число пунктов, число разных вердиктов, число разных значений готовности в день. |
| A3 | 0 пунктов с запрещёнными словами или техническими состояниями (σ, SD, z, baseline, capture, «предварительн…», латиница в RU). Повторы за 7 дней < 10 %. | Тот же прогон + тест запрещённых слов из шага 1, расширенный на каталог (C1). |
| A4 | **Одна метрика — одно имя.** Для каждой метрики каталога с `ui_group` и каждого производного понятия (готовность, энергия, оценка сна, нагрузка, стресс, сон без фаз) все серверные поверхности дают одно и то же `name` на языке пользователя: `/api/metrics`, `/api/sections`, explanations, today-insights, тексты Inbox. | Go-тест: сбор всех имён по поверхностям из фикстур и сравнение с каталогом. После релиза iOS — grep, что в `Localizable.xcstrings` и `apps/web/src/i18n` не осталось собственных имён метрик каталога (кроме офлайн-фолбэка). |
| A5 | Каждое объяснение начинается с блока уровня 1: одна фраза и действие. Уровень 3 свёрнут по умолчанию в web и (после релиза) в iOS. | Тесты presenter'ов, тесты web, ручная проверка на iPhone. |
| A6 | Удалено: B1 (около 6 тыс. строк), вечерний `computeInsights`, дублирующие вердикты, доменные AI-слоты. | `git grep` пустой; CI зелёный. |

---

## 2. Текущее состояние и целевая картина

### 2.1 Что есть [есть]

- **Объяснения.** `internal/explain/view.go`: конверт `ExplanationView`, шесть типов блоков (equation, contributions, changes, facts, notes, text), правило «клиент пропускает неизвестные типы и поля», числа приходят готовыми строками, `tone` выражает смысл, а не цвет. Тексты лежат во встроенном каталоге `texts.go`, за интерфейсом `Catalog` («позже можно подменить реализацию без смены контракта»). Ключей два: `readiness`, `sleep_duration` (`internal/ui/explanation.go:16`). Порядок блоков readiness: equation → contributions → notes → changes (`readiness.go`). Метки компонентов («HRV») и деталь `z = {z}` берутся из `texts.go:127,145`, то есть z уже на втором уровне. Клиенты: web `apps/web/src/features/explanations/ExplanationBlocks.tsx`; iOS `ExplanationModels.swift:107-118`, где неизвестный тип декодируется в `.unknown` и рисуется как `EmptyView()` (`ExplanationView.swift:79`).
- **Семантический каталог.** `experiments/dbt_metrics/models/health_metric_catalog.yml` (около 2,2 тыс. строк): id, единицы, `inclusive_range`, `ui_group`, `daily_column`. Пользовательских имён нет. `semantic_metric_catalog_v1.sql` собирает JSON из `meta.health_catalog` на этапе компиляции. Go каталог не читает.
- **Снимок каталога метрик** `internal/storage/metric_catalog.go` — это инвентарь наблюдённых метрик тенанта (`MetricSummary{Name, Units, Count, Min, Max}`, `queries.go:18`), он хранится в `settings`. Имя для `/api/metrics` подставляется на лету: `MetricName(lang, key)` из `internal/ui/i18n_*.go` (`handler.go:865-900`, `i18n.go:42`). Например, EN «Resting HR», «HRV»; RU «Пульс покоя», «ВСР».
- **PR #350** (смёржен и выкачен 2026-12-06, `6f18ce0`) добавляет `color_token` (`internal/ui/sections.go`, захардкожено на каждый график) и `axis_min/axis_max` (`storage.MetricAxisHint`) в Go.
- **Инсайты.** `/api/today-insights` → `TodayInsightsResponse{DailyInsightSnapshot, Generation}` (`internal/api/types.go:116`). Снимок содержит `primary{title, observation, meaning, next_step}`, `domains[]` (с доменным `ai_insight`), `changes[]`, `evidence[]` (`internal/health/daily_insights.go:150-260`). Отбор идёт в Go: `choosePrimaryInsight`, `detectMaxDeviation` (`headline.go`). Вечерний `computeInsights` (`insights.go:32`, вызов в `scoring.go:64`, вывод в `notify/report.go:1130`). Вердикт склеивается из трёх источников в `daily_decision.go:40-55`. Готовность лежит в трёх полях (`types.go`: `readiness_score`, `readiness_today`, `readiness_display_score`).
- **Мёртвый B1.** `EnsureDailyInsightNarrativeSlotsAsync` (`storage/daily_insight_orchestrator.go:127`) не вызывается из продового кода. Вместе с ним мертвы `internal/ai/narrative_corpus.go` (1987 строк), `internal/ai/daily_insights.go` (502), большая часть `health/daily_insights.go` (3777), `cmd/daily_insight_eval` (807), админ-эндпоинты `/api/admin/today-insights/b1-quality-gate` (`handler.go:199`) и таблица `daily_insight_narrative_slots` в контракте схемы (`schema_contract.go:114,213`).
- **dbt-решения.** Механизм журнала уже работает на проде: Go пишет входы в `hdbt_decision_inputs(metric, decision_key, input_hash, formula_version, inputs jsonb)`, воркер собирает `hdbt_w_*` и публикует в `hdbt_decision_results` (`internal/storage/sql/hdbt_decision_inputs.sql`, `tenant_aggregate_worker.py:1120-1180`). Так уже считаются `today_decision` (`worker_today_decisions.sql` + `daily_decision_boundary`), readiness и energy. Таблицы `hdbt_w_*` в манифест контракта схемы не входят.
- **Оценка.** `cmd/ai_insight_eval` — офлайн-оценка AI-слотов A2 на замороженном корпусе (grounding, безопасность, род). `cmd/daily_insight_eval` оценивает только B1. Рубрики полезности нет нигде.

### 2.2 Целевая картина [новое]

```mermaid
flowchart LR
  subgraph dbt["dbt (семантический слой)"]
    CAT["metric_presentation<br/>(yml: имя, смысл, направление,<br/>шаблоны состояний, действия, cooldown)"]
    SEM["semantic_* + personal_baseline<br/>readiness · energy · sleep"]
    CAND["insight_candidates_v1"] --> NOV["insight_novelty_v1"] --> RANK["insight_ranked_v1<br/>+ daily_verdict"]
    CAT --> CAND
    SEM --> CAND
  end
  CAT -- "go:embed (сгенерированный JSON)" --> GO
  RANK -- "hdbt_decision_results<br/>metric = insight_day" --> GO["Go: только отдаёт<br/>/api/today-insights · /api/explanations · /api/metrics · Inbox"]
  GO --> WEB["web"]
  GO --> IOS["iOS"]
  GO --> INBOX["Inbox → push (нейтральный)"]
  GO -- "выбранные находки + тексты каталога" --> LLM["LLM: формулирует 1 раз в утро<br/>(фолбэк — детерминированный текст)"]
  LLM --> GO
```

---

## 3. Расширение семантического каталога

### 3.1 Где живёт [новое]

- **Отдельный файл** `experiments/dbt_metrics/models/metric_presentation.yml`: модель `metric_presentation_v1`, данные в `config.meta.health_presentation`. Устроено так же, как `semantic_metric_catalog_v1`. Инженерный инвентарь `health_metric_catalog.yml` не трогаем: он про lineage и не должен разрастаться текстами.
- Ключ записи — `metric_id` каталога (`resting_heart_rate`) или id производного понятия (`readiness`, `energy`, `sleep_score`, `strain`, `stress`, `sleep_unspecified`). Проверка в C1: каждый id существует в `semantic_metric_catalog_v1` или в списке производных понятий.
- **Как его читает dbt:** на этапе компиляции из `meta`, как сейчас. Модели инсайтов берут оттуда направление, пороги, cooldown и шаблоны.
- **Как его читает Go:** скрипт генерирует `experiments/dbt_metrics/presentation/metric_presentation.json`, а Go встраивает его через `go:embed`, по образцу `experiments/dbt_metrics/*.go`. `make contract-check` падает, если JSON устарел относительно yml.
- **В снимок каталога метрик (`metric_catalog.go`) не кладём.** Снимок — это наблюдённые данные тенанта, а тексты одинаковы для всех и меняются с релизом. Если хранить их в снимке, пришлось бы менять формат снимка и пересобирать его при каждой правке текста. Тексты присоединяются при ответе.
- **Бамп контракта схемы не нужен:** нет DDL. Воркеры передеплоятся только вместе с юнитами I1/X1.

### 3.2 Поля (все локализуемые — `{en, ru, sr}`) [новое]

| Поле | Пример (RU) | Кто использует |
|---|---|---|
| `name` | «Пульс покоя» | все поверхности |
| `short_name` | «Пульс покоя» / «ВСР» | чипы, оси, узкие места |
| `plain` | «Как часто бьётся сердце, когда ты спокоен» | уровень 1, «Что это?», вход LLM |
| `good_direction` | `lower_better` / `higher_better` / `target_band` / `neutral` (не локализуется) | dbt-кандидаты, `tone` |
| `good_when` | «Ниже обычного — обычно хорошо» | «Что это?» |
| `unit_label` + `format` | «уд/мин»; `format: {decimals: 0, thousands: true}` или `duration_hm` | Go-форматирование, оси |
| `plausibility` | `max_daily_jump_pct: 15`, `min_persist_days: 2`, `robust_z: 1.5` (не локализуется) | dbt-кандидаты; вместе с `inclusive_range` |
| `state_words` | `usual`: «как обычно», `above`: «выше обычного», `below`: «ниже обычного» | шаблоны уровня 1 и находок |
| `templates` | `above`: «{name} {state} ({value} против обычных {usual}) — {so_what}» | детерминированный текст |
| `so_what` | по направлению: `above`, `below` | уровень 1, находки |
| `actions` | id из общего словаря `actions:` (`keep_intensity`, `walk_15`, `earlier_bedtime`, `rest_day`, `none`) с текстами | находки, уровень 1 |
| `cooldown_days` | 3 (не локализуется) | новизна |
| `axis_hint` | `{min: 40, max: 100}` или отсутствует | графики; заменяет `MetricAxisHint` из #350 |
| `color_token` | `heart` (enum, как в #350) | графики; заменяет хардкод в `sections.go` из #350 |
| `audience` | `user` / `details_only` | можно ли выносить на уровень 1 |

**Объём текстов на старте:** около 15 метрик с `daily_column` и типичными графиками (`heart_rate_variability`, `resting_heart_rate`, `respiratory_rate`, `step_count`, `active_energy`, `apple_exercise_time`, `vo2_max`, `blood_oxygen_saturation`, `body_mass`, стадии сна и `sleep_unspecified`), плюс 6 производных понятий. Для остальных `ui_group`-метрик сначала обязательны только `name` и `short_name`. Сейчас они берутся из `internal/ui/i18n_*.go` (`metric_*`), туда же их и переносим.

### 3.3 Линт [новое]

- Расширить `experiments/dbt_metrics/scripts/check_semantic_catalog.py`, или сделать новый `check_metric_presentation.py`, и вызывать его из `make contract-check`:
  - полнота: `name` и `short_name` во всех трёх языках для каждой метрики с `ui_group`; поля `plain`, `good_direction` и `state_words` — для стартового списка;
  - запрещённые слова: список из шага 1 плюс σ, SD, z, baseline, deviation, canonical, provisional, suspect, threshold; латиница в RU и SR, кроме белого списка (`REM`, `Apple Watch`);
  - плейсхолдеры шаблонов совпадают во всех языках.

### 3.4 Как отдаём [новое]

- `/api/metrics`: опциональные поля `short_name`, `plain`, `good_when`, `unit_label`, `color_token`, `axis_min/axis_max`. `display_name` начинает браться из каталога, `MetricName()` удаляется. Released iOS уже декодирует `display_name`, поэтому новые имена заработают у него без релиза.
- `/api/sections`: подписи графиков и `color_token` — из каталога.
- Серверные тексты (explanations, Inbox, дайджест `prettyMetric` в `notify/digest.go`) берут имена из каталога через тот же Go-пакет.
- Отдельный эндпоинт глоссария **не делаем**. «Что это?» для производных понятий — это уровень 1 их объяснения (§4), а для обычных метрик — поля `/api/metrics`.

---

## 4. Explanations v2: слоистое раскрытие

### 4.1 Контракт [новое]

- Новый тип блока **`summary`** всегда идёт первым. Поля: `text` (одна фраза, до 20 слов), `action` (новое опциональное поле блока, до 15 слов, или явное «ничего менять не нужно»), `tone`.
- Новое опциональное поле блока **`level`**: 1, 2 или 3. Уровень 1 — `summary`. Уровень 2 — contributions и changes с человеческими метками. Уровень 3 — equation, facts и notes с техническими деталями; новые клиенты сворачивают его по умолчанию.
- **Совместимость.** Released iOS пропускает неизвестный тип (`ExplanationModels.swift:118` → `EmptyView`) и игнорирует новые поля, поэтому видит ровно то же, что сейчас. Web обновляется вместе с сервером. Порядок v1-блоков после `summary` не меняется, чтобы старые клиенты не получили другой вид. Обновляем `ContractNote` и OpenAPI, затем `make contract-generate`, `npm --prefix apps/web run contract:generate`.
- Метки уровня 2 берутся из каталога (`short_name`): «Пульс покоя», «ВСР» вместо «HRV». Деталь `z = …` уходит из contributions в уровень 3 (facts) (`texts.go:145`).
- Текст уровня 1 собирается из полей каталога `state_words`, `so_what` и `actions` по уже посчитанным значениям. Presenter ничего не считает, правило пакета сохраняется. Для readiness направление берётся по знаку крупнейшего вклада и по сработавшему ограничению.
- `Catalog` в `texts.go` дополняется вторым источником — встроенным JSON каталога. Интерфейс не меняется.

### 4.2 Какие ключи и в каком порядке [новое]

1. **`readiness`, `sleep_duration`** — добавить `summary` и `level` (юнит E1).
2. **`energy`** — источник главной путаницы («резерв полный» при 51/91). Входы уже посчитаны: `semantic_energy_guidance_v1` и энергия в брифинге. Блоки: summary («Запас на сегодня 51 из 91 — обычная нагрузка ок, тяжёлую лучше утром»), changes (расход за день), notes (ограничения стресса и болезни) (юнит E4a).
3. **`resting_hr` и `hrv`** — одно объяснение на метрику: значение против обычного по `personal_baseline`, правдоподобие, тренд за 7 дней. Сюда ведут строки `changes` из инсайтов (юнит E4b).
4. **`sleep_score`** — последним: сначала нужен паритет `semantic_sleep_quality_v1` с Go (юнит E4c, может переехать в следующий этап).

Каждый новый ключ — это значение в `requiredPathEnumParameter` (`openapi.go:374`) и в поле `explanation_key` своей поверхности. Клиенты рисуют ключи общим кодом, поэтому новый ключ не требует релиза iOS: у released iOS кнопка «Почему?» появится там, где он уже читает `explanation_key`. Новые места кнопок — уже релиз.

### 4.3 Клиенты [новое]

- **Web (E2):** компонент `Summary` первым в `ExplanationBlocks.tsx`; блоки уровня 3 под `<details>` «Как считается»; тесты в `ExplanationPanel.test.tsx`.
- **iOS (E3, релиз):** `.summary` в `ExplanationBlockKind`; `DisclosureGroup` для уровня 3 в `ExplanationView.swift`; плюс перевод захардкоженных строк `InsightPairView.swift:51-91` (из аудита).

---

## 5. Insights v2 в dbt

### 5.1 Модели [новое; детали — гейт I0]

Используем механизм журнала решений, который уже работает на проде, с новой метрикой `insight_day`:
- `decision_key` = дата профиля;
- `inputs` = значения и базы метрик дня, уже опубликованные результаты readiness, energy, `today_decision` и сравнение сна, а также ключи находок за прошлые 14 дней. Ключи Go читает из `hdbt_decision_results` той же метрики. Go только **собирает** опубликованное и ничего не считает, как сейчас для `today_decision`.

| Модель | Что делает |
|---|---|
| `insight_candidates_v1` | Одна строка на (дата, `finding_type`, метрика): value, usual (median/MAD из `personal_baseline`), robust z, направление по `good_direction`, `persist_days`, `plausible` (скачок ≤ `max_daily_jump_pct`, `inclusive_range`), `confidence`. Технические состояния (не финализировано, мало часов пульса) **не становятся кандидатами**. Типы на старте: отклонение метрики (RHR, ВСР, дыхание, шаги), сон против обычного, недосып за 3 ночи, запас энергии против нагрузки, признаки болезни (safety), «всё как обычно». |
| `insight_novelty_v1` | Сравнение с ключами прошлых 14 дней: `is_new`, `days_since_same`, `magnitude_changed`. Повтор допускается после `cooldown_days` или при смене направления или величины. |
| `insight_ranked_v1` | `score = severity × confidence × actionability × novelty`. Safety (болезнь, сильный недосып) идёт вне очереди. Top-3, rank 1 — главная. `action_id` из каталога, детерминированный текст из шаблонов каталога на трёх языках, округлённые числа как строки. |
| `daily_verdict` | **Не новая модель**, а расширение `today_decision` (`daily_decision_boundary`): тот же `mode` плюс `reason_finding_id` = rank 1. Одно значение готовности — `readiness_display_score`, ровно то, что воспроизводит объяснение. |

- Новая таблица воркера `hdbt_w_insight` попадает в `union` публикации (`tenant_aggregate_worker.py:1147-1176`). `hdbt_w_*` в манифест контракта не входят, поэтому бамп контракта **не ожидается** [проверить в I0]. Нужен только передеплой пяти воркеров с новым образом.
- Новизна обходится без новой таблицы истории: «показанное» = опубликованный результат прошлого дня, потому что после переключения все поверхности показывают ровно его.

### 5.2 Что отдаёт Go [новое]

- **`/api/today-insights` — единственный источник** для Today (web, iOS), утреннего и вечернего Inbox и входа LLM. Форма ответа прежняя, поэтому released iOS работает без релиза:
  - `primary` = находка rank 1 (`title` → headline, `observation` → evidence, `meaning` → so_what, `next_step` → действие);
  - `changes` = находки rank 2–3, каждая с `explanation_key` [новое опциональное поле];
  - `domains[].summary` — одна фраза из каталога; доменные `ai_insight` больше не заполняются. Released iOS тогда раскрывает серверный вывод: это сделано в пакете 2 ревью 2026-11-09;
  - `ai_insight` (верхний уровень) — одна AI-формулировка дня;
  - новое опциональное поле `verdict {mode, label, readiness}` для героя Today.
- **Inbox:** утренний отчёт = вердикт + те же находки + AI-текст. Вечерний отчёт = итог дня + находка, только если она новая (`report.go:1130` больше не читает `Insights`). `sleep_update` и `guidance_change` создаются, только когда меняется `daily_verdict.mode` или rank 1, и текст у них тот же.
- **Флаг:** глобальный `HEALTH_INSIGHTS_V2=1` в runtime env. Воркеры считают `insight_day` сразу после деплоя, а Go читает результат только при включённом флаге. Откат — выключить флаг и перезапустить backend. Поэтапной раскатки по тенантам нет.

### 5.3 Контракт AI-формулировки [новое]

- **Один вызов в день** — утром, после того как пришёл сон и опубликован `insight_day`. Повтор только при смене rank 1 до 14:00. Это опирается на «AI раз в утро» из шага 1.
- **Вход:** до 3 выбранных находок: `id`, `name`, `plain`, `so_what`, текст действия, числа строками, детерминированный текст. Плюс язык и обращение на «ты». Ни сырых float'ов, ни `server_insight`, ни состояний данных.
- **Выход (JSON-схема):** `{main: {finding_id, text ≤ 40 слов}, findings: [{finding_id, text ≤ 25 слов}] ≤ 2}`.
- **Валидатор (детерминированный, без второго LLM):** `finding_id` ⊆ входа; каждое число в тексте есть во входе; запрещённые слова; длина; действие не противоречит `mode`. При провале — детерминированный текст из `insight_ranked_v1`.
- Заменяет промпты A1 (`internal/ai/prompt.txt`) и A2 (`internal/ai/ai_insight.go`), второй LLM-ревьюер и гендерное ревью полей.

### 5.4 Что удаляем после переключения [новое]

- B1: `daily_insight_orchestrator.go`, `ai/narrative_corpus*.go`, `ai/daily_insights.go`, narrative-часть `health/daily_insights.go`, `cmd/daily_insight_eval`, админ-эндпоинты `b1-quality-gate` и `today-insights/config` вместе с web-админкой, таблица `daily_insight_narrative_slots`.
- `computeInsights` (`insights.go`), `detectMaxDeviation` и headline (`headline.go`), `choosePrimaryInsight` и fallback-пары, `buildDailyInsightNarrativeFacts`.
- Доменные AI-слоты A2: `storage/ai_insight_refresh.go`, `health/ai_insight.go`, триггеры регенерации.
- Склейка вердикта из трёх мест (`daily_decision.go:40-55` упрощается до чтения `daily_verdict`). Поля `readiness_score` и `readiness_today` остаются в API, потому что их декодирует released iOS, но ни одна поверхность больше не называет их «Готовностью».
- **Единственный бамп контракта схемы этапа** — `DROP` таблицы `daily_insight_narrative_slots`. Его делаем в юните X1 одним пакетом, вместе с другими удалениями, если они появятся. Номер — следующий свободный (сейчас 28 → 29); сверить с программой fast-recompute, где T1 отложен. После бампа — передеплой пяти воркеров по шагу 6 раннбука.

---

## 6. Юниты работ

Роли — как в программе fast-recompute. Ведущий (Opus) пишет брифы, проводит гейт I0 и принимает реальный diff. Исполнители по умолчанию Sonnet, Haiku — для механики. Codex (локальный CLI, read-only) подключается только на рискованных юнитах, не больше 2 раундов, дальше решает ведущий. Каждый юнит — отдельный worktree от свежего `origin/main` и отдельный PR. Одновременно работают не больше 4 агентов.

| Юнит | Что | Владеет файлами | Зависит от | Исполнитель | Ревью | iOS-релиз |
|---|---|---|---|---|---|---|
| **C1** | Схема `metric_presentation.yml`, генератор JSON, `go:embed`, линт, проверка в `make contract-check` | `experiments/dbt_metrics/models/metric_presentation.yml`, `presentation/*`, `scripts/check_metric_presentation.py`, `experiments/dbt_metrics/presentation.go`, `Makefile` | шаг 1 (список запрещённых слов) | Sonnet | ведущий + CI | нет |
| **C2** | Тексты: около 15 метрик и 6 понятий, EN/RU/SR; перенос `metric_*` из `ui/i18n_*.go` | `metric_presentation.yml` (после C1) | C1 | Sonnet (черновик) → владелец смотрит RU-выборку | ведущий | нет |
| **C3** | Серверная раздача: `/api/metrics` (новые поля, `display_name` из каталога), `/api/sections`, `prettyMetric` дайджеста, метки explain. Перенос `color_token` и `axis_*` из Go в каталог. Удаление `MetricName` и `metric_*` | `internal/ui/handler.go` (listMetrics), `internal/ui/sections.go`, `internal/api/sleep_detail.go`, `internal/notify/digest.go`, `internal/ui/i18n_*.go`, OpenAPI и сгенерированные типы | C2 | Sonnet | ведущий + CI | нет |
| **C4** | Web: имена метрик, легенда сна, подписи графиков — из API; бандл-строки остаются только как офлайн-фолбэк | `apps/web/src/features/metrics/catalog.ts`, `features/sleep/*`, `i18n/index.ts` | C3 | Haiku | ведущий | нет |
| **E1** | Explain v2 на сервере: блок `summary`, поле `level`, метки из каталога, z на уровень 3; readiness и sleep_duration | `internal/explain/*`, `internal/api/openapi.go`, сгенерированные контракты | C2 | Sonnet | ведущий + CI | нет |
| **E2** | Web: рендер `summary`, сворачивание уровня 3 | `apps/web/src/features/explanations/*`, `styles/index.css` | E1 | Haiku | ведущий | нет |
| **E4a/b/c** | Ключи `energy` → `resting_hr`/`hrv` → `sleep_score` | `internal/explain/<key>.go`, `internal/ui/explanation.go`, OpenAPI | E1; E4b после I2 (ссылки из `changes`) | Sonnet | ведущий; E4c — Codex (паритет сна) | нет |
| **Q1** | `cmd/insight_rubric`: детерминированные пункты (длина, запрещённые слова, число вердиктов и пунктов, повторы) плюс LLM-судья для пунктов 1–3; ручная калибровка 30 пунктов; замер **«до»** | `cmd/insight_rubric/*`, `docs/ai-insight-corpus/RUBRIC.md` | — (запускать рано) | Sonnet | ведущий | нет |
| **I0** | Гейт проектирования: схема находки, правила кандидатов по типам, пороги, формула ранга, состав `inputs`, golden-фикстуры (14 дней admin, обезличенные), подтверждение «без бампа». Дельта к этому плану | `docs/ai-plans/…-insights-v2-design.md` | C1 | **Opus** | **Codex** (≤ 2 раунда) | нет |
| **I1** | dbt: `insight_candidates_v1`, `insight_novelty_v1`, `insight_ranked_v1`, расширение `today_decision`; модель воркера `hdbt_w_insight`, union публикации; тесты на golden | `experiments/dbt_metrics/models/insight_*`, `worker_insight_decisions.sql`, `macros/daily_decision_boundary.sql`, `scripts/tenant_aggregate_worker.py` | I0 | Sonnet | **Codex** (≤ 2) | нет |
| **I2** | Go: сбор `inputs` для `insight_day`; раздача `/api/today-insights`, Inbox (утро, вечер, sleep_update, guidance_change) из результата под `HEALTH_INSIGHTS_V2`; одно значение готовности; `explanation_key` и `verdict` в ответе | `internal/storage/decision_journal.go` и соседние, `internal/ui/handler.go` (todayInsights), `internal/notify/report.go`, `internal/notify/sleep_analysis_update.go`, `internal/api/types.go` | I1, шаг 1 | Sonnet | **Codex** (≤ 2: контракт API и Inbox) | нет |
| **I3** | AI-формулировка: один вызов, новая схема входа и выхода, детерминированный валидатор, фолбэк; утренний Inbox и Today используют её | `internal/ai/*` (новый `phrasing.go`), `internal/storage/ai_briefing.go`, `cmd/server/ai_insight_lifecycle.go` | I2 | Sonnet | ведущий | нет |
| **CUT** | Переключение: деплой, 2 дня сверки v2 и v1 в логах, включение флага, 14 дней наблюдения, замер **«после»** (Q1) | прод (только с разрешения) | I1–I3, Q1 «до» | ведущий | — | нет |
| **X1** | Удаления по §5.4 + бамп контракта (DROP `daily_insight_narrative_slots`) + передеплой воркеров | файлы из §5.4, `schema_contract*.go`, `SCHEMA_VERSION` | CUT + 7 дней без отката | Sonnet | **Codex** (≤ 2: бамп) | нет |
| **R1** | Релиз iOS: рендер `summary` и сворачивание (E3), имена из API вместо `Localizable.xcstrings` (C5), локализация `InsightPairView`, удаление сиротского ключа «Asleep» | `health-sync/health-sync/Explanation*.swift`, `MetricsView.swift`, `SleepStageLegend.swift`, `DashboardChartSupport.swift`, `InsightPairView.swift`, `Localizable.xcstrings` | E1, C3 | Sonnet | ведущий + xcodebuild-тесты | **да (отдельное «да» владельца)** |

**Параллельность.** Сразу стартуют Q1 и C1. Затем C2 и I0. Потом две ветки: C3, E1 и далее C4, E2, E4a; и I1 → I2 → I3. R1 собирается, когда E1 и C3 в main. Общие файлы закреплены за одним владельцем по очереди: `internal/ui/handler.go` (C3 → I2), `internal/api/openapi.go` (C3 → E1 → E4*), `tenant_aggregate_worker.py` (I1, потом X1).

---

## 7. Проверки

- **Unit и golden.**
  - C1: тесты генератора и линта, включая падение на запрещённом слове и на неполном языке.
  - E1/E4: golden-JSON каждого presenter'а на трёх языках. Тест «`summary` первый, порядок v1-блоков не изменился». Тест «released-декодер iOS (фикстура из `ExplanationModels.swift`) видит те же блоки, что раньше».
  - I1: dbt-тесты на golden-днях из I0: рост, падение, неправдоподобный скачок RHR −22 %, повтор находки в пределах cooldown, safety-override, день «всё как обычно», ночь без данных (кандидата нет).
  - I3: валидатор — лишнее число, чужой `finding_id`, запрещённое слово, превышение длины → фолбэк.
- **Контракты.** `make contract-generate && make contract-check`, `npm --prefix apps/web run contract:generate`, `scripts/check-client-routes.py --ios ../health-sync` (сначала подтянуть health-sync до `origin/main`). Все новые поля опциональны.
- **БД-интеграция.** Локальный Homebrew PG17 по рецепту из workspace `CLAUDE.md`: `HEALTH_DB_TESTS=1 … go test ./internal/storage/ ./internal/ui/ ./internal/api/`. Воркер: `scripts/check_tenant_aggregate_worker.py` с метрикой `insight_day`.
- **Тест «одно имя» (A4).** Go-тест обходит фикстуры `/api/metrics`, `/api/sections`, explanations, today-insights и тексты Inbox на трёх языках и сравнивает имена с каталогом.
- **Рубрика (A1–A3).** `go run ./cmd/insight_rubric --from <дата> --days 14 --profile admin --out <scratch>/rubric-before.json`. Источник — `report_history`, `inbox_items` и снимки `daily_insight_bundles`. Чтение прода — только read-only и только с разрешения владельца, либо по локальной копии. `cmd/ai_insight_eval` остаётся гейтом безопасности до X1, потом переводится на новую схему I3 или удаляется вместе с A2.
- **Ручная QA.**
  - Web: Today, «Почему?» для readiness, energy и RHR, Inbox утро и вечер; RU и SR.
  - iPhone 17 Pro (симулятор, затем свой телефон после релиза R1): released-сборка против нового сервера — ничего не сломано, доменные карточки раскрыты. Новая сборка — `summary` и свёрнутый уровень 3.
- **Сверка перед флагом (CUT).** 2 дня v2 считается рядом с v1. Сравниваем вердикты v2 и `today_decision`: `mode` обязан совпадать, потому что v2 его не меняет, а только выбирает причину.

---

## 8. Риски, откат, вне объёма

**Риски.**
- *Пороги отбора дают тишину или шум.* Защита: golden-дни в I0, 2 дня сверки, явная находка «всё как обычно». Пороги лежат в каталоге и правятся без кода Go.
- *Новизна прячет важное.* Safety-находки игнорируют cooldown; смена направления или величины снимает cooldown.
- *Тексты каталога на RU звучат как перевод.* Владелец смотрит выборку в C2; линт ловит латиницу и жаргон.
- *Released iOS ведёт себя иначе на новой форме.* Форма `/api/today-insights` не меняется; доменные `ai_insight` пропадают — ровно тот сценарий, который пакет 2 ревью 2026-11-09 уже сделал корректным. Это проверяется вручную released-сборкой до CUT.
- *Бамп контракта задевает воркеры.* Он один, в X1, по раннбуку; откат — `release.env.before-<sha>` и `worker.env.before-<sha>`.
- *Конфликт с программой fast-recompute* по `tenant_aggregate_worker.py` и номеру контракта. Один владелец файла по очереди; номер согласуется при старте X1.

**Откат.**
- До X1: выключить `HEALTH_INSIGHTS_V2` и перезапустить backend. Старые пути живы, воркер просто продолжает считать `insight_day` впустую.
- После X1: откат только roll-forward (revert PR удалений плюс обратный бамп не планируется). Поэтому X1 стартует не раньше, чем через 7 дней без отката.
- Explain v2 и каталог аддитивны: revert PR без последствий для released-клиентов.

**Вне объёма.**
- Шаг 1 (быстрые правки текста).
- Кнопка «полезно / непонятно» и таблица обратной связи (следующий этап; потребует DDL).
- Перевод readiness, energy и сна в dbt как источник правды: это программа fast-recompute. Здесь используется то, что уже опубликовано.
- Тексты синхронизации iOS (`SyncStatusView`), настройки уведомлений, недельный дайджест кроме имён метрик.
- Методология метрик и новые метрики; цели и контекст пользователя во входе LLM.

---

## 9. Запись об одобрении

- **Статус:** Draft, Revision 1. **Одобрение владельца: ожидается.**
- **Что прошу одобрить:** юниты Q1, C1–C4, E1, E2, E4a, I0–I3 как локальную работу в worktree с PR до squash-merge по правилам программы (Codex — только на I0, I1, I2, X1 и E4c, не больше 2 раундов).
- **Всегда отдельным «да»:**
  - чтение прода для замера рубрики «до» и «после»;
  - каждый деплой (backend, frontend, передеплой 5 воркеров);
  - включение `HEALTH_INSIGHTS_V2`;
  - X1 с бампом контракта;
  - релиз iOS R1.
- **Решения владельца, уже принятые и не переоткрываемые:** слоистое раскрытие объяснений с уровнем 1 из семантического слоя; один голос и один AI-вызов в день; инсайты как dbt-модели, Go только отдаёт, LLM только формулирует, при сбое — детерминированный фолбэк; удаление B1 и `computeInsights`; без поэтапной раскатки по тенантам; совместимость с released iOS.
- **Открытые вопросы владельцу:**
  1. Флаг глобальный (env) — подтвердить. Альтернатива — настройка тенанта, как у `readiness_explanation_enabled`.
  2. Вечерний отчёт: оставить «итог дня + новая находка» или убрать вечерний отчёт совсем, если нового нет?
  3. Кто вычитывает RU и SR тексты каталога в C2: владелец сам или достаточно выборки из 10 строк?
