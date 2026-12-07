# План: полный перенос расчётов в dbt

**Revision 1 · Draft · Требует одобрения владельца**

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
| R6 | Сравнения объяснения readiness: среднее 30 прошлых решений, вчера, movers, остаток | `storage/readiness_explanation_build.go:311-430`, `explain/readiness.go:234` | G поверх строк макроса | нет | это и есть объяснение | С | A4 |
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

v30 делает две вещи:
1. **Генерический триггер очереди решений.** `hdbt_decision_inputs.sql` ставит в очередь **любую** квитанцию с `metric` из реестра `hdbt_decision_metrics(metric, formula_version, authority)` вместо захардкоженных пар. Реестр заполняет миграция контракта (как ACL-объекты), воркер берёт из него селекторы и ветки `union` вместо хардкода (`tenant_aggregate_worker.py:966-974`). Неизвестная метрика → строка `blocked_reason = 'unknown_metric'`, а не тихий пропуск. **Эффект:** следующие версии формул (`readiness/4`, `today_decision/2`, `insight_day/3` в этом плане и в Phase 2) не требуют бампа контракта — только строки реестра, которые пишет штатный `migrate-contract` без DDL… **Открытый вопрос для Codex:** можно ли менять строки реестра без смены checksum контракта, не ослабив аудит. Если нельзя — реестр становится частью checksum и каждая новая формула всё равно бампает контракт; тогда v30 оставляет только п. 2, а A2/A3/V30b переходят на inline-L1 без новой версии квитанции до следующего бампа Phase 2.
2. **`insight_day/2`**: потребность во сне (S1) и типичное пробуждение (S2) считает dbt из ночей квитанции. Квитанция вместо готовых `sleep_need_h`/`typical_wake_min` несёт сырьё: ночи D−30..D−1 с полями `{date, hours, status, finalization, source, epoch, algorithm}` (часть уже есть в `in.Series["sleep_duration"]`), значения `wake_time` за 14 дней и `sleep_goal_h` (настройка — вход, не расчёт). Новая модель `insight_sleep_need_v1.sql` (медиана, когорта, `basis goal|usual|none`, `n`) и `insight_typical_wake_v1.sql`. `worker_insight_decisions.sql` берёт их вместо квитанции. Результат `insight_day/2` публикует `sleep_need {hours, basis, n, window}` и `typical_wake_min` — для объяснения `sleep_need`.
   - Определение сохраняется **медианой** (как сейчас в Go), а не средним `sleep_duration_reference_v1` (D4).
   - Совместимость: воркер на v30 обслуживает квитанции `insight_day/1` (старые) по прежнему пути, пока они есть в очереди; Go пишет `/2` только после деплоя v30.

Деплой v30 — по `CLAUDE.md` шаг 6: backend через гейт, затем пять dbt-воркеров. Отдельного «да» на прод-флаги v30 не требует (флагов нет), но идёт только после зелёного CI и ревью.

### 4.3 Где L1 упирается в L2

`today_decision` и `readiness` сверяют результат воркера с Go-квитанцией (`decision_parity`). Когда headline (A2) и guidance (A3) переходят в макросы, квитанция по-прежнему несёт их как входы, а воркер пересчитывает режим. Перенос самих headline/guidance в воркер (чтобы квитанция несла сырьё, а не готовый ключ) — это `readiness/4` и `today_decision/2` в Phase 1/2.9 fast-recompute; с генерическим триггером v30 они не потребуют бампа.

## 5. Решения владельца (нужны до старта соответствующих юнитов)

| # | Вопрос | Рекомендация | Блокирует |
|---|---|---|---|
| D1 | Генерический триггер решений в v30 (§4.2 п. 1) | Да: один бамп сейчас вместо бампа на каждую новую формулу | V30 |
| D2 | Alerts (C3) и legacy insights (C4) | insights.go — удалить (вечер уже читает `insight_day`, MCP получает находки `insight_day`); alerts: дыхание и температуру перенести в находки `insight_day` (там уже есть ночные дыхание и SpO₂), CV HRV — удалить | B5 |
| D3 | `sleepQualityEvidence` кладёт deep % в «качество», из-за чего кап «низкое качество сна» фактически не срабатывает (R5) | Перенести как есть (паритет), исправление — отдельной сменой формулы `readiness/4` с записью в CALCULATION_UPDATES | A2 |
| D4 | Потребность во сне — медиана (сейчас) или среднее (как эталон сравнения) | Медиана, без изменения поведения | V30 |
| D5 | Заполнение кольца Energy: `current/100` (web) или `current/capacity` (iOS) | `current/capacity`, как в выпущенном iOS: iOS не меняется | B3 |
| D6 | Read-only запросы в прод-БД для прод-паритета и проверки флагов чтения опубликованного у тенантов | Разрешить read-only (`default_transaction_read_only=on`) на время плана | шаг 6 §4.1, B7 |
| D7 | Параллельность | До 7 исполнителей одновременно (по слову владельца «в параллель везде, где можешь») | все волны |

