import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";

import { ClientApiError } from "../../api/client";
import {
  checkProviderModel,
  getAISettings,
  listProviderModels,
  updateAISettings,
  type AdminAISettingsResponse,
  type AICheckResponse,
  type AIModelInfo,
  type AIProviderSettings,
} from "../../api/operations";
import type { Locale } from "../../i18n";
import { tp, type PageMessageKey } from "../../i18n/pages";

type Notice = { tone: "good" | "danger"; text: string };

const REASONS: Record<string, PageMessageKey> = {
  no_key: "adminAiR_no_key",
  invalid_model: "adminAiR_invalid_model",
  unauthorized: "adminAiR_unauthorized",
  not_found: "adminAiR_not_found",
  rate_limited: "adminAiR_rate_limited",
  refused: "adminAiR_refused",
  truncated: "adminAiR_truncated",
  schema: "adminAiR_schema",
  unavailable: "adminAiR_unavailable",
  timeout: "adminAiR_timeout",
  bad_answer: "adminAiR_bad_answer",
};

const EFFORTS: Record<string, PageMessageKey> = {
  default: "adminAiE_default",
  none: "adminAiE_none",
  minimal: "adminAiE_minimal",
  low: "adminAiE_low",
  medium: "adminAiE_medium",
  high: "adminAiE_high",
  xhigh: "adminAiE_xhigh",
  max: "adminAiE_max",
};

const OVERRIDES: Record<string, PageMessageKey> = {
  provider: "adminAiSetProvider",
  model: "adminAiSetModel",
  api_key: "adminAiSetKey",
  reasoning_effort: "adminAiSetReasoning",
};

// These failures say nothing about the choice, and the server keeps its receipt.
const PASSING_FAILURES = new Set(["timeout", "rate_limited", "unavailable"]);

const effortLabel = (locale: Locale, effort: string) =>
  EFFORTS[effort] ? tp(locale, EFFORTS[effort]) : effort;

const savedModel = (p: AIProviderSettings) => p.model || p.default_model || "";
const savedEffort = (p: AIProviderSettings) =>
  p.reasoning_effort || p.reasoning_efforts?.[0] || "";

function effortsFor(provider: AIProviderSettings, models: AIModelInfo[], model: string): string[] {
  return (
    models.find((m) => m.id === model)?.reasoning_options ??
    (model === savedModel(provider) ? provider.reasoning_options : undefined) ??
    provider.reasoning_efforts ??
    []
  );
}

function costText(locale: Locale, cost: number | undefined): string {
  if (cost === undefined) return tp(locale, "adminAiCostUnknown");
  if (cost < 0.0001) return tp(locale, "adminAiCostTiny");
  return tp(locale, "adminAiCost", { cost: cost.toFixed(4) });
}

