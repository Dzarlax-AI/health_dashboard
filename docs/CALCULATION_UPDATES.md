# Updating Health calculations

Go schedules live processing and owns its transactions. The local migration embeds shared dbt SQL in selected Go readers and writers. The disposable dbt project runs those definitions against fixtures. See the [migration plan](ai-plans/2026-11-22-dbt-all-derived-metrics.html) for the verified scope.

## Готовность, формула 7, и insight_day/8: один разброс с монитором, свежесть ночной базы

Этап 5 научного аудита (D-7, baselines F4/F15, правило 7). Формула 6 делила z ночного пульса на SD базы без пола, а монитор (insight_day/7) — на SD с полом 1 уд/мин. Для когорты с SD < 1 уд/мин знак z совпадал, а величина нет: готовность получала завышенный |z|. База также не проверяла свежесть: после перерыва недели в три ночь сравнивалась с ночами месячной давности.

Что изменилось (формула готовности 7, `ScoreVersion` 7; insight_day/8):
- **Один разброс.** z пульса готовности = `(сегодня − среднее) / max(SD, 1 уд/мин)`, как у монитора и общей базы (`health.BuildNightBaseline`). Пол ВСР ln(1,05) был общим и раньше. Тест: на когорте с SD 0,2 уд/мин z готовности и монитора совпадают по знаку и по модулю (`TestReadinessV7HeartRateFloorMatchesMonitor`).
- **Свежесть базы.** Канал (пульс, ВСР) пригоден, только если среди ночей базы D-29..D-7 не меньше **3** датированы D-20..D-7 (последние 14 дат окна базы; константа `health.NightBaselineFreshMinNights`). Почему 3: минимум 7 ночей на 23 датах уже требует около 2 ночей в неделю, то есть около 4 ночей на 14 датах; k = 3 ниже этого, поэтому человек, который набирает минимум равномерно (часы сняты 3–5 ночей в неделю), никогда не попадает в «устаревшую» базу. Правило срабатывает, когда база состоит в основном из ночей старше двух недель: возврат после перерыва (§5a.6). Иначе причина `stale`: значение ночи показывается со своей датой, вывода нет, компонент выпадает из оценки (`rhr_skip_reason` / `hrv_skip_reason` = `stale_baseline`, перенормировка по остальным, без штрафа и ограничения). Пояснение: «обычный уровень собран по давним ночам; он обновится после нескольких новых ночей»; в разборе готовности такая база показывается как `insufficient_observations` без центра и разброса (как у монитора), а слагаемые z пульса берутся из формулы 7 (`rhr_z_today`, `rhr_z_trend`), чтобы разбор сходился с `rhr_z` и проходил проверку; разброс базы в разборе — с тем же полом (пульс 1 уд/мин, ВСР — мс-эквивалент ln 1,05 у центра), поэтому ровная база — `valid`, а не `zero_spread`.
- **Заголовок `headline_v3`** (формула 7 и живой заголовок): то же правило свежести для ночных каналов и пол 1 уд/мин для z ночного пульса. Канал (ночной или сон) становится кандидатом отклонения только при наличии значения D-1: `headline_v2` пропускал проверку скачка «к вчера», если вчерашнего значения не было, и удаление вчерашней ночи или сна превращало отклонённый скачок в `single_deviation` (правило 7, `TestHeadlineV3MissingYesterdayAddsNoDeviation`). На стационарном ряде заголовок совпадает с `headline_v2` (изменились только z пульса в 2 из 18 эталонных случаев, ключи те же); после перерыва со сдвигом уровня `headline_v2` давал `stress` (и ограничение 65), `headline_v3` — нет. Пол z ВСР в заголовке (линейные мс) не менялся — отдельный вопрос.
- **Заголовок «стресс» (stress §3.15, перенесено из PR болезни/стресса).** `stress` в `headline_v3` требует хотя бы один автономный сигнал (ночной пульс +5 уд/мин или ВСР z ≤ −1); два «сонных» признака (сон < 6,5 ч и бодрствование > 0,5 ч) больше не стресс (при коротком сне остаётся `sleep_debt`). Формула 7 снимает ограничение 65 у заголовка `stress` (у источника его не было; ночной пульс и ВСР уже входят в оценку), Go-проход согласованности тоже больше не ограничивает. Ограничение `sleep_debt` осталось. Чтобы прореживание не добавляло ограничение (правило 7), день «стресс + короткий сон» передаёт оценке `sleep_debt` (`readiness_headline_v6`): без ночи D стресса нет, остаётся `sleep_debt`, и ограничение то же (`TestReadinessV7StressWithSleepDebtThinning`). Подпись («организм под нагрузкой») не менялась.
- **`value > 0` и даты.** Ночь со значением ≤ 0 не измерение ни на одном канале (раньше это правило было только у ВСР). База считается в датах: одна ночь на дату (в dbt `distinct on` по дате, в `BuildNightBaseline` первая запись даты); прогрев, `n` и `fresh` — числа дат. На реальных данных ни одно из двух условий не срабатывает (ночные медианы > 0, ряд по датам уникален), это защита.
- **Монитор (insight_day/8).** Продюсер кладёт в `inputs.night_baselines` причину `health.NightBaseline.Usability()` (`stale` при несвежей базе, без `center`) и поле `fresh`. dbt не менялся: `worker_insight_decisions_v8` = правила `/7`; плитка при `stale` — `insufficient` / `stale`, значение и дата показываются. Фикстура `testdata/insight_night_baseline_v8.json` (новый сценарий `stale_after_break`); `insight_night_baseline_v7.json` заморожена для воспроизведения `/7`.
- **Прореживание (правило 7, К1).** `TestReadinessV7ThinningNeverAddsCapsOrAlarms`: стационарный ряд, 80 случайных удалений 30 % и 50 % ночей, все выходные, через ночь, перерыв 21 день, нет ночи D. Ни одного нового ограничения или тревоги, ни одного нового компонента; канал есть в оценке тогда и только тогда, когда общая база пригодна (с учётом свежести). Изменение балла от перенормировки — принятое следствие пропуска (O9 = а).

Не перенесено (отдельно): illness и Energy читают `Reason`/`ZToday` общей базы без свежести — их результаты в этом PR не меняются; переход на `Usability()` — вместе с их версиями формул.

Версии и пересчёт:
- `ScoreVersion` 6 → 7: устаревшие оценки пересчитываются (полный пересчёт готовности разрешён владельцем, решение 2026-12-09). Квитанции `readiness/7` (форма квитанции формулы 5, тот же ключ целостности) считает `hdbt_readiness_decisions` через `readiness_headline_v6` и `readiness_score_v7`; формулы 3–6 воспроизводятся своими макросами без изменений (`readiness_score_v6`, `headline_v2` побайтно прежние). Семантический читатель и `native_published_decisions` читают `/7`.
- insight_day 7 → 8 (`WriteFormulaVersion` 8, читаются `/1`–`/8`).
- `AuxiliaryCacheVersion` остаётся 4: `stress_flags`, `sustained_hr_load` и другие вспомогательные кэши эти изменения не читают; оценки готовности пересчитывает смена `ScoreVersion` (входит в идентичность обслуживания кэша).
- `SCHEMA_VERSION`, `SchemaContractVersion` и HTTP-контракт не меняются. Воркер надо пересобрать из образа релиза: без `readiness/7` и `insight_day/8` он блокирует такие квитанции как `unsupported_formula`.

**Пересчёт истории готовности: дневные ряды читаются один раз на диапазон.** Обслуживание кэша для каждой «дыры» (даты без сна и без ночи, у которой есть предшественник в пределах 31 дня) заново читало три дневных ряда и ночной ряд за 31 день. Теперь дневные ряды берутся из чтения всего диапазона (`readinessHistoryInputsWithin`, обрезка до d-31..d), а ночной ряд по-прежнему читается на каждую дыру ровно за d-31..d: `readiness_night_vitals_v1` ограничивает строки стадий сна первым и последним эпизодом самого чтения (±1 день), поэтому более широкое чтение может захватить другой интервал бодрствования и поменять `points_version` ночи, а с ним и квитанцию. Входы совпадают с прежними байт в байт (`TestReadinessHistoryGapInputsFromOneRead`). Замер на синтетической базе (85 дней, 25 дыр): дневные ряды 19 мс из 530 мс чтений на дыры, весь `rebuildMaintenanceDependenciesRange` 0,87 с → 0,77 с. Основная стоимость — ночное чтение; чтобы читать ночи один раз, нужно сделать границы `readiness_night_vitals_v1` независимыми от диапазона (отдельное изменение, меняет квитанции).

## insight_day/7: ночной пульс и ВСР монитора судятся по ночной базе готовности

Этап 5 научного аудита (D-4, D-6, D-9). До `/7` монитор сравнивал ночное значение `resting_hr` и `hrv` со своей нормой: медиана и MAD·1,4826 ряда квитанции за 30 дней, ВСР в линейных мс. На реальном профиле обычный диапазон ВСР выходил около 20–75 мс: явно низкая ночь читалась как «обычно», и монитор расходился с готовностью.

С `/7` обе плитки судятся по той же базе, что готовность:
- **Одна база.** Go-продюсер квитанции (`CollectInsightDayInputs`) кладёт в `inputs.night_baselines.<key>.<дата плитки>` результат `health.BuildNightBaseline` по ночному ряду (`NightSeries.Baseline`): ночи D-29..D-7 той же когорты (источник + эпоха + метод), не меньше 7, оценщик готовности формулы 5/6 — среднее и SD (population), пол разброса 1 уд/мин и ln(1,05). Поля: `scale` (`ln` / `linear`), `estimator` (`mean_sd`), `n`, `center`, `spread` (полная точность, `null` без базы), `cohort`, `reason` (`cohort_warming` / `no_observation`). Даты: день квитанции, D-1 и D-2 (находки судят вчера; при предварительной ночи судится предыдущий полный день). dbt базу не пересчитывает, поэтому монитор не может разойтись с готовностью.
- **Шкала.** ВСР судится в ln: обычный диапазон `center ± max(z·spread, ln(1 + min_delta / exp(center)))`, то есть `min_delta` (4 мс) переводится в относительный пол у центра базы; `usual_low`, `usual_high` и `median` возвращаются в мс (`exp`), клиенты не меняются. Пульс линейный: `center ± max(z·spread, 2)`. `z` политики прежний (1,5), `insight_policy` и `policy_rev` не менялись.
- **Нулевой разброс** не даёт `insufficient`: пол разброса из базы готовности.
- **Прогрев.** База с `reason` (`cohort_warming`) или без блока в квитанции (`few_samples`) даёт `insufficient` с этой причиной, но значение показывается со своей датой.
- **Согласие с готовностью.** Центр — то же среднее, поэтому `above` всегда при z готовности > 0, `below` — при z < 0. Тест: фикстура `experiments/dbt_metrics/testdata/insight_night_baseline_v7.json` строится Go-тестом `internal/insight/night_baseline_test.go` (базы `BuildNightBaseline`, z готовности, ожидаемое состояние) и проверяется `test_insight_day.py` на опубликованном результате dbt.

Версии:
- Бэкенд пишет `insight_day/7` (`insight.WriteFormulaVersion = 7`), читает `/1`–`/7`. Модель воркера `worker_insight_decisions_v7` (relation `hdbt_w_insight_v7`), запись в `SUPPORTED_FORMULAS` и `INSIGHT_INTEGRITY` (тот же блок `presentation`). Опубликованный typical wake читает и `/7`.
- Изменение только в `insight_monitor_v1` при `formula_version >= 7` для `resting_hr` и `hrv`; остальные плитки и формулы 1–6 воспроизводятся без изменений.
- `SCHEMA_VERSION`, `SchemaContractVersion`, HTTP-контракт и `AuxiliaryCacheVersion` (4) не меняются: хеш квитанции покрывает версию формулы и новый блок, поэтому сегодняшняя квитанция `/7` создаётся заново и считается воркером. Воркер надо пересобрать из образа релиза: без `/7` он блокирует такие квитанции как `unsupported_formula`.

## insight_day/6: скачок ночного пульса и ВСР больше не «неправдоподобен»

