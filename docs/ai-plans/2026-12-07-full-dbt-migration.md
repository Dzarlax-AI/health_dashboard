# План: полный перенос расчётов в dbt

**Revision 3 · Approved 2026-12-07 · In progress**

R1 — первая версия. R2–R3 — ответы на ревью Codex (раунды 1–2, REVISE): §4.2 переписан (без реестра в БД, версии формул — в коде релиза, честный откат v30, версионированные хэши и декодеры), якорь когорты сна, владельцы интеграционных правок, пропуски инвентаря. Ответы — §10.

База: `origin/main` @ `dfb2fcb1` (2026-12-07). Ветка плана `docs/full-dbt-migration`.

Этот план **продолжает** уже одобренные планы и не повторяет их:
- `2026-12-04-fast-full-recompute.md` (R9) и `…-implementation.md`: протокол публикации, оракул §4, контракт объяснения §9, вывод из эксплуатации §8, Phase 1 (readiness) и Phase 2 (recovery…Today в воркере). Здесь эти юниты только упоминаются по номерам.
- `2026-12-06-insights-explanations-semantic.md`: каталог, Explanations v2, `insight_day/1` (v29), удаления X1.
- `2026-11-22-dbt-all-derived-metrics.html`, `2026-11-24-full-dbt-publication.html`, `2026-11-24-dbt-serving-hardening.html`, `2026-11-22-readiness-hrv-dbt.html`: каталог 456 идентификаторов, `metric_read_v1`, паритет пяти архивов.

Новое здесь: полный инвентарь того, **что ещё считает Go и клиенты**, уровни владения формулой, единственный бамп контракта v30 и порядок параллельных юнитов.

## 1. Цель, рамки, приёмка

**Цель.** Каждое число, оценка, полоса, вход вердикта или сравнение, которое видит пользователь (web, iOS, Inbox/push, MCP), получает формулу из dbt. Go только собирает входы, читает результат, форматирует и локализует. Клиенты только отображают.

**Два уровня владения формулой** (вводятся этим планом):
- **L1 — формула в dbt.** Макрос или модель в `experiments/dbt_metrics` — единственное место формулы. Go может исполнять макрос inline (как сейчас readiness, energy, illness classifier), но своей арифметики не держит. Это критерий «dbt — единый слой расчётов».
- **L2 — результат публикует воркер.** Значение считается в `tenant_aggregate_worker.py` и читается из `hdbt_*`. Нужно для быстрого полного пересчёта и для объяснения «из той же публикации». Переход L1 → L2 идёт по Phase 1/2 плана fast-recompute и здесь не переписывается.

**Приёмка (наблюдаемая):**
1. Таблица владения (§3) — все строки в состоянии L1 или L2; в Go не осталось функции, которая повторяет формулу dbt (кроме test-оракула до юнита удаления).
2. Каждый перенос прошёл паритет: на фикстурах и на временной копии admin новая dbt-формула совпадает с прежней Go-формулой по ключу и типизированным полям (оракул §4 fast-recompute). Намеренное расхождение — только с записью в `docs/CALCULATION_UPDATES.md` и одобрением владельца.
3. Каждая **оценка или полоса** объяснима через `/api/explanations/{key}`; презентер не считает, он читает колонки dbt.
4. Правило «нет значения за сегодня → последнее значение и его дата с сервера» сохраняется в каждом перенесённом выводе (фикстура «сегодня пусто» в каждом юните).
5. Web и iOS не считают ни одной оценки, полосы, дельты или среднего (§3.6).
6. Не больше **одного** бампа контракта схемы (v30) на весь план.

**Вне объёма:** L2 для readiness/energy/illness/Today (это P1-c и Phase 2 fast-recompute), T1/T2/T5, медицинские изменения формул (кроме решений §5), релиз iOS (не требуется; см. §3.6).

**Каждое внешнее действие — отдельно:** деплой выполняется по workspace `CLAUDE.md` «Deploying Health» и уже разрешён владельцем для смёрженной зелёной работы. Отдельное «да» владельца нужно на: любую запись в прод-данные, переключение флага или режима (`dbt_decision_result_reads_v1`, `sleep_rollout_mode` и т. п.), релиз iOS/TestFlight, read-only запросы в прод-БД (§5, D6).

## 2. Что уже есть (проверено по коду `dfb2fcb1`)

- **Воркер публикует** только агрегаты (`hdbt_hourly_metrics`, `hdbt_daily_metrics`, `hdbt_step_state`) и решения в `hdbt_decision_results`: `readiness/3`, `energy_bank/4`, `today_decision/1`, `insight_day/1`. Для первых трёх воркер сверяет свой результат с Go-квитанцией (`decision_parity`), `insight_day` считает только dbt.
- **Триггер очереди решений** перечисляет пары метрика/версия жёстко: `hdbt_decision_inputs.sql:50,60`. Поэтому **каждая** новая версия формулы решения требует бампа контракта (так было v20, v27, v29).
- **Go исполняет макросы dbt inline** (пакет `dbtmetrics`, `go:embed`): readiness, energy bank/guidance/bands, illness classifier, SRI, сравнение сна, баланс сна, качество сна на дашборде, тренды карточек, статусы activity/cardio, wake candidate/confirmation, stress, personal baseline, chip baselines. Чтение опубликованного включается `dbt_decision_result_reads_v1` + `hdbt_state.shadow_enabled` (по памяти на 2026-12-03 — только у admin; **не перепроверено**, см. D6).
- **Большая часть остальных моделей** (`semantic_*`, `briefing_*`, `sleep_balance_*`, `native_*`) — shadow/parity за var-флагами, без читателя в проде.
- **Объяснения** есть для `readiness`, `energy`, `sleep_score`, `sleep_duration`, `resting_hr`, `hrv` (`internal/ui/explanation.go`, `internal/explain`).
- `SCHEMA_VERSION = 29` (`tenant_aggregate_worker.py:27`, `schema_contract.go:23`). Упоминаний «v30» в репозитории нет: v30 вводится этим планом.

## 3. Инвентарь: что ещё считает Go и клиенты

Обозначения: **G** — чистая Go-арифметика, dbt-аналога нет; **D** — дубль: формула есть в dbt, но Go держит свою копию в живом пути; **E** — dbt только повторяет значение, которое посчитал Go (квитанция). Риск: В/С/Н.

### 3.1 Readiness, headline, Today

