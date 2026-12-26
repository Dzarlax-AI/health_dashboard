import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import * as clientApi from "../../api/client";
import * as ops from "../../api/operations";
import { SettingsPage } from "./SettingsPage";

describe("SettingsPage", () => {
  beforeEach(() => {
    vi.spyOn(ops, "getPersonFacts").mockResolvedValue({ facts: [], options: [] });
    vi.spyOn(ops, "listDevices").mockResolvedValue({ devices: [] });
  });

  afterEach(() => {
    vi.restoreAllMocks();
    window.history.replaceState({}, "", "/");
  });

  it("loads settings and saves preferred sleep source", async () => {
    window.history.replaceState({}, "", "/settings?lang=en");
    vi.spyOn(ops, "getNotificationSettings").mockResolvedValue({
      is_admin: true,
      preferred_sleep_source: "",
      sleep_sources: ["Apple Watch", "Oura"],
      report_lang: "en",
      timezone: "Europe/Belgrade",
      report_morning_weekday: 8,
      report_morning_weekend: 9,
      report_evening_weekday: 20,
      report_evening_weekend: 21,
      report_daytime_enabled: false,
      report_daytime_start_hour: 9,
      report_daytime_end_hour: 21,
    });
    const updateSpy = vi
      .spyOn(ops, "updateNotificationSettings")
      .mockResolvedValue({ status: "ok" });

    render(<SettingsPage />);

    const select = await screen.findByLabelText("Sleep source");
    fireEvent.change(select, { target: { value: "Apple Watch" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith({
        preferred_sleep_source: "Apple Watch",
      });
    });

    expect(screen.queryByText(/webhook/i)).not.toBeInTheDocument();
    // The EnergyBank backfill is maintenance, not a reader setting.
    expect(
      screen.queryByRole("button", { name: "Run Energy backfill" }),
    ).not.toBeInTheDocument();
    // History now arrives from the phone; the Apple Health file import is gone.
    expect(
      screen.queryByRole("button", { name: "Choose file (.zip, .xml)" }),
    ).not.toBeInTheDocument();
  });

  it("loads and saves notification preferences", async () => {
    window.history.replaceState({}, "", "/settings?lang=en");
    vi.spyOn(ops, "getNotificationSettings").mockResolvedValue({
      is_admin: false,
      preferred_sleep_source: "",
      sleep_sources: [],
      report_lang: "en",
      timezone: "Europe/Belgrade",
      report_morning_weekday: 8,
      report_morning_weekend: 9,
      report_evening_weekday: 20,
      report_evening_weekend: 21,
      report_daytime_enabled: true,
      report_daytime_start_hour: 9,
      report_daytime_end_hour: 21,
    });
    const getPrefsSpy = vi.spyOn(clientApi, "getNotificationPreferences").mockResolvedValue({
      morning_weekday_hour: 8,
      morning_weekend_hour: 9,
      evening_weekday_hour: 20,
      evening_weekend_hour: 21,
      daytime_enabled: true,
      daytime_start_hour: 9,
      daytime_end_hour: 21,
      push_morning_report: true,
      push_evening_report: true,
      push_checkins: true,
      push_daytime_updates: true,
      push_digests_nudges: true,
      telegram_notifications_enabled: false,
      inbox_enabled: true,
      apns_push_enabled: true,
      apns_push_configured: true,
      apns_transport_mode: "direct",
      telegram_configured: false,
      active_push_devices_count: 0,
    });
    const putSpy = vi
      .spyOn(clientApi, "putNotificationPreferences")
      .mockResolvedValue({
        morning_weekday_hour: 8,
        morning_weekend_hour: 9,
        evening_weekday_hour: 20,
        evening_weekend_hour: 21,
        daytime_enabled: true,
        daytime_start_hour: 9,
        daytime_end_hour: 21,
        push_morning_report: true,
        push_evening_report: false,
        push_checkins: true,
        push_daytime_updates: true,
        push_digests_nudges: true,
        telegram_notifications_enabled: false,
        inbox_enabled: true,
        apns_push_enabled: true,
        apns_push_configured: true,
        apns_transport_mode: "direct",
        telegram_configured: false,
        active_push_devices_count: 0,
      });

    render(<SettingsPage />);

    const eveningPush = await screen.findByLabelText("Evening report");
    expect(screen.queryByLabelText(/Telegram/i)).not.toBeInTheDocument();
    fireEvent.click(eveningPush);

    expect(getPrefsSpy).toHaveBeenCalledWith("en", expect.anything());
    fireEvent.click(screen.getByRole("button", { name: "Save preferences" }));

    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith(
        {
          push_morning_report: true,
          push_evening_report: false,
          push_checkins: true,
          push_daytime_updates: true,
          push_digests_nudges: true,
        },
        "en",
      );
    });
    expect(screen.getByText("Notification preferences saved.")).toBeInTheDocument();
  });

  describe("devices", () => {
    const phone: ops.Device = {
      id: "00000000-0000-4000-8000-000000000001",
      name: "Test phone",
      scope: "read",
      created_at: "2026-12-01T10:00:00Z",
    };
    beforeEach(() => {
      vi.spyOn(ops, "getNotificationSettings").mockResolvedValue({
        preferred_sleep_source: "", sleep_sources: [], report_lang: "en",
        timezone: "Europe/Belgrade", report_morning_weekday: 8,
        report_morning_weekend: 9, report_evening_weekday: 20,
        report_evening_weekend: 21, report_daytime_enabled: true,
        report_daytime_start_hour: 9, report_daytime_end_hour: 21,
      });
      vi.spyOn(clientApi, "getNotificationPreferences").mockRejectedValue(new Error());
    });

    it("names each action and removes only the confirmed device after success", async () => {
      vi.mocked(ops.listDevices).mockResolvedValue({ devices: [phone, {
        ...phone, id: "00000000-0000-4000-8000-000000000002",
        name: "Tablet", scope: "full", last_used_at: "2026-12-02T12:00:00Z",
      }] });
      vi.spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValue(true);
      const revoke = vi.spyOn(ops, "revokeDevice").mockRejectedValueOnce(new Error()).mockResolvedValue(undefined);
      render(<SettingsPage />);
      const remove = await screen.findByRole("button", { name: "Disconnect Test phone" });
      expect(remove).toHaveAccessibleDescription(/Connected /);
      expect(screen.getByRole("region", { name: "Devices" })).toHaveTextContent("View only");
      expect(screen.getByText(/Last used /)).toBeInTheDocument();
      fireEvent.click(remove);
      expect(revoke).not.toHaveBeenCalled();
      fireEvent.click(remove);
      await screen.findByText(/Could not disconnect/);
      fireEvent.click(remove);
      await screen.findByText("Device disconnected.");
      expect(revoke).toHaveBeenCalledWith(phone.id);
      expect(screen.queryByText(phone.name)).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Disconnect Tablet" })).toBeEnabled();
    });

    it.each([
      ["ru", "Устройства", "Повторить", "Пока нет устройств, подключённых через браузер."],
      ["sr", "Uređaji", "Pokušaj ponovo", "Nema uređaja povezanih putem pregledača."],
    ])("retries an isolated list failure in %s", async (lang, title, retry, empty) => {
      window.history.replaceState({}, "", `/settings?lang=${lang}`);
      vi.mocked(ops.listDevices).mockRejectedValueOnce(new Error());
      render(<SettingsPage />);
      fireEvent.click(await screen.findByRole("button", { name: retry }));
      await screen.findByText(empty);
      expect(screen.getByRole("region", { name: title })).toHaveTextContent(empty);
    });
  });

  describe("settings panels", () => {
    const rules = [
      {
        id: "sleep_analysis_update",
        title: "Sleep analysis update",
        description: "When the night's data is fully counted.",
        enabled: true,
      },
      {
        id: "verdict_change",
        title: "Change of today's advice",
        description: "When new sleep data changes the advice.",
        enabled: true,
      },
    ];
    const prefs = (daytimeRules?: typeof rules) => ({
      morning_weekday_hour: 8,
      morning_weekend_hour: 9,
      evening_weekday_hour: 20,
      evening_weekend_hour: 21,
      daytime_enabled: true,
      daytime_start_hour: 9,
      daytime_end_hour: 21,
      push_morning_report: true,
      push_evening_report: true,
      push_checkins: true,
      push_daytime_updates: true,
      push_digests_nudges: true,
      telegram_notifications_enabled: false,
      inbox_enabled: true,
      apns_push_enabled: true,
      apns_push_configured: true,
      apns_transport_mode: "direct" as const,
      telegram_configured: false,
      active_push_devices_count: 0,
      ...(daytimeRules ? { daytime_rules: daytimeRules } : {}),
    });
    const setup = (daytimeEnabled: boolean, daytimeRules?: typeof rules) => {
      window.history.replaceState({}, "", "/settings?lang=en");
      vi.spyOn(ops, "getNotificationSettings").mockResolvedValue({
        is_admin: false,
        preferred_sleep_source: "",
        sleep_sources: [],
        report_lang: "en",
        timezone: "Europe/Belgrade",
        report_morning_weekday: 8,
        report_morning_weekend: 9,
        report_evening_weekday: 20,
        report_evening_weekend: 21,
        report_daytime_enabled: daytimeEnabled,
        report_daytime_start_hour: 9,
        report_daytime_end_hour: 21,
      });
      vi.spyOn(clientApi, "getNotificationPreferences").mockResolvedValue(
        prefs(daytimeRules),
      );
    };

    it("saves the form of address with the report settings", async () => {
      setup(true);
      const save = vi.spyOn(ops, "updateNotificationSettings").mockResolvedValue({ status: "ok" });
      render(<SettingsPage />);
      const select = await screen.findByRole("combobox", { name: "Form of address" });
      expect(select).toHaveValue("");
      fireEvent.change(select, { target: { value: "feminine" } });
      fireEvent.submit(select.closest("form")!);
      await waitFor(() =>
        expect(save).toHaveBeenCalledWith(expect.objectContaining({ reader_gender: "feminine" })),
      );
    });

    it("adds and forgets a fact using the localized options and expiry", async () => {
      setup(true);
      window.history.replaceState({}, "", "/settings?lang=ru");
      const options = [
        { kind: "restriction", code: "leg", label: "Беречь ногу", default_days: 28 },
        { kind: "circumstance", code: "cold", label: "У меня простуда", default_days: 7 },
      ] as const;
      const empty = { facts: [], options: [...options] };
      const fact = { ...options[0], id: "test-leg", starts_on: "2026-12-20", expires_on: "2026-12-21" };
      vi.mocked(ops.getPersonFacts).mockResolvedValueOnce(empty)
        .mockResolvedValueOnce({ ...empty, facts: [fact] }).mockResolvedValueOnce(empty);
      const add = vi.spyOn(ops, "addPersonFact").mockResolvedValue({ status: "ok" });
      const forget = vi.spyOn(ops, "forgetPersonFact").mockResolvedValue({ status: "ok" });
      render(<SettingsPage />);
      const select = await screen.findByRole("combobox", { name: "Что учесть в совете на сегодня?" });
      expect(screen.getByRole("heading", { name: "Что я о тебе знаю" })).toBeInTheDocument();
      fireEvent.change(select, { target: { value: "cold" } });
      expect(screen.getByRole("spinbutton")).toHaveValue(7);
      fireEvent.change(select, { target: { value: "leg" } });
      const days = screen.getByRole("spinbutton", { name: /Срок в днях/ });
      expect(days).toHaveValue(28);
      fireEvent.change(days, { target: { value: "2" } });
      fireEvent.click(screen.getByRole("button", { name: "Добавить" }));
      expect(add).toHaveBeenCalledWith({ code: "leg", days: 2 });
      expect(await screen.findByText("по 21 декабря включительно")).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Забыть — Беречь ногу" }));
      expect(forget).toHaveBeenCalledWith("test-leg");
      await waitFor(() => expect(screen.queryByText("по 21 декабря включительно")).not.toBeInTheDocument());
    });

    it("renders the server list and sends one rule per toggle", async () => {
      setup(true, rules);
      const putSpy = vi
        .spyOn(clientApi, "putNotificationPreferences")
        .mockResolvedValue(
          prefs([rules[0]!, { ...rules[1]!, enabled: false }]),
        );
      render(<SettingsPage />);

      const toggle = await screen.findByLabelText("Change of today's advice");
      expect(toggle).toBeChecked();
      expect(toggle).toBeEnabled();
      expect(screen.getByText("When new sleep data changes the advice.")).toBeInTheDocument();
      fireEvent.click(toggle);

      await waitFor(() => {
        expect(putSpy).toHaveBeenCalledWith({ daytime_rules: { verdict_change: false } }, "en");
      });
      await waitFor(() => {
        expect(screen.getByLabelText("Change of today's advice")).not.toBeChecked();
      });
      expect(screen.getByLabelText("Sleep analysis update")).toBeChecked();
    });

    it("greys the switches out while daytime updates are off", async () => {
      setup(false, rules);
      render(<SettingsPage />);

      const toggle = await screen.findByLabelText("Sleep analysis update");
      expect(toggle).toBeDisabled();
      expect(screen.getByLabelText("Change of today's advice")).toBeDisabled();
    });

    it("renders nothing when the server lists no rules", async () => {
      setup(true);
      render(<SettingsPage />);

      await screen.findByLabelText("Evening report");
      expect(screen.queryByText("Which daytime updates to send")).not.toBeInTheDocument();
    });
  });
});