## 6. Юниты и распределение моделей

**Роли.** Ведущий (Opus) — брифы, контракты, приёмка diff, разрешение конфликтов, деплой. Исполнители — Sonnet по умолчанию, Haiku для механики. Codex (локальный, read-only) — только V30 и A5, ≤ 2 раунда, дальше решает ведущий. Один юнит = свой worktree от свежего `origin/main` = один PR; перед PR — rebase на main.

**Занятые файлы.** Пока открыт #371 (latest value with date) и #369, их файлы не трогаем: `internal/health/{scoring,sleep,activity,cardio,readiness,types,aligned_daily,i18n_*}.go`, `internal/storage/{briefing,latest_values,queries,local_shadow_readiness}.go`, `internal/insight/present.go`, `internal/notify/report.go`, `internal/ui/{handler,sections}.go`, `internal/api/sleep_detail.go`, весь `apps/web/src/features/{dashboard,sleep,metrics,energy,health-detail}`, `metric_presentation.yml`. Юниты волны A сделаны так, чтобы их не касаться; где точка вызова лежит в таком файле, переключение вызова переносится в волну B.

**Общие файлы — один владелец за раз:** `contracts/openapi.json` и `apps/web/src/api/generated/schema.ts` — регенерируются после rebase каждым PR, мёрж строго по очереди; `schema_contract*.go`, `tenant_aggregate_worker.py`, `hdbt_decision_inputs.sql` — только V30; `internal/ui/explanation.go` и enum ключей — A4 → (A6, B1, B3) по очереди.

### Волна A — сразу после одобрения, все параллельно (7 исполнителей)

