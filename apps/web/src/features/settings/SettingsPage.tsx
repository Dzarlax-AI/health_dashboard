import { useEffect, useRef, useState, type FormEvent } from "react";

import {
  ClientApiError,
  getNotificationPreferences,
  putNotificationPreferences,
  type NotificationPreferencesResponse,
} from "../../api/client";
import {
  addPersonFact,
  forgetPersonFact,
  getPersonFacts,
  type PersonFactsResponse,
  type Device,
  listDevices,
  revokeDevice,
  getNotificationSettings,
  updateNotificationSettings,
} from "../../api/operations";
import {
  clearSessionRecoveryAttempt,
  recoverSessionOnUnauthorized,
} from "../../auth/sessionRecovery";
import { AppHeader } from "../../components/AppHeader";
import { StatusPanel } from "../../components/StatusPanel";
import { resolveLocale, translate, type Locale } from "../../i18n";
import { tp } from "../../i18n/pages";

type PageStatus =
  | { status: "loading" }
  | { status: "ready" }
  | { status: "unauthenticated" }
  | { status: "error"; message: string };

interface NoticeState {
  tone: "good" | "warn" | "danger";
  text: string;
}

export function SettingsPage() {
  const params = new URLSearchParams(window.location.search);
  const locale = resolveLocale(params.get("lang"));

  const [pageStatus, setPageStatus] = useState<PageStatus>({ status: "loading" });
  const [reloadKey, setReloadKey] = useState(0);
  const [isAdmin, setIsAdmin] = useState<boolean>();

  // Preferred sleep source
  const [sleepSources, setSleepSources] = useState<string[]>([]);
  const [savedSleepSource, setSavedSleepSource] = useState("");
  const [selectedSleepSource, setSelectedSleepSource] = useState("");
  const [savingSleepSource, setSavingSleepSource] = useState(false);
  const [sleepSourceNotice, setSleepSourceNotice] = useState<NoticeState | null>(null);

  // In-app & push notification preferences
  const [savingRuleId, setSavingRuleId] = useState<string | null>(null);
  const [notifPrefs, setNotifPrefs] = useState<NotificationPreferencesResponse | null>(null);
  const [pushMorning, setPushMorning] = useState(true);
  const [pushEvening, setPushEvening] = useState(true);
  const [pushCheckins, setPushCheckins] = useState(true);
  const [pushDaytime, setPushDaytime] = useState(true);
  const [pushDigests, setPushDigests] = useState(true);
  const [savingPrefs, setSavingPrefs] = useState(false);
  const [prefsNotice, setPrefsNotice] = useState<NoticeState | null>(null);

  const [reportLang, setReportLang] = useState("en");
  const [readerGender, setReaderGender] = useState("");
  const [timezone, setTimezone] = useState("");
  const [daytimeEnabled, setDaytimeEnabled] = useState(true);
  const [savingNotify, setSavingNotify] = useState(false);
  const [notifyNotice, setNotifyNotice] = useState<NoticeState | null>(null);

  useEffect(() => {
    document.documentElement.lang = locale;
  }, [locale]);

  useEffect(() => {
    const controller = new AbortController();

    getNotificationSettings(controller.signal)
      .then((settings) => {
        if (controller.signal.aborted) return;
        clearSessionRecoveryAttempt(window.sessionStorage);

        const sources = settings.sleep_sources ?? [];
        const preferred = settings.preferred_sleep_source ?? "";
        setSleepSources(sources);
        setSavedSleepSource(preferred);
        setSelectedSleepSource(preferred);

        if (typeof settings.is_admin === "boolean") {
          setIsAdmin(settings.is_admin);
        }

        setReportLang(settings.report_lang || "en");
        setReaderGender(settings.reader_gender ?? "");

        if (settings.timezone) {
          setTimezone(settings.timezone);
        } else {
          try {
            const detected = Intl.DateTimeFormat().resolvedOptions().timeZone;
            if (detected) setTimezone(detected);
          } catch {
            // ignore
          }
        }

        setDaytimeEnabled(Boolean(settings.report_daytime_enabled));

        setPageStatus({ status: "ready" });

        // Hydrate secondary panels independently
        void getNotificationPreferences(locale, controller.signal)
          .then((prefs) => {
            if (controller.signal.aborted) return;
            setNotifPrefs(prefs);
            setPushMorning(prefs.push_morning_report);
            setPushEvening(prefs.push_evening_report);
            setPushCheckins(prefs.push_checkins);
            setPushDaytime(prefs.push_daytime_updates);
            setPushDigests(prefs.push_digests_nudges);
          })
          .catch(() => undefined);
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return;
        if (
          recoverSessionOnUnauthorized(
            error,
            window.location,
            window.sessionStorage,
            (target) => window.location.assign(target),
          )
        ) {
          return;
        }
        if (error instanceof ClientApiError && error.status === 401) {
          setPageStatus({ status: "unauthenticated" });
          return;
        }
        setPageStatus({
          status: "error",
          message:
            error instanceof Error
              ? error.message
              : tp(locale, "sleepSourceLoadError"),
        });
      });

    return () => controller.abort();
  }, [locale, reloadKey]);

  const handleSaveSleepSource = async (event: FormEvent) => {
    event.preventDefault();
    if (savingSleepSource || selectedSleepSource === savedSleepSource) return;
    setSavingSleepSource(true);
    setSleepSourceNotice(null);
    try {
      await updateNotificationSettings({
        preferred_sleep_source: selectedSleepSource,
      });
      setSavedSleepSource(selectedSleepSource);
      setSleepSourceNotice({
        tone: "good",
        text: tp(locale, "sleepSourceSaved"),
      });
    } catch (error: unknown) {
      setSleepSourceNotice({
        tone: "danger",
        text:
          error instanceof Error
            ? error.message
            : tp(locale, "sleepSourceSaveError"),
      });
    } finally {
      setSavingSleepSource(false);
    }
  };

  const handleSaveNotify = async (event: FormEvent) => {
    event.preventDefault();
    setSavingNotify(true);
    setNotifyNotice(null);
    try {
      await updateNotificationSettings({
        report_lang: reportLang,
        reader_gender: readerGender,
        timezone,
        report_daytime_enabled: String(daytimeEnabled),
      });
      setNotifyNotice({ tone: "good", text: tp(locale, "notifySaved") });
    } catch (error: unknown) {
      setNotifyNotice({
        tone: "danger",
        text:
          error instanceof Error
            ? error.message
            : tp(locale, "notifySaveError"),
      });
    } finally {
      setSavingNotify(false);
    }
  };

  const handleToggleDaytimeRule = async (id: string, enabled: boolean) => {
    if (savingRuleId) return;
    setSavingRuleId(id);
    setPrefsNotice(null);
    try {
      const updated = await putNotificationPreferences(
        { daytime_rules: { [id]: enabled } },
        locale,
      );
      setNotifPrefs(updated);
    } catch (error: unknown) {
      setPrefsNotice({
        tone: "danger",
        text:
          error instanceof Error
            ? error.message
            : tp(locale, "notifyDaytimeRuleSaveError"),
      });
    } finally {
      setSavingRuleId(null);
    }
  };

  const handleSaveNotifPrefs = async (event: FormEvent) => {
    event.preventDefault();
    if (savingPrefs) return;
    setSavingPrefs(true);
    setPrefsNotice(null);
    try {
      const updated = await putNotificationPreferences(
        {
          push_morning_report: pushMorning,
          push_evening_report: pushEvening,
          push_checkins: pushCheckins,
          push_daytime_updates: pushDaytime,
          push_digests_nudges: pushDigests,
        },
        locale,
      );
      setNotifPrefs(updated);
      setPushMorning(updated.push_morning_report);
      setPushEvening(updated.push_evening_report);
      setPushCheckins(updated.push_checkins);
      setPushDaytime(updated.push_daytime_updates);
      setPushDigests(updated.push_digests_nudges);
      setPrefsNotice({ tone: "good", text: tp(locale, "notifyPrefsSaved") });
    } catch (error: unknown) {
      setPrefsNotice({
        tone: "danger",
        text:
          error instanceof Error ? error.message : tp(locale, "notifyPrefsSaveError"),
      });
    } finally {
      setSavingPrefs(false);
    }
  };

  const hasSavedUnavailableSource =
    Boolean(savedSleepSource) && !sleepSources.includes(savedSleepSource);
  const sleepSourceEmpty = sleepSources.length === 0 && !savedSleepSource;

  const hasTimezone = Boolean(timezone.trim());

  return (
    <div className="app-shell" data-locale={locale}>
      <AppHeader
        locale={locale}
        isAdmin={isAdmin}
      />
      <main className="subpage subpage--narrow">
        <header className="subpage__header">
          <div className="subpage__heading">
            <a className="subpage__back" href={`/?lang=${locale}`}>
              ← {tp(locale, "backToToday")}
            </a>
            <h1>{tp(locale, "settingsTitle")}</h1>
          </div>
        </header>

        {pageStatus.status === "loading" ? (
          <StatusPanel
            state="loading"
            title={tp(locale, "loading")}
            detail={translate(locale, "loadingDetail")}
          />
        ) : pageStatus.status === "unauthenticated" ? (
          <div className="standalone-status">
            <StatusPanel
              state="error"
              title={translate(locale, "signInTitle")}
              detail={translate(locale, "signInDetail")}
            />
            <a
              className="primary-action"
              href={`/login?next=${encodeURIComponent(`/settings?lang=${locale}`)}`}
            >
              {translate(locale, "signIn")}
            </a>
          </div>
        ) : pageStatus.status === "error" ? (
          <div className="standalone-status">
            <StatusPanel
              state="error"
              title={tp(locale, "sleepSourceLoadError")}
              detail={pageStatus.message}
            />
            <button
              type="button"
              className="primary-action"
              onClick={() => {
                setPageStatus({ status: "loading" });
                setReloadKey((n) => n + 1);
              }}
            >
              {tp(locale, "retry")}
            </button>
          </div>
        ) : (
          <>
            {/* Preferred sleep source */}
            <section className="panel" aria-labelledby="sleep-source-heading">
              <h2 className="panel__title" id="sleep-source-heading">
                {tp(locale, "sleepSourceTitle")}
              </h2>
              <form className="field-grid" onSubmit={handleSaveSleepSource}>
                <div className="field">
                  <label className="field__label" htmlFor="cfg-sleep-source">
                    {tp(locale, "sleepSourceLabel")}
                  </label>
                  <select
                    id="cfg-sleep-source"
                    className="field__select"
                    value={selectedSleepSource}
                    disabled={savingSleepSource || sleepSourceEmpty}
                    onChange={(event) => {
                      setSelectedSleepSource(event.target.value);
                      setSleepSourceNotice(null);
                    }}
                  >
                    <option value="">{tp(locale, "sleepSourceAutomatic")}</option>
                    {sleepSources.map((source) => (
                      <option key={source} value={source}>
                        {source}
                      </option>
                    ))}
                    {hasSavedUnavailableSource ? (
                      <option value={savedSleepSource} disabled>
                        {savedSleepSource} ({tp(locale, "sleepSourceUnavailable")})
                      </option>
                    ) : null}
                  </select>
                  <span className="field__hint">
                    {sleepSourceEmpty
                      ? tp(locale, "sleepSourceEmpty")
                      : tp(locale, "sleepSourceHint")}
                  </span>
                </div>
                <div className="btn-row">
                  <button
                    type="submit"
                    className="btn btn--primary"
                    disabled={
                      savingSleepSource ||
                      sleepSourceEmpty ||
                      selectedSleepSource === savedSleepSource
                    }
                  >
                    {savingSleepSource ? tp(locale, "saving") : tp(locale, "save")}
                  </button>
                </div>
                {sleepSourceNotice ? (
                  <div
                    role="status"
                    className={`notice notice--${sleepSourceNotice.tone}`}
                  >
                    {sleepSourceNotice.text}
                  </div>
                ) : null}
              </form>
            </section>

            <PersonFactsCard locale={locale} />

            {/* In-app & push notification preferences */}
            {notifPrefs ? (
              <section className="panel" aria-labelledby="notify-prefs-heading">
                <h2 className="panel__title" id="notify-prefs-heading">
                  {tp(locale, "notifyPrefsTitle")}
                </h2>
                <p className="subpage__muted">{tp(locale, "notifyPrefsDesc")}</p>
                <div className="notify-channel-pills">
                  <span
                    className={
                      notifPrefs.inbox_enabled ? "pill pill--good" : "pill"
                    }
                  >
                    {tp(locale, "notifyChannelInbox")}:{" "}
                    {notifPrefs.inbox_enabled
                      ? tp(locale, "notifyChannelActive")
                      : tp(locale, "notifyChannelDisabled")}
                  </span>
                  <span
                    className={
                      notifPrefs.apns_push_enabled &&
                      notifPrefs.active_push_devices_count > 0
                        ? "pill pill--good"
                        : "pill"
                    }
                  >
                    {tp(locale, "notifyChannelPush")}:{" "}
                    {!notifPrefs.apns_push_configured ||
                    notifPrefs.apns_transport_mode === "none"
                      ? tp(locale, "notifyChannelNotConfigured")
                      : !notifPrefs.apns_push_enabled
                        ? tp(locale, "notifyChannelDisabled")
                        : notifPrefs.active_push_devices_count > 0
                          ? tp(locale, "notifyPushDevices", {
                              count: notifPrefs.active_push_devices_count,
                            })
                          : tp(locale, "notifyPushNoDevices")}
                  </span>
                </div>

                <form className="field-grid" onSubmit={handleSaveNotifPrefs}>
                  <div className="field">
                    <span className="field__label">
                      {tp(locale, "notifyPushCategories")}
                    </span>
                    <label className="field__checkbox">
                      <input
                        type="checkbox"
                        checked={pushMorning}
                        onChange={(e) => setPushMorning(e.target.checked)}
                      />
                      {tp(locale, "notifyPushMorning")}
                    </label>
                    <label className="field__checkbox">
                      <input
                        type="checkbox"
                        checked={pushEvening}
                        onChange={(e) => setPushEvening(e.target.checked)}
                      />
                      {tp(locale, "notifyPushEvening")}
                    </label>
                    <label className="field__checkbox">
                      <input
                        type="checkbox"
                        checked={pushCheckins}
                        onChange={(e) => setPushCheckins(e.target.checked)}
                      />
                      {tp(locale, "notifyPushCheckins")}
                    </label>
                    <label className="field__checkbox">
                      <input
                        type="checkbox"
                        checked={pushDaytime}
                        onChange={(e) => setPushDaytime(e.target.checked)}
                      />
                      {tp(locale, "notifyPushDaytime")}
                    </label>
                    <label className="field__checkbox">
                      <input
                        type="checkbox"
                        checked={pushDigests}
                        onChange={(e) => setPushDigests(e.target.checked)}
                      />
                      {tp(locale, "notifyPushDigests")}
                    </label>
                  </div>

                  <div className="btn-row">
                    <button
                      type="submit"
                      className="btn btn--primary"
                      disabled={savingPrefs}
                    >
                      {savingPrefs
                        ? tp(locale, "saving")
                        : tp(locale, "notifyPrefsSave")}
                    </button>
                  </div>

                  {prefsNotice ? (
                    <div
                      role="status"
                      className={`notice notice--${prefsNotice.tone}`}
                    >
                      {prefsNotice.text}
                    </div>
                  ) : null}
                </form>
              </section>
            ) : null}

            {/* Report preferences */}
            <section className="panel" aria-labelledby="notify-heading">
              <h2 className="panel__title" id="notify-heading">
                {tp(locale, "notifyTitle")}
              </h2>
              <form className="field-grid" onSubmit={handleSaveNotify}>
                <div className="field-grid field-grid--two">
                  <div className="field">
                    <label className="field__label" htmlFor="cfg-report-lang">
                      {tp(locale, "notifyLang")}
                    </label>
                    <select
                      id="cfg-report-lang"
                      className="field__select"
                      value={reportLang}
                      onChange={(event) => setReportLang(event.target.value)}
                    >
                      <option value="en">English</option>
                      <option value="ru">Русский</option>
                      <option value="sr">Srpski</option>
                    </select>
                  </div>
                  <div className="field">
                    <label className="field__label" htmlFor="cfg-reader-gender">
                      {tp(locale, "notifyGender")}
                    </label>
                    <select
                      id="cfg-reader-gender"
                      className="field__select"
                      aria-describedby="cfg-reader-gender-hint"
                      value={readerGender}
                      onChange={(event) => setReaderGender(event.target.value)}
                    >
                      <option value="">{tp(locale, "notifyGenderNone")}</option>
                      <option value="masculine">
                        {tp(locale, "notifyGenderMasculine")}
                      </option>
                      <option value="feminine">
                        {tp(locale, "notifyGenderFeminine")}
                      </option>
                    </select>
                    <span className="field__hint" id="cfg-reader-gender-hint">
                      {tp(locale, "notifyGenderHint")}
                    </span>
                  </div>
                  <div className="field">
                    <label className="field__label" htmlFor="cfg-timezone">
                      {tp(locale, "notifyTimezone")}
                      {!hasTimezone ? (
                        <span className="field__required" aria-hidden="true">
                          *
                        </span>
                      ) : null}
                    </label>
                    <input
                      id="cfg-timezone"
                      type="text"
                      className="field__input"
                      autoComplete="off"
                      placeholder="Europe/Belgrade"
                      value={timezone}
                      onChange={(event) => setTimezone(event.target.value)}
                    />
                    <span className="field__hint">
                      {tp(locale, "notifyTimezoneHint")}
                    </span>
                  </div>
                </div>

                <p className="field__hint">{tp(locale, "notifyScheduleAuto")}</p>

                <div className="field">
                  <span className="field__label">
                    {tp(locale, "notifyDaytimeTitle")}
                  </span>
                  <label className="field__checkbox">
                    <input
                      type="checkbox"
                      checked={daytimeEnabled}
                      onChange={(event) => setDaytimeEnabled(event.target.checked)}
                    />
                    {tp(locale, "notifyDaytimeEnabled")}
                  </label>
                  <span className="field__hint">
                    {tp(locale, "notifyDaytimeHint")}
                  </span>
                </div>

                {notifPrefs?.daytime_rules && notifPrefs.daytime_rules.length > 0 ? (
                  <div className="field" role="group" aria-labelledby="cfg-daytime-rules">
                    <span className="field__label" id="cfg-daytime-rules">
                      {tp(locale, "notifyDaytimeRulesTitle")}
                    </span>
                    {notifPrefs.daytime_rules.map((rule) => (
                      <div key={rule.id}>
                        <label className="field__checkbox">
                          <input
                            type="checkbox"
                            checked={rule.enabled}
                            disabled={!daytimeEnabled || savingRuleId !== null}
                            onChange={(event) =>
                              void handleToggleDaytimeRule(rule.id, event.target.checked)
                            }
                          />
                          {rule.title}
                        </label>
                        <span className="field__hint">{rule.description}</span>
                      </div>
                    ))}
                    {!daytimeEnabled ? (
                      <span className="field__hint">
                        {tp(locale, "notifyDaytimeRulesOffHint")}
                      </span>
                    ) : null}
                  </div>
                ) : null}

                <div className="btn-row">
                  <button
                    type="submit"
                    className="btn btn--primary"
                    disabled={savingNotify}
                  >
                    {savingNotify ? tp(locale, "saving") : tp(locale, "notifySave")}
                  </button>
                </div>

                {notifyNotice ? (
                  <div
                    role="status"
                    className={`notice notice--${notifyNotice.tone}`}
                  >
                    {notifyNotice.text}
                  </div>
                ) : null}
              </form>
            </section>

            <DevicesPanel locale={locale} />
          </>
        )}
      </main>
    </div>
  );
}

