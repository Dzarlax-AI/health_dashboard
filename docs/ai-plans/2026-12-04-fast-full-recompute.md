# План: dbt как единый слой расчётов — быстрый полный пересчёт и объяснимость

**Revision 4 · Draft · Требует одобрения**

База: `origin/main` @ `c285303` (#320 partial parse воркера; aggregate contract 9; schema contract 27). Формат исполнения как в `2026-12-03-review-remediation.md`: юнит = ветка/PR, отдельный worktree, ревьюер на реальный diff.

**История ревизий.**
- R1: оптимизация Go по окнам и параллелизму.
- R2: Go batch-движок скоринга.
- **R3 (решение владельца):** dbt — единственный слой расчётов, включая скоринг. Go отвечает за ingest, API, оркестрацию (запустить dbt, дождаться публикации) и provenance. Go batch-движок как цель снят. От R1/R2 остаются граф горизонтов (теперь в meta моделей dbt), харнесс, гейт эквивалентности и опасности детерминизма.
- **R4:** Phase 0 = фреймворк выката, обобщённый из выката сна (PR #280/#286). Его первый шаг — довести сон с prepare до serve на проде как доказательство работоспособности. Phase 1 = пилот readiness на этом фреймворке.

## 1. Цели и критерии

1. **H1.** Полный пересчёт крупнейшего тенанта (admin: ~3 500 дней с 2014 года, `metric_points` ~3,6 ГБ) на VPS (4 vCPU, 7 ГБ, load ~1,1, пять тенантных воркеров) занимает **< 1 ч**, стретч — ≤10–15 мин.
2. **H2.** Свежесть после sync: опубликованные пересчитанные оценки — p50 ≤ 15 с, p95 ≤ 60 с. В промежутке читатели получают «published clean + live для dirty».
3. **E1. Объяснимость — первоклассное требование.** Пользователь видит, почему у него такая оценка: входы, baselines, компоненты, веса, вклады и что сдвинуло оценку против вчера и против baseline, с версией формулы.
4. **X1. Эксперименты.** Вариант модели прогоняется на всей истории в shadow, сравнивается с текущим и продвигается без записи в серверные таблицы.
5. **Одна точка изменения.** Формула меняется в одной модели или макросе. Go не дублирует математику.

**Гейт для каждого перевода писателя.** dbt-владелец побайтово равен текущей Go-реализации:
- на fuzz-фикстурах за несколько лет;
- на shadow-diff всей истории на проде (только с разрешения).

Если результат расходится намеренно, это бамп версии формулы, запись в CALCULATION_UPDATES.md и пересчёт.

**Вне объёма (на каждое нужно отдельное разрешение):** commit/push/PR/merge, деплой и передеплой воркеров, прогоны и флаги на проде, релиз iOS (`health-sync`), смена семантики «локальной даты».

## 2. Факты и инвентарь dbt-аналогов

**Стоимость сейчас** (локально, мс/день): sustained 304 (`hrAwakeBaselineSQL` 234; после P1 ≈ 95), aggregates 113, recovery 30, chronic 28, acute 10, derived 7, passive 7, baseline 2. На проде полный rebuild admin занимает 1,2–3,5 ч, множитель m = 2,5–7 (glibc `en_US.utf8`, диапазонные сравнения TEXT). Путь: `cache_maintenance_runner.go:37-161`, ~1,2–1,4 млн запросов.

**Ключевой вывод инвентаря.** Математика формул уже живёт в **общих dbt-макросах**: Go исполняет их в рантайме через `dbtmetrics.*SQL` (`macro_body.go`), то есть одна точка изменения формулы уже есть. Не хватает трёх вещей:
- **нативной сборки входов** в dbt (окна, выбор сэмплов, eligibility, эпохи, wake-окна). Сейчас её делает Go, а модели в основном **переигрывают захваченные Go-входы** (`hdbt_decision_inputs`, pilot captures);
- **публикации** результатов воркером;
- **чтения** опубликованного набора серверными читателями.

Воркер сейчас запускает только `+daily_metrics`, `metric_read_v1` и decision-replay (`tenant_aggregate_worker.py:403-407`).

| Область | dbt-модели | Входы | Статус | Пробелы до владения |
|---|---|---|---|---|
| Агрегаты | `retained_metric_points`, `step_hour_state`, `hourly_metrics`, `daily_metrics` | нативные (`metric_points`, `health_records`) | **владелец в воркере**. Читатели: шаги (флаг, admin), hourly-чарты и daily-каталог (admin, «всё или ничего») | Full-history режим (батч 16 дней); перевод читателей; вывод Go-rebuild |
| Сон | `native_night_calendar_v1`, `native_sleep_*`, `semantic_sleep_day/intervals/continuity/quality/stages_v1`, `semantic_main_night_metrics_v1`, `sleep_duration_reference_v1` (view с v13), `sleep_duration_balance_v1`, `sleep_regularity_index_v1`, `sleep_architecture_*`, `wake_candidate_v1`/`wake_confirmation_v1` | частично нативные; зависят от Go-таблиц `completed_night_sleep` (`completed_night_sleep.go:38`), `sleep_stage_day`; SRI, архитектура и wake — replay | shadow и parity в CI (`semantic_*_test.go`), воркер их не запускает | Нативная сборка `completed_night_sleep` (выбор эпизода — stateful); запуск в воркере |
| HRV | `semantic_hrv_observation/night/daily_v1`, `semantic_hrv_workout*`, `hrv_receipt_points_v1` | нативные плюс `completed_night_sleep` / `daily_hrv` | shadow | Как у сна |
| Personal baselines | `personal_baseline_v1`, `hrv_fixed_window_baseline_v1` | replay (captures + receipts) | макрос исполняется Go в проде | Нативные окна выборок (`baselineSampleSource`), DST-окна |
| Sustained / stress | `stress_hour_z_v1` | replay `captured_inputs` | только часовой z | **Нет**: awake-HR baseline, load, flags, `baseline_hr_overnight` |
| Recovery / passive / acute / chronic | `chip_baseline/targets/feature_windows/recovery_sleep/calibration/display_v1`, `native_feature_replay_v1`, `recorded_feature_decision_v1`, `archived_target/features/naive_baseline_v1` | replay `chip_captures` и receipts | chip-макросы исполняются Go | Нативная сборка фич и таргетов (форвард-окна +3/+14), EWMA (180/45, lookback 540), эпохи; публикация `target_snapshots`/`feature_snapshots`/`naive_baselines` |
| Readiness | `semantic_readiness_score_v1`, `semantic_readiness_hrv_component_v1`, `captured_readiness_component_v1`, `hdbt_readiness_decisions` | replay (`readiness_score_inputs`, receipts) | decision-replay в воркере (admin) | Нативные входы HRV/RHR/sleep и baselines за 30 дней; illness как вход |
| Energy | `semantic_energy_bank_v3`, `semantic_energy_guidance_v1`, `semantic_energy_legacy_v1`, `worker_energy_decisions` | replay (`energy_capture`, receipts) | солвер исполняется Go (`energyRunSQL`); replay в воркере (admin) | Нативные 21-дневные runs из `daily_metrics` + sustained; EOD-цепочка |
| Illness | `illness_suspicion_v1`, `captured_illness_evidence_v1` | replay | shadow | Stateful-классификатор; нативные каналы |
| Today / брифинг | `worker_today_decisions`, `briefing_*_v1` | replay | admin | После скоринга |

**Вывод:**
- Агрегаты готовы к владению.
- Сон и HRV ближе всех, но упираются в Go-таблицу `completed_night_sleep`.
- Формулы скоринга готовы как макросы, но входы собирает Go.
- Для sustained и awake-HR baseline моделей нет вообще. Это самая дорогая часть пересчёта.

## 3. Целевая архитектура

```text
metric_points ─► dbt (воркер тенанта, всегда запущен)
                  агрегаты ─► baselines ─► sustained ─► recovery/passive/acute ─► chronic
                       └──► сон/HRV ─► readiness ─► Energy EOD ─► Today/брифинг
                  каждый скоринг-узел ─► score_explanation (единый контракт)
                  публикация по поколению (hdbt_state.source_generation) ─► pg_notify
Go: ingest → hdbt_dirty; API читает published (+ live overlay для dirty); оркестрация; provenance
```

- **Граф = DAG dbt плюс горизонты в `meta` модели**: `meta: {back_days, forward_days, formula_version, owner_since}`. Значения из кода (R1, проверены):

  | Узел | Back | Forward |
  |---|---|---|
  | агрегаты | 2 (halo шагов 4) | 2 |
  | baseline_hr_overnight | 0 | 1 |
  | sustained | 0 | 31 |
  | recovery, passive | 3 | 540 |
  | acute | 3 | 180 |
  | chronic | 17 | 540 (транзитивно) |
  | readiness | 0 | 30 |
  | energy | 0 | 20, транзитивно ~52 |

  Воркер раскрывает dirty D в `[D − Back*, min(today, D + Forward*)]` по транзитивному замыканию из `manifest.json`. Это обобщение текущих `date_window(days, 2)` / `date_window(days, 4)` (`tenant_aggregate_worker.py:216-217`). Если у модели нет meta, используется широкое окно `[min − 17, today]`; тест проверяет наличие meta у каждой опубликованной модели.
- **Полный rebuild** = `dbt build --full-refresh --select <узел>+`: set-based по всей истории, материализация во временные relations и атомарная публикация по поколению.
- **Инкрементальный путь** = те же модели на раскрытом множестве дат (текущий механизм `hdbt_i_*`).
- **Version-scoped**: бамп `formula_version` узла запускает `--select узел+`.
- **Провенанс**: в ответах опциональное поле источника (`go`/`dbt`), как 4-d remediation, плюс `formula_version` и `generation`.

**Рекуррентная математика в SQL:**
- **EWMA.** Пользовательский агрегат `health_ewma(value float8, alpha float8 [, eligible bool])` через `CREATE AGGREGATE` с состоянием `(s, initialized)`. Используется как оконная функция `OVER (ORDER BY day ROWS BETWEEN 539 PRECEDING AND CURRENT ROW)`.
  - Текущий `windowEWMA` (`sub_score_window_helpers.go:105`) на каждое t заново проходит окно `max(3N, 90)` с клиппингом по эпохе. Поэтому нужен фрейм, а не бесконечная цепочка: 3 500 × 540 переходов ≈ 2 млн, это секунды.
  - Клиппинг по эпохе — `PARTITION BY`/фильтр по `source_epoch`.
- **Цепочки «вчера → сегодня»** (Energy). Солвер `energy_bank_v3` уже итерирует 21-дневное окно на каждый run. Set-based: runs × days через LATERAL. Если появится настоящая цепочка состояния, агрегат с состоянием станет оконной функцией с `ROWS UNBOUNDED PRECEDING`.
- **Скользящие медианы и перцентили.** `percentile_cont` в PG не бывает оконной функцией, поэтому используется **LATERAL-подзапрос на 30-дневное окно** на дату (≈ 3 500 × ≤500 значений). Для awake-HR медиана 5-мин минимумов считается один раз на час (модель `hr_hour_stats`), окно читает часы, а не сырые точки.
- **Где живут функции.** В schema contract (`MigrateSchemaContractContext`, бамп `SchemaContractVersion` и `SCHEMA_VERSION`/`SCHEMA_CHECKSUM` воркера, видны в `tenant_isolation --mode audit`). dbt-макросы только оборачивают вызов. Создавать функции из `on-run-start` нельзя: это объекты вне аудита и ACL-контракта.

**Почему одним слоем.** Прозрачность, быстрые эксперименты и одна точка изменения. Цена — перенос нативной сборки входов в SQL и правила читаемости (§7).

## 4. Гейт эквивалентности и детерминизм

- **Оракул** — текущий Go-путь. На время перевода он остаётся shadow и fallback за флагом.
- **Сравнение** — побайтово равные опубликованные таблицы и receipts против Go-таблиц. Инструмент — отпечаток G1: хэш по таблице и дате без волатильных `computed_at`, `updated_at`, `created_at`, `captured_at`, `heartbeat_at` и серийных id.
- **Фикстуры:** несколько лет, оба смещения, DST, fuzz поздних данных, правки, удаления и withdrawals, XML поверх live. Обязательный кейс: поздние данные за старую дату D пачкают D и объявленных зависимых, включая более ранние дни с форвард-таргетами на D.
- **Прод:** shadow-diff всей истории по тенанту (`cmd/recompute_verify`, только с разрешения).

**Опасности, каждая с тестом:**
1. **Порядок суммирования.** Parallel aggregate в PG меняет порядок float-сумм, поэтому в сессии воркера `max_parallel_workers_per_gather=0` (`PGOPTIONS`, вместе с 3-d remediation). Порядок `ORDER BY` в `array_agg` и json фиксируется.
2. **REAL против float8.** `metric_points.qty` и колонки `daily_scores` имеют тип REAL. Go читает их как `::text::float8` (`energy_bank_sql.go`). dbt повторяет ровно этот путь.
3. **Определение перцентиля.** Только `percentile_cont`, как сейчас.
4. **FMA.** Go на arm64 может сливать `x*y + z`, а прод на amd64 — нет. Эталон для EWMA и Energy — Go на amd64 (CI ubuntu); Mac-прогоны в этом месте не эталон.
5. **Атрибуция дня и TZ.** Day key — собственное смещение рендеринга (`substring(date,1,10)`), окна строятся через `localClock` в TZ тенанта, DST.
6. **NULL против измеренного нуля.** Структурный ноль awake, `qty > 0`.
7. **Записи, зависящие от истории.** `coalesce($2, sustained_hr_load)` (`sustained_hr_load.go:302`), baseline при `!ok` не пишет, Energy не трогает live-строки. dbt-материализация «с нуля» этого не воспроизводит. Решение: зафиксировать текущее поведение в фикстурах, а различие объявить **out** с бампом версии при переводе соответствующего узла.
8. **Хэш receipt.** `sha256(jsonb_build_array(formula_version, inputs)::text)` (`decision_journal.go:116-122`), считается только в SQL. Receipts и explanation формируются одной моделью.

## 5. Юниты и порядок

Параллельные треки: **T (< 1 ч)** и **Phase 0 → Phase 1** (фреймворк на основе выката сна, затем пилот readiness). После них **Phase 2** — масштабирование по писателям. Колонка «Выход»: **perf** — результат побайтово равен; **out** — бамп и пересчёт; **schema** — бамп контракта и передеплой 5 воркеров (шаг 6 workspace CLAUDE.md).

### Трек T — меньше часа

| # | Юнит | Выход | Приёмка |
|---|---|---|---|
| T0 | **G1 харнесс.** `cmd/seed_review_tenant --days 3500 --density prod-like` (сейчас `defaultDays = 120`). Бенчмарк Go-пути и `dbt build` (`run_results.json` timings) на CI ubuntu PG17 `--locale=en_US.UTF-8`. Отпечаток. Логи фаз и ETA на проде | — | Бюджет мс/день и на модель с допуском 20 % |
| T1 | **Разделение идентичности.** `CacheMaintenanceIdentity` по узлам, журнал v2 в два шага (`cache_maintenance.go:99` отвергает неизвестную версию). Бамп скоринга больше не перестраивает Go-агрегаты | perf | Прежняя строка хэша пиннится; тест «бамп energy не трогает aggregates» |
| T2 | **Full-history режим воркера.** `HEALTH_DBT_BATCH_DAYS=365` или `--full-refresh` для bootstrap и formula-change (сейчас 16, `tenant_aggregate_worker.py:89`); модели агрегатов set-based без циклов по датам; fleet-семафор — один full rebuild на VPS | perf | Время admin по G1; отпечаток равен инкрементальному |
| T3 | **Awake-HR baseline + sustained + stress flags + `baseline_hr_overnight` в dbt.** Новые модели: `hr_5min_min` → `hr_hour_stats` → `hr_awake_baseline` (LATERAL 30 дней) → `sustained_hr_load` (+ flags). Каналы resp/temp/HRV — через `personal_baseline` на нативных окнах. Go-писатели — shadow/fallback (`HEALTH_DBT_OWNER_SUSTAINED`). Читатели Energy, Readiness и Today читают published | perf, или out по опасности 7 | Гейт §4; ≥14 дней shadow без расхождений |
| T4 | **Временный быстрый выигрыш в Go:** chronic одним range-вызовом (25 → 7,7 мс/день), пока chronic не переведён | perf | Отпечаток равен |
| T5 | **Агрегаты: перевод читателей (overlay) и вывод Go-rebuild** — §6, R-a…R-e | perf | Критерии вывода §8 |

### Опыт выката сна: шаблон для фреймворка

Источники:
- `2026-11-19-sleep-rollout.html` (PR #280);
- `2026-11-22-sleep-comparison-sql-contract.html`;
- `2026-11-22-today-sleep-explanation.html` (PR #286/#287);
- код `sleep_rollout*.go`, `sleep_go_projection.go`, `cmd/sleep_shadow`.

**Состояние прода (read-only, 2026-12-04):**
- `sleep_rollout_mode = prepare` только у admin: 121 строка `sleep_rollout_results`, shadow, **не serve**;
- у остальных 4 тенантов режим не задан, результатов 0;
- `sleep_duration_comparison_enabled = true` у admin;
- `HEALTH_SLEEP_V2_ENABLED=1`.

Механизм построен, но переход на serve не доведён.

**Что сработало (переиспользуемое):**
- **Режимы тенанта `off → prepare → serve`** в `settings` (`SleepRolloutModeSetting`, `sleep_rollout_batch.go:62,112`). В prepare результаты считаются в shadow, читатели остаются на прежнем пути.
- **Публикация как запись тенанта** (`SleepRolloutPublication`: окно, `packet_boundary`, `evidence`, `sleep_rollout_publication.go:20-31`).
  - `evidence` — fingerprint набора таблиц по версиям кортежей.
  - Переключение `SwitchSleepRollout` (`:184`) принимает **ровно тот отчёт аудита, который смотрел оператор**, и fence-ит окно в одной транзакции. Если входы изменились после аудита, возвращается `ErrSleepRolloutEvidenceChanged`.
- **Двойной ключ на serve:** процессный флаг `HEALTH_SLEEP_SERVE_ENABLED=1` (`:109-111`) и режим тенанта. Откат = `active=false` или снятие флага, без копирования строк.
- **Snapshot-читатель с fallback:** `withActiveSleepRollout` / `readSleepRolloutSnapshot` (`:113-121`). Даты вне опубликованного окна или с неоднозначным покрытием остаются на прежнем пути (`sleep_go_projection.go:99-109`).
- **Общий SQL-контракт как объект схемы:** view `sleep_duration_reference_v1`, `security_invoker`, владелец, ACL, checksum в schema contract. Today, Sleep, MCP и исследования читают один объект.
- **Объяснение из той же версии результата, которую видит пользователь** (`fact_version`/hash). Архив отправленного отчёта хранит прежний текст.
- **Проверка понятности пользователем** нашла служебный идентификатор в карточке (#287). Отсюда правило: в UI нет внутренних id, окно и причины поздних изменений объясняются словами.
- **Приёмка на двух изолированных профилях:** включено и выключено, права, отсутствие доступа между профилями, record/compare.

**Что не сработало или осталось открытым:**
- **Serve не доведён до прода.** Переключение требует ручного шага оператора с отчётом аудита (`cmd/sleep_shadow`), и шаг так и не был сделан. Нужен регламентированный, повторяемый cutover-раннбук и критерии выхода.
- **Окно подготовки ограничено** (`sleep_rollout_preparation_window`): это не вся история, поэтому паритет на всей истории не доказан.
- **Двойники читателей.** Формулы Readiness и Energy остались в Go, поэтому для serve появились параллельные функции `servedSleepReadinessHistory`, `servedSleepEnergyHistory`, `computeServedSleepBank`, `sleepRolloutBriefing` (`sleep_rollout_serving.go:22-349`). Каждый потребитель получил «served-двойник». **Антипаттерн для фреймворка:** публикуется результат узла, а потребители читают опубликованный вход своего узла, а не держат свои двойники.
- **Расчёт в Go с исполнением dbt-макросов, а не в воркере.** Модели dbt служили только для паритета.
- **Не измерены:** задержка после естественной синхронизации; повторная оценка понятности.

**Специфично для сна (не обобщать):**
- проводной формат `sleep_candidates_v1`, ревизии и ретракции (`sleep_rollout_revision.go`, `sleepwire`);
- атрибуция по `wake_zone`;
- выбор эпизода (`sleep_rollout_selection.go`);
- правила слотов наблюдений Energy;
- `legacy_sleep_dbt_enabled`;
- `ACK`-заголовок кандидатов.

### Phase 0 — фреймворк выката на основе сна

| # | Юнит | Содержание | Приёмка |
|---|---|---|---|
| **0.1** | **Довести переход сна на serve** — доказательство, что схема работает от начала до конца | (1) Расширить окно подготовки admin до всей истории или явно согласованного окна. (2) `cmd/sleep_shadow` audit: `pendingSleepRolloutLegacyDates = 0`, паритет summary, readiness-history и Energy history против legacy на окне, отчёт сохранить. (3) `HEALTH_SLEEP_SERVE_ENABLED=1` и `SwitchSleepRollout(..., evidence, active=true)` по просмотренному отчёту. (4) Пост-проверки. (5) Затем prepare → serve для остальных 4 тенантов по очереди. Все шаги на проде — по отдельному разрешению на каждый | Ответы Today, Sleep, Energy, readiness-history и MCP до и после переключения совпадают, кроме задокументированных расхождений. Тест отката (`active=false`) на проде. Задержка после естественного sync измерена (p50/p95). 7 дней без fallback-ошибок. Затем повтор на каждом тенанте |
| **0.2** | **Обобщить механизм** в `internal/storage/rollout`: режим на (тенант, узел) `rollout_mode:<узел>` = `off/prepare/serve`, публикация `{узел, formula_version, generation, окно, evidence}`, переключение с аудитом и fence, `withPublished(узел, …)` с fallback на Go-путь, двойной ключ (процессный флаг + тенант). Публикатор — dbt-воркер (`hdbt_state.source_generation`), а не Go | Сон переводится на общий механизм без изменения поведения: отпечаток и ответы те же. Тесты на двух изолированных профилях |
| **0.3** | **Гейт паритета как инструмент:** `cmd/rollout_audit --node <узел> --from --to` — отпечаток G1 published против Go-оракула, fuzz-фикстуры (§4), отчёт = `evidence` для переключения | Повторяемый отчёт; изменение входов после аудита блокирует переключение |
| **0.4** | **Контракт объяснения** (§9) по образцу объяснения сна: из той же версии результата, архив хранит показанное, без служебных id в UI, общий макрос `score_explanation` | Объяснение сна сводится к общему контракту без изменения ответа; `make contract-check` |
| **0.5** | **Правило «без двойников»:** потребитель читает опубликованный вход своего узла. Served-двойники сна (`servedSleepReadinessHistory`, `servedSleepEnergyHistory`, `computeServedSleepBank`) удаляются, когда Readiness и Energy получают dbt-владельцев (Phase 1–2) | Lint-список двойников с датой удаления (§8) |

### Phase 1 — пилот readiness на фреймворке

**Почему readiness:**
- это самый частый вопрос «почему такая оценка»;
- формула и HRV-компонент уже есть как макросы и replay (`semantic_readiness_score_v1`, `semantic_readiness_hrv_component_v1`);
- горизонт умеренный: Forward 30, без EWMA;
- входы — дневные HRV/RHR/sleep и их baseline. Sleep после 0.1 уже опубликован, поэтому readiness становится **первым потребителем, который читает опубликованный вход** вместо served-двойника.

Energy хуже как пилот: она рекуррентная и зависит от sustained (T3). Recovery требует EWMA-540 и эпох.

| # | Юнит | Содержание |
|---|---|---|
| P1-a | **Нативный readiness в dbt** | `readiness_inputs_v1`: HRV и RHR из `daily_metrics`, sleep из опубликованного сна 0.1, baselines за 30 дней. Illness на время пилота — вход из Go-receipt, явный пробел (D-ill). Затем `readiness_score_v1` и `readiness_explanation_v1` (контракт 0.4). Go-путь `computeReadinessHistoryAt` и `servedSleepReadinessHistory` — оракул и fallback через `rollout_mode:readiness` |
| P1-b | **API, web, iOS** | Аддитивное `explanation` в ответах readiness и Today, генерация из Go-типов (`make contract-generate`, `npm --prefix apps/web run contract:generate`, `make contract-check`). Web: «Почему такая оценка». iOS: sheet, ленивое декодирование; релиз — отдельное разрешение. Проверка понятности с пользователем, как в #287 |
| P1-c | **Свежесть** | Цепочка §6, замер p50/p95 после естественного sync на проде (с разрешения) |
| P1-d | **Cutover** | Раннбук 0.1: prepare на всей истории → аудит 0.3 → serve на admin → остальные тенанты |

**Критерии выхода из Phase 1** (до масштабирования):
- побайтовый паритет readiness на всей истории admin и одного малого тенанта;
- свежесть p95 ≤ 60 с;
- объяснение на web и в API, iOS — по готовности;
- 14 дней serve без fallback-срабатываний;
- `servedSleepReadinessHistory` удалён;
- ретро: время на перенос входов и читаемость моделей.

### Оценки полного пересчёта (admin, прод)

| После | Бамп скоринга | Бамп агрегатов (full) | Комментарий |
|---|---|---|---|
| сейчас | 1,2–3,5 ч | 1,2–3,5 ч | измерено |
| P1/P2 (в работе) | 43 мин – 2,0 ч | то же | агрегаты всё равно идут |
| T1 | 26–73 мин | 43 мин – 2,0 ч | скоринг 179 мс/день локально × m |
| T3 + T4 | **10–29 мин → M1 (H1 для частого случая)** | 26–75 мин | dbt sustained 1–3 мин (set-based), остаток Go 64 мс/день × 3 500 × m; худший случай ~40 мин |
| T2 + T5 | 10–29 мин | **16–44 мин → M1b** | dbt агрегаты по всей истории 6–15 мин (оценка) + остаток |
| Phase 2 завершена | **≈ 8–20 мин → S1** | ≈ 10–25 мин | весь граф set-based в dbt; скоринг над дневными и часовыми рядами — секунды–минуты |

**Неопределённости:**
- m — доля collation, Q1;
- IO на 4 vCPU при скане 3,6 ГБ — оценка агрегатов 6–15 мин, замер в T0/T2;
- вклад разбора текстовых дат в каждой dbt-модели (см. §10).

**M1 надёжно < 1 ч после T3 + T4**, при условии T1. Это происходит параллельно с Phase 0 и Phase 1, без ожидания Phase 2.

## 6. Свежесть, читатели и живость

- **Цепочка.**
  1. Ingest пишет `hdbt_dirty` (триггер enrollment).
  2. Воркер (всегда запущен; debounce 3-f: 2–5 с для малых sync, 30 с для импорта) раскрывает даты по `meta`, запускает `dbt build` на множестве дат (partial parse #320) и публикует в одной транзакции с ACK.
  3. В той же транзакции — `pg_notify('hdbt_published', schema)`.
  4. Go-слушатель (fallback-поллинг `published_at` раз в 30 с) инвалидирует кэши и снапшоты.
- **Overlay-читатель** — обобщение `readHDBTSteps` (`hdbt_steps.go`): published clean-даты плюс live для `hdbt_dirty ∪ hdbt_backfill` (±2, halo 4), fencing по поколению.
  - Сейчас hourly-чарты и daily-каталог работают по схеме «всё или ничего» (`published_chart_hours.go:39-44`, `daily_catalog_reader.go:33-45`).
  - Пока Go-писатель скоринга жив, live для dirty-дат даёт он. После вывода — последнее опубликованное значение с пометкой «обновляется» (`stale_since`).
- **Today, брифинг, push.**
  - AI-слоты и утренний отчёт ждут поколение, покрывающее сегодня. Бюджет — существующие 3 мин отчёта; после него отправляется с текущим опубликованным и пометкой.
  - Push и проактивные сообщения отправляются после публикации, не на ingest.
  - Брифинг собирается из опубликованного снапшота (5-c remediation).
- **SLO и мониторинг:**
  - heartbeat ≤ 2 мин;
  - лаг (поколение − watermark) p95 ≤ 60 с, алерт > 5 мин;
  - backlog `hdbt_dirty`/`hdbt_backfill`;
  - время build по моделям из `run_results.json`.

  Всё это видно в admin status и логах, без значений здоровья. Если воркер лежит, overlay отдаёт live/stale, API работает. Аварийный флаг Go-писателя действует до вывода (§8).
- **UI во время full rebuild.**
  - Баннер «пересчитываем историю (N %)».
  - Отдаются прежние опубликованные значения: атомарная замена по поколению, пустых данных не бывает.
  - Объяснение показывает версию формулы данных.
- **Ресурсы VPS:**
  - full rebuild тенантов — последовательно (fleet-семафор = 1, D3 remediation);
  - инкрементальные сборки — ≤ 2 одновременно;
  - `threads=1`;
  - `work_mem` сессии воркера 64 МБ;
  - `statement_timeout` для full-режима повышен отдельно;
  - запас по памяти ~5 × 150 МБ процессов воркеров плюс PG.
- **R-a…R-e (агрегаты, T5).** Overlay → перевод читателей по одному: входы скоринга, `/api/metrics/data`, Today/дашборд, Readiness и Energy API, MCP, отчёты и AI-evidence, каталог. Для каждого: dual-read shadow с подсчётом расхождений и parity против Go-агрегата, затем решение ADR #27 (`hdbt_daily_metrics` канонический, в `daily_scores` остаются только скоринговые колонки), затем вывод Go-rebuild (фаза `aggregates` и агрегатная часть `UpsertRecentCache`).

## 7. Правила читаемости моделей

- Маленькие модели: одна ответственность и ≤ ~150 строк SQL. Stateful-писатели (выбор эпизода сна, состояния калибровки baseline, illness) дробятся на цепочку моделей.
- Каждая колонка документирована в `.yml` (единицы, окно, NULL против 0). Тесты `unique`/`not_null`/`accepted_values`.
- **dbt unit tests** на граничные случаи: DST, пропуск ночи, структурный ноль awake, граница эпохи, поздние данные.
- В Jinja-макросах минимум логики: макрос — переиспользуемое выражение, а не программа. Математика в SQL, а не в Jinja-циклах.
- `meta` с горизонтами и `formula_version` обязательны для публикуемых моделей (тест).
- `dbt docs generate` и lineage публикуются для внутренней прозрачности: статический артефакт за Cloudflare Access, по разрешению.

## 8. Критерии вывода из эксплуатации (на каждого писателя)

Писатель выводится, только когда выполнены все условия:
1. Побайтовый паритет на всей истории всех тенантов (или объяснённые расхождения с бампом).
2. 14 дней shadow на проде без расхождений.
3. Все читатели переключены. Lint-тест запрещает чтение Go-таблицы или колонки этого выхода.
4. **Go-код писателя и его флаг удалены не позже чем через 4 недели после переключения.** Срок фиксируется в журнале плана; просрочка блокирует перевод следующего писателя.

Бессрочная двойная система запрещена.

## 9. Контракт объяснения (0.4, до переводов; по образцу объяснения сна)

```text
explanation = {
  score, date, formula_version, generation, input_hash,
  inputs:      [{key, value, unit, source, window:{from,to}, quality, n}],
  baselines:   [{key, center, spread, n, window, state}],
  components:  [{key, raw, normalized, weight, contribution}],
  total,
  movers: {
    vs_previous_day: [{component, delta_contribution, cause_input, delta_input}],
    vs_baseline:     [{component, z, contribution}]
  },
  limitations: [{code}]
}
```

- Каждый скоринг-узел выдаёт explanation одним общим макросом.
- Ранжирование movers по |Δ contribution|.
- Тексты локализуются на клиенте по `code`/`key`, модель тексты не генерирует.
- API — аддитивные опциональные поля, генерируются из Go-типов.
- `input_hash` = хэш receipt (опасность 8).

## 10. Эксперименты, типизированное время, прочее

- **Эксперименты (X1).**
  - Переменная `var('experiment', '<имя>')` строит варианты моделей в relations с префиксом `hdbt_x_<имя>_*` в схеме тенанта, под ролью самого тенанта.
  - Другие тенанты недоступны: изоляция `tenant_isolation`.
  - Серверные читатели читают только allowlist published relations.
  - Модель diff сравнивает вариант и текущее по датам и компонентам, плюс отчёт по распределениям.
  - Продвижение = PR с изменением модели и бампом `formula_version`, затем version-scoped rebuild.
  - Ограничители: без шага публикации, TTL-удаление `hdbt_x_*`, off-peak, fleet-семафор, `statement_timeout`. На проде — только с разрешения. По умолчанию используется локальная синтетика T0.
- **Типизированное время.** Снова важно, но не для M1.
  - Каждая set-based dbt-модель парсит `metric_points.date` построчно (`metricInstantSQL`, `substring`), а full-history сканы делают это миллионы раз на модель.
  - После замера T2: если разбор дат и TEXT-сравнения ≥ 30 % времени full rebuild, добавить `ts timestamptz`, `local_date date` (= собственное смещение рендеринга, семантика сохраняется), `utc_offset_min`, для hourly — `hour_ts`/`local_hour`.
  - Значения из одной IMMUTABLE-функции поверх `metricInstantTemplate` (`metric_instant.go`). Online backfill батчами по id с `lock_timeout`, индексы через `CREATE INDEX CONCURRENTLY`. Это schema-бамп и передеплой.
  - Ставится перед Phase 2, если порог достигнут, иначе после.
  - **COLLATE "C" на колонках — нет**: пересборка индексов под `ACCESS EXCLUSIVE` и тихая смена порядка (`en_US` игнорирует `+`/`-`).
- **Journal и receipts.** Семантика `hdbt_decision_inputs` (ключ `(metric, decision_key, input_hash)`, `on conflict do nothing`, capture по `SettingDecisionCapture`) сохраняется. Во время перевода Go-shadow пишет receipts, dbt-владелец — свои, сравнение по `input_hash`.

## 11. Открытые вопросы

| ID | Вопрос | Метод | Блокирует |
|---|---|---|---|
| Q1 | Доля collation в m | T0: `en_US` против `C` | Оценки |
| Q2 | Время батча dbt и full-history на проде | Логи воркера — **только с разрешения** | T2, M1b |
| Q3 | Range-вызов recovery медленнее | Профиль | Phase 2 |
| D-27 | ADR #27: `hdbt_daily_metrics` канонический | Владелец | R-d/R-e |
| D-ill | Illness как вход из Go в пилоте readiness | Рекомендация: да, явный пробел до Phase 2.4 | P1-a |

## 12. Риски и откат

- **Расхождение dbt-владельца** → снять флаг владельца: читатели возвращаются к Go-писателю (до вывода).
- **Задержка свежести** → overlay live/stale, аварийный Go-fallback.
- **Нагрузка на VPS** → fleet-семафор, `threads=1`, последовательный full rebuild.
- **Нечитаемые модели** → правила §7, ревью на читаемость.
- **Схемные шаги** (агрегаты EWMA, typed time) → гейт деплоя и передеплой 5 воркеров, откат через `release.env.before-<sha>` / `worker.env.before-<sha>` (шаг 7 workspace CLAUDE.md).
- **Двойная система затягивается** → жёсткий срок §8.

## 13. Одобрение

- **Требует одобрения:** Revision 4 (архитектура §3, треки §5: Phase 0 начинается с перехода сна на serve, контракт §9, правила §7–8), решения D-27, D-ill.
- **Отдельно:** commit/push/PR на каждый юнит; Q2; каждый шаг перехода сна на serve и последующих переходов (флаг процесса, режим тенанта, `SwitchSleepRollout`); деплой и передеплой; shadow-diff и прогоны на проде; релиз iOS; публикация dbt docs.

_Журнал выполнения — заполняется по ходу работ._