Правило `implausible` монитора (`|v − медиана| > max_jump`, и вчера не за пределом) делалось для дневных средних. С insight_day/5 плитки `resting_hr` и `hrv` — ночные значения: медиана по целой ночи проверенных по качеству отсчётов, а не одно показание. Первая ночь с настоящим подъёмом (реальная ночь с ростом ночного пульса на +17 уд/мин при повышенном дыхании и температуре) — как раз тот сигнал, который надо показать, а формула 5 скрывала плитку (`insufficient` / `implausible`, значения нет). По правилу владельца «данные есть — показываем» это неверно.

Версии:
- Бэкенд пишет `insight_day/6` (`insight.WriteFormulaVersion = 6`), читает `/1`–`/6`. Модель воркера `worker_insight_decisions_v6` (relation `hdbt_w_insight_v6`), запись в `SUPPORTED_FORMULAS` и `INSIGHT_INTEGRITY` (тот же блок `presentation`, что у `/3`–`/5`). Опубликованный typical wake читает и `/6`.
- Единственное отличие от `/5` в `insight_monitor_v1`: при `formula_version >= 6` правило `implausible` не применяется к `resting_hr` и `hrv`; они получают обычное состояние `above` / `below` / `usual` и показывают значение. Вчерашняя плитка тоже судится, поэтому двухночный подъём даёт находку. `respiratory_rate`, `wrist_temp`, `spo2` и `sleep_duration` сохраняют `max_jump`. Формулы 1–5 воспроизводятся без изменений (квитанции совпадают побайтно).
- `insight_policy` и `policy_rev` не менялись, `SCHEMA_VERSION` и `SchemaContractVersion` тоже. Воркер надо пересобрать из образа релиза: без `/6` он блокирует такие квитанции как `unsupported_formula`.
- `AuxiliaryCacheVersion` остаётся 4: хеш квитанции покрывает версию формулы, поэтому сегодняшняя квитанция `/6` создаётся заново и считается воркером; кэши агрегатов эта формула не читает.

## Флаги стресса, формула 3: порог `hrv_drop` 2,0 (этап 4 научного аудита)

После этапа 4 `hrv_drop` — настоящий z (минус z ночной ВСР, шкала ln, медиана/MAD, общая база). Со старым порогом 1 `hrv_drop` срабатывал в 16 % дат, а `recovery_debt` в 8,8 % (до этапа 4 около 0,5 %). Порог 2,0 даёт `hrv_drop` 3,8 % и `recovery_debt` 2,5 % (стенд на локальной копии admin, правило задано заранее).

Порог 2,0 применён ко всем членам `hrv_drop` в `briefing_stress_signals`: `illness_signature` (`temp>1 and resp>1 and hrv_drop>2`), `recovery_debt` (`hrv_drop>2 and rhr>0.5`) и симметрично `parasympathetic_rebound` (`hrv_drop<-2`). Пороги `rhr` (0,5), температуры, дыхания и `day_hr` не менялись: калибровка `rhr` — этап 5.

Версии:
- Квитанции `stress_signals` пишутся с `formula_version = 3`. Квитанции 1 и 2 остаются читаемыми и воспроизводятся со старым порогом 1,0 (макрос принимает порог параметром `hrv_drop_threshold`; `briefing_signals_v1` выбирает его по версии квитанции). Нагрузка версии 3 сравнивается с точностью REAL, как у версии 2.
- `AuxiliaryCacheVersion` остаётся 4: версия 4 ещё не выпущена (в `main` она 3) и уже пересчитывает `stress_flags` для этапа 4.A, так что отдельная версия не нужна.
- Golden `illness_evidence_build.json.gz` пересобран (`UPDATE_ILLNESS_GOLDEN=1`): из 1620 записей изменился только `HRV.ZScore` (756 записей, шкала ln), флаги в записях заданы заранее и не изменились.

## Утренняя ночь до полудня считается предварительной, а не «нет данных» (без смены версий)

Сравнение длительности сна (`sleep_duration_comparison_fields`, им пользуются вердикт и плитка сна insight_day, экран сна) раньше требовало `capture_completeness = 'complete'` и для предварительной ночи. Приложение помечает ночь полной только после закрытия окна «полдень–полдень», поэтому до полудня вердикт каждый день писал «данных сна за ночь нет», хотя readiness формулы 5 ту же ночь уже учитывала (`readiness_night_vitals_v1`: partial + plausible = eligible, provisional). Теперь правило одно: предварительная правдоподобная ночь считается и при `partial`; финальная по-прежнему должна быть `complete` и `eligible`. Чеки insight_day меняются сами (другой список ночей), отдельная версия не нужна.

Ночные показатели монитора (частота дыхания, SpO2, температура запястья в `insight_night_series.go`) идут по тому же правилу предварительной ночи. Утренние (observed) запросы принимают `capture_completeness in ('complete','partial')` и `duration_assessment = 'plausible'`; запросы по финализированным ночам (`claim_eligibility = 'eligible'`) не менялись. Если у частичной ночи нет сохранённых эпизодов, главный эпизод строится как в `readiness_night_vitals_v1`: интервалы стадий сна источника ночи внутри covered interval, разрыв больше 30 минут делит сессии, берётся самая длинная; когда приходят полная ночь и её эпизоды, побеждает сохранённый эпизод. Температура запястья читается по covered interval и для частичной ночи. Дневные точки вне сессии не попадают. Версия чека insight_day не меняется: меняются входные точки, а значит и хеш.

Монитор: пока результат для свежего чека считается и доставленной ревизии нет, показывается последняя опубликованная ревизия того же дня и политики (`revision.source = "published"`). Она только для показа: не доставляется в отчёт и не считается свежей.

## Метка `suspect`: медиана и MAD по логарифму вместо среднего и 3σ (исправление этапа 3; без смены версий)

Правило этапа 3 на всей истории помечало обычные показания: 5–6 % точек HRV, около 5 % пульса покоя, около 1 % SpO2 и 1,6 % частоты дыхания. Причина — сама статистика, а не состав базы (база и раньше состояла из отдельных точек того же источника). HRV скошена вправо и ночью выше, поэтому среднее + 3σ лежит около 99-го перцентиля точек, и верхний хвост обычных ночей за него выходит. Отмеченные точки выпадают из баз следующих дат, хвост срезается, SD сужается, и при пересчёте по порядку меток становится всё больше. У редких метрик (пульс покоя — одно значение в день) и целочисленных (SpO2) SD узкое, и 3σ — это несколько ударов или процентных пунктов.

Новое правило в `suspectPointsSQL` (одно для ночного прохода, приёма и `cmd/suspect_reeval`):

`|ln(qty) − медиана| / max(1,4826 · MAD, пол метрики) > 5` (`SuspectSigma = 5`),

где медиана и MAD (медиана абсолютных отклонений от медианы) считаются по `ln(qty)` отдельных точек базы. База прежняя: точки `quality='ok'` той же метрики и того же источника (NULL-источник — отдельная база) за 30 локальных дат до даты точки, не меньше 7 разных дат с положительным количеством, даты по возрастанию; учитываются только конечные `qty > 0`. Логарифм делает распределение HRV симметричным, а пол превращает в относительный разброс: точка помечается, только если она больше медианы в `exp(5 · пол)` раз или меньше во столько же. Пол (`suspectScaleFloor`, в единицах ln) выбран так, чтобы клинически значимые настоящие показания не прятались:

| метрика | пол | граница при типичной медиане |
|---|---|---|
| HRV | 0,05 | ×/÷ 1,28 (настоящий разброс HRV шире, пол почти не действует) |
| пульс покоя | 0,08 | ×/÷ 1,49: при медиане 55 и узкой базе 82 остаётся `ok`, 83 помечается |
| SpO2 | 0,05 | ×/÷ 1,28: при узкой базе с медианой 97 % граница 75,5 % — 75 % помечается, 76 % остаётся `ok` |
| частота дыхания | 0,08 | ×/÷ 1,49: при медиане 15/мин 22 остаётся `ok`, 23 помечается |

`wrist_temperature` больше не проверяется (как `body_mass` и `vo2_max`): это шкала интервалов, логарифм отношения на ней не имеет смысла, а ночь с лихорадкой — именно то показание, которое относительное правило спрятало бы, тогда как недельный сдвиг температуры нужен для предупреждения. Её прежние метки `suspect` пересмотр возвращает в `ok`; жёсткие пределы невозможных значений остаются.

Разделение по времени суток проверено и не нужно: после логарифма и медианы/MAD оно почти не меняет HRV, а для пульса покоя добавляет ложные метки.

Оценка на полной истории владельца (пересчёт всех дат по порядку, как `cmd/suspect_reeval`): помеченных точек HRV 5,9 % → 0,01 %, пульса покоя 4,7 % → 0,01 %, SpO2 1,1 % → 0, частоты дыхания 1,6 % → 0,2 %. Оставшиеся метки — значения далеко за пределами обычного для этого источника. Оффлайн-оценщик и SQL дали одинаковые наборы меток; в репозитории соответствие держит `TestSuspectRuleMatchesGoTwin` (SQL против Go-двойника), края базы — `TestSuspectBaselineEdgeCasesNonPositiveDatesAndNullSource`, обычные показания и артефакты — `TestSuspectRobustRuleOrdinaryVersusArtefacts`.

Ограничение. Помеченные точки по-прежнему не входят в базы следующих дат. Медиана и MAD почти не сдвигаются от единичных выбросов, поэтому каскада на обычных данных нет. Но если уровень сменился сразу на величину больше границы (например, пульс покоя с 60 до 95 несколько дней подряд), новые значения будут помечаться, пока в базе остаётся не меньше 7 старых дат, то есть до ~24 дней. Пол подобран так, чтобы обычные изменения при болезни под это не попадали.

`cmd/suspect_reeval` перед пересчётом выполняет `ANALYZE` своей временной таблицы: без статистики планировщик выбирает вложенные циклы, и одна дата может считаться секунды.

Не менялось: окно 7 дней, 30 дат базы, ≥ 7 дат, порядок и сходимость ночных запусков, проверка при приёме только добавляет метки, `ScoreVersion`, версии формул dbt, `SCHEMA_VERSION`. Уже стоящие метки по новому правилу пересматривает `cmd/suspect_reeval` (отдельное «да» владельца); без него ночной проход пересчитывает только последние 7 дней.

## Метка `suspect`: база без своей даты, по источнику, воспроизводимый порядок (этап 3, D-4; без смены версий)

`suspectPointsSQL` (`internal/storage/quality_audit.go`) — одна проверка для ночного прохода, проверки при приёме и пересмотра. Точка метрики получает `suspect`, если отстоит от своей базы больше чем на 3σ (порог и статистика заменены медианой/MAD по логарифму — см. раздел выше). База теперь — точки `quality='ok'` с количеством (`qty IS NOT NULL`) той же метрики и **того же источника** за 30 локальных дат **до даты точки**. Сама точка и её соседи по дате в базу не входят, поэтому пара выбросов одной ночи больше не расширяет себе SD, а показания кольца не сравниваются с часами. Базе нужно не меньше 7 разных дат и SD > 0 (`SuspectMinBaselineDates`): новый прибор не судится по первым двум-трём значениям. Раньше база была общей для всех источников, включала проверяемые 7 дней и отсчитывалась от `NOW()`.

Порядок. Ночной проход за номинальную дату R (`MarkSuspectPointsAsOf`) пересчитывает всё окно R−7 … R заново: метки `suspect` в окне возвращаются в `ok`, затем даты проверяются по возрастанию, так что точка может перейти и в `suspect`, и обратно в `ok` (`impossible` не трогается). Вердикт даты зависит только от её точек и состояния более ранних дат, поэтому последовательные ночные запуски дают ровно то же, что один прогон `ReplaySuspectPoints` по тому же диапазону, в том числе когда данные приходят с опозданием в пределах окна следующего запуска (тесты `TestSuspectSequentialNightlyRunsEqualReplay`, `TestSuspectNightlySweepConvergesAfterLateArrival`). Поправки, пришедшие позже окна в 7 дней, требуют `cmd/suspect_reeval`. Проверка при приёме только добавляет метки; более поздние даты пересматривает следующий ночной проход. Следующий запуск считается как 03:00 местного времени следующего календарного дня, а не +24 ч (`nextQualityScanRun`, тест на обе смены DST для Europe/Belgrade).

`body_mass` и `vo2_max` больше не проверяются (сводка аудита, `verification-code.md`, «Пропущенное», п. 4): вес — несколько замеров в неделю с малым 30-дневным SD, поэтому настоящее быстрое изменение или другие весы выглядят как > 3σ; VO2 max — редкая оценка прибора, которая скачет при смене алгоритма или прибора. Для обеих остаются жёсткие пределы невозможных значений. Это самый осторожный вариант; правило ждёт подтверждения владельца.