| Юнит | Что | Владеет файлами | Исполнитель | Ревью | Приёмка |
|---|---|---|---|---|---|
| **V30** | §4.2: реестр и генерический триггер, `insight_day/2` (S1, S2), объяснение `sleep_need`. `present.go` не трогается: `insight_day.go` заполняет прежние поля `SleepNeedH`/`TypicalWakeMin` для презентации из опубликованного результата | `internal/storage/sql/hdbt_decision_inputs.sql`, `schema_contract*.go`, `internal/tenants/*` (только если нужно для реестра), `experiments/dbt_metrics/scripts/tenant_aggregate_worker.py` + тесты воркера, `models/insight_*`, `worker_insight_decisions.sql`, `internal/storage/insight_day.go`, `internal/insight/{inputs,result}.go`, новый `internal/explain/sleepneed.go` | Sonnet | **Codex ≤ 2** + ведущий | смешанная очередь `/1`+`/2`; A→B→A; медиана == прежняя Go-медиана на фикстурах и копии admin; `bedtime` не изменился; неизвестная метрика блокируется с причиной; CI воркера зелёный |
| **A2** | Headline (R1), капы (R2), классификация evidence (R5) — макросы `headline_v1`, `readiness_evidence_v1`; readiness-макрос получает реальный headline; Go-капы удаляются | новые `macros/headline_v1.sql`, `macros/readiness_evidence_v1.sql`, `experiments/dbt_metrics/headline.go`, `…/readiness_evidence.go`, тесты паритета в `internal/storage/headline_sql_test.go`; `internal/health/headline.go` (кап illness остаётся в `illness.go` у A5 и переносится в макрос в B1) | Sonnet | ведущий | паритет на фикстурах (каждая ветка stress/sleep_debt/deviation, границы порогов, пустой день); **переключение вызова** — в B1 после #371 |
| **A3** | Today guidance (R3) и fallback режима (R4) — макрос `today_guidance_v1`; `daytime.go` читает guidance через тот же путь | `macros/today_guidance_v1.sql`, `experiments/dbt_metrics/today_guidance.go`, `internal/health/{dashboard_guidance,daily_decision}.go`, `internal/notify/daytime.go`, новый `internal/storage/today_guidance_sql.go` | Sonnet | ведущий | паритет: illness × push_hard × provisional × not-final; `dailyDecisionID` не меняется для тех же входов; переключение в `briefing.go:879` — в B1 |
| **A4** | Сравнения объяснения readiness (R6) — макрос `readiness_explanation_compare_v1`; Go только упорядочивает блоки | `macros/readiness_explanation_compare_v1.sql`, `experiments/dbt_metrics/readiness_explanation.go`, `internal/storage/readiness_explanation_build.go`, `internal/explain/readiness.go` | Sonnet | ведущий | golden G1–G5 из #333 без изменений; `VerifyReadinessExplanation` проходит |
| **A5** | Стадия сигналов illness (I1, S7) — цепочка макросов `illness_channels_v1 → illness_signals_v1` поверх `personal_baseline_stats`; классификатор уже dbt | `macros/illness_*_v1.sql` (новые), `experiments/dbt_metrics/illness_signals.go`, `internal/storage/illness_evidence.go`, `internal/health/illness.go` (весь файл) | Sonnet | **Codex ≤ 2** + ведущий | паритет сигналов, паттерна и persistence на фикстурах и на копии admin за всю историю; `local_shadow_readiness.go` переключается в B1 |
| **A6** | `/api/sleep/nights`: эффективность из `recovery_sleep_assessment_v1` (S6), новые поля `coverage`, `in_bed_hours`, `stage_pct`; `summary` метрик (avg/min/max/**sum**, по источникам) — макрос `metric_summary_v1` (N7, для W6) | `internal/api/sleep_nights.go`, `internal/ui/sleep_nights.go`, `internal/api/*summary*`, `experiments/dbt_metrics/metric_summary.go`, `macros/metric_summary_v1.sql`, `health/recovery_stability.go` (удаление `ComputeSleepEfficiency` из живого пути), OpenAPI | Sonnet | ведущий + CI | эффективность совпадает с прежней на фикстурах; новые поля опциональные; `make contract-check` |
| **A7** | MCP-аналитика (N6) — макросы `period_compare_v1`, `metric_anomalies_v1` (с защитой SD = 0), `weekly_summary_v1`, `personal_records_v1` | `internal/mcpserver/tools.go`, `macros/mcp_*_v1.sql`, `experiments/dbt_metrics/mcp_analytics.go` | Haiku | ведущий | ответы инструментов байт-в-байт на фикстурах, кроме случая SD = 0 (теперь без NaN — отмечено в CALCULATION_UPDATES) |

### Волна B — после мёржа #371/#369 и соответствующего юнита A

| Юнит | Что | Зависит от | Исполнитель | Ревью |
|---|---|---|---|---|
| **B1** | Переключение вызовов A2/A3/A5 в `scoring.go`, `briefing.go`, `local_shadow_readiness.go`; секции sleep/recovery/activity/cardio (S3, S4, C1, C2) — расширить `briefing_sections` входами сна и HRV/RHR, заметки и тренды — макрос `briefing_section_notes_v1`; объяснения `section_sleep`, `section_recovery` | #371, A2, A3, A5 | Sonnet | ведущий |
| **B2** | `activity_vs_usual` (W1), `sleep_tile` (W5), carry-forward карточек (C6) — сервер, с датой последнего значения | #371 | Sonnet | ведущий |
| **B3** | Energy после банка (R8) в макрос `energy_display_v1`; `fill_pct` (W4, D5) | #371 | Haiku | ведущий |
| **B4** | Полосы и эмодзи readiness из макроса (R7), рассогласование 60/75 устраняется | #371 | Haiku | ведущий |
| **B5** | D2: удаление `insights.go`; перенос alerts дыхания/температуры в находки `insight_day` (новая версия политики, без бампа при D1 = да); проверка, что B0 (S5) удалён в X1 insights-плана | D2, V30 | Sonnet | ведущий |
| **B6** | Свежесть (N3), утренний кап по типичному пробуждению (S2) из `insight_day/2`, дайджест (N5) — макрос `data_freshness_v1` | #371, V30 | Sonnet | ведущий |
| **V30b** | Решения в презентации (N1, N2) переходят в `insight_day/3`: предварительный кап, `staleVerdict`, `dropTrend`, `update_reason`, `watch_silent`; `present.go` только форматирует | V30, #371 | Sonnet | **Codex ≤ 2** |
| **W-b** | Web: W1–W6, W8 читают серверные поля; клиентская арифметика удаляется | A6, B2, B3 | Haiku | ведущий + `make web-check` |
| **B7** | Удаление Go-двойников §3.7 и оракулов волны A, когда прод-паритет (D6) чистый; `cmd/readiness_probe`, `cmd/illness_probe` — на макросы или удалить; fallback `formatTrend` | все A и B, D6 | Sonnet | ведущий |

### Волна C — L2 и прод (каждый прод-шаг с «да» владельца)

- Включение чтения опубликованного (`dbt_decision_capture_v1`, `dbt_decision_result_reads_v1`, `shadow_enabled`) у всех тенантов — **переключение флага, отдельное «да»** (если D6 покажет, что не у всех).
- P1-c и Phase 2 fast-recompute (`readiness/4`, `today_decision/2`, illness 2.8, Today 2.9) — по тому плану; благодаря v30 без бампов контракта.

### Порядок

```mermaid
flowchart LR
  OK[Одобрение] --> V30 & A2 & A3 & A4 & A5 & A6 & A7
  M371[#371/#369 в main] --> B1 & B2 & B3 & B4 & B6 & V30b
  A2 & A3 & A5 --> B1
  V30 --> B5 & B6 & V30b
  A6 & B2 & B3 --> WB[W-b]
  B1 & B2 & B3 & B4 & B5 & B6 & V30b & WB --> B7
  D6[прод-паритет, D6] --> B7
```

Деплой: каждый смёрженный зелёный PR выкатывается по `CLAUDE.md`; V30 — с передеплоем пяти воркеров. Волна A без V30 не меняет поведение (паритет), её можно катить пачкой.

### Бриф исполнителю (шаблон)

Цель и приёмка из таблицы; база — свежий `origin/main`; протокол §4.1; занятые файлы — запрещены; владеемые файлы — список юнита; проверки — §7; запрещено: commit/push в чужие ветки, изменение SCHEMA_VERSION (кроме V30), правка общих файлов не своего юнита, любые прод-действия. Вернуть: изменённые файлы, выводы проверок, отклонения, открытые вопросы.

## 7. Проверки

| Требование | Проверка | Ожидание |
|---|---|---|
| Паритет формулы | табличный тест «оракул Go == макрос» на PG17 (локально по рецепту workspace, в CI — DB-тесты) | точное совпадение целых/enum, float ≤ 1e-9 |
| «Последнее значение с датой» | фикстура «сегодня пусто» в каждом юните | значение прошлого дня и его `date`, не 0 и не среднее |
| Контракт API | `make contract-check`, `npm --prefix apps/web run contract:generate` | только аддитивные поля |
| Маршруты клиентов | `scripts/check-client-routes.py --ios ../health-sync` (health-sync на `origin/main`) | без расхождений |
| v30 | `TestHDBTWorkerPinsTenantContract`, CI job `dbt-worker`, `check_tenant_aggregate_worker.py`, `test_insight_day.py` + новые кейсы `/1`→`/2` | зелёные; смешанная очередь обработана |
| Объяснимость | `/api/explanations/{key}` для каждого нового ключа воспроизводит показанное значение | совпадение |
| Web | `make web-check` | зелёный, клиентская арифметика удалена (grep по W1–W8) |
| Прод-паритет (D6) | read-only сравнение старой и новой формулы за всю историю пяти тенантов на копии | 0 необъяснённых расхождений |
| После деплоя | логи backend и воркеров: `{"status": "idle", "consecutive_failures": 0}`, брифинг admin визуально | без ошибок |

Ручная проверка: web Today/Сон/Метрики/Energy у admin после W-b; iOS — что прежние экраны показывают те же числа (без релиза).

## 8. Риски и откат

- **Скрытая семантика в Go** (R5, headline, guidance): паритет на фикстурах и на всей истории; без него оракул не удаляется.
- **v30 и смешанная очередь:** старые квитанции `/1` обрабатываются старым путём; откат — прежний `release.env` и `worker.env.before-<sha>` (шаг 7 `CLAUDE.md`). После первой записи `/2` откат backend возможен, т. к. v29-воркер такие квитанции пропустит — **проверяется тестом A→B→A** до деплоя.
- **Генерический триггер ослабляет аудит** — открытый вопрос Codex (§4.2); при «нельзя» — запасной вариант без реестра.
- **Конфликты с параллельными сессиями** (#371, #369, insights X1): rebase перед каждым PR; занятые файлы не трогаются в волне A.
- **Производительность inline-макросов** в брифинге: замер p50/p95 `/api/health-briefing` до и после B1 на копии admin; рост > 20 % — стоп и оптимизация до мёржа.
- **Откат L1-юнита** — revert PR: Go-оракул ещё в тестах, вернуть его в живой путь тривиально до B7.

## 9. Одобрение и журнал

- **Требует одобрения:** Revision 1 целиком; решения D1–D7.
- **Уже разрешено владельцем:** деплой смёрженной зелёной работы по `CLAUDE.md`.
- **Отдельное «да»:** прод-запросы (D6), любые записи в прод-данные, флаги и режимы, релиз iOS/TestFlight.

_Журнал выполнения — заполняется по ходу работ._
