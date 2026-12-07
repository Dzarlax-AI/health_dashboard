# План: полный перенос расчётов в dbt

**Revision 2 · Draft · Требует одобрения владельца**

R1 — первая версия. R2 — ответ на ревью Codex (раунд 1, REVISE): §4.2 переписан (без реестра в БД, версии формул — в коде релиза, честный откат v30, версионированные хэши и декодеры), якорь когорты сна, владельцы интеграционных правок, пропуски инвентаря. Ответы — §10.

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
| S1 | **Потребность во сне**: цель, иначе медиана ≥7 `available`+`final` ночей D−30..D−1 той же когорты (источник, эпоха, алгоритм) | `storage/insight_day.go:200-236` | G; dbt повторяет из квитанции (`worker_insight_decisions.sql:120`), Go-fallback bedtime в `insight/present.go:85` | нет (`sleep_duration_reference_v1` — **среднее**, другая величина) | нет | **В**: время отбоя | **V30-1** | §4.2 релиз 1: триггер без белого списка (бамп 30), обе версии `insight_day` в воркере и Go, backend пишет `/1` | `internal/storage/sql/hdbt_decision_inputs.sql`, `schema_contract*.go`, `experiments/dbt_metrics/scripts/tenant_aggregate_worker.py` + тесты воркера, `models/insight_*`, `worker_insight_decisions.sql`, `internal/storage/insight_day.go`, `internal/insight/{inputs,result}.go` | Sonnet | **Codex ≤ 2** + ведущий | поведение не меняется; смешанная очередь и A→B→A (§4.2 п. 3); `unsupported_formula` виден; реальные бинари v30 на тенанте v30; CI `dbt-worker` зелёный |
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
- **Триггер без белого списка:** очередь получает и неподдерживаемые квитанции; они видимы как `unsupported_formula` и не блокируют поддерживаемые. Авторитет формулы — только код релиза.
- **Конфликты с параллельными сессиями** (#371, #369, insights X1): rebase перед каждым PR; занятые файлы не трогаются в волне A.
- **Производительность inline-макросов** в брифинге: замер p50/p95 `/api/health-briefing` до и после B1 на копии admin; рост > 20 % — стоп и оптимизация до мёржа.
- **Откат L1-юнита** — revert PR: Go-оракул ещё в тестах, вернуть его в живой путь тривиально до B7.

## 9. Одобрение и журнал

- **Требует одобрения:** Revision 2 целиком; решения D1–D8.
- **Уже разрешено владельцем:** деплой смёрженной зелёной работы по `CLAUDE.md`.
- **Отдельное «да»:** прод-запросы (D6), любые записи в прод-данные, флаги и режимы, релиз iOS/TestFlight.

## 10. Ответы на ревью Codex

**Раунд 1 (REVISE: 3 CRITICAL, 3 WARNING, 1 NOTE):**
- CRITICAL: образы v29 не откатывают тенант v30 — принято. §4.2 «Откат»; V30 разбит на V30-1 (бамп без смены поведения) и V30-2 (без бампа).
- CRITICAL: строки реестра в БД не могут авторизовать формулу — принято. Реестра нет, поддерживаемые версии в коде релиза, триггер без белого списка, `unsupported_formula`.
- CRITICAL: воркер различает `policy_rev`, а не версию формулы — принято. Выбор по `(metric, version)` до `LIMIT`, версионированные хэш, декодер и модели, тесты §4.2 п. 3.
- WARNING: якорь когорты и правила медиан — принято. Якорная ночь в квитанции, верхняя средняя для пробуждения, отбой до публикации (D8).
- WARNING: интеграционные правки без владельца — принято. E-need — отдельный юнит после A4; переключение `summary`/`readiness change` в `handler.go` — в B2.
- WARNING: пропуски инвентаря — принято. R6 расширен, W9 добавлен, A7 владеет `workouts_tools.go` и `storage/workouts.go`.
- NOTE: ссылки на воркер и оракул паритета — исправлены; паритет `/2` — отдельный тест против Go.

_Журнал выполнения — заполняется по ходу работ._