Пересмотр уже стоящих меток — миграция данных, отдельное «да» (план §8): `cmd/suspect_reeval` по умолчанию только показывает, что изменится; Пробный прогон считает план без блокировок. `--apply` и `--revert` держат на всё время команды advisory-блокировку журнала (вторая команда на тот же журнал сразу получает отказ). `--apply --journal-table T` резервирует уникальный id запуска в `T_runs` (статус `applying` → `applied`) и идёт по календарным месяцам: в каждой транзакции берёт блокировку журнала кэша, заново считает вердикты месяца по зафиксированным данным (месяц и 30 дней перед ним) и пишет изменение, только если у точки те же метка, `qty` и `health_record_id`, что в снимке расчёта; счётчики попадают в отчёт после фиксации месяца; ключи, количество и квитанция пишутся в `T`, даты помечаются грязными, а кэш метрики за эти даты (часовой, минутный, столбцы `daily_scores`) очищается так же, как после ночного прохода. `--revert <run-id>` (неизвестный id — ошибка; прерванный запуск в статусе `applying` откатывается) возвращает метку только точкам, которые с тех пор не менялись; остальные показываются как конфликт или удалённые и остаются в журнале. Без запуска команды история не меняется.

Что не менялось: среднее/SD (переход на медиану/MAD и отказ от исключения необычных точек из чтений — остальная часть D-4, этап 5), порог 3σ, окно 7 дней, `ScoreVersion`, версии формул dbt, `SCHEMA_VERSION` и dbt-воркер. Новые метки с завтрашнего прохода ставятся по новому правилу; меток станет меньше там, где источников несколько, и больше там, где выбросы шли парами в одну ночь.

## Нижняя граница ночи 3,0 ч вместо 3 ч и 3,95 ч (recovery_stability formula 3 → 4)

Одна граница правдоподобной ночи `internal/sleepbounds.PlausibleMinHours = 3.0` (Go) и макрос `sleep_plausible_min_hours()` (dbt, `macros/sleep_plausible_min_hours.sql`, подставляется в Go через `macroBody`). Ею пользуются четыре места: `completed_night_duration_assessment_v1` (ночь «plausible» при 3,0–14 ч), `PlausibleNightDuration` в `completed_night_sleep.go`, `sleep_balance_period_v1` (выброс при сумме < 3,0 ч) и `recovery_sleep_assessment_v1` вместе с `sleepTotalMinHours` в `recovery_stability.go` (раньше 3,95 ч).

Что меняется по числам: ночи 3,0–3,95 ч теперь проходят в восстановление (`eligible = true`, эффективность `total/(total+awake)`), а в балансе сна ночи 3,0–3,95 ч больше не помечаются как выброс. Ночи до 3,0 ч по-прежнему не учитываются. Верхняя граница 14 ч не менялась. Обоснование: ночь 3–3,95 ч настоящая короткая ночь, и её исключение из восстановления скрывало бы самые тяжёлые ночи.

Версия формулы `recoveryStabilityFormulaVersion` поднята 3 → 4: исход меняется для части ночей. Внутренний недельный долг чипа (`chip_recovery_sleep_v1`) использует ту же границу 3,0 ч. `SCHEMA_VERSION` не менялся. История пересчитывается.

Тесты: `TestComputeSleepEfficiency_SleepTotalOutOfRange`, `TestComputeSleepEfficiency_BorderlineMinimumTolerance`, `TestComputeSleepCaptureConfidence_PartialShortCapture` переведены на границу 3,0 ч; `TestRecoverySleepAssessmentSQLMatchesGoOracle` дополнен ночами 3,5 ч (eligible) и 2,9 ч (not eligible).

## Баланс сна по измеренным ночам, цель 7 ч по умолчанию (sleep balance formula 2, recovery_stability feature_version 4)

Баланс сна (`sleep_balance_period_v2`, `sleep_balance_window_v2`, journal `sleep_balance` formula 2). Цель — ручная цель пользователя, действующая на дату, иначе 7 ч (было 8 ч). Новое поле `goal_source`: `manual`, `default` или `mixed`. Баланс складывается только из периодов с полным покрытием. Пропущенный или частичный период ничего не добавляет: он не считается долгом и не заполняется средним. Период с полным покрытием, но без эпизодов сна, тоже не измерен (причина `episodes_missing`) и никогда не становится ночью в 0 ч. Баланс отдаётся при 6 и более измеренных периодах из 14:

- `state = complete` при 14 из 14;
- `state = partial` при 6–13, confidence `low`;
- `state = incomplete` при < 6, баланс `null`.

Новые необязательные поля ответа: `goal_source`, `measured_periods`, `required_periods` (и `goal_source` у периода). Страница сна в вебе пишет «по N ночам из 14» и «цель 7 ч по умолчанию», если ручной цели нет. Снимки пересчитываются при следующем reconcile. Снимок, записанный прежней версией алгоритма (`algorithm_version` не `sleep-duration-balance-v2`), не отдаёт `measured_periods` и `required_periods` до пересчёта, чтобы не показывать «0 из 14». При старте сервера, после обновления кэша тенанта, каждый снимок старой версии алгоритма пересчитывается один раз (`ReconcileStaleSleepDurationBalances`, по одной дате в своей короткой транзакции; ошибка даты логируется и не прерывает остальные, такая дата повторится на следующем старте). Новые даты не создаются; когда устаревших снимков нет, старт ничего не пишет. В логе: `sleep balance reconcile: stale=N reconciled=M failed=K`.

Чип `sleep_debt_7d_hours` (`chip_recovery_sleep_v1`, recovery_stability `feature_version` 3 → 4) теперь равен Σ(цель − часы) по ночам с известной длительностью 3,0–14 ч, включая ночи без стадий. Цель — ручная или 7 ч. Если известных ночей меньше 3 из 7, чип равен NULL. Раньше формула `52,5 − сумма` превращала каждую пропущенную ночь в 7,5 ч недосыпа. Смена версии пересчитывает исторические `feature_snapshots` recovery_stability.

Обоснование: пользователь, который иногда снимает часы на ночь, не должен получать долг сна за ночи без записи (план аудита, §1 правило 7, §5a).

## Качество сна: длительность от потребности, неизвестное пробуждение остаётся неизвестным (visible change)

`semantic_sleep_quality` и Go-сторона (`aligned_daily.go`, `briefing_metric_trends.go`):

- множитель длительности равен `min(1, total / need)`, где `need` — ручная цель на дату или 7 ч (было фиксированное 8 ч);
- время бодрствования, которое не записано и не следует из стадий, остаётся NULL (`awake_basis = 'not_observed'`). Если строки `sleep_awake` нет, но deep + rem + core сходятся с итогом ночи в пределах 2 %, это записанный ноль (`awake_basis = 'structural_zero'`, awake = 0): часовой кэш отбрасывает строки `sleep_awake` с нулевым количеством, так что явно записанный 0 доходит до читателя как «строки нет». Это то же правило 2 %, что в `recovery_sleep_assessment_v1` (`ok_awake_structural_zero`); в реальных данных около 69 исторических ночей иначе потеряли бы оценку качества сна и эффективность Energy. Записанный 0 остаётся нулём. Без записанного бодрствования и без такого объяснения стадиями непрерывность неизвестна, и, как для любой неполной ночи, оценка качества не выдаётся. В объяснении появляется пометка `sleepscore.note_awake_missing`. Go-сторона (`aligned_daily.go`, `StructuralZeroAwake`, опубликованный блок сна в `shadowSleepEvidence`) применяет то же правило.

## EnergyBank formula 5: без подстановки сна, потребность вместо 8 ч (visible change)

`semantic_energy_bank_v3` (formula revision 5), `energy_bank_sql.go` (колонка `sleep_need` по дням), `energy_config.go` (`FormulaVersion = 5`), `native_published_decisions.sql`, воркер (`("energy_bank", 5)`).

- Длительность считается как `min(1, sleep_total / need)`; `need` — ручная цель на дату, иначе 7 ч (было 8 ч).
- Если строки бодрствования нет, но deep + rem + core сходятся с `sleep_total` в пределах 2 %, это структурный ноль, как в ревизии 4 (часовой кэш отбрасывает нулевые строки `sleep_awake`): множитель эффективности равен 1, флага нет. Если стадии с итогом не сходятся, бодрствование неизвестно: множитель эффективности выпадает, остальные множители остаются, ничего не подставляется, флаг `efficiency_unknown`.
- Ночь без стадий (известен только итог) использует только множитель длительности (`sleep_input_status = 'duration_only'`, флаг `duration_only`, текст `energy.flag_duration_only`). Такой день настоящий вход и остаётся в выборке порогов вердикта.
- Ночь с `sleep_total` вне диапазона 3,0–14 ч (например, 1,25 ч при частичной записи) считается ночью без пригодных данных о сне: банк удерживается, день получает флаг `missing_sleep_input`. Границы те же, что в `completed_night_duration_assessment_v1`.
- Ночь без пригодных данных о сне больше не заполняется средним за 7 дней или медианой и не считается ночью с нулевым качеством. Шаг удерживает банк (нет восстановления, расход не применяется), а день получает флаг `missing_sleep_input`. Брифинг отдаёт необязательное поле `energy_bank.value_date` с датой последнего настоящего значения, и веб подписывает резерв этой датой («Energy reserve · 6 дек»). Число, ёмкость, расход, восстановление и вердикт в таком брифинге и в объяснении берутся из опубликованного конечного снимка этой даты (`ApplyHeldEnergyValue`), а не из банка удерживаемого дня, который пересчитывается скользящим окном с 50.
- Новое поле компонентов `sleep_input_status`: `complete`, `efficiency_unknown`, `duration_only` или `missing`. Декодер `EnergyComponents` принимает старые и новые снимки.
- Пороги вердикта (`energy_verdict_bands_v1`) принимают снимки v5 вместе с v4 и v3. Дни с `missing_sleep_input` исключаются из выборки порогов, как раньше `imputed_sleep`.

Известное ограничение: удержание пропускает расход этого дня. Это вернётся на рассмотрение в этапе 6 плана аудита. Голдены перегенерированы (`UPDATE_ENERGY_GOLDEN`). История пересчитывается полным пересчётом.

## MCP compare_periods: «нет данных» вместо нуля (mcp_period_compare_v2)

Если в периоде A, B или в обоих нет данных, период получает `status: "no_data"`, а `value`, `min`, `max` и `avg_per_day_with_data` равны `null` (было 0). `change_pct` от «нет данных» не считается: он `null`, причина в новом поле `change_reason`. Измеренный ноль остаётся нулём. Для каждого периода добавлено покрытие: `days_with_data`, `days_in_period`, `coverage` и `avg_per_day_with_data` (на день с данными, а не на календарный день). `TestMCPPeriodCompare*` и `period_compare_test.go` покрывают пустые и частичные периоды.

## Dashboard cards show the latest value with its date (visible change)

Every dashboard card without a value for the dashboard day now shows its latest earlier non-zero value (among the 31 latest earlier days that have at least one non-zero hourly row, the newest whose source-resolved daily value is non-zero; days with only zero rows do not count toward the 31), with the date that value belongs to (`CardData.date`). Before, only resting heart rate and wrist temperature carried, and only from the previous day; every other card without a value today was hidden, and a measured zero of heart rate, energy, sleep and similar cards was hidden too. The carried value uses the same aggregation as today's value (source priority for sums, sample-weighted average for averages, physical step hours for steps). A measured zero still counts as today's value only for steps. A card with no history at all is still hidden. `prev` stays the previous day's value. The unit label comes from the day the value belongs to.

The rule is `dashboard_card_carry_v1`; the candidate days per card are found in `dashboardCacheQuery`. `TestDashboardCardCarryFollowsLatestValueRule` checks the macro against the rule, and `TestGetDashboardServesOnlyAnAtomicallyCompletedSnapshot` checks a five-day-old carry end to end. The response shape is unchanged. The evening report (published to the in-app inbox and APNs) and the MCP `get_dashboard` tool read these cards: in the evening activity block a carried card names its own date, so an older value is never presented as today's.

## Briefing callers read the dbt macros (no formula change)

