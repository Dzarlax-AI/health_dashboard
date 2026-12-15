import { useState } from "react";
import { ClientApiError } from "../../api/client";
import type { components } from "../../api/generated/schema";
import { insightLab } from "../../api/operations";
import "./insightLab.css";

type Data = components["schemas"]["InsightLabResponse"];
type Config = Data["config"];
type Pair = NonNullable<Config["routes"]>[number]["pair"];
type Role = Pair["author"];
type Rule = NonNullable<Config["rules"]>[number];
type Request = components["schemas"]["InsightLabRequest"];
const names: Record<string, string> = {
  default: "По умолчанию",
  overall: "История дня",
  sleep: "Сон",
  recovery: "Восстановление",
  energy: "Энергия",
  workout: "Тренировка",
  morning: "Утро",
  evening: "Вечер",
  activity: "Активность",
  stress: "Стресс и отдых",
  pattern: "Закономерность MCP",
  generate: "Запустить",
  interval: "Отложено до конца интервала",
  disabled: "Выключено",
  unchanged: "Нет новых событий",
  below_threshold: "Изменение ниже порога",
  no_eligible_facts: "Нет подходящих наблюдений",
  ready: "Принято",
  no_added_value: "Нет новой информации",
};
const models: Record<string, string[]> = {
  openai: ["gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol"],
  gemini: ["gemini-4-hydrogen", "gemini-3.8-flash"],
  anthropic: [],
};
const providerNames: Record<string, string> = {
  openai: "OpenAI",
  gemini: "Google Gemini",
  anthropic: "Anthropic Claude",
};
const blank = { provider: "", model: "", effort: "" };
const roles = ["author", "reviewer"] as const;
const label = (r: Role) => [r.model, r.effort].join(" · ");
function geminiLevels(model: string) {
  const id = model.toLowerCase();
  if (id.startsWith("gemini-3.1-flash-lite")) return ["minimal", "high"];
  if (
    ["gemini-3.1-pro", "gemini-3.7-flash", "gemini-3.8-flash"].some((p) =>
      id.startsWith(p),
    )
  )
    return ["low", "medium", "high"];
  if (
    ["gemini-3-flash-preview", "gemini-3.5-flash", "gemini-3.6-flash"].some(
      (p) => id.startsWith(p),
    )
  )
    return ["minimal", "low", "medium", "high"];
  return ["low", "high"];
}
function RoleEditor({
  role,
  value,
  set,
  base,
}: {
  role: keyof Pair;
  value: Role;
  set: (v: Role) => void;
  base?: Role;
}) {
  const title = role === "author" ? "Автор" : "Проверка";
  const levels =
    value.provider === "gemini"
      ? geminiLevels(value.model)
      : [
          "none",
          "low",
          "medium",
          "high",
          "xhigh",
          ...(value.provider === "openai" ? ["max"] : []),
        ];
  return (
    <div className="lab-role">
      <strong>{title}</strong>
      <select
        aria-label={title}
        className="field__input"
        value={value.provider}
        onChange={(e) => {
          const provider = e.target.value;
          set(
            provider
              ? {
                  provider,
                  model: models[provider][0] ?? "",
                  effort: provider === "gemini" ? "low" : "medium",
                }
              : blank,
          );
        }}
      >
        {base && <option value="">По умолчанию · {label(base)}</option>}
        {Object.entries(providerNames).map(([id, n]) => (
          <option key={id} value={id}>
            {n}
          </option>
        ))}
      </select>
      {value.provider && (
        <>
          <input
            aria-label={title + " · модель"}
            className="field__input"
            placeholder="ID модели"
            list={"models-" + value.provider}
            value={value.model}
            onChange={(e) => {
              const model = e.target.value;
              const options =
                value.provider === "gemini" ? geminiLevels(model) : levels;
              set({
                ...value,
                model,
                effort: options.includes(value.effort)
                  ? value.effort
                  : options[0],
              });
            }}
          />
          <select
            className="field__input"
            aria-label={title + " · рассуждение"}
            value={value.effort}
            onChange={(e) => set({ ...value, effort: e.target.value })}
          >
            {levels.map((l) => (
              <option key={l}>{l}</option>
            ))}
          </select>
        </>
      )}
    </div>
  );
}
function PairEditor({
  pair,
  set,
  base,
}: {
  pair: Pair;
  set: (p: Pair) => void;
  base?: Pair;
}) {
  return (
    <div className="lab-grid">
      {roles.map((k) => (
        <RoleEditor
          key={k}
          role={k}
          value={pair[k]}
          set={(value) => set({ ...pair, [k]: value })}
          base={base?.[k]}
        />
      ))}
    </div>
  );
}
function details(d: NonNullable<Data["preview"]>) {
  return [names[d.slot], names[d.event], names[d.reason] ?? d.reason]
    .filter(Boolean)
    .join(" · ");
}
function LabPanel({ initial }: { initial: Data }) {
  const [data, setData] = useState(initial);
  const [config, setConfig] = useState(initial.config);
  const [provider, setProvider] = useState("anthropic");
  const [key, setKey] = useState("");
  const [slot, setSlot] = useState("overall");
  const [date, setDate] = useState(initial.today);
  const [busy, setBusy] = useState("");
  const [notice, setNotice] = useState("");
  const [trial, setTrial] = useState<Data>();
  const [pairs, setPairs] = useState<Pair[]>([]);
  const routes = config.routes ?? [];
  const base = routes[0].pair;
  const current = routes.find((r) => r.slot === slot)!.pair;
  const effective = {
    author: current.author.provider ? current.author : base.author,
    reviewer: current.reviewer.provider ? current.reviewer : base.reviewer,
  };
  const variants = pairs.length ? pairs : [effective];
  const missing = variants.some((p) =>
    roles.some((k) => !data.configured?.includes(p[k].provider) || !p[k].model),
  );
  function edit(c: Config) {
    setConfig(c);
    setTrial(undefined);
    setNotice("");
  }
  function changePair(id: string, pair: Pair) {
    edit({
      ...config,
      routes: routes.map((r) => (r.slot === id ? { ...r, pair } : r)),
    });
  }
  function changeRule(rule: Rule) {
    edit({
      ...config,
      rules: config.rules!.map((r) => (r.event === rule.event ? rule : r)),
    });
  }
  async function run(body: Request) {
    setBusy(body.action);
    setNotice("");
    setTrial(undefined);
    try {
      const res = await insightLab(body);
      if (body.action === "key") {
        setData({ ...data, configured: res.configured });
        setNotice("Ключ сохранён. Назначения моделей не изменились.");
      } else if (body.action === "apply") {
        setData({ ...res, decisions: data.decisions });
        setNotice(
          res.config.enabled
            ? "Настройки применены к профилю владельца."
            : "Пилот выключен. Действует прежний маршрут.",
        );
      } else if (body.action === "read") {
        setData(res);
      } else setTrial(res);
    } catch (err) {
      const status = err instanceof ClientApiError ? err.status : 0;
      setNotice(
        status === 409
          ? "Сравнение уже идёт."
          : status === 422
            ? "Проверьте наличие данных, ключи и доступ к AI."
            : status === 400
              ? "Проверьте модели, уровни рассуждения и правила."
              : "Не удалось подтвердить результат. Обновите страницу перед повтором.",
      );
    } finally {
      setBusy("");
      setKey("");
    }
  }
  return (
    <fieldset className="lab" disabled={!!busy}>
      {Object.entries(models).map(([id, ids]) => (
        <datalist key={id} id={"models-" + id}>
          {ids.map((m) => (
            <option key={m} value={m} />
          ))}
        </datalist>
      ))}
      <div className="notice">
        Профиль владельца · Русские инсайты ·{" "}
        {data.config.enabled ? "Пилот активен" : "Пилот выключен"}
      </div>
      <details>
        <summary>Ключи провайдеров</summary>
        <div className="btn-row">
          <select
            className="field__input"
            aria-label="Провайдер ключа"
            value={provider}
            onChange={(e) => {
              setProvider(e.target.value);
              setKey("");
            }}
          >
            {Object.entries(providerNames).map(([id, n]) => (
              <option key={id} value={id}>
                {n}
                {data.configured?.includes(id) ? " ✓" : ""}
              </option>
            ))}
          </select>
          <input
            type="password"
            autoComplete="new-password"
            className="field__input"
            placeholder="Новый ключ"
            value={key}
            onChange={(e) => setKey(e.target.value)}
          />
          <button
            className="btn"
            disabled={!key.trim()}
            onClick={() => void run({ action: "key", provider, key })}
          >
            Сохранить ключ
          </button>
        </div>
        <small>
          Замена ключа действует для всех пар пилота с этим провайдером. Галочка
          означает наличие ключа.
        </small>
      </details>
      <details>
        <summary>Модели и правила запуска</summary>
        {routes.map((r) => (
          <details key={r.slot}>
            <summary>
              {names[r.slot]} ·{" "}
              {[
                r.pair.author.model || base.author.model,
                r.pair.reviewer.model || base.reviewer.model,
              ].join(" → ")}
            </summary>
            <PairEditor
              pair={r.pair}
              base={r.slot === "default" ? undefined : base}
              set={(p) => changePair(r.slot, p)}
            />
          </details>
        ))}
        <h3>События</h3>
        <p>
          Интервал отсчитывается от последней принятой карточки. Порог учитывает
          накопленное изменение. История задаёт глубину дневных записей, личные
          ориентиры рассчитываются отдельно.
        </p>
        {config.rules?.map((r) => (
          <details key={r.event}>
            <summary>
              {names[r.event]} · {r.enabled ? r.minutes + " мин" : "выключено"}
            </summary>
            <div className="btn-row">
              <label>
                <input
                  type="checkbox"
                  checked={r.enabled}
                  onChange={(e) =>
                    changeRule({ ...r, enabled: e.target.checked })
                  }
                />{" "}
                Учитывать
              </label>
              <label>
                <input
                  type="checkbox"
                  checked={r.overall}
                  onChange={(e) =>
                    changeRule({ ...r, overall: e.target.checked })
                  }
                />{" "}
                Обновлять историю дня
              </label>
              {(["minutes", "days", "threshold"] as const).map((k) =>
                k === "threshold" &&
                !["energy", "activity"].includes(r.event) ? null : (
                  <label key={k} className="field">
                    {k === "days"
                      ? "Дней истории"
                      : k === "minutes"
                        ? "Интервал, мин"
                        : r.event === "energy"
                          ? "Порог, баллы"
                          : "Порог, шаги"}
                    <input
                      type="number"
                      min={k === "days" ? 1 : 0}
                      max={k === "days" ? 7 : k === "minutes" ? 1440 : 100000}
                      className="field__input"
                      value={r[k]}
                      onChange={(e) =>
                        changeRule({ ...r, [k]: Number(e.target.value) })
                      }
                    />
                  </label>
                ),
              )}
            </div>
          </details>
        ))}
        <label>
          <input
            type="checkbox"
            checked={config.enabled}
            onChange={(e) => edit({ ...config, enabled: e.target.checked })}
          />{" "}
          Включить для следующих автоматических генераций
        </label>
        <p>
          {config.enabled
            ? "Данные профиля будут передаваться выбранным провайдерам для генерации и проверки."
            : "Сохранение не запускает пилот."}
        </p>
        <button
          className="btn btn--primary"
          onClick={() => void run({ action: "apply", config })}
        >
          Применить настройки
        </button>
      </details>
      <h3>Сравнение на одном снимке</h3>
      <div className="btn-row">
        <input
          type="date"
          aria-label="Дата"
          className="field__input"
          value={date}
          max={data.today}
          onChange={(e) => {
            setDate(e.target.value);
            setTrial(undefined);
          }}
        />
        <select
          aria-label="Карточка"
          className="field__input"
          value={slot}
          onChange={(e) => {
            setSlot(e.target.value);
            setPairs([]);
            setTrial(undefined);
          }}
        >
          {routes.slice(1).map((r) => (
            <option value={r.slot} key={r.slot}>
              {names[r.slot]}
            </option>
          ))}
        </select>
        <button
          className="btn"
          onClick={() => void run({ action: "preview", config, slot, date })}
        >
          Проверить без AI
        </button>
      </div>
      <div className="lab-grid">
        {variants.map((pair, i) => {
          const result = trial?.results?.[i];
          return (
            <section className="lab-card" key={i}>
              <strong>Вариант {"ABC"[i]}</strong>
              <PairEditor
                pair={pair}
                set={(p) => {
                  setTrial(undefined);
                  setPairs(variants.map((v, j) => (j === i ? p : v)));
                }}
              />
              {variants.length > 1 && (
                <button
                  className="btn btn--small"
                  onClick={() => {
                    setTrial(undefined);
                    setPairs(variants.filter((_, j) => j !== i));
                  }}
                >
                  Убрать вариант
                </button>
              )}
              {result && (
                <>
                  <strong>{names[result.status] ?? result.status}</strong>
                  {result.attempts?.map((a) => (
                    <article key={a.number} className="notice">
                      <strong>
                        №{a.number} · {names[a.reason] ?? a.reason}
                      </strong>
                      <p style={{ whiteSpace: "pre-wrap" }}>{a.text}</p>
                      {a.action && <p>{a.action}</p>}
                      {a.excerpt && <blockquote>{a.excerpt}</blockquote>}
                      {[a.author, a.review].map((s, j) => (
                        <div key={j}>
                          <small>
                            {j ? "Проверка" : "Автор"} · {s.model || "—"} ·{" "}
                            {s.ms} мс ·{" "}
                            {s.cost_usd == null
                              ? "нет оценки"
                              : "≈ $" + s.cost_usd.toFixed(6)}
                          </small>
                        </div>
                      ))}
                    </article>
                  ))}
                  {result.status === "ready" && (
                    <button
                      className="btn"
                      onClick={() => {
                        changePair(slot, result.pair);
                        setNotice(
                          "Пара выбрана. Подтвердите в разделе «Модели и правила запуска».",
                        );
                      }}
                    >
                      Выбрать для карточки
                    </button>
                  )}
                </>
              )}
            </section>
          );
        })}
      </div>
      <div className="btn-row">
        <button
          className="btn"
          disabled={variants.length >= 3}
          onClick={() => {
            setTrial(undefined);
            setPairs([...variants, effective]);
          }}
        >
          Добавить вариант
        </button>
        <button
          className="btn btn--primary"
          disabled={missing || !date}
          onClick={() =>
            void run({ action: "compare", config, slot, date, pairs: variants })
          }
        >
          Сравнить без публикации
        </button>
      </div>
      <small>
        Данные выбранного дня получат{" "}
        {[
          ...new Set(
            variants.flatMap((v) =>
              roles.map((k) => providerNames[v[k].provider]),
            ),
          ),
        ].join(", ")}
        . До {variants.length * 4} этапов с учётом одной правки на вариант.
        {missing ? "Заполните модели и ключи." : ""}
      </small>
      {trial?.preview && (
        <div className="notice">
          {details(trial.preview)} · {trial.facts?.length} наблюдений
          {trial.simulation && (
            <p>
              Энергия за последние 10 дней по выбранную дату · дней с данными{" "}
              {trial.simulation.days}. Изменений с учётом первой записи дня —{" "}
              {trial.simulation.changes}, проходят порог и интервал —{" "}
              {trial.simulation.selected}. Это оценка по снимкам энергии без
              повторов и других событий.
            </p>
          )}
        </div>
      )}
      <details>
        <summary>Почему обновились карточки</summary>
        <button className="btn" onClick={() => void run({ action: "read" })}>
          Обновить журнал
        </button>
        {data.decisions?.map((d, i) => (
          <p key={i}>
            {new Date(d.at).toLocaleString("ru")} · {details(d)}
          </p>
        ))}
        {!data.decisions?.length && <p>Пока нет событий пилота.</p>}
      </details>
      <div role="status">{busy ? "Выполняется…" : notice}</div>
    </fieldset>
  );
}
export function InsightLab() {
  const [data, setData] = useState<Data>();
  const [state, setState] = useState("closed");
  return (
    <section className="panel">
      <div className="panel__header">
        <h2 className="panel__title">Лаборатория инсайтов</h2>
        <button
          className="btn"
          disabled={state === "loading"}
          onClick={async () => {
            if (data) {
              setData(undefined);
              setState("closed");
              return;
            }
            setState("loading");
            try {
              setData(await insightLab({ action: "read" }));
              setState("open");
            } catch {
              setState("error");
            }
          }}
        >
          {data
            ? "Закрыть"
            : state === "loading"
              ? "Загрузка…"
              : "Открыть лабораторию"}
        </button>
      </div>
      {state === "error" && (
        <div role="alert">
          Лаборатория доступна только владельцу. Проверьте подключение и права.
        </div>
      )}
      {data && <LabPanel initial={data} />}
    </section>
  );
}