| # | Что | Где | Сейчас | dbt есть? | Объяснение | Риск | Юнит |
|---|---|---|---|---|---|---|---|
| R1 | Headline: stress (≥2 из: RHR +5, сон <6,5 ч, HRV z ≤ −1, awake >0,5 ч), sleep_debt (<6,5 ч), max deviation (|z| ≥ 1, пороги `headlineMetricBounds`, warning при |z| ≥ 1,5) | `health/headline.go:53,101,155,196`; вызов `scoring.go:127` | G; ключ уходит в readiness-макрос и `today_decision` как вход (E) | нет; `readiness_score_v1` уже принимает `headline` | нет | **В**: управляет капом 65 и `signal_keys` | A2 |
| R2 | Каппинг после dbt-оценки: headline → 65, illness → 45/65, понижение recovery-секции | `headline.go:404,432`, `illness.go:265` | D (макрос умеет те же капы, Go передаёт пустой headline и капирует сам) | да | капы — да | С | A2 |
| R3 | Today guidance: illness, push_hard → moderate при неполной готовности, кап по неокончательному сну | `health/dashboard_guidance.go:6`; вызовы `storage/briefing.go:879`, `notify/daytime.go:104-105` | G; результат — вход `today_decision` (E) | нет | нет | **В**: финальное действие дня | A3 |
| R4 | Fallback режима дня 80/50 и домены, `dailyDecisionID` | `health/daily_decision.go:68,88,99` | D (`daily_decision_boundary.sql`) | да | — | С (дрейф) | A3 |
| R5 | Классификация evidence: HRV ≥4 → final, stale → provisional, `sleepQualityEvidence` = deep % (из-за этого `LowQuality` фактически никогда не true) | `storage/briefing.go:195-330` | G, вход readiness-макроса | нет | частично (caps) | **В** (скрытая семантика) | A2 + D3 |
| R6 | Объяснение readiness: z, эффективные веса, баллы компонентов, балл до капа; среднее 30 прошлых решений, вчера, movers, остаток | `storage/readiness_explanation_build.go:137-162,311-443`, `explain/readiness.go:234` | G поверх строк макроса | нет | это и есть объяснение | С | A4 |
| R7 | Полосы readiness (80/50) и `readinessEmoji` 60/75 (**рассогласовано**) | `readiness.go:464`, `notify/report.go:439` | G | полосы есть в макросе | — | Н (баг) | B4 |
| R8 | Energy после банка: clamp 0..100, drain ≥0, capacity = min(100, display+drain), `MorningLevel`, уровни 70/40/20 | `storage/briefing.go:752-833`, `health/types.go:529` | G | нет | energy — да | С | B3 |

### 3.2 Сон

| # | Что | Где | Сейчас | dbt есть? | Объяснение | Риск | Юнит |
|---|---|---|---|---|---|---|---|
| S1 | **Потребность во сне**: цель, иначе медиана ≥7 `available`+`final` ночей D−30..D−1 той же когорты (источник, эпоха, алгоритм) | `storage/insight_day.go:200-236` | G; dbt повторяет из квитанции (`worker_insight_decisions.sql:120`), Go-fallback bedtime в `insight/present.go:85` | нет (`sleep_duration_reference_v1` — **среднее**, другая величина) | нет | **В**: время отбоя | **V30** |
| S2 | Типичное пробуждение: медиана ≥7 `wake_time` за 14 дней | `storage/wake_detection.go:556`, legacy `typical_wake.go:24` | G; вход квитанции, кап утреннего отчёта | нет | нет | С | **V30** (квитанция), B6 (утренний кап) |
| S3 | Секция сна: средняя 3 ночей, баллы 7/6/5 ч, deep 15/10 %, awake <0,5 ч, SRI ≥75 или SD ≤0,5 ч, статус good/fair/low, заметки ±5 %, deep/REM % | `health/sleep.go:8-220` | G | статус есть в `briefing_sections`, но без входов сна | нет | С | B1 |
| S4 | Полоса качества сна 80/60/40 | `health/daily_insights.go:3830`, `explain/sleepscore.go:75,135` | G | нет | sleep_score — да, полоса — Go | Н | B1 |
| S5 | «3 из 4 последних ночей короче обычного» (B0) | `health/completed_night_sleep.go:180` | G | нет | нет | С | X1 insights-плана (удаляется вместе с `daily_insights`); проверить в B5 |
| S6 | Эффективность сна по ночи | `health/recovery_stability.go:136` для `/api/sleep/nights` | **D** (`recovery_sleep_assessment_v1.sql`) | да | нет | С (две формулы) | A6 |
| S7 | Z сна для illness (≥7 ночей) | `storage/local_shadow_readiness.go:265` | G | нет | нет | С | A5 |
| S8 | Слияние served/legacy сна, выбор источника | `sleep_rollout_serving.go:163`, `sleep_go_projection.go:125` | выбор, не формула | — | — | — | вне (Phase 2 / M-S2) |

### 3.3 Секции, карточки, alerts