The dashboard briefing and the local sleep-shadow readiness now take four results from dbt macros instead of Go functions: the readiness evidence classification (`readiness_evidence_v1`), the headline (`headline_v1`), the day's action with its caps (`today_guidance_v1`) and the sleep-disruption evidence of a published sleep night (the `sleep` key of `illness_channels_v1`). Each macro was compared with the Go function it replaced on PostgreSQL before the switch. The headline's Go evaluator is deleted; its results are pinned in `experiments/dbt_metrics/fixtures/golden/headline_cases.json.gz` and `headline_health_cases.json` and checked by `TestHeadlineMacroMatchesGolden`, `TestHeadlineMacroMatchesGoldenHealthFixtures` and `TestLiveBriefingServesMacroHeadlineAndGuidance`. The Energy bank, verdict and daily-fallback twins (`DrainV2`, `AsymptoticCapacity`, `ChooseVerdictV2`, `ApplyStressFlagVerdictOverride`, `computeLegacyEnergyBank`) are deleted the same way (`energy_bank_cases`, `energy_verdict_cases`, `energy_legacy_cases` fixtures; `energy_golden_test.go`, `energy_legacy_golden_test.go`). The other twins named above (`readiness_evidence_sql_test.go`, `today_guidance_sql_test.go`, `TestIllnessEvidenceBuildMatchesReference`, `TestShadowSleepEvidenceMatchesGoComponents`) remain test oracles.

Two label-level differences, no number changes:

- The `method` of the sleep-disruption signal of a published night is `daily_scores_mean_std:local_shadow_sleep` (it was `local_shadow_sleep`).
- A failed illness evidence evaluation is now an error returned through the briefing and the shadow readiness. Before, an internal `evidence_unavailable` stress flag carried the failure to the classifier.

## Briefing sections read the dbt macros (no number changes)

The status, the per-line notes and trends and the summary of the sleep, recovery, activity and cardio sections now come from `briefing_sections` (extended with the sleep nights and HRV/RHR inputs) and the new `briefing_section_notes_v1`. Go only picks the inputs and localizes the text. Both sections also return their scored steps, served as `explanation_key` and `steps` on the briefing section (additive fields) and explained by `GET /api/explanations/section_sleep` and `section_recovery`. When a metric has no value for the day, the line shows the latest value with its date, never 0 or an average. `TestBriefingSectionsMacroMatchesGoScorers` compares the macros with the former Go scorers on PostgreSQL; the scorers remain only as test oracles and for the pure `ComputeBriefing*` family that B7 removes. The readiness caps (R2) are still in Go.

## MCP analytics computed in dbt (one intentional change: find_anomalies with SD = 0)

The MCP tools `compare_periods`, `find_anomalies`, `get_weekly_summary` and `get_personal_records` now take their arithmetic from dbt macros (`mcp_period_compare_v1`, `mcp_metric_anomalies_v1`, `mcp_weekly_summary_v1`, `mcp_personal_records_v1`). The daily points, the SUM or AVG choice per metric, the ISO-week grouping, the rounding to two places and the tie rules are the same as before, and the responses are byte-identical in the parity fixtures. `TestMCPPeriodCompareMatchesGoOracle`, `TestMCPMetricAnomaliesMatchesGoOracle`, `TestMCPWeeklySummaryMatchesGoOracle` and `TestMCPPersonalRecordMatchesGoOracle` compare them with the former Go arithmetic.

The one change: when every point in the window has the same value, the population SD is 0 and `find_anomalies` now returns an empty `anomalies` list. Before, each z-score was 0/0 or x/0 (NaN or Inf). Points that differed from the mean only by floating-point noise could be reported as infinite-z anomalies, and an infinite z-score cannot be encoded as JSON, so the response was an error. `mean` and `stddev` are reported as before (`stddev` is 0). `TestMCPMetricAnomaliesZeroSDHasNoAnomalies` covers this case.

## Readiness band emoji follows the band (visible change)

The readiness band (`optimal` at 80 and above, `fair` at 50 and above, otherwise `low`) is defined once in `experiments/dbt_metrics/macros/readiness_band_v1.sql`. `readiness_score_v1` uses that macro for its `band` column. The Go `health.ReadinessBand` mapping stays identical to it; `TestReadinessBandMacroMatchesGoForEveryScore` compares every integer 0..100 against the macro on PostgreSQL. The band thresholds and the scores themselves do not change.

Before, the Telegram and report readiness emoji in `internal/notify/report.go` used their own cut-offs (60 and 75), which disagreed with the band. Now the emoji is taken from the band. Only the displayed emoji changes:

| Readiness score | Band | Emoji before | Emoji after |
| --- | --- | --- | --- |
| 0-49 | low | red | red |
| 50-59 | fair | red | yellow |
| 60-74 | fair | yellow | yellow |
| 75-79 | fair | green | yellow |
| 80-100 | optimal | green | green |

`TestReadinessEmojiFollowsBand` pins the mapping at the boundaries.

## Briefing alerts and legacy insights move to dbt (D2; new insight policy revision, no schema bump)

`internal/health/insights.go` and `alerts.go` are deleted. `insight_day` computes the two alerts that survive as findings, with the same rule as before: the new finding keys `respiratory_rate_week_shift` and `wrist_temp_week_shift` (kind `multiday`, model `insight_candidates_v1`, policy block `insight_policy.week_shift`). The mean of the last 7 days differs from the mean of the 23 days before it by more than 2 population standard deviations of those 23 days (either direction); it needs 4 days with a value in the week, 2 in the baseline and 9 in total; values at or below 0 are missing; a flat baseline (SD 0) stays silent. Editing `insight_policy` changes `policy_rev`, so this is a new policy revision: the backend and the dbt workers must be deployed together (a receipt of another revision waits for its own worker). `SchemaContractVersion` and the formula versions (`insight_day/1`, `/2`) do not change.

`BriefingResponse.Alerts` is filled from the day's insight_day view (briefing endpoint, morning and evening reports, MCP `get_health_briefing`); `GetHealthBriefing` leaves it empty. `correlation` and `insights` stay in the response as `null` (retired; released clients decode them as optional).

Parity: `internal/health/week_shift_oracle_test.go` keeps the old Go rule as the oracle and writes 42 scenarios to `experiments/dbt_metrics/fixtures/week_shift_oracle.json` (both thresholds at 1.98 and 2.02 SD in both directions, today and the day before missing, coverage edges 3/4 recent days, 1/2 baseline days and 8/9 total days, flat baseline, stale data ten days old, non-positive values, sparse baseline, data older than 30 days). `scripts/test_insight_day.py` replays every scenario through the real dbt models and requires the finding exactly when the oracle fires, in the oracle's direction.

Visible changes:
- **Data source.** Breathing is now the overnight mean of the main-sleep window and wrist temperature the night's sleeping sample (as the other insight_day tiles), not the daily value of the aggregate cache. The window is anchored at the receipt day (today) instead of the last date with data.
- **Texts.** The alert texts are kept in en/ru/sr, minus the advice clause ("rest if something is off"): findings never carry advice. A repeat and a chronic line show the same full text.
- **Ranking.** The finding competes with the other cards (limit 2) and, as the top card, can be the verdict's reason (`verdict.reason.<key>`, new short texts) and action `easy_day`. Before, alerts never touched the verdict. It also appears in the morning report as a new finding, and with a revision that is not yet published (or a fallback) the alerts list is empty.
- **Removed.** The HRV variability alert (CV over 15 %) and the legacy briefing insights (steps, HRV after active days, sleep on active days, overtraining) and the evening "Observations" block are gone (decision D2); the `correlation` chart data is no longer computed. In the evening report an alert is no longer repeated as a "new finding" (it is listed once, in the alerts section).

## insight_day/2: sleep need and typical wake time in dbt (V30-2, no contract bump)

The backend writes `insight_day/2` receipts. Go no longer calculates the sleep need or the typical wake time; the receipt carries their raw inputs and dbt calculates them (macros `insight_sleep_need_v1` and `insight_typical_wake_v1`, model `worker_insight_decisions_v2`). `SchemaContractVersion` stays 30; the `/1` model and reader stay in place.

- **Sleep need.** The goal (`sleep_goal_h`, a setting) wins. Otherwise the median of at least 7 nights that are `available` and `final`, in the cohort of the anchor night (source, epoch, algorithm), within D-30..D-1. The anchor is the night of day D, else the latest night, even with status `insufficient_history`. An even count gives the mean of the two middle values; the result is rounded to 3 decimals as `insight.Round3` did. Output: `sleep_need {hours, basis goal|usual|none, n, window}`. It stays the median (decision D4), not the mean of `sleep_duration_reference_v1`.
- **Typical wake time.** At least 7 local wake minutes (`wake_times`, last 14 days before D); the median, and for an even count the upper middle value, as `typicalDerivedWakeMinutes` does. Output: `typical_wake_min`.
- **Behaviour change (D8).** The bedtime used to be computed in Go from receipt fields before the result existed. Now `SleepNeedH` and `TypicalWakeMin` that the presenter reads are filled only from the published result (a `/1` result keeps feeding them from its evening block). Until the result is published (seconds to minutes after capture, or with capture off) there is no bedtime line. `internal/insight/present.go` is unchanged.
- **Parity.** `internal/storage/insight_sleep_need_parity_test.go` keeps the Go implementation as the oracle and compares it with the macros on fixtures (source change on day D, 6 and 7 usable nights, goal priority, even counts, upper-middle wake time, window edges, DST, random cases) and compares the rendered night hint. `experiments/dbt_metrics/scripts/test_insight_day.py` replays every `/1` case as a `/2` receipt and requires the `/1` result plus the two new fields.
- **Rollback.** Release V30-1 (writes `/1`, reads both versions).

## insight_day/4: partial day for resting heart rate and HRV, favorable tile colour (no contract bump)

Apple Health refines the day's resting heart rate and HRV during the day (2026-12-08: 53 in the morning, 57 at 17:05, final daily values usually 64-68), and a receipt is always captured on its own day. The backend writes `insight_day/4` receipts (same inputs as `/3`; the hash covers the version); `worker_insight_decisions_v4` gives the `/3` result except for the partial day:

- A tile of a key with `partial_today` in `insight_policy.monitor` (`resting_hr`, `hrv`) whose value is the receipt day's own has state `partial` (`state_reason` `partial_day`): the value is shown (never "—"), with the usual range when one exists, label "partial day so far" / «за неполный день» / "za nepotpun dan" (`monitor.state.partial`), no verdict, not adverse, not favorable. For the domain state it is neither a deviation nor insufficient. Without a value today the tile shows the latest earlier value with its day, as before.
- Findings never read a partial value. `insight_monitor_v1` adds, for those keys, judged rows of the last complete day (tile day minus one); `insight_candidates_v1` reads only judged rows, so a single-metric signal, recovery strain and the illness rule use yesterday and the day before. The trend finding leaves the receipt day's value of those keys out of its series. Other keys and complete days are unchanged; `/1` to `/3` results are byte for byte the same (`test_insight_day.py` replays them).
- The verdict's `pulse` check (any resting heart rate or HRV today, else `stale_watch`) is about data presence and still counts a partial value.

Tile colour (presentation, all versions): `InsightMonitorTile.favorable` (optional) is true for a deviation in the metric's good direction (`good` in `insight_policy.monitor`, from the catalog `good_direction`: resting heart rate below, HRV and SpO₂ above); breathing, wrist temperature and sleep (target band) never get it. The web tile is green for favorable and warn for adverse; usual, insufficient and partial stay neutral. The resting heart rate and HRV explanation of the current day (`explain.PresentVitalPartialDay`) shows the value without the usual-level sentence and the comparison; the readiness contribution block is unchanged.

`SchemaContractVersion` and `SCHEMA_VERSION` stay 30. The worker supports `/1` to `/4`; the backend reads all four and writes `/4`. The policy revision changes (`good`, `partial_today` in the monitor policy), so the backend and the five tenant dbt workers are deployed together; rollback follows the `/3` steps below with `/3` in place of `/2`.

## insight_day/3: verdict rules decided by dbt (V30b, no contract bump)

The backend writes `insight_day/3` receipts (same inputs as `/2`; the hash covers the version). The result is the `/2` result plus a `presentation` block, computed by the macro `insight_presentation_v1` in model `worker_insight_decisions_v3` from `insight_policy.presentation` of `metric_presentation.yml`. `SchemaContractVersion` and `SCHEMA_VERSION` stay 30. The worker supports `/1`, `/2` and `/3`; the backend reads all three. The policy revision changes with the new `presentation` block, like any policy change (receipts and delivered stand-ins of the old revision are not mixed with the new one).