// A date without a time, so no time zone may move it.
function factDate(date: string, locale: Locale) {
  return new Intl.DateTimeFormat(locale === "sr" ? "sr-Latn" : locale, { day: "numeric", month: "long", timeZone: "UTC" })
    .format(new Date(`${date}T00:00:00Z`));
}

function PersonFactsCard({ locale }: { locale: Locale }) {
  const [data, setData] = useState<PersonFactsResponse>();
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const [reload, setReload] = useState(0);
  const loading = useRef<AbortController | null>(null);
  const selected = data?.options?.find((option) => option.code === code);

  useEffect(() => {
    const controller = new AbortController();
    loading.current = controller;
    void getPersonFacts(locale, controller.signal)
      .then((result) => {
        if (!controller.signal.aborted) {
          setData(result);
          setFailed(false);
        }
      })
      .catch(() => {
        if (!controller.signal.aborted) setFailed(true);
      });
    return () => controller.abort();
  }, [locale, reload]);

  async function update(write: Promise<unknown>) {
    loading.current?.abort(); // An older list must not replace the updated one.
    setBusy(true);
    try {
      await write;
      setCode("");
      setData(await getPersonFacts(locale));
      setFailed(false);
    } catch {
      setFailed(true);
    } finally {
      setBusy(false);
    }
  }

  function add(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!selected) return;
    const days = Number(new FormData(event.currentTarget).get("days"));
    void update(addPersonFact({ code: selected.code, days }));
  }

  return (
    <section className="panel" aria-labelledby="person-facts-heading" aria-busy={busy}>
      <h2 className="panel__title" id="person-facts-heading">
        {tp(locale, "personFactTitle")}
      </h2>
      {failed && (
        <div role="alert" className="notice notice--danger">
          {tp(locale, "personFactError")}{" "}
          <button type="button" className="btn" disabled={busy} onClick={() => setReload(reload + 1)}>
            {tp(locale, "retry")}
          </button>
        </div>
      )}
      {data?.facts?.map((fact) => (
        <div className="btn-row" key={fact.id}>
          <span>
            {fact.label}{" "}
            {fact.expires_on && (
              <time dateTime={fact.expires_on}>
                {tp(locale, "personFactUntil", { date: factDate(fact.expires_on, locale) })}
              </time>
            )}
          </span>
          <button
            type="button"
            className="btn"
            aria-label={`${tp(locale, "personFactForget")} — ${fact.label}`}
            disabled={busy}
            onClick={() => void update(forgetPersonFact(fact.id))}
          >
            {tp(locale, "personFactForget")}
          </button>
        </div>
      ))}
      {data && (
        <form className="field-grid" onSubmit={add}>
          <label className="field">
            <span className="field__label">{tp(locale, "personFactOption")}</span>
            <select className="field__select" required disabled={busy} value={code}
              onChange={(event) => setCode(event.target.value)}>
              <option value="">—</option>
              {data.options?.map((option) => (
                <option key={option.code} value={option.code}>{option.label}</option>
              ))}
            </select>
          </label>
          {selected && (
            <label className="field">
              <span className="field__label">{tp(locale, "personFactDays")}</span>
              <input key={code} name="days" type="number" className="field__input"
                min={1} max={90} defaultValue={selected.default_days} required disabled={busy} />
            </label>
          )}
          <div className="btn-row">
            <button type="submit" className="btn btn--primary" disabled={!selected || busy}>
              {tp(locale, "personFactAdd")}
            </button>
          </div>
        </form>
      )}
    </section>
  );
}