| # | Что | Где | Сейчас | dbt есть? | Объяснение | Риск | Юнит |
|---|---|---|---|---|---|---|---|
| C1 | Recovery-секция: 7 дней против 8+, порог HRV SD/base 3–15 %, RHR −2/+3 %, 0,75/0,4 | `health/readiness.go:5` | G (макрос `briefing_sections` считает recovery, но Go не передаёт входы и игнорирует) | частично | нет | С | B1 |
| C2 | Activity/cardio: заметки и тренды (3 дня против окна, SpO₂ 95/92, дыхание 12–20); `overallStatus` | `activity.go:5`, `cardio.go:3`, `scoring.go:187` | статусы — dbt inline, тексты/тренды — G | статусы да | нет | Н | B1 |
| C3 | Alerts: дыхание и температура |среднее 7 − база 8–30| > 2 SD, CV HRV >15 % | `health/alerts.go:16` | G, пересекается с illness и находками `insight_day` | нет | нет | С (противоречия) | D2 → B5 |
| C4 | Legacy insights (шаги 5 из 7, ×1,2/×0,95, сон в активные дни, overtraining) | `health/insights.go:32` | G; вечер при `Verdict == nil`, MCP | `briefing_signals_v1` (shadow) — только корреляция | нет | С | D2 → B5 |
| C5 | Тренды карточек, недельный сон, качество сна дашборда | `storage/briefing_metric_trends.go` | L1 (макросы inline); Go `formatTrend` — fallback | да | — | Н | удалить fallback в B7 |
| C6 | Снимок карточек: carry-forward RHR/температуры | `storage/queries.go writeDashboardSnapshot` | G | нет | — | Н | B2 (после #371, `latest_values.go`) |

### 3.4 Illness

| # | Что | Где | Сейчас | Риск | Юнит |
|---|---|---|---|---|---|
| I1 | Стадия сигналов: z по метрикам (1,0/1,5/2,0), кластер SpO₂, устойчивый HR, autonomic prodrome, persistence; 30-дневные mean/SD, median/MAD каналов, objective-pattern дни | `health/illness.go:56,316-560`, `storage/illness_evidence.go` (~1 100 строк) | G; только итоговая классификация — dbt inline | **В** по объёму | A5 (L1); L2 — Phase 2.8 |

### 3.5 Insight, отчёты, уведомления, MCP

| # | Что | Где | Сейчас | Юнит |
|---|---|---|---|---|
| N1 | Предварительный кап push_hard → moderate, `staleVerdict`, `dropTrend`, `DayPart` 12/19, `pastBedtime` | `insight/present.go:403,519,663,121,99` | G — **решение вердикта в коде презентации** | V30b (после #371) |
| N2 | `deriveUpdateReason`, `watchSilent` 36 ч | `storage/insight_day.go:449,519` | G | V30b |
| N3 | Баннеры свежести 36/36/24 ч, `staleDays`, кап утреннего отчёта | `notify/report.go:326-451` | G | B6 |
| N4 | Дневные уведомления: смена режима только через сон; допуск 1 мин в `sleep_update` | `notify/daytime.go:36`, `sleep_analysis_update.go:35` | G (пересчитывает guidance в Go) | A3 (daytime читает guidance из dbt) |
| N5 | Недельный дайджест: счётчики качества, пропущенные ночи, часы без часов | `notify/digest.go`, `storage/weekly_quality.go:27` | G (SQL-счётчики) | B6 |
| N6 | MCP: `compare_periods` change_pct, `find_anomalies` (z ≥ σ, без защиты SD = 0), недельные суммы, рекорды, `summarize_metric`, `workout_stats` | `mcpserver/tools.go:117,211,273,347`, `storage/queries.go` | G | A7 |
| N7 | `NewMetricDataSummary` (avg/min/max), `NewReadinessChange` | `api/sleep_nights.go` и соседние | G (простые агрегаты для API) | A6 (summary в макрос) |

### 3.6 Клиенты

iOS почти полностью отображает серверное (HealthKit-агрегация только для отправки). **Релиз iOS не нужен**: все новые поля аддитивные, iOS их не обязан читать.

| # | Клиент | Что считает | Где | Серверное поле (новое, опциональное) | Юнит |
|---|---|---|---|---|---|
| W1 | web | «% от обычного» для шагов: сегодня ÷ среднее до 30 дней, ≥8 точек, гейдж min(100, %) | `features/health-detail/model.ts:53-63` | `activity_vs_usual {value, baseline_avg, baseline_days, pct_of_usual, progress_pct, date}` в секции activity | B2 + W-b |
| W2 | web | кольцо сна при отсутствии оценки = длительность / 9 ч (выдуманная цель) | `features/sleep/SleepPage.tsx:119-120` | `sleep_quality.progress_pct` по цели или нет кольца | W-b |
| W3 | web | покрытие фаз ночи (coarse/partial/complete, допуск 0,08 ч), «unspecified», in-bed | `features/sleep/model.ts:28-121` | перейти на `/api/sleep/nights` + `coverage`, `in_bed_hours`, `stage_pct` | A6 + W-b |
| W4 | web ↔ iOS | заполнение кольца Energy: web = `current`, iOS = `current/capacity` (**расходятся**) | `dashboard/model.ts:91`, `EnergyPage.tsx:144`; iOS `TodaySections.swift:90` | `energy_bank.fill_pct` | B3 + W-b (D5) |
| W5 | web | плитка сна: оценка или длительность; показывает среднее `total_avg` вместо последней ночи | `dashboard/model.ts:102-123` | `sleep_tile {mode, value, date}` | B2 + W-b |
| W6 | web | статистика графика метрики (avg/min/max/sum), в режиме по источникам — среднее по всем источникам | `features/metrics/catalog.ts:466-492` | рисовать `summary`; добавить `summary.sum` и сводки по источникам | A6 + W-b |
| W7 | web | сравнение с прошлым периодом (оверлей) | `MetricDetailPage.tsx:399-422` | опционально `compare=previous_period` | отложено |
| W8 | web | список SUM/AVG-метрик захардкожен | `catalog.ts:187-226` | `native_agg` в каталоге метрик | W-b |
| W9 | web | график сна в деталях метрики заполняет отсутствующие фазы нулём | `catalog.ts:229-265`, `MetricDetailPage.tsx:370` | ночи и покрытие из `/api/sleep/nights` | W-b |

Мелочь (оси, масштаб графиков, clamp 0..100 для отрисовки) остаётся на клиентах: это не расчёт смысла.

### 3.7 Мёртвые Go-двойники (только пробы и тесты)

`ComputeReadinessScore`, `computeReadiness*`, `ComputeSleepQualityBreakdown`, `computeSleepAnalysis`, `computeLegacyEnergyBank`, `DrainV2`, `AsymptoticCapacity`, `ChooseVerdictV2`, `ApplyStressFlagVerdictOverride`, `ComputeIllnessSuspicion`, `CalculateSleepDurationBalance`, `CanonicalizeCompletedNight`. Используются `cmd/readiness_probe`, `cmd/illness_probe`, тестами паритета. Удаляются в B7, оракулы заменяются golden-фикстурами (`fixtures/expected.json`).

## 4. Архитектура переноса

### 4.1 Протокол одного L1-переноса (шаблон для исполнителя)

1. **Макрос** `experiments/dbt_metrics/macros/<name>_v1.sql` + Go-обёртка с `go:embed` в **своём** файле `experiments/dbt_metrics/<name>.go` (без правки общих файлов). Колонки и NULL против 0 описаны в `.yml`. Макрос возвращает и значение, и шаги для объяснения (как `readiness_score_v1`).
2. **Паритет до переключения:** табличный тест «Go-функция (оракул) == макрос на PostgreSQL» на фикстурах: пустая история, граница порога, DST, пропуск сегодняшнего дня (правило «последнее значение и дата»), поздняя правка. Целые и enum — точно, float — допуск `1e-9`, явный в тесте.
3. **Переключение вызова** на макрос в том же PR; Go-функция остаётся **только** в `_test.go` как оракул (переносится в тестовый файл).
4. **Объяснение:** если результат — оценка или полоса, презентер в `internal/explain` читает шаги макроса; ключ добавляется в `explanation_key` enum (OpenAPI, аддитивно).
5. **Проверки:** `go test ./...` по затронутым пакетам, DB-тесты на локальном PG17 (рецепт workspace `CLAUDE.md`), `make contract-check`, `make web-check` при изменении API.
6. **Прод-паритет** (после деплоя, read-only, с разрешения владельца, D6): сравнение старой и новой формулы за всю историю каждого тенанта на копии — как в `2026-11-24-full-dbt-publication`. Расхождение без объяснения блокирует удаление оракула (B7).

### 4.2 Бамп v30 — единственный в плане

v30 выкатывается **двумя релизами**; бамп контракта — только в первом.

**Релиз V30-1 (бамп 29 → 30, поведение не меняется).**
1. **Триггер очереди без белого списка версий.** Сейчас `hdbt_decision_inputs.sql:48-63` ставит в очередь только пары `(energy_bank,4)`, `(readiness,3)`, `(today_decision,1)`, `(insight_day,1)`, миграционный backfill повторяет тот же список. В том же журнале лежат и архивные квитанции других метрик (`wake_segments/2`, `wake_confirmation/2`, `personal_baseline/1` — `wake_detection.go:774`, `sustained_hr_load_range_writer.go:588`), их в очередь ставить нельзя. Поэтому в v30 триггер фильтрует по **имени** метрики решения (`energy_bank`, `readiness`, `today_decision`, `insight_day`) и пропускает **любую версию**. Какие версии поддерживаются, решает **код релиза** (константа в воркере и в Go), а не строки в БД: реестра нет, tenant-роль не может «разрешить» формулу, аудит контракта не ослабляется. Квитанция неподдерживаемой версии получает `blocked_reason = 'unsupported_formula'` — видно в очереди, поддерживаемые не блокируются. **Миграционный backfill не меняется:** ставит в очередь только прежние четыре пары, архив не трогается. **Эффект:** следующие версии формул (`insight_day/3`, `readiness/4`, `today_decision/2`) требуют только релиза воркера и backend; бамп нужен только для новой метрики решения.
   - Приёмка: миграция непустого v29-тенанта (с архивными `wake_*`/`personal_baseline` квитанциями) — состав очереди до и после совпадает, поддерживаемое решение публикуется, архив не попадает в очередь.
2. **Воркер и backend понимают `insight_day/1` и `/2`:** выбор из очереди группами по `(metric, formula_version)` **до** `LIMIT` (селекторы — `tenant_aggregate_worker.py:42,1017`, оба `union` — `:1200-1203,1230-1234`); отдельные модели и проверки целостности для `/1` и `/2` (сейчас проверка прибита к `/1`, `:70,1212-1219`); Go-хэш включает версию, читатель и декодер принимают обе (`insight_day.go:97,315-317,335,422-425`, `insight/result.go:94`). Backend **продолжает писать `/1`**.
3. **Отложенные квитанции не теряются:** тест «A→B→A» с одинаковой и разной `policy_rev`, смешанной пачкой `/1`+`/2`, точным чтением и чтением доставленного, возобновлением отложенных.

**Релиз V30-2 (без бампа).** Backend пишет `insight_day/2`: потребность во сне (S1) и типичное пробуждение (S2) считает dbt из сырья квитанции.
- Квитанция несёт: **якорную ночь** дня D (или последнюю), даже со статусом `insufficient_history`, — она задаёт когорту (источник, эпоха, алгоритм), как сейчас (`insight_day.go:189-205`); ночи D−30..D−1 с полями `{date, hours, status, finalization, source, epoch, algorithm}`; локальные минуты `wake_time` за 14 дней; `sleep_goal_h` (настройка — вход, не расчёт).
- `insight_sleep_need_v1.sql`: цель, иначе медиана ≥ 7 ночей `available` + `final` той же когорты в D−30..D−1; при чётном числе — среднее двух средних, округление до 3 знаков (как `insight.Round3`); `basis goal|usual|none`, `n`. `insight_typical_wake_v1.sql`: ≥ 7 значений за 14 дней, при чётном числе — **верхняя** средняя (как `wake_detection.go:579-589`).
- `worker_insight_decisions.sql` берёт их вместо полей квитанции; результат `/2` публикует `sleep_need {hours, basis, n, window}` и `typical_wake_min`.
- Определение остаётся **медианой** (D4), не средним `sleep_duration_reference_v1`.
- **Время отбоя до публикации.** Сейчас `present.go:85-94` считает отбой из полей квитанции, если результата ещё нет. После V30-2 отбой берётся только из опубликованного результата; пока его нет (секунды–минуты после захвата или при выключенном захвате), строки отбоя нет (D8). Записывается в `docs/CALCULATION_UPDATES.md`. `present.go` не меняется: `insight_day.go` заполняет прежние поля `SleepNeedH`/`TypicalWakeMin` из результата.
- **Паритет `/2` не следует из зелёной очереди** (для `insight_day` воркер проверяет целостность, а не сравнивает с Go). Отдельный тест: типизированный вывод `/2` и отрисованный текст отбоя == прежняя Go-реализация на фикстурах (смена источника в день D, 6 и 7 пригодных ночей, приоритет цели, чётное число ночей, верхняя средняя пробуждения, отбой до публикации) и на копии admin за всю историю.

**Откат.** Образы v29 **не** откатывают тенант v30: воркер и backend требуют точного совпадения маркера (`tenant_aggregate_worker.py:27-28,712-717`, `tenants/manager.go:349,377`), понижение контракта запрещено (`schema_contract.go:547-551`). Поэтому:
- откат V30-2 — релиз V30-1 (пишет `/1`, читает обе версии);
- откат V30-1 — только roll-forward исправлением на v30; восстановление БД из бэкапа 03:00 теряет записи после миграции, не планируется и требует отдельного «да»;
- V30-1 не меняет поведения и до деплоя прогоняется реальными бинарями: v30-backend + v30-воркер на тенанте v30 со смешанной очередью.

### 4.3 Где L1 упирается в L2

`today_decision` и `readiness` сверяют результат воркера с Go-квитанцией (`decision_parity`). Когда headline (A2) и guidance (A3) переходят в макросы, квитанция по-прежнему несёт их как входы, а воркер пересчитывает режим. Перенос самих headline/guidance в воркер (чтобы квитанция несла сырьё, а не готовый ключ) — это `readiness/4` и `today_decision/2` в Phase 1/2.9 fast-recompute; с генерическим триггером v30 они не потребуют бампа.

## 5. Решения владельца (нужны до старта соответствующих юнитов)

| # | Вопрос | Рекомендация | Блокирует |
|---|---|---|---|
| D1 | Триггер без белого списка версий в v30 (фильтр по имени метрики), поддерживаемые версии — в коде релиза (§4.2) | Да: один бамп сейчас вместо бампа на каждую новую формулу | V30-1 |
| D2 | Alerts (C3) и legacy insights (C4) | insights.go — удалить (вечер уже читает `insight_day`, MCP получает находки `insight_day`); alerts: дыхание и температуру перенести в находки `insight_day` (там уже есть ночные дыхание и SpO₂), CV HRV — удалить | B5 |
| D3 | `sleepQualityEvidence` кладёт deep % в «качество», из-за чего кап «низкое качество сна» фактически не срабатывает (R5) | Перенести как есть (паритет), исправление — отдельной сменой формулы `readiness/4` с записью в CALCULATION_UPDATES | A2 |
| D4 | Потребность во сне — медиана (сейчас) или среднее (как эталон сравнения) | Медиана, без изменения поведения | V30-2 |
| D8 | Строка «время отбоя» до публикации результата (§4.2): пропадает на секунды–минуты | Принять | V30-2 |
| D5 | Заполнение кольца Energy: `current/100` (web) или `current/capacity` (iOS) | `current/capacity`, как в выпущенном iOS: iOS не меняется | B3 |
| D6 | Read-only запросы в прод-БД для прод-паритета и проверки флагов чтения опубликованного у тенантов | Разрешить read-only (`default_transaction_read_only=on`) на время плана | шаг 6 §4.1, B7 |
| D7 | Параллельность | До 7 исполнителей одновременно (по слову владельца «в параллель везде, где можешь») | все волны |

## 6. Юниты и распределение моделей

**Роли.** Ведущий (Opus) — брифы, контракты, приёмка diff, разрешение конфликтов, деплой. Исполнители — Sonnet по умолчанию, Haiku для механики. Codex (локальный, read-only) — только V30-1/V30-2 и A5, ≤ 2 раунда, дальше решает ведущий. Один юнит = свой worktree от свежего `origin/main` = один PR; перед PR — rebase на main.

**Занятые файлы.** Пока открыт #371 (latest value with date) и #369, их файлы не трогаем: `internal/health/{scoring,sleep,activity,cardio,readiness,types,aligned_daily,i18n_*}.go`, `internal/storage/{briefing,latest_values,queries,local_shadow_readiness}.go`, `internal/insight/present.go`, `internal/notify/report.go`, `internal/ui/{handler,sections}.go`, `internal/api/sleep_detail.go`, весь `apps/web/src/features/{dashboard,sleep,metrics,energy,health-detail}`, `metric_presentation.yml`. Юниты волны A сделаны так, чтобы их не касаться; где точка вызова лежит в таком файле, переключение вызова переносится в волну B.

**Общие файлы — один владелец за раз:** `contracts/openapi.json` и `apps/web/src/api/generated/schema.ts` — регенерируются после rebase каждым PR, мёрж строго по очереди; `schema_contract*.go`, `tenant_aggregate_worker.py`, `hdbt_decision_inputs.sql` — только V30-1 → V30-2; ключи объяснений (`internal/explain/view.go:61`, `internal/ui/explanation.go`, `internal/api/openapi.go:377`) — по очереди A4 → E-need → B1 → B3.

### Волна A — сразу после одобрения, все параллельно (7 исполнителей)

| Юнит | Что | Владеет файлами | Исполнитель | Ревью | Приёмка |
|---|---|---|---|---|---|
| **V30-1** | §4.2 релиз 1: триггер без белого списка (бамп 30), обе версии `insight_day` в воркере и Go, backend пишет `/1` | `internal/storage/sql/hdbt_decision_inputs.sql`, `schema_contract*.go`, `experiments/dbt_metrics/scripts/tenant_aggregate_worker.py` + тесты воркера, `models/insight_*`, `worker_insight_decisions.sql`, `internal/storage/insight_day.go`, `internal/insight/{inputs,result}.go` | Sonnet | **Codex ≤ 2** + ведущий | поведение не меняется; смешанная очередь и A→B→A (§4.2 п. 3); `unsupported_formula` виден; реальные бинари v30 на тенанте v30; CI `dbt-worker` зелёный |
| **V30-2** | §4.2 релиз 2: `insight_day/2` (S1, S2), сразу после V30-1 | те же файлы, что V30-1 (тот же исполнитель, отдельный PR) | Sonnet | **Codex** (общий лимит 2 раунда на V30) + ведущий | паритет `/2` по §4.2; отбой до публикации — по D8 |
| **E-need** | Объяснение `sleep_need` (facts: основа, n ночей, окно, медиана; читает результат `/2`) | `internal/explain/sleepneed.go` (новый), `internal/explain/view.go`, `internal/ui/explanation.go`, `internal/api/openapi.go` | Haiku | ведущий | после A4 и V30-2; ключ в OpenAPI аддитивный |
| **A2** | Headline (R1), капы (R2), классификация evidence (R5) — макросы `headline_v1`, `readiness_evidence_v1`; readiness-макрос получает реальный headline; Go-капы удаляются в B1 | новые `macros/headline_v1.sql`, `macros/readiness_evidence_v1.sql`, `experiments/dbt_metrics/headline.go`, `…/readiness_evidence.go`, тесты паритета в `internal/storage/headline_sql_test.go`; `internal/health/headline.go` (кап illness остаётся в `illness.go` у A5 и переносится в макрос в B1) | Sonnet | ведущий | паритет на фикстурах (каждая ветка stress/sleep_debt/deviation, границы порогов, пустой день); **переключение вызова** — в B1 после #371 |
| **A3** | Today guidance (R3) и fallback режима (R4) — макрос `today_guidance_v1`; `daytime.go` читает guidance через тот же путь | `macros/today_guidance_v1.sql`, `experiments/dbt_metrics/today_guidance.go`, `internal/health/{dashboard_guidance,daily_decision}.go`, `internal/notify/daytime.go`, новый `internal/storage/today_guidance_sql.go` | Sonnet | ведущий | паритет: illness × push_hard × provisional × not-final; `dailyDecisionID` не меняется для тех же входов; переключение в `briefing.go:879` — в B1 |
| **A4** | Объяснение readiness (R6): z, эффективные веса, баллы компонентов, балл до капа (`readiness_explanation_build.go:137-162,443`), сравнения со вчера и с базой, movers — макрос `readiness_explanation_v1`; Go только упорядочивает блоки | `macros/readiness_explanation_compare_v1.sql`, `experiments/dbt_metrics/readiness_explanation.go`, `internal/storage/readiness_explanation_build.go`, `internal/explain/readiness.go` | Sonnet | ведущий | golden G1–G5 из #333 без изменений; `VerifyReadinessExplanation` проходит |
| **A5** | Стадия сигналов illness (I1, S7) — цепочка макросов `illness_channels_v1 → illness_signals_v1` поверх `personal_baseline_stats`; классификатор уже dbt | `macros/illness_*_v1.sql` (новые), `experiments/dbt_metrics/illness_signals.go`, `internal/storage/illness_evidence.go`, `internal/health/illness.go` (весь файл) | Sonnet | **Codex ≤ 2** + ведущий | паритет сигналов, паттерна и persistence на фикстурах и на копии admin за всю историю; `local_shadow_readiness.go` переключается в B1 |
| **A6** | `/api/sleep/nights`: эффективность из `recovery_sleep_assessment_v1` (S6), новые поля `coverage`, `in_bed_hours`, `stage_pct`. Макрос `metric_summary_v1` (avg/min/max/**sum**, по источникам) только **готовится** с паритетом; переключение `summary` и `readiness change` в `internal/ui/handler.go:1292,1314` — в B2 | `internal/api/sleep_nights.go`, `internal/ui/sleep_nights.go`, `internal/api/*summary*`, `experiments/dbt_metrics/metric_summary.go`, `macros/metric_summary_v1.sql`, `health/recovery_stability.go` (удаление `ComputeSleepEfficiency` из живого пути), OpenAPI | Sonnet | ведущий + CI | эффективность совпадает с прежней на фикстурах; новые поля опциональные; `make contract-check` |
| **A7** | MCP-аналитика (N6) — макросы `period_compare_v1`, `metric_anomalies_v1` (с защитой SD = 0), `weekly_summary_v1`, `personal_records_v1` | `internal/mcpserver/tools.go`, `internal/mcpserver/workouts_tools.go`, `internal/storage/workouts.go` (статистика тренировок), `macros/mcp_*_v1.sql`, `experiments/dbt_metrics/mcp_analytics.go` | Haiku | ведущий | ответы инструментов байт-в-байт на фикстурах, кроме случая SD = 0 (теперь без NaN — отмечено в CALCULATION_UPDATES) |

### Волна B — после мёржа #371/#369 и соответствующего юнита A

| Юнит | Что | Зависит от | Исполнитель | Ревью |
|---|---|---|---|---|
| **B1** | Переключение вызовов A2/A3/A5 в `scoring.go`, `briefing.go`, `local_shadow_readiness.go`; секции sleep/recovery/activity/cardio (S3, S4, C1, C2) — расширить `briefing_sections` входами сна и HRV/RHR, заметки и тренды — макрос `briefing_section_notes_v1`; объяснения `section_sleep`, `section_recovery` | #371, A2, A3, A5 | Sonnet | ведущий |
| **B2** | `activity_vs_usual` (W1), `sleep_tile` (W5), carry-forward карточек (C6) — сервер, с датой последнего значения; переключение `summary` и `readiness change` в `handler.go` на макрос A6 | #371 | Sonnet | ведущий |
| **B3** | Energy после банка (R8) в макрос `energy_display_v1`; `fill_pct` (W4, D5) | #371 | Haiku | ведущий |
| **B4** | Полосы и эмодзи readiness из макроса (R7), рассогласование 60/75 устраняется | #371 | Haiku | ведущий |
| **B5** | D2: удаление `insights.go`; перенос alerts дыхания/температуры в находки `insight_day` (новая версия политики, без бампа при D1 = да); проверка, что B0 (S5) удалён в X1 insights-плана | D2, V30-2 | Sonnet | ведущий |
| **B6** | Свежесть (N3), утренний кап по типичному пробуждению (S2) из `insight_day/2`, дайджест (N5) — макрос `data_freshness_v1` | #371, V30-2 | Sonnet | ведущий |
| **V30b** | Решения в презентации (N1, N2) переходят в `insight_day/3`: предварительный кап, `staleVerdict`, `dropTrend`, `update_reason`, `watch_silent`; `present.go` только форматирует | V30-2, #371 | Sonnet | **Codex ≤ 2** |
| **W-b** | Web: W1–W6, W8, W9 читают серверные поля; клиентская арифметика удаляется | A6, B2, B3 | Haiku | ведущий + `make web-check` |
| **B7** | Удаление Go-двойников §3.7 и оракулов волны A, когда прод-паритет (D6) чистый; `cmd/readiness_probe`, `cmd/illness_probe` — на макросы или удалить; fallback `formatTrend` | все A и B, D6 | Sonnet | ведущий |

### Волна C — L2 и прод (каждый прод-шаг с «да» владельца)

- Включение чтения опубликованного (`dbt_decision_capture_v1`, `dbt_decision_result_reads_v1`, `shadow_enabled`) у всех тенантов — **переключение флага, отдельное «да»** (если D6 покажет, что не у всех).
- P1-c и Phase 2 fast-recompute (`readiness/4`, `today_decision/2`, illness 2.8, Today 2.9) — по тому плану; благодаря v30 без бампов контракта.

### Порядок

```mermaid
flowchart LR
  OK[Одобрение] --> V301[V30-1] & A2 & A3 & A4 & A5 & A6 & A7
  V301 --> V302[V30-2]
  V302 & A4 --> EN[E-need]
  M371[#371/#369 в main] --> B1 & B2 & B3 & B4 & B6 & V30b
  A2 & A3 & A5 --> B1
  V302 --> B5 & B6 & V30b
  A6 & B2 & B3 --> WB[W-b]
  B1 & B2 & B3 & B4 & B5 & B6 & V30b & WB --> B7
  D6[прод-паритет, D6] --> B7
```

Деплой: каждый смёрженный зелёный PR выкатывается по `CLAUDE.md`; V30-1 и V30-2 — с передеплоем пяти воркеров (V30-1 — через гейт с бампом контракта). Волна A без V30 не меняет поведение (паритет), её можно катить пачкой.

### Бриф исполнителю (шаблон)

Цель и приёмка из таблицы; база — свежий `origin/main`; протокол §4.1; занятые файлы — запрещены; владеемые файлы — список юнита; проверки — §7; запрещено: commit/push в чужие ветки, изменение SCHEMA_VERSION (кроме V30), правка общих файлов не своего юнита, любые прод-действия. Вернуть: изменённые файлы, выводы проверок, отклонения, открытые вопросы.

## 7. Проверки

| Требование | Проверка | Ожидание |
|---|---|---|
| Паритет формулы | табличный тест «оракул Go == макрос» на PG17 (локально по рецепту workspace, в CI — DB-тесты) | точное совпадение целых/enum, float ≤ 1e-9 |
| «Последнее значение с датой» | фикстура «сегодня пусто» в каждом юните | значение прошлого дня и его `date`, не 0 и не среднее |
| Контракт API | `make contract-check`, `npm --prefix apps/web run contract:generate` | только аддитивные поля |
| Маршруты клиентов | `scripts/check-client-routes.py --ios ../health-sync` (health-sync на `origin/main`) | без расхождений |
| v30 | `TestHDBTWorkerPinsTenantContract`, CI job `dbt-worker`, `check_tenant_aggregate_worker.py`, `test_insight_day.py` + кейсы §4.2 п. 3; паритет `/2` против Go (§4.2) | зелёные; смешанная очередь обработана; вывод `/2` и текст отбоя совпадают |
| Объяснимость | `/api/explanations/{key}` для каждого нового ключа воспроизводит показанное значение | совпадение |
| Web | `make web-check` | зелёный, клиентская арифметика удалена (grep по W1–W8) |
| Прод-паритет (D6) | read-only сравнение старой и новой формулы за всю историю пяти тенантов на копии | 0 необъяснённых расхождений |
| После деплоя | логи backend и воркеров: `{"status": "idle", "consecutive_failures": 0}`, брифинг admin визуально | без ошибок |

Ручная проверка: web Today/Сон/Метрики/Energy у admin после W-b; iOS — что прежние экраны показывают те же числа (без релиза).

## 8. Риски и откат

- **Скрытая семантика в Go** (R5, headline, guidance): паритет на фикстурах и на всей истории; без него оракул не удаляется.
- **v30 и смешанная очередь:** откат по §4.2 — V30-2 откатывается на V30-1; V30-1 образами v29 не откатывается (маркер), только roll-forward. Поэтому V30-1 не меняет поведения и проверяется реальными бинарями до деплоя.
- **Триггер без белого списка версий:** очередь получает квитанции неподдерживаемых версий метрик решений (архив других метрик — нет); они видимы как `unsupported_formula` и не блокируют поддерживаемые. Авторитет формулы — только код релиза.
- **Конфликты с параллельными сессиями** (#371, #369, insights X1): rebase перед каждым PR; занятые файлы не трогаются в волне A.
- **Производительность inline-макросов** в брифинге: замер p50/p95 `/api/health-briefing` до и после B1 на копии admin; рост > 20 % — стоп и оптимизация до мёржа.
- **Откат L1-юнита** — revert PR: Go-оракул ещё в тестах, вернуть его в живой путь тривиально до B7.

## 9. Одобрение и журнал

- **Требует одобрения:** Revision 3 целиком; решения D1–D8.
- **Уже разрешено владельцем:** деплой смёрженной зелёной работы по `CLAUDE.md`.
- **Отдельное «да»:** прод-запросы (D6), любые записи в прод-данные, флаги и режимы, релиз iOS/TestFlight.

## 11. После переноса: научный аудит методик (решение владельца 2026-12-07)

**Когда:** после волн A/B и B7 (все формулы в одном месте — dbt, Go-копий нет) и после того, как полный пересчёт стал дешёвым (H1). Тогда любую правку методики можно проверить пересчётом всей истории.

**Зачем:** методики (readiness, Energy, сон, стресс, illness, базы и пороги) собирались по разным статьям; нужно актуализировать их по свежей литературе и проверить, что каждая формула корректна с точки зрения физиологии и статистики.

**Исходные материалы в репозитории:** `SCORING.md`, `STRESS_MEASUREMENT.md`, `ENERGY_BANK.md`, `ENERGY_BANK_V2_2_DRAFT.md`, `READINESS_REDESIGN_*.md`, `docs/ai-plans/2026-06-01-illness-suspicion-mcp-evidence.html`, `docs/ai-plans/2026-09-10-evidence-grounded-ai-insights.html` — в них около 40 ссылок на публикации.

**Как (черновик, отдельный план и одобрение перед стартом):**
1. **Реестр методик.** Для каждого макроса dbt: что считает, константы и пороги, какой источник это обосновывает, какое утверждение источника используется. Пробелы — «порог без источника».
2. **Глубокое исследование — модель Fable** (по слову владельца), по доменам параллельно: HRV и RHR (окна, нормировка, ln-RMSSD против SDNN, веса), сон (длительность, стадии, регулярность, потребность во сне), нагрузка и Energy, стресс, illness (дыхание, температура, SpO₂, пороги z), базы и робастная статистика (медиана/MAD, минимальные n). Для каждого: что нового с даты исходного источника, консенсус, ограничения носимых устройств.
3. **Вердикт по каждой формуле:** подтверждена / устарела / не обоснована / ошибка, с ссылками.
4. **Проверка на своих данных:** предлагаемые изменения прогоняются на копиях пяти профилей; сравнение с имеющимися метками (чек-ины, отметки болезни, обратная связь по пробуждению) — стала ли методика лучше предсказывать, а не только «по статье».
5. **Изменения** — только с одобрения владельца по каждой формуле: бамп `formula_version`, запись в `docs/CALCULATION_UPDATES.md`, полный пересчёт, обновлённые объяснения (в объяснение добавляется блок «на чём основано» со ссылками).

**Границы:** приложение не ставит диагнозов; аудит проверяет обоснованность wellbeing-оценок, а не превращает их в медицинские. Независимую проверку выводов Fable делает вторая модель (Codex или Opus) по тем же источникам.

## 10. Ответы на ревью Codex

**Раунд 1 (REVISE: 3 CRITICAL, 3 WARNING, 1 NOTE):**
- CRITICAL: образы v29 не откатывают тенант v30 — принято. §4.2 «Откат»; V30 разбит на V30-1 (бамп без смены поведения) и V30-2 (без бампа).
- CRITICAL: строки реестра в БД не могут авторизовать формулу — принято. Реестра нет, поддерживаемые версии в коде релиза, триггер без белого списка, `unsupported_formula`.
- CRITICAL: воркер различает `policy_rev`, а не версию формулы — принято. Выбор по `(metric, version)` до `LIMIT`, версионированные хэш, декодер и модели, тесты §4.2 п. 3.
- WARNING: якорь когорты и правила медиан — принято. Якорная ночь в квитанции, верхняя средняя для пробуждения, отбой до публикации (D8).
- WARNING: интеграционные правки без владельца — принято. E-need — отдельный юнит после A4; переключение `summary`/`readiness change` в `handler.go` — в B2.
- WARNING: пропуски инвентаря — принято. R6 расширен, W9 добавлен, A7 владеет `workouts_tools.go` и `storage/workouts.go`.
- NOTE: ссылки на воркер и оракул паритета — исправлены; паритет `/2` — отдельный тест против Go.

**Раунд 2 (REVISE: 2 CRITICAL):**
- CRITICAL: в R2 при правке выпал кусок плана (склейка строк) — исправлено: R2 пересобран от R1.
- CRITICAL: триггер без фильтра поставил бы в очередь архивные квитанции `wake_*`/`personal_baseline` — принято: фильтр по имени метрики решения, любая версия; backfill миграции без изменений; приёмка на непустом v29-тенанте.
- По `decision_parity` блокеров нет; отдельный тест `/2` против Go подтверждён как нужный.
- Лимит в 2 раунда исчерпан; дальше решает ведущий.

### Журнал выполнения

**2026-12-07, ночь (ведущий, владелец спит; деплой смёрженного зелёного — предодобрен).**
- Смёржено: #377 A2, #376 A3, #378 A7, #381 A4, #382 A6, #379 B4, #383 B3, #384 (паритет A2 теперь реально идёт в CI: хелпер требовал `READINESS_TEST_DSN`, а CI даёт только `PG*`), #387 A5, #380 V30-1, #388 B2, #389 V30-2.
- Codex: V30 — 2 раунда (V30-1: 3 WARNING исправлены, «/2 уже в V30-1» не принято — модель `/2` это V30-2; при откате `/2` ждёт как `unsupported_formula`). A5 — 2 раунда (NaN в истории ломал сериализацию; SD не бит-в-бит с Go на пороге z=2; NaN→0 давал ложный сигнал; лишние запросы; тесты паритета не шли в CI) — всё исправлено.
- Деплой 093c6fe3 (03:29–03:35 UTC): гейт — миграция 5/5 на контракт v30, аудит 0 находок; пять воркеров на образе V30-2 (idle, 0 ошибок); frontend healthy. Бэкапы: `release.env.before-093c6fe3`, `worker.env.before-093c6fe3`. Перед этим ведущая сессия выкатила 2e8eeade (A2–A7 без бампа).
- Отклонения: A4 — выбор «двигателей» (порог 0,5, топ-3) и классификация базы остались в Go (нужно поле контракта) → B7. B3 — `Level()` сохраняет пороги для legacy-пути без снимка → B7. A5 — NaN-нагрузка больше не даёт ложного продромального сигнала (в проде нагрузка конечна). B1 часть 1 (#390): метод сигнала сна `daily_scores_mean_std:local_shadow_sleep`; каппы R2 → `readiness/4`.
- Инцидент: неудачный `git worktree add` + цепочка команд сдвинули локальный `main` основной копии на ветку V30-1; возвращено `reset --keep` на прежний HEAD (0d6c273f), неотслеживаемый файл не тронут.
- В работе: B1 часть 2 (секции), E-need, B5, B6, W-b.

- **2026-12-07.** Владелец добавил §11: после полного переноса — глубокий научный аудит методик (Fable), актуализация по свежей литературе.

- **2026-12-07.** Владелец одобрил Revision 3 и решения D1–D8 «как предложено» («Да, делай как предложено»). D6 (read-only запросы в прод-БД) разрешён этим одобрением. Запущена волна A: V30-1, A2–A7 параллельно (Sonnet; A7 — Haiku).
- **2026-12-07.** Предложение владельца: прогонять серверные фразы через AI ради читаемости и вариативности. Обсуждается отдельно (не входит в r3).

**2026-12-07, день и вечер (ведущий исполнения; деплой — через сессию «Расчеты, БД и dbt ревью»).**
- **Смёржено.**
  - #394 B5. Недельные сдвиги из insight_day стали Alerts, включая сдвиги, не попавшие в карточки. Фикстура округлена до 1e-9 (FMA на arm64).
  - #401 V30b. insight_day/3 с блоком `presentation`: правила вердикта считает dbt, Go только форматирует. Codex — 2 раунда, все находки исправлены.
  - #408 B7b. «Двигатели» объяснения (топ-3 и остаток ≥0,5) и состояние базы считает dbt. Закрыто отклонение A4. Добавлены защиты от непредставимых чисел в макросах `/2`/`/3` подъёма и потребности во сне.
  - #409 G1. `readiness_capped` и `cap_key` вместо ложного `readiness_pending`. Новое состояние домена `deviation` вместо пустого `omitted`. `InsightModelsRevision` → `insight_models_v2`. Codex — 1 раунд.
  - #410 B7a. Удалены двойники illness, `cmd/readiness_probe`, fallback `formatTrend` и Go-пороги уровня Energy (закрыто отклонение B3).
  - #412 B7c. Удалены двойники readiness, сна и брифинга, а также opt-in архивные оракулы (их заменяет D6).
  - #415 B7d. Удалены двойники Energy, вердикта и заголовков.
  - Во всех B7 оракулы заменены golden-фикстурами (`experiments/dbt_metrics/fixtures/golden/`, хелпер `internal/goldenfix`), все кейсы сохранены.
- **D6.** Прод-паритет чистый на всех 5 профилях: 27 сравнений, 0 расхождений, float-разница ≤1,4e-14. Харнесс #400 закрыт без мержа: он локальный, opt-in, свою задачу выполнил.
- **Деплой** (ведущая сессия).
  - d22b3efe (B5).
  - ce680d74 (#407–#410 с воркерами), гейт pass, воркеры idle, ошибок 0.
  - #412 и #415 уходят ближайшими релизами. Это удаление мёртвого кода: контракт, `SCHEMA_VERSION` и `policy_rev` не меняются.
- **Отклонения и остатки.**
  - Пиннинговано одно расхождение: NaN-активность в старом Go давала stale, в макросе слагаемое активности просто выпадает. В проде активность конечна.
  - Сознательно оставлены:
    - `internal/insight/present_oracle_test.go` и `LegacyPresentation` — пока читаются результаты `/2`;
    - Go-оракул отображения в `energy_display_sql_test.go`;
    - `dashboard_guidance_oracle_test.go`.
  - Предложение для владельца (не сделано): если поменялся только текст причины, показывать время более свежего расчёта вместо «Утренняя оценка · HH:MM».
- §3.7 закрыт: Go-копий формул вне тестовых оракулов, перечисленных выше, нет.