`internal/insight/present.go` only formats what the result says. What moved, and what stays request-time:

| Decision | Owner now |
| --- | --- |
| Preliminary cap push_hard -> moderate, its action, the modes a preliminary verdict may speak for | dbt: `presentation.preliminary {mode, action_id}`; the rule table is `preliminary.cap_modes` / `modes` of the policy |
| Bedtime and "bedtime is past" | dbt: `presentation.night {bedtime_min, past_from_min}` (0 when the bedtime is before midnight); Go compares the clock with `past_from_min` |
| Day part boundaries 12 / 19 | dbt publishes `presentation.day_parts {morning_until_hour, day_until_hour}`; the clock is request-time, Go compares it |
| `staleVerdict` (a stand-in never speaks for another mode) | dbt publishes `stand_in.same_mode_only`; the revision source and the live briefing mode are request-time |
| `dropTrend` (stand-in whose readiness echo differs, or a live mode in `trend.suppress_modes`) | dbt publishes `stand_in {drop_kinds, drop_on_readiness_mismatch, drop_modes}`; source, live mode and live readiness are request-time |
| `deriveUpdateReason` | dbt publishes the ordered rules `update.rules` and the facts `update.facts {sleep_today_milli, readiness}` of each result; Go compares the facts of the delivered revision with the current ones (the delivered revision is request-time) |
| `watchSilent` 36 h | dbt macro `data_freshness_v1` since B6 (no change here); freshness depends on the clock, so it stays outside the result |
| Wake time used for "before wake" (`nowMin < wake`) | the 07:00 default is dbt's (`night.default_wake_min`); the typical wake and the profile's morning report hour (a setting, not an input of the result) stay request-time |

Results of earlier versions and the fallback revision (no result) carry no block. `insight.LegacyPresentation` builds the same structure from the catalog policy and the receipt fields exactly as the presenter did before, so `/1` and `/2` results show the same output as before; it and `insight.UpdateFactsFromInputs` are removed with the last readable `/2` result. `internal/insight/present_oracle_test.go` keeps the previous presenter and `deriveUpdateReason` verbatim as oracles; `present_parity_test.go` compares them with the new path, with the block computed by the macro on PostgreSQL, over clock boundaries (11:59, 12:00, 18:59, 19:00, every minute around bedtimes), sources, modes, readiness echoes and every update reason. `TestInsightWatchSilentMatchesPreB6Oracle` pins the 36 h boundary.

Rollback: release V30-2 writes `/2` and reads `/1` and `/2`; a delivered `/3` revision reads as missing there (the fallback verdict shows) until the next receipt is published. **The backend alone is not a rollback.** The V30b worker computes only receipts of its own policy revision (the `presentation` block is part of it), so after a backend-only rollback every new `/2` receipt stays pending (the V30-2 backend writes the old revision). Roll back in this order: (1) restore the previous `release.env` and the previous `worker.env` of each of the five tenant dbt workers (`worker.env.before-<sha>`), (2) run the deploy gate with the previous backend image, (3) redeploy the five workers from the previous worker image, and check that they log `{"status": "idle", "consecutive_failures": 0}`, (4) check that a newly captured `/2` receipt gets published: after the next sync, its `insight_day` row appears in `hdbt_decision_results` with `formula_version = 2` and the decision queue holds no pending or blocked `insight_day` row for the current policy revision. Roll forward is the supported direction.

**Unrepresentable numbers.** The macro reads the readiness and the sleep value through `insight_json_float` (a number that underflows or overflows float8 reads as unknown) and computes the bedtime in `bigint` minutes with a bounded sleep need, so one malformed receipt gets null facts or no bedtime instead of failing the build of the whole batch (`TestInsightPresentationMacroSurvivesUnrepresentableNumbers`, `/3 rule` cases in `test_insight_day.py`). **Incomplete blocks.** The worker's integrity check (`PRESENTATION_FIELDS`) blocks a `/3` result whose presentation block misses a field or has the wrong type, and `insight.ParseResult` rejects such a result, so an empty `day_parts` or `stand_in` never decodes to zero hours or a rule that never applies. **Default wake.** `presentation.night.default_wake_min` (policy `presentation.night`, 07:00) is the usual wake time assumed without a typical wake time and a morning report hour; `LegacyPresentation` reads the same policy value.

## Report freshness and weekly digest numbers in dbt (B6)

**Freshness (macro `data_freshness_v1`).** The "watch is off", "phone is off" and "sleep is stale" verdicts of the morning and evening reports now come from one macro: sleep (`sleep_total`) 36 h, watch (the fresher of HRV and resting heart rate) 36 h, phone (`step_count`) 24 h. A source is stale when it is unknown or older than the threshold; exactly the threshold is still fresh, one second more is stale. The age is whole hours since the newest text timestamp of the metric (never negative); the banner text, "Nh" up to 47 h and "N days" from 48 h, is unchanged. Go (`notify.freshnessFrom`) only carries the rows and formats. `DB.watchSilent` (the insight "watch is silent" flag) reads the same watch row instead of its own copy of the 36 h threshold. `TestDataFreshnessMatchesGolden` compares the macro with the golden results of the former Go arithmetic (`fixtures/golden/data_freshness.json`) on the threshold edges (+-1 s), DST (Europe/Belgrade, 29 March), offset formats, future timestamps, an unparseable newest text and the lexicographic maximum across offsets. No visible change. One unreachable difference: a timestamp in year 0000 or with a UTC offset beyond +-15:59 now counts as unknown, where Go parsed it.

**Weekly digest (N5, macro `weekly_data_quality_v1`).** The counts of impossible and suspect points per metric, the missed sleep nights and the watch-off hours (silence since the last HRV write, capped at the window, not reported under 6 h) come from one macro. The MCP weekly macro `mcp_weekly_summary_v1` does not fit (it sums ISO weeks of a metric). The only visible difference: the metrics inside "impossible" and "suspect" lists are now printed in alphabetical order (the Go map made the order random). `TestWeeklyQualityMatchesGolden` compares the macro with the golden results of the former code (`fixtures/golden/weekly_quality*.json`; window edges, quality filter, zero quantity, the 6 h and window-cap edges, future HRV).

## Morning cap takes the published typical wake time (S2, B6)

The adaptive deadline (typical wake time + 1 h, clamped to 23:00) takes the typical wake time from the published `insight_day/2` or `/3` result (`typical_wake_min`, calculated by dbt) through `DB.PublishedTypicalWake`, instead of the Go median. Which result: today's newest published `/2` or `/3` result (latest receipt capture wins); until today's receipt has one, yesterday's stands in. Not used: anything older, a `/1` result, a result with fewer than seven wake times (null), a blocked result, a value outside 0..1439, and any result when result reads are off.

When no `/2` result is published (profiles without decision capture, a new profile, or before the first result) `DB.TypicalWakeContext` falls back to the former Go path, `GetTypicalWakeTime` with its median over canonical wake rows and its sleep-stage fallback, unchanged. Only when neither knows the wake time does the static order apply: the configured cap hour, else the morning hour + 4 with a floor of 11, clamped to 23. So no profile loses the adaptive cap; the Go median goes away once every profile publishes `/2` (wave B). `TestMorningCapUsesPublishedTypicalWake` covers each case.

## Overnight baseline range writer (no formula change)

The baseline phase of full recompute and of historical repair now writes `daily_scores.baseline_hr_overnight` for up to 128 dates per maintenance unit instead of one date per transaction. Only the execution strategy changed. The formula, the wake-window rule, the `quality='ok'` filter, the median, the fallback 03:00 to 06:00 window and the rule that a date without a valid median is left untouched are the same, and `AggregateContractVersion` is not bumped.

A unit resolves wake times with the batched resolver (`WakeTimesForDatesContext`, already tested for per-date equality), then reads every window's median in one statement and updates all rows in one statement: five statements per chunk instead of about four per date. Each chunk is a savepoint inside the unit's transaction. Outside maintenance, a confirmed rollback replays the remaining dates through the per-date writer. Inside a maintenance unit it goes to the runner, which releases the gate and retries a smaller span (128, 8, 1 date) with a fresh deadline. An unknown commit outcome stops the run. The per-date writer stays in place for the live Today pass and single-date rebuilds. `TestBaselineRangeWriterMatchesPerDate` compares the whole `daily_scores` table row for row against the per-date path over a fixture with two DST changes.

## Sustained HR load range writer (no formula change)

`upsertSustainedHRLoadRangeContext(ctx, from, to, loc)` writes `daily_scores.sustained_hr_load` and `stress_flags` for a date range with a fixed number of statements per chunk (at most 128 dates by default) instead of about 35 statements per date. Only the execution strategy changes. The coverage gate, awake-HR baseline, hourly series, dbt hourly-stress and stress-signal macros, `energy.z_threshold`, the gated/NULL rules, the `stress_signals` and `personal_baseline` decision receipts and `AggregateContractVersion` are unchanged.

A chunk resolves wake windows with the batched resolver for the chunk and its 30-day lookback, counts coverage and builds the 5-minute buckets once per window, merges them per date, and evaluates the dbt macros over all dates in one statement each (HRV, temperature, respiratory and overnight-HR channels included). The load is written as shortest-decimal text cast straight to `real`, as the per-date literal is parsed. The writer requires the simple query protocol (the production pool setting) and returns an error on a pool configured for another mode. With decision capture on, the SQL text is about 83 KB per date at prod-like overnight density (40 HRV and 90 respiratory samples per night). Measured over a true 1,024-date fixture, a 128-date chunk has 17 statements, a largest statement of about 8.6 MB and about 10.6 MB in total, while a 1,024-date chunk has a largest statement of about 69 MB and about 85 MB in total, which is why the default is 128. Top-level chunks commit as one transaction; only `pgx.ErrTxCommitRollback`, 40001 and 40P01 replay the chunk's dates, each in its own transaction, and every other commit error (08xxx, 40003, transport) stops the run as unknown. Inside a caller's transaction a chunk is a savepoint: a failed SAVEPOINT or RELEASE is fatal and never replayed, while a work error whose rollback to the savepoint succeeded replays per date. A released savepoint is not counted as durable. `TestSustainedRangeWriterMatchesPerDate` compares `daily_scores` and every receipt (except `captured_at`) with the per-date path, with capture on and off, over a fixture with both DST changes.

## Recovery, passive, acute, chronic and derived phase chunks (no formula change)

Full recompute and historical repair ran these five phases one date per transaction. A maintenance unit now covers up to `maintenancePhaseChunkDates` (32) dates and calls the phase's existing range function once (`backfillRecoveryStabilitySnapshotsForMaintenance`, `BackfillPassiveEfficiencySnapshots`, `BackfillAcuteRiskSnapshots`, `BackfillChronicLoadSnapshots`, which now reaches its chunked range writer). The journal cursor advances past a chunk only after its transaction commits; a crash mid-chunk redoes the chunk, and every write is an idempotent upsert. Only the execution strategy changed: formulas, versions and `AggregateContractVersion` are untouched, and the sustained phase calls its range writer (`upsertSustainedHRLoadRangeContext`) through `dispatchSustained` in units of 128 dates. Inside a unit, the range writers (baseline, sustained, chronic) and every optional lookup return a confirmed rollback (40001/40P01) to the runner instead of replaying or falling back in the unit; outside maintenance (live reads on a pooled connection, single-date rebuilds) the range writers keep their own per-date replay and a rolled-back optional publication lookup still falls back to the local evaluator.