export function AdminAISettingsPanel({ locale }: { locale: Locale }) {
  const [settings, setSettings] = useState<AdminAISettingsResponse | null>(null);
  const [providerId, setProviderId] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [clearApiKey, setClearApiKey] = useState(false);
  const [model, setModel] = useState("");
  const [reasoning, setReasoning] = useState("");
  const [maxTokens, setMaxTokens] = useState("5000");
  const [models, setModels] = useState<AIModelInfo[]>([]);
  const [search, setSearch] = useState("");
  const [loadingModels, setLoadingModels] = useState(false);
  const [checking, setChecking] = useState(false);
  // The latest check of exactly what the form shows, and whether that choice
  // has passed one; any edit drops both.
  const [check, setCheck] = useState<AICheckResponse | null>(null);
  const [passed, setPassed] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<Notice | null>(null);

  const pendingModels = useRef<AbortController | null>(null);
  const pendingCheck = useRef<AbortController | null>(null);
  const confirmRef = useRef<HTMLDivElement>(null);
  const submitRef = useRef<HTMLButtonElement>(null);
  const returnFocus = useRef(false);

  const resetCheck = useCallback(() => {
    pendingCheck.current?.abort();
    setChecking(false);
    setCheck(null);
    setPassed(false);
    setConfirming(false);
  }, []);
  const resetModels = useCallback(() => {
    pendingModels.current?.abort();
    setLoadingModels(false);
    setModels([]);
    setSearch("");
  }, []);

  const applyProvider = useCallback(
    (data: AdminAISettingsResponse, id: string) => {
      const target = data.providers.find((p) => p.id === id) ?? data.providers[0];
      if (!target) return;
      setProviderId(target.id);
      setApiKey("");
      setClearApiKey(false);
      setModel(savedModel(target));
      setReasoning(savedEffort(target));
      resetModels();
      resetCheck();
    },
    [resetCheck, resetModels],
  );

  // Server messages are English and technical: show our text and the code.
  const failure = useCallback(
    (error: unknown, key: PageMessageKey = "adminAiServerError"): Notice => ({
      tone: "danger",
      text: error instanceof ClientApiError
        ? tp(locale, key, { code: error.code ?? error.status })
        : tp(locale, "errorGeneric"),
    }),
    [locale],
  );

  const loadSettings = useCallback(
    async (signal?: AbortSignal) => {
      try {
        const data = await getAISettings(signal);
        if (signal?.aborted) return;
        setSettings(data);
        setMaxTokens(String(data.max_output_tokens || 5000));
        applyProvider(data, data.provider);
      } catch (error: unknown) {
        if (!signal?.aborted) setNotice(failure(error));
      }
    },
    [applyProvider, failure],
  );

  useEffect(() => {
    const controller = new AbortController();
    // eslint-disable-next-line react-hooks/set-state-in-effect -- state is set after the request resolves
    void loadSettings(controller.signal);
    return () => {
      controller.abort();
      pendingModels.current?.abort();
      pendingCheck.current?.abort();
    };
  }, [loadSettings]);

  useEffect(() => {
    if (confirming) confirmRef.current?.focus();
    else if (returnFocus.current) {
      returnFocus.current = false;
      submitRef.current?.focus();
    }
  }, [confirming]);

  const current = settings?.providers.find((p) => p.id === providerId);

  if (!settings || !current) {
    return (
      <section className="panel" aria-labelledby="admin-ai-heading">
        <h2 className="panel__title" id="admin-ai-heading">{tp(locale, "adminAiTitle")}</h2>
        {notice ? (
          <div className="notice notice--danger" role="alert">{notice.text}</div>
        ) : (
          <p className="subpage__muted">{tp(locale, "loading")}</p>
        )}
      </section>
    );
  }

  const nameOf = (id: string) => settings.providers.find((p) => p.id === id)?.display_name ?? id;
  const company = current.display_name;
  const active = settings.providers.find((p) => p.id === settings.provider);
  const switching = current.id !== settings.provider;
  const unchanged =
    !switching && !apiKey.trim() && model.trim() === savedModel(current) && reasoning === savedEffort(current);
  const savedChoice = !apiKey.trim() && model.trim() === savedModel(current) && reasoning === savedEffort(current);
  const checked = passed || (savedChoice && Boolean(current.checked));
  const hasKey = !clearApiKey && (current.configured || Boolean(apiKey.trim()));
  // Saving the active choice (token limit), with or without removing its key,
  // needs no check.
  const keepsChoice = unchanged;
  const canSave = !saving && !checking && Boolean(model.trim()) && (keepsChoice || (checked && hasKey));
  const efforts = effortsFor(current, models, model.trim());
  const effortChoices = reasoning && !efforts.includes(reasoning) ? [reasoning, ...efforts] : efforts;
  const query = search.trim().toLowerCase();
  const matches = models.filter(
    (m) => !query || `${m.id} ${m.display_name ?? ""}`.toLowerCase().includes(query),
  );
  const card = settings.card_model;
  const cardDiffers = card && active && (card.provider !== active.id ||
    card.model !== savedModel(active) || card.reasoning_effort !== savedEffort(active));
  // The server says this provider's card ignores the choice made for it.
  const choiceUnused = card && card.provider === current.id && current.card_model === card.model &&
    (model.trim() !== card.model || reasoning !== card.reasoning_effort);
  const why: PageMessageKey = !model.trim() ? "adminAiNeedModel"
    : clearApiKey ? "adminAiClearOnly" : "adminAiNeedCheck";
  const overrides = settings.profile_overrides ?? [];

  const chooseModel = (next: string, list: AIModelInfo[] = models) => {
    resetCheck();
    setModel(next);
    const options = effortsFor(current, list, next.trim());
    if (next.trim() === savedModel(current)) setReasoning(savedEffort(current));
    else if (options.length && !options.includes(reasoning)) {
      setReasoning(options.includes("default") ? "default" : options[0]!);
    }
  };

  const handleLoadModels = async () => {
    resetModels();
    const controller = new AbortController();
    pendingModels.current = controller;
    setLoadingModels(true);
    setNotice(null);
    try {
      const res = await listProviderModels(current.id, apiKey.trim(), controller.signal);
      if (controller.signal.aborted) return;
      if (!res.models?.length) setNotice({ tone: "danger", text: tp(locale, "adminAiEmpty") });
      setModels(res.models ?? []);
    } catch (error: unknown) {
      if (!controller.signal.aborted) setNotice(failure(error, "adminAiModelsError"));
    } finally {
      if (!controller.signal.aborted) setLoadingModels(false);
    }
  };

  // Follows the server's receipts: a pass replaces the provider's one, a real
  // failure removes it when it was for this very choice.
  const markSaved = (checkedNow: boolean) => {
    setSettings({
      ...settings,
      providers: settings.providers.map((p) => (p.id === current.id ? { ...p, checked: checkedNow } : p)),
    });
  };

  const handleCheck = async () => {
    pendingCheck.current?.abort();
    const controller = new AbortController();
    pendingCheck.current = controller;
    setCheck(null);
    setConfirming(false);
    setChecking(true);
    setNotice(null);
    try {
      const res = await checkProviderModel({
        provider: current.id,
        model: model.trim(),
        reasoning_effort: current.supports_reasoning ? reasoning : "",
        api_key: apiKey.trim() || undefined,
      }, controller.signal);
      if (controller.signal.aborted) return;
      setCheck(res);
      if (res.ok) {
        setPassed(true);
        markSaved(savedChoice);
      } else if (!PASSING_FAILURES.has(res.reason)) {
        setPassed(false);
        if (savedChoice) markSaved(false);
      }
    } catch (error: unknown) {
      if (!controller.signal.aborted) setNotice(failure(error));
    } finally {
      if (!controller.signal.aborted) setChecking(false);
    }
  };

  const save = async (confirmed: boolean) => {
    if (switching && !confirmed) {
      setConfirming(true);
      return;
    }
    resetModels();
    setConfirming(false);
    setSaving(true);
    setNotice(null);
    try {
      await updateAISettings({
        provider: current.id,
        api_key: apiKey.trim() || undefined,
        clear_api_key: clearApiKey,
        model: model.trim(),
        reasoning_effort: current.supports_reasoning ? reasoning : "",
        max_output_tokens: Number(maxTokens) || 5000,
        // A stale tab may not know that this is a change of company.
        confirm_provider_change: confirmed || undefined,
      });
      setNotice({ tone: "good", text: tp(locale, "saved") });
      await loadSettings();
    } catch (error: unknown) {
      const code = error instanceof ClientApiError ? error.code : undefined;
      if (code !== "ai_provider_confirmation_required" && code !== "ai_check_required") {
        setNotice(failure(error));
        return;
      }
      // The settings changed since this page read them: show the real active
      // provider and keep what the form says.
      try {
        const data = await getAISettings();
        if (code === "ai_provider_confirmation_required") {
          setSettings(data);
          setConfirming(true);
        } else {
          setPassed(false);
          setCheck(null);
          setSettings({
            ...data,
            providers: data.providers.map((p) => (p.id === current.id ? { ...p, checked: false } : p)),
          });
          setNotice({ tone: "danger", text: tp(locale, "adminAiNeedCheck") });
        }
      } catch (reloadError: unknown) {
        setNotice(failure(reloadError));
      }
    } finally {
      setSaving(false);
    }
  };

  const cancelConfirm = () => {
    returnFocus.current = true;
    setConfirming(false);
  };

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (canSave) void save(false);
  };

  return (
    <section className="panel ai-panel" aria-labelledby="admin-ai-heading">
      <h2 className="panel__title" id="admin-ai-heading">{tp(locale, "adminAiTitle")}</h2>
      {card && (cardDiffers || choiceUnused) ? (
        <p className="notice notice--warn" role="status">
          {tp(locale, "adminAiCardNow", { company: nameOf(card.provider), model: card.model })}
          {choiceUnused ? ` ${tp(locale, "adminAiCardUnaffected")}` : ""}
        </p>
      ) : null}
      <form className="field-grid" onSubmit={handleSubmit}>
        <fieldset disabled={saving} className="ai-service">
          <legend className="field__label">{tp(locale, "adminAiProvider")}</legend>
          <div className="ai-service__choices">
            {settings.providers.map((p) => (
              <label key={p.id}>
                <input type="radio" name="ai-provider" value={p.id}
                  checked={providerId === p.id}
                  onChange={() => { setNotice(null); applyProvider(settings, p.id); }} />
                <strong>{p.display_name}</strong>
                <small>{tp(locale, "adminAiKey")} · {tp(locale, p.configured ? "adminAiKeyConfigured" : "adminAiKeyMissing")}</small>
                {settings.provider === p.id && <small>{tp(locale, "adminAiDefault")} · {savedModel(p)}</small>}
              </label>
            ))}
          </div>
          <small>{tp(locale, "adminAiScope")}</small>
        </fieldset>

        {current.id === "xai" && !checked ? (
          <p className="notice notice--warn" role="status">{tp(locale, "adminAiGrok")}</p>
        ) : null}

        <div className="field">
          <label className="field__label" htmlFor="cfg-ai-key">
            {tp(locale, "adminAiKey")}
            <span className={current.configured ? "pill pill--good" : "pill"}>
              {tp(locale, current.configured ? "adminAiKeyConfigured" : "adminAiKeyMissing")}
            </span>
          </label>
          <input
            id="cfg-ai-key"
            type="password"
            className="field__input"
            autoComplete="off"
            placeholder={current.api_key_placeholder}
            value={apiKey}
            disabled={saving || clearApiKey}
            onChange={(event) => { resetModels(); resetCheck(); setApiKey(event.target.value); }}
          />
          <label className="field__checkbox">
            <input
              type="checkbox"
              checked={clearApiKey}
              disabled={saving}
              onChange={(event) => { resetModels(); resetCheck(); setApiKey(""); setClearApiKey(event.target.checked); }}
            />
            {tp(locale, "adminAiClearKey")}
          </label>
        </div>

        <div className="field">
          <label className="field__label" htmlFor="cfg-ai-model">{tp(locale, "adminAiModel")}</label>
          <div className="field__row-inline">
            <input
              id="cfg-ai-model"
              className="field__input"
              disabled={saving}
              required
              value={model}
              onChange={(event) => chooseModel(event.target.value)}
            />
            <button
              type="button"
              className="btn btn--small"
              disabled={saving || loadingModels || !hasKey}
              onClick={() => void handleLoadModels()}
            >
              {tp(locale, loadingModels ? "loading" : "adminAiLoadModels")}
            </button>
          </div>
          {models.length > 0 && (
            <>
              <input type="search" className="field__input" aria-label={tp(locale, "adminAiSearch")}
                placeholder={tp(locale, "adminAiSearch")} value={search}
                // Enter in a search field must not submit the settings.
                onKeyDown={(event) => { if (event.key === "Enter") event.preventDefault(); }}
                onChange={(event) => setSearch(event.target.value)} />
              <select className="field__select" aria-label={tp(locale, "adminAiAvailable")}
                disabled={saving}
                value={matches.some((m) => m.id === model) ? model : ""}
                onChange={(event) => chooseModel(event.target.value)}>
                <option value="" disabled>
                  {tp(locale, matches.length ? "adminAiAvailable" : "adminAiNoMatch")}
                </option>
                {matches.map((m) => (
                  <option key={m.id} value={m.id}>{m.display_name || m.id}</option>
                ))}
              </select>
            </>
          )}
        </div>

        {current.supports_reasoning ? (
          <div className="field">
            <label className="field__label" htmlFor="cfg-ai-reasoning">{tp(locale, "adminAiReasoning")}</label>
            <select
              disabled={saving}
              id="cfg-ai-reasoning"
              className="field__select"
              value={reasoning}
              onChange={(event) => { resetCheck(); setReasoning(event.target.value); }}
            >
              {effortChoices.map((effort) => (
                <option key={effort} value={effort}>{effortLabel(locale, effort)}</option>
              ))}
            </select>
          </div>
        ) : null}

        <div className="field">
          <label className="field__label" htmlFor="cfg-ai-max-tokens">{tp(locale, "adminAiMaxTokens")}</label>
          <input
            disabled={saving}
            id="cfg-ai-max-tokens"
            type="number"
            className="field__input"
            min={200}
            max={128000}
            value={maxTokens}
            onChange={(event) => setMaxTokens(event.target.value)}
          />
        </div>

        <div role="status">
          {check ? (
            <div className={`notice notice--${check.ok ? "good" : "danger"}`}>
              <p>
                {check.ok
                  ? tp(locale, "adminAiCheckPassed")
                  : `${tp(locale, "adminAiCheckFailed")} ${tp(locale, REASONS[check.reason] ?? "adminAiR_unavailable")}`}
              </p>
              {check.latency_ms > 0 ? (
                <p>
                  {tp(locale, "adminAiLatency", { seconds: (check.latency_ms / 1000).toFixed(1) })}
                  {" · "}{costText(locale, check.cost_usd)}
                </p>
              ) : null}
            </div>
          ) : null}
        </div>

        <div className="btn-row">
          <button
            type="button"
            className="btn"
            disabled={saving || checking || !hasKey || !model.trim()}
            onClick={() => void handleCheck()}
          >
            {tp(locale, checking ? "adminAiChecking" : "adminAiCheck")}
          </button>
          <button
            ref={submitRef}
            type="submit"
            className="btn btn--primary"
            disabled={!canSave || confirming}
            aria-describedby={canSave ? undefined : "cfg-ai-why"}
          >
            {tp(locale, saving ? "saving" : keepsChoice ? "save" : "adminAiMake")}
          </button>
        </div>
        {!canSave && !saving ? (
          <p className="subpage__muted" id="cfg-ai-why">
            {tp(locale, why)}
          </p>
        ) : null}

        {confirming ? (
          <div className="notice notice--warn field" role="alertdialog" tabIndex={-1} ref={confirmRef}
            aria-labelledby="cfg-ai-confirm"
            onKeyDown={(event) => { if (event.key === "Escape") cancelConfirm(); }}>
            <p id="cfg-ai-confirm">
              {tp(locale, "adminAiConfirm", { company })}
              {current.id === "openrouter" ? ` ${tp(locale, "adminAiConfirmOpenRouter")}` : ""}
            </p>
            <div className="btn-row">
              <button type="button" className="btn btn--primary" disabled={!canSave} onClick={() => void save(true)}>
                {tp(locale, "adminAiConfirmYes", { company })}
              </button>
              <button type="button" className="btn" onClick={cancelConfirm}>
                {tp(locale, "adminAiConfirmNo")}
              </button>
            </div>
          </div>
        ) : null}
        {notice ? (
          <div className={`notice notice--${notice.tone}`} role={notice.tone === "danger" ? "alert" : "status"}>
            {notice.text}
          </div>
        ) : null}
      </form>

      {settings.profile_overrides_unavailable ? (
        <p className="subpage__muted">{tp(locale, "adminAiOverridesUnread")}</p>
      ) : null}
      {overrides.length ? (
        <div>
          <h3 className="field__label">{tp(locale, "adminAiOverrides")}</h3>
          <ul>
            {overrides.map((o) => (
              <li key={o.profile}>
                <strong>{o.profile}</strong>:{" "}
                {o.unavailable
                  ? tp(locale, "adminAiOverrideUnread")
                  : (o.settings ?? []).map((n) => (OVERRIDES[n] ? tp(locale, OVERRIDES[n]) : n)).join(", ")}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </section>
  );
}