function DevicesPanel({ locale }: { locale: Locale }) {
  const [devices, setDevices] = useState<Device[]>();
  const [unavailable, setUnavailable] = useState(false);
  const [loadError, setLoadError] = useState(false);
  const [reload, setReload] = useState(0);
  const [revoking, setRevoking] = useState(false);
  const [notice, setNotice] = useState<NoticeState | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    listDevices(controller.signal)
      .then(({ devices }) => {
        if (!controller.signal.aborted) setDevices(devices);
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return;
        if (error instanceof ClientApiError && error.status === 404) {
          setUnavailable(true);
        } else {
          setLoadError(true);
        }
      });
    return () => controller.abort();
  }, [reload]);

  if (unavailable) return null;
  const date = new Intl.DateTimeFormat(locale === "sr" ? "sr-Latn" : locale, {
    dateStyle: "medium",
    timeStyle: "short",
  });

  async function disconnect(device: Device) {
    if (!window.confirm(tp(locale, "deviceConfirm", { name: device.name }))) return;
    setRevoking(true);
    setNotice(null);
    try {
      await revokeDevice(device.id);
      setDevices((items) => items?.filter((item) => item.id !== device.id));
      setNotice({ tone: "good", text: tp(locale, "deviceRevoked") });
    } catch {
      setNotice({ tone: "danger", text: tp(locale, "deviceRevokeError") });
    } finally {
      setRevoking(false);
    }
  }

  return (
    <section className="panel" aria-labelledby="devices-heading">
      <h2 className="panel__title" id="devices-heading">{tp(locale, "devicesTitle")}</h2>
      {loadError ? (
        <div className="btn-row">
          <span role="alert">{tp(locale, "devicesLoadError")}</span>
          <button className="btn" type="button" onClick={() => {
            setLoadError(false);
            setReload((n) => n + 1);
          }}>{tp(locale, "retry")}</button>
        </div>
      ) : !devices?.length ? (
        <p className="subpage__muted">{tp(locale, devices ? "devicesEmpty" : "loading")}</p>
      ) : devices.map((device) => (
        <div className="panel__header device-row" key={device.id}>
          <div className="field">
            <strong><bdi>{device.name}</bdi></strong>
            <span>{tp(locale, device.scope === "read" ? "deviceRead" : "deviceFull")}</span>
            <span className="subpage__muted" id={`connected-${device.id}`}>
              {tp(locale, "deviceCreated", { date: date.format(new Date(device.created_at)) })}
            </span>
            <span className="subpage__muted">
              {device.last_used_at
                ? tp(locale, "deviceUsed", { date: date.format(new Date(device.last_used_at)) })
                : tp(locale, "deviceUnused")}
            </span>
          </div>
          <button
            type="button"
            className="btn"
            aria-label={`${tp(locale, "deviceRevoke")} ${device.name}`}
            aria-describedby={`connected-${device.id}`}
            disabled={revoking}
            onClick={() => void disconnect(device)}
          >
            {tp(locale, "deviceRevoke")}
          </button>
        </div>
      ))}
      {notice && <div role="status" className={`notice notice--${notice.tone}`}>{notice.text}</div>}
    </section>
  );
}