A unit that the server confirms rolled back (`pgx.ErrTxCommitRollback`, SQLSTATE 40001 or 40P01) is not repaired inside its transaction. The error goes to the runner (`maintenanceMustPropagate`), which rolls the unit back, releases the gate and retries a smaller span with a fresh deadline, each unit with its own gate hold, timeout and transaction. The ladder is 32 then 8 then 1 date; the sustained phase steps 128, 8, 1. A unit of more than one date has a 3 minute budget, a single date 30 seconds. A unit that exceeds its own deadline while the caller's context is still live is rolled back and steps down the same ladder. The reduced span is held until the end of the interval whose unit failed, so a runner does not pay another full timeout at the failing size inside that interval; right after it the phase's normal span is tried again. Frames nest, and the startup runner advances the cursor after every committed unit. The precedence is the same everywhere in a unit: a fatal marker, a spent context or a confirmed rollback is checked before any fallback, miss mapping, probe or per-date replay (decision-journal capture, publication lookups, Energy config, settings reads, epoch preloads), and a writer stops at its first date error. The fatal markers are an unknown commit outcome (chronic, baseline, sustained), a failed release of the sustained chunk, a sustained pool without the simple protocol, and a failed publication, decision-journal or aggregate savepoint. A fatal marker is never retried or replayed. Any other failure, including an unknown commit outcome, is fatal as well; replaying a unit that did commit is idempotent (upserts, `ON CONFLICT DO NOTHING` receipts, deterministic updates). Derived readiness scores a chunk with strict receipt capture and, if that fails, retries date by date so one rejected receipt only costs its own date. Readiness inputs that sum REAL values now aggregate in a fixed order (`ORDER BY qty`) so the same rows always give the same sum; stored integer scores are unchanged on the verification fixture. Event base rates and the recovery and passive feature replays are clipped to the history a single-date call loaded (90 and 180 days before the date), because the single-date maintenance did not see older rows and the stored payloads must stay identical.

Derived readiness is scored for a chunk in one `history` call over the same calendar windows (`readinessSourceMaps`, `calendarAlignedValues`) and written with one batched UPDATE of `readiness` and `score_version`; the scoring reads nothing from `daily_scores`, so no date depends on a score written earlier in the chunk. Dates without any HRV, resting HR or sleep data still go through the old per-date call so decision receipts stay identical. The historical Energy repair stays per date inside the chunk's transaction. `TestMaintenancePhaseChunksMatchPerDate` and `TestRepairHistoricalDependenciesChunksMatchPerDate` compare every output table row for row (excluding `computed_at` and the journal's `captured_at`) against the legacy per-date behaviour for chunks of 1, 7 and 32 over a 2024 fixture with both Belgrade DST changes.

**Transactions per full recompute.** For N dates of history the runner opens, before retries and journal writes: N aggregate units (one date each), ceil(N/128) baseline units, ceil(N/128) sustained units, and ceil(N/32) units in each of the Recovery, Passive Efficiency, Acute Risk, Chronic Load and derived phases. For 365 dates that is 365 + 3 + 3 + 5 x 12 = 431 writer transactions (365 aggregate + 6 baseline/sustained + 60 across the other five phases); for 4,000 dates it is 4,000 + 32 + 32 + 5 x 125 = 4,689. Every unit also advances the journal cursor in its own small transaction. A rolled-back or timed-out unit is retried smaller: a 128-date unit splits into sixteen 8-date units, a 32-date unit into four, and an 8-date unit into eight single dates. Plan deployment estimates from these counts and from the 3-minute and 30-second unit budgets, not from the date count alone.

**Dirty dates during a recompute.** Foreground ingest keeps marking dates dirty in the durable journal while a recompute runs. When the aggregate phase ends, the runner clears, in one journal transaction, the dirty entries that a foreground refresh of this process applied at exactly the entry's generation and whose whole repair window the run covers: the date minus 17 days is not before the run's start, and the run's end date is not before the tenant-local today (a correction repairs that window, and the run stops at a fixed end date). Absorption is fail-safe against a timezone change: in the same transaction the runner re-reads the stored timezone strictly, and if the read fails, the value changed since the run started, or it differs from the zone the run uses, absorption is skipped entirely (one log line); every entry stays durable and the phase transition still commits, which only costs extra repair work. Absorption is also disabled outright when the tenant timezone is unset (no setting and no `REPORT_TZ`): the writers then run in UTC while the repair window's "today" is the process-local date, so the runner does not approximate a zone and every dirty generation is left to the Today coordinator. The remaining phases read those dates' current aggregates. A date mutated again after that refresh carries a newer generation and stays dirty, as do dates nothing applied (for example after a restart), dates with a pending HRV repair, and dates outside the range. At the end the runner passes no dates to the dependent stages: its finish callback only wakes the Today coordinator, which captures the durable journal itself (every dirty date with its generation, in one read), rebuilds and repairs those dates, and clears exactly the generations it captured. The journal is the single source of truth, so a requeue after a wait timeout, an ingest pass that already captured a generation, or a date dirtied again can neither be pended twice nor lost. A wake while a pass is running schedules one follow-up capture after it, which sees only what was dirtied meanwhile. Known limitation: a delayed ingest callback for a generation that a maintenance-triggered pass has already captured queues that date for one more repair pass. It costs one extra pass for an ingest-carried date (almost always a recent one) and never loses an update.

## Aggregate contract 9

`AggregateContractVersion` 8 was the shared-formula release (#295) and was not described separately here. Contract 9 changes two rollup rules.

**History is rebuilt at startup.** The contract checksum is part of `CacheMaintenanceIdentity`. The first start of a release with contract 9 therefore finds an unknown identity, and `RunCacheMaintenance` rebuilds each tenant's whole history. The range runs from the earliest date in `metric_points` or `daily_scores` through the latest. The worker repeats the range once per phase, in this order: aggregates (hourly and daily caches), overnight baseline, sustained HR, Recovery, Passive Efficiency, Acute Risk, Chronic Load, and the derived readiness and Energy writers. A unit is a span of dates in its own transaction: 32 dates for the Recovery, Passive Efficiency, Acute Risk, Chronic Load and derived phases, 128 for the baseline and sustained phases, with a 3-minute deadline; after a confirmed rollback or a timeout it steps down 32, 8, 1 date (a single date has a 30-second deadline). See the phase chunks section above. The worker runs one tenant at a time and gives way to foreground ingest between units. Expect roughly (days of history ÷ span) × (eight phases) short transactions per tenant, so plan for minutes to tens of minutes of background database load after the deploy. The cursor is persisted, so a restart resumes where it stopped. Synthetic `backfilled` Energy EOD rows are recalculated. Observed intraday Energy snapshots are kept.

**Sleep midnight summaries.** A row from an Apple Health archive import is always an interval fragment, even when it starts at exactly `00:00:00`. Such a row has `origin='apple_health_xml'` or, for imports older than the `origin` column, an `apple-health-import` receipt. Before contract 9, one archive interval that started at midnight counted as the source's day summary. It then dropped every other fragment of that metric, source and calendar day. Only a non-archive midnight row can now act as a summary, and it still takes precedence over fragments from the same source and day, including archive fragments. The rule lives in `keep_sleep_point.sql` and reaches every writer and raw reader through `sleepDedupClause`. The dbt hourly model and the native stage-day model use the same rule.

**Step physical hours.** The hourly source selection and the per-source grain selection now identify an hour by the UTC instant at which its local hour starts, within the label's calendar date. Before contract 9 the key was the wall hour together with the offset text. A live Watch hour stored as `10:00 +0100` and an archive rendering of the same hour as `11:xx +0200` therefore counted twice, both across sources and across grains of one source. Now they compete as one hour under the usual Watch > iPhone > other ranking, and the label of the winning cell is kept. A clock-change repeat of a wall hour still has two instants and counts twice. Offset-free labels keep the wall-hour key.

Known limit: when two spellings of one hour fall on different calendar dates (for example `00:00 +0100` and `23:00 +0000` the day before), both still count. Every single-date writer and reader would need the neighboring date to resolve that pair. Keeping the date in the key keeps single-date writers, ranged charts and the dbt worker in agreement. The pair can occur only for the hour next to midnight when two offsets are present.

Sleep fragments from a source without a summary are still assigned to the calendar date on which each fragment starts. A night that crosses midnight is therefore split between two dates. Assigning fragments to a noon-to-noon wake date would change sleep day grouping in every sleep reader and would require refreshing neighboring dates. That change is outside contract 9.

## Aggregate contract 7

Positive, accepted observations are ordered by their original timestamp before an hourly
average. Summed metrics first choose the maximum in each writer minute, then add those
float32 minute values in chronological order. Daily means and sums process hours in
chronological order within each source. A daily average gives each source equal weight
and visits sources in PostgreSQL's C collation. These orders fix the rounding seen by
both historical and incremental writers. Step-specific alias and withdrawal handling
continues to use its dedicated projections.

If a represented source/hour contains only rejected observations, both average writers
remove its obsolete cached hour atomically. An hour absent from the incoming source set
does not prove withdrawal. If a daily input is missing, the existing per-field and
whole-night retention rules still apply. A completed full repair is a separate result
from a historical production cache that predates this contract.

The archive harness in `experiments/dbt_metrics/scripts/verify_exact_aggregate_archive.py`
checks raw projections and records previous cache differences. Its average-hour repair
mode also executes the application writer on a private copy. The verification matrix records the
independent recalculation separately from the prior publication.

## Where to change a calculation

| Layer | Source | Responsibility |
| --- | --- | --- |
| Bucket and source policy | `internal/storage/aggregation_policy.go` | Known SUM metrics, daily mappings, sleep selection rules and aggregation contract identity |
| Hourly/daily SQL | `internal/storage/sql/aggregates/` | Embedded live and legacy queries; execution and transactions stay in `aggregates.go` |
| Pure business formulas | `internal/health/` | Readiness, activity, Energy and sleep calculations without database I/O |
| Versioned derived writers | `internal/storage/derived_metrics.go`, `wake_detection.go`, readiness writers | Input hashes, formula/feature versions, persistence and eligibility |
| Independent comparison | `experiments/dbt_metrics/` | Synthetic expectations, Go/dbt comparisons and local timings |

The exported `SumMetrics` map remains compatible with existing callers. Treat
it as read-only. Add or change canonical definitions in the policy catalog;
do not introduce another list in a transport package.

## Existing version storage

| Output | Existing identity | Meaning |
| --- | --- | --- |
| `derived_metrics` (including wake time) | `formula_version`, `inputs_hash`, calculation/finalization timestamps | Formula and exact input identity are persisted per metric/date |
| Readiness target and naive baseline snapshots | `formula_version`, `source_epoch` | Persisted writer/formula identity within the source epoch |
| Readiness feature snapshots | `feature_version`, `source_epoch` | One canonical payload per date/sub-score, overwritten by upsert |
| Energy snapshots | `formula_version`, components audit trail | Existing Energy formula identity; historical EOD backfill is separate from live buckets |
| Readiness daily score | `score_version` | Existing score revision |
| Raw hourly/daily rollups | Code-level aggregation contract version and checksum | Identifies the implementation in comparison reports; it does **not** stamp historical cache rows |

Do not interpret an updated code checksum as proof that every historical row
has been recalculated. Persisting rollup versions or running a production
migration requires separate design and authorization.

## Preserve context-specific behavior

Aggregate contract 6 counts equivalent timestamp representations of a usable step measurement once. The source, measurement grain, quantity and UTC instant must all agree. An observed nonzero offset takes precedence over a UTC rendering. Remaining ties use bytewise timestamp order, which gives the same local date on every replay. A repeated wall-clock hour with two distinct UTC instants contributes twice. Unknown offsets retain the legacy wall-hour rules.

Since schema contract v26, writers apply the same identity to two nonzero-offset renderings. Apple Health `export.xml` renders every record with the export-time offset, so exports from different DST seasons describe one sample with two texts. Live ingest and XML promotion rewrite such an incoming point to the stored rendering before the exact-key precedence rules run. The stored row keeps its day key. When several equivalent rows exist, the bytewise-first one is used, which is also the row contract 6 counts. UTC renderings are not merged on write; contract 6 aliases them at read time and a correction of either row ends the alias. Rows written before v26 are not rewritten by this change. To remove the duplicates that already exist, use the one-off `cmd/dedup_instant` tool; see [INSTANT_DEDUP.md](INSTANT_DEDUP.md) for the dry-run, staged apply, verification and rollback.

XML import coverage still uses the day the export itself rendered (the staged `local_date`), not the day of a stored rendering that a point repeats. A rewritten point therefore cannot extend verified coverage to the previous or next day and delete that day's other rows. XML imports resolve renderings in their own transaction before promotion, with one index probe per staged key and a separate time budget, so a full re-export of a large history does not consume the promotion budget or hold the cache lock. A point written between that pass and promotion is not merged; in the worst case one duplicate rendering remains, as before v26.

Aggregate contract 5 introduced a rule that selects the step source independently for each physical hour, using the local hour and UTC offset.
Apple Watch (including Ultra) takes priority over iPhone, followed by other
devices. Within a priority tier the largest usable total wins. The daily value
sums these hours. The combined v2 hourly and daily graphs and latest value
use this ranking. Device-specific graphs expose each device's observations.
A withdrawal reselects the affected hour from its surviving sources. The final withdrawal
leaves a missing daily value. An incomplete incoming packet preserves valid
measurements previously received from other sources.

Live and historical day totals reconstruct physical hours from retained points
and their sync or import receipts. A verified hourly zero contributes a
measured zero. Two occurrences of the same clock hour can select different
devices. Their contributions share one label on the hourly chart.

Legacy hourly keys contain local time and source. If a cache cell outlives
its source observations and a later partial sync cannot reconstruct it, keep
the previous winner for the entire wall-clock hour. A confirmed restoration
or withdrawal can change that result. Device charts still expose the individual
sources. The bounded post-wake calculation uses timed observations because
an old whole-hour total cannot be allocated to minutes after waking.

The daily steps chart and Activity read published daily quantities from
`daily_scores` when the maintenance journal certifies the calculation. A
dirty date is reconstructed from physical hours in the same database snapshot.
An incomplete rebuild or missing journal requires reconstructing the requested
range. The detailed metrics API still computes observation extrema and source
breakdowns separately.

Aggregate contract 3 gives each source equal weight for daily HRV, resting
heart rate, oxygen saturation, VO₂ max and respiratory rate. Each source
contributes its mean across valid hourly rows to foreground, full, incremental,
and date-bounded writers and the unfiltered daily chart. Raw morning evidence
and per-source or intraday readings retain their own grain. An unknown ordinary
metric defaults to AVG. The live writer sums an unknown `sleep_` metric.
Historical hourly aggregation applies its catalog and default rule.

Sleep selection has a conservative divergence check (minimum above one hour,
maximum greater than minimum × 1.4), then Watch/RingConn/maximum priority.
Non-archive midnight summaries take precedence over fragments from the same source/day (contract 9).
Incomplete picked sleep preserves the previous daily block. A complete
coarse replacement can clear prior stage values. Ordinary nullable daily
fields use COALESCE. Non-sleep hourly upserts can retain an old row when all
points become invalid; a clean rebuild has no previous row to retain.

Deleted points are different from invalid ones. Within the dates it rebuilds,
the historical aggregate writer (full recompute, both unit shapes) deletes every
non-step hourly cell (metric, wall hour, source) that has no stored point left,
clears a daily metric column whose rebuild query returns no row, and clears the
daily sleep block of a date without any sleep hourly row
(`cache_maintenance_orphans.go`). `step_count` hours stay: a legacy step hour can
be the last record of its measurements, so a bulk deletion of step points must
withdraw those hours itself. A dirty date the full recompute catches up (a large dirty journal) is written by the live writer plus the same cleanup, in one transaction. The derived phase (both writer shapes) clears the
readiness score of a date that has no HRV, resting HR or sleep input of its own
left; no writer scores such a date. `daily_scores` rows are never deleted by
cache invalidation: the legacy Energy columns (`energy_capacity`,
`energy_eod_current`, `energy_drain`, `energy_verdict`) are end-of-day
snapshots of that day's live briefing and cannot be recomputed, so
`InvalidateDateRangeAggregates` clears only the recomputable columns. It also
keeps the `step_count` hours and daily steps, which the recompute rebuilds from
the surviving hours under the step rules.

These are explicit existing contracts. Correcting or unifying them is a
formula/behavior change, not a routine SQL cleanup.

## Workflow

1. Identify the affected writer and intended date/source policy. State whether
   the change should preserve, replace, or clear prior values when inputs are
   missing or invalid. Include timezone/day-key and source-epoch behavior.
2. For refactoring, record a baseline **before editing** with the guarded
   synthetic runner below. Keep that baseline for comparison; never overwrite
   it with the candidate output.
3. Edit the policy, SQL or pure formula. For a semantic change, bump the
   relevant existing formula/feature/score version and the aggregation
   contract version if rollup semantics change. Update independent expectations
   and dbt models only when the behavior change is intentional.
4. Test edge cases: competing sources, unequal coverage, source ties, midnight
   summaries, incomplete sleep, late data, quality invalidation, repeat writes,
   untouched dates, and incremental versus clean rebuild.
5. Compare old/new results by metric/date/source. Explain every difference
   with an input example and intended rule. Synthetic parity is a prerequisite,
   not proof of clinical validity or production performance.
6. For a future real-data comparison, define a read-only/isolated comparison
   scope first. Choose affected dates and required lookbacks, inspect coverage,
   review the diff, then authorize the specific production recalculation and
   release. Whole-cache force rebuild is not an automatic consequence of a
   formula edit.

## Local synthetic checks

Use Python 3.12+ and local Docker. Run one driver at a time; generated artifacts
and dbt profiles are shared within the experiment directory.

```bash
python3 experiments/dbt_metrics/scripts/run_go_contract.py --record
# Make the refactor, keeping the recorded baseline intact.
python3 experiments/dbt_metrics/scripts/run_go_contract.py --compare
python3 experiments/dbt_metrics/scripts/run_pilot.py
go test ./internal/storage ./internal/health
go test ./...
make contract-check
CGO_ENABLED=0 go build -o /tmp/health-calculation-modularity-server ./cmd/server
```

`--record` refuses to overwrite an existing ignored baseline. Each driver
creates its own marker-checked, loopback-only synthetic PostgreSQL container
and removes only that owned container and volume. The Go harness never reads
`DATABASE_URL`. Legacy coverage deliberately calls the aggregate writers
directly; it does not invoke later baseline/sustained-HR backfill stages.

The main pilot covers the existing completeness/coarse/quality differences
and benchmarks. The contract runner also pins unequal source coverage and
unknown metrics and compares live, legacy-force and legacy-incremental
snapshots against the recorded implementation. Ordinary DB integration tests
remain opt-in; a skipped integration test is not a successful DB check.

## Readiness formula 4

`ScoreVersion` is 4 and the worker supports readiness formula 4 next to 3 (`SUPPORTED_FORMULAS`); `SCHEMA_VERSION` is unchanged. Formula 4 is `readiness_score_v4` (formula 3 stays `readiness_score_v1`, byte for byte, for old receipts). A score needs at least two components that produced a z (count, not weight: RHR + sleep scores). With none the status is `no_components`, with one `insufficient_components`; raw and display scores and the band are NULL, never a neutral value, and `daily_scores.readiness` stays NULL. A missing same-day component is renormalized and no longer caps at 65; `hrv_provisional`, `hrv_sparse`, illness (45/65), the headline caps (`stress`, `sleep_debt`) and `low_sleep_quality` stay. The sleep z part is clamped to [-2.5, +1.0] and the duration and variability penalties are added after the clamp. A missing awake time is never imputed as zero (`infer_zero_awake` defaults to false); a recorded zero is kept. The v4 receipt carries the raw headline inputs, and the Go evaluation and the worker both run `headline_v1` and then the formula. The API adds optional `readiness_components_present` and `readiness_present_weight`; a day without a score is `missing` with a reason and the latest value with its date is served; the history response omits such dates. Cached readiness is recomputed through the `ScoreVersion` bump.

Expected effect on the owner profile (local copy, 2026-12-08, history reader, 2553 dates): 636 dates lose their score (602 with one component, 34 with none). They all fall in 2018–2025, none in 2026. The sleep clamp changes 147 dates: 122 with a raw sleep z above +1.0 go down, and 25 below −2.5 go up. It is the only cause of a changed score on dates scored by both formulas. The change is at most 3 points on 78 dates, 4–10 on 50 and over 10 on 19 (range −32 to +42). The 19 dates over 10 points all had an extreme raw sleep z (|z| from 3.2 to 26) that formula 3 passed through unclamped. Five of them are the tiny-sleep-SD case (30-day sleep SD under 0.4 h, z up to 26). The rest are single nights far from a normal SD of 0.8 to 2 h, such as a cluster in February 2026 with z 4 to 5. Eight had only RHR and sleep present (weight 0.60), where one component moves the score most. Six of the 19 are in 2026. The clamp now bounds these contributions, so the deltas are the intended correction, not a regression. A MAD floor on the sleep SD follows in audit stage 5.

## Readiness formula 5

`ScoreVersion` is 5 and the worker supports readiness formula 5 next to 3 and 4 (`SUPPORTED_FORMULAS`: `("readiness", 5)` stages `hdbt_w_readiness`); `SCHEMA_VERSION` is unchanged. Formula 5 is `readiness_score_v5` (formulas 3 and 4 stay byte for byte for old receipts). It changes what heart rate and HRV read: one value per night instead of a day average. The calculation is the macro `readiness_night_vitals_v1`; Go runs it over the live tables once per request and builds the receipt series (`NightHR`, `NightHRV`, newest first, with device, epoch, method and a points hash). No night number is computed in Go.

- **Night (O2).** Key = wake date of `completed_night_sleep` (complete and plausible). The anchor is the owner's longest complete episode. Another complete episode joins when its gap to a part already in the night is at most 60 minutes. A gap over 3 hours is a separate sleep and is ignored. A gap in between is ambiguous and gives no value (`ambiguous_segment`). Other no-value reasons: `night_not_eligible`, `no_complete_episode`, `segment_cap_conflict` (span over 16 h), `partial_stage_attribution` (stage rows cover under 90 % of a segment), `short_night` (window under 3 h). With stage rows the window is asleep stages minus awake stages; without them, the whole episode.
- **Device (O10).** Chosen per channel, not taken from the sleep owner: among devices that reach the channel minimum on their own, Apple Watch, then other watches and bands, then rings; tie: more points, then name. Cohort = device + profile epoch + method.
- **Night heart rate (O1).** Median of `heart_rate` points of the window; at least 24 points and points in two thirds of the elapsed hours; two different values at one instant of one device drop both.
- **Night HRV.** Median of eligible SDNN points, at least 3. No caps: `hrv_provisional` and `hrv_sparse` do not exist in formula 5 and n = 3 scores normally (the machine `quality` is `limited` for 3 and `final` for 4 or more; no text or status warns about it, and the serving status stays `fresh`). A live HealthKit receipt (plain `application/json`, or `application/json; metrics-contract=2`) without a method counts as SDNN, the only HealthKit HRV type; an explicit other method stays out. This is local to formula 5.
- **Baseline.** Calendar: today = night D, recent = nights D-6..D, baseline = nights D-29..D-7 of the same cohort. A channel needs the night of D and at least 7 baseline nights (`readiness_baseline_state_v2` counts by calendar window, not total minus 7). A cohort change (device, epoch or method) resets the baseline: the channel is absent for the next 7 nights. Sleep keeps its positional windows with at least 9 values and the formula 4 clamp and penalties.
- **Score.** Weights 0.40 HRV, 0.25 night heart rate, 0.35 sleep, renormalised over the components present, at least 2. Fewer gives no score (`no_components`, `insufficient_components`). A missing component is absent, never a cap or penalty. The API says `components_used` of `components_total` and `components_basis` (`full` or `partial`); the partial label is "по 2 из 3" (en "based on 2 of 3", sr "na osnovu 2 od 3"), with no penalty wording. Kept caps: low sleep quality, illness, and the headline caps. The headline is `headline_v2` (night heart rate and HRV, at least 7 baseline nights, no delta for a missing night).
- **API (all optional).** Briefing: `readiness_components_used`, `readiness_components_total`, `readiness_components_basis`, `readiness_baseline_warming` (channels `hrv`/`rhr` that have tonight but fewer than 7 baseline nights), `latest_night_hr`, `latest_night_hrv` (`{value, night_date, n, source}`, newest eligible night, omitted when none, display only). Each readiness component adds `window` (`night` or `7n`), `night_date`, `sample_count`, `coverage_h`, `device`, `quality`. The metric id stays `resting_heart_rate`; clients label by `window` ("Heart rate in sleep" for `night`). Explanation: `components_*`, `baseline_warming`, `latest_night_*`, per-input `night_date`, `coverage_h`; baseline window ids `nights_8_30` (heart rate, HRV) and `days_8_30` (sleep).
- **Cache.** A late point, replaced night or source correction marks the wake date dirty in the same commit; dates that read it in the recent or baseline window are recomputed. The `ScoreVersion` bump rebuilds cached readiness.

## Readiness formula 6: HRV z on the ln scale (visible change)

`ScoreVersion` is 6. Formula 6 is `readiness_score_v6`: formula 5 with the HRV z computed on ln(SDNN). `hrv_z_today = (ln today − mean ln baseline) / sd_pop ln baseline` and `hrv_z_trend = (mean ln recent − mean ln baseline) / sd_pop ln baseline`, over the same cohort and calendar windows as formula 5 (D, D-6..D, D-29..D-7; at least 7 baseline nights). A night value of 0 or less has no logarithm and is left out of the ln statistics. The ln spread has the floor ln(1.05): the denominator is `greatest(sd_ln, ln 1.05)`, the same floor as the shared night baseline, so a flat baseline gives `ln(today/base)/ln 1.05` instead of 0 (the unfloored z = 0 case is gone). Resting heart rate keeps its unfloored rule (SD under 1e-9 gives 0). Heart rate stays linear in bpm, the weights, the 0.6 / 0.4 blend, `70 + 15·Z`, the points mapping and every cap are those of formula 5. The ms fields (`hrv_current_ms`, `hrv_recent7_mean_ms`, `hrv_baseline_mean_ms`, `hrv_baseline_sd_ms`) stay linear and are display values; they are no longer the exact inputs of the HRV z.

Reason (stand 4.E, held-out dates, aggregate numbers only): the linear night SDNN z was right-skewed (skew 0.72, P(z > 2) = 7.6 %), the ln SDNN z is symmetric (skew 0.04, P(z > 2) = 3.8 %), so a high HRV night no longer reads as an outlier twice as often as it should. The shared night baseline (`internal/health/night_baseline.go`) already uses the same scale for HRV.

Rollout: `("readiness", 6)` is added to `SUPPORTED_FORMULAS` and stages `hdbt_w_readiness`; formula 5 worker receipts stay readable (`readiness_score_v5` is unchanged and still evaluated for them). Saved local formula 5 captures are not accepted by `VerifyLocalReadinessDecision` after the bump and must be recaptured. The receipt shape is that of formula 5, so no worker schema change: `SCHEMA_VERSION` is unchanged. The worker must be rebuilt from the release image. The `ScoreVersion` bump rebuilds cached readiness; scores move on dates where the HRV z changes (the same rise in ms reads differently on the ln scale; the direction depends on the level of the baseline).

## Go twins removed (B7a)

The macros are the only source of these formulas. Parity tests that compared a macro with a Go twin now compare it with golden results generated once from the twin before it was deleted (`experiments/dbt_metrics/fixtures/golden/`, helper `internal/goldenfix`; floats rounded and compared to 1e-9, integers and enums exactly): the illness signal stage (`illness_signals.json.gz`, including NaN and +-Inf measurements), the illness evidence build in three report zones (`illness_evidence_build.json.gz`: UTC, America/Los_Angeles, Pacific/Kiritimati), data freshness and the weekly data quality. `ComputeIllnessSuspicion` and the Go evidence builder no longer exist. `cmd/readiness_probe` is deleted (it only ran the Go briefing evaluator); `cmd/illness_probe` keeps working through the storage reader, which runs the macros.

The card trend has no Go fallback: a briefing card whose metric has no macro trend shows the latest value with its date and no trend text (status empty), never a trend computed in Go. `EnergyBank.Level()` returns only the `energy_display_v1` band; the legacy bank without a snapshot and the historical replay now take their band (and, for the replay, the clamp, drain floor and capacity) from the macro too.

## Earliest plausible date

`storage.EarliestPlausibleHealthDate` is `2000-01-01`. A client epoch-zero
timestamp (1970-01-01) once made the maintenance range walk about 16,700 empty
dates per phase.

- The cutoff is enforced at the storage write layer only. The receiver's
  parsing and validation (`internal/handler`) do not judge it, so a payload is
  accepted or rejected exactly as it was before the cutoff existed, and the
  storage writers then discard what is too old. Every raw writer (point
  inserts, XML import, bulk insert, sleep coverage, sleep periods with their
  episodes) skips rows dated before the cutoff and logs one `[QUALITY]` line
  with the writer name and counts only, never client names, sources or
  timestamps. The batch is not failed. Only a well-formed timestamp or an exact
  calendar date is judged (`IsImplausibleMetricTime`,
  `IsBeforeEarliestPlausibleHealthDay`); malformed values keep their previous
  behaviour. A skipped epoch period never deletes or replaces another night's
  saved episodes. No DB CHECK constraint exists.
- `CacheMaintenanceDateRange`, the journal cursor, dirty entries, repair
  windows and equivalent-instant resolution ignore pre-cutoff dates. A tenant
  with only such rows has an empty range, and its repeated maintenance runs
  write nothing.
- Only well-formed dates are judged; a malformed date is left to the existing
  validation.

Accepted limitation: if a dedup or HRV deletion removes an already-published
pre-cutoff row, the aggregate it fed is not marked dirty (`markAggregateDatesDirty`
filters those dates). Production holds no such rows and the writers cannot create
new ones, so this is not repaired.

## Startup recovery and historical corrections

Startup uses the tenant-local `_cache_maintenance_v1` journal in `settings`.
Its identity includes aggregate SQL/policy, readiness score, auxiliary cache,
Energy, and all readiness writer formula/feature versions. Bump the relevant
version when semantics change. The first unknown identity requires a historical
baseline; an exact completed identity with no dirty dates skips historical work.
A matching interrupted target resumes its persisted phase/date cursor.

Recovery runs bounded date transactions in dependency order: aggregate, overnight
baseline, sustained HR, Recovery, Passive Efficiency, Acute Risk, Chronic Load,
and readiness/Energy. The cursor advances only after commit. Background units
have a 30-second SQL deadline and yield to foreground cache waiters between
units. Continuous foreground work may delay maintenance. Source changes and
per-date dirty generations commit together; completion cannot clear a newer
correction. Final dashboard publication and the completion marker commit together.

Historical corrections rebuild changed live aggregate dates, then auxiliary and
writer-major dependencies from 17 days before the earliest changed date through
today. The extra horizon covers Chronic's 14 forward days and Recovery's three
forward nights. Synthetic `backfilled` Energy EOD rows are recalculated; observed
intraday rows remain the record of what was calculated at that time. Historical
hourly Energy graphs are not reconstructed by this repair.

When a contributing HRV point is withdrawn, the quality sweep, authoritative
XML promotion or Auto Export removal records an exact-date repair in the
tenant's settings, in the same transaction as the point change. That transaction
also clears the date's HRV hourly/minute rows, daily HRV, readiness and score
version, and refreshes the dashboard snapshot. All cached readers therefore
withhold withdrawn values even if the subsequent repair fails. The morning
reader additionally suppresses pending cached HRV while allowing fresh samples.
The aggregate writer rebuilds surviving samples with its usual weighting rule
and clears the marker in one transaction. Other
dates keep their same-day fallback. Startup can recover a surviving marker
even if an older binary has already drained the general dirty journal. This
event-driven repair covers new confirmed changes; old caches without such an
event require separate evidence before any retrospective repair. When the
withdrawal removes the tenant's last hourly observation, the coordinator
publishes an empty dashboard and completes the matching dirty generations.
Archived delivery attempts retain their original bodies. The dbt pilot carries
the date's pending-repair flag in its HRV cache extract so its morning value
matches the Go reader throughout the repair.

The startup worker retries incomplete tenants without monopolizing the installation
queue. Manual backfill commands remain available. Local parity and isolated DB
checks do not prove production latency; release acceptance requires a real sync
and repeated startup on the deployed image pair.

## Revision-bound sleep projection pilot

Each tenant can pin one revision-bound pilot range and source set. A rollback
returns reads to Go and retains this association to enforce confirmed sleep
withdrawals against legacy records and stale replays. Subsequent preparations
use the same range and sources. Changing them requires an explicit handoff
that preserves the withdrawn dates already owned by the projection. Deleting
the publication row would discard that protection.

Candidate preparation and publication are separate operator actions. Review
the range and source coverage, retain unknown dates, and use a disposable
database for rehearsal. Synthetic parity tests cover calculation and state
transitions. Source selection on a physical device requires separate review.

## Daytime sleep in the EnergyBank experiment

`HEALTH_SLEEP_EARLY_OBSERVATIONS_ENABLED=1` enables early observations and
collects episode evidence for the local comparison as new projections are
prepared. The server default is off. The normal EnergyBank and Readiness
calculations continue to use their existing formulas. Early observations are
excluded from the revision-bound publication audit.

Use `cmd/sleep_shadow --compare-nap-energy-at RFC3339` with the restricted
tenant and schema options and a disposable database on a local Unix socket.
`--nap-energy-html` renders the Russian explanation. The comparison reads the
current database snapshot and reports immediate and gradual hypothetical
credits within the local date. It does not replay historical bank versions or
persist any credit. Dates prepared before the flag was enabled may have no
episode evidence. Calibration and real-device validation are required before
a formula is enabled for users.

## Sleep rollout eligibility report (read-only)

`cmd/sleep_rollout_eligibility` tells which transition path a tenant can take
before any switch is attempted. It never writes: the session is opened with
`default_transaction_read_only=on` (refused if the server does not confirm it),
and each report is one `REPEATABLE READ` `BEGIN READ ONLY` snapshot that is only
rolled back. It reuses the production audit, projection loader and gate
predicates (`SleepRolloutAudit.RevisionBoundServable` /
`LegacyPreparationComplete`, which the switch also calls) and the writer's flag
and path selection (`SleepRolloutFlags.ActivationPath`).

```bash
export SLEEP_ELIGIBILITY_DATABASE_URL=postgres://...   # preferred over --dsn (ps shows argv)
sleep_rollout_eligibility --schema health_mariia          # one tenant, text
sleep_rollout_eligibility --all --json                    # every active tenant in health_registry.users
sleep_rollout_eligibility --schema health --assume-flags V2,GO_PROJECTION,SERVE --evidence
```

Use an admin login for `--all`; a restricted tenant login works for
`--schema`. Exit status is 1 when any tenant could not be reported.

Two verdicts per tenant:

- **data readiness**: `legacy-switch`, `revision-bound` or `none` with every
  failing reason.
  - legacy-switch: no projection configured; the audit from the preparation
    window start to the tenant's today has every date matched, no unowned dates,
    no unfinished candidate packets (early observations included) or mixed
    batches, no pending ingest or legacy dirty dates, no revision-bound selections.
  - revision-bound: projection loaded (at most 14 dates, 1-16 sources) and the
    audit is `ProjectionReady` with at least one verified date.
- **switch eligibility**: `eligible` only when the writer, run with the flags
  given by `--assume-flags V2,GO_PROJECTION,SERVE`, would take that same path.
  Without `--assume-flags` it is `unverified_flags` and lists the required flags
  (the report process usually does not see the server environment); wrong
  flags give `blocked`. `--as-of` marks the report `simulation` and never
  yields `eligible`, since the live tenant date decides the legacy gate.

With `--assume-flags` the report evaluates the path the writer would take
under those flags (a stored projection does not force the revision-bound audit
when the projection flag is off). `--all` carries `health_registry.users.tenant_id`
and reads each schema's identity marker first; a missing, incomplete or
mismatched marker is an error for that tenant and nothing else is read from it.
Registry labels that are not plain identifiers print as placeholders. Active rows with `db_isolation_ready=false` or a registry contract that
differs from the build are listed as reasons. The live tenant-local date is
computed per tenant when it is audited, with the same timezone resolution as the
switch: the tenant `timezone` setting, else `REPORT_TZ`, so run the report with
the server's `REPORT_TZ`.

Cost: by default no tuple-version fingerprint is computed and known blockers
short-circuit the per-day legacy audit (`--full-audit` forces it). `--evidence`
computes the exact fingerprint `SwitchSleepRollout` compares, which scans all
input tables, under `--evidence-timeout` (statement and lock timeout); a timeout
marks the report `incomplete`. The revision-bound evidence is always printed
because it is cheap.

Output carries only strictly parsed dates, counts, normalized modes (unknown
values print as `unknown`), fixed-text reasons, hex evidence and SQLSTATE or
category error text. Date lists are deduplicated, counted, then truncated to the
latest `--list-limit`. "pending" follows the path's own semantics (legacy:
all unfinished packets plus dirty dates; revision-bound: packets touching the
window); the tenant-wide backlog is listed separately.
