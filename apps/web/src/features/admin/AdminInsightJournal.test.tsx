import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { AdminInsightJournal } from "./AdminInsightJournal";
import { AdminPage } from "./AdminPage";
import * as client from "../../api/client";
import * as ops from "../../api/operations";

const author = { model: "Luna", calls: 1, ms: 1500, cost_usd: 0.002 };
const entry = {
  id: "first", run_id: "run1", started_at: "2026-01-01T12:00:00Z",
  date: "2026-01-01", number: 1, outcome: "rejected", reason: "missing_fact",
  slot: "overall", lang: "ru", author, review: { calls: 0, ms: 0 },
};
const retry = {
  ...entry, number: 2, id: "second", outcome: "saved", reason: "ready", review: { calls: 1, ms: 2000 },
};

describe("Private insight journal", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    window.history.replaceState({}, "", "/");
  });

  it("groups retries, totals known costs and reveals escaped rejected text only on demand", async () => {
    const text = "<img src='example' />" + "x".repeat(1000);
    const request = vi.fn()
      .mockResolvedValueOnce(Response.json({ items: [retry, entry] }))
      .mockResolvedValueOnce(Response.json({ items: [{ ...entry, text, facts: [{id: "test", value: "snapshot"}] }] }));
    vi.stubGlobal("fetch", request);
    render(<AdminInsightJournal locale="en" />);
    const run = await screen.findByRole("article");
    expect(screen.getByText("$0.004000")).toBeVisible();
    expect(screen.getByText("Some rates unknown")).toBeVisible();
    expect(screen.getByText("5.00")).toBeVisible();
    expect(request).toHaveBeenCalledTimes(1);
    const buttons = within(run).getAllByText("Details");
    fireEvent.click(buttons[0]);
    expect(await screen.findByText(text)).toBeVisible();
    expect(screen.getByText(/Rejected draft/)).toBeVisible();
    expect(screen.getByText(/snapshot/)).toBeVisible();
    expect(run.querySelector("img")).toBeNull();
    expect(request).toHaveBeenLastCalledWith("/api/admin/insight-attempts?id=first", expect.objectContaining({cache: "no-store"}));
    fireEvent.click(screen.getByText("Hide"));
    expect(screen.queryByText(text)).toBeNull();
  });

  it("keeps filters on navigation, drops stale detail, and handles errors safely", async () => {
    let resolveDetail!: (response: Response) => void;
    const request = vi.fn()
      .mockResolvedValueOnce(Response.json({items: []}))
      .mockResolvedValueOnce(Response.json({items: [entry], next_cursor:"next+"}))
      .mockImplementationOnce(() => new Promise(resolve => {resolveDetail = resolve;}))
      .mockResolvedValueOnce(Response.json({items: [{...retry, outcome: "pending"}]}))
      .mockResolvedValueOnce(new Response("private", {status: 500}));
    vi.stubGlobal("fetch", request);
    render(<AdminInsightJournal locale="ru" />);
    await screen.findByText(/Нет записей/);
    fireEvent.change(screen.getByLabelText("Раздел"), {target:{value:"overall"}});
    fireEvent.click(screen.getByText("Показать"));
    fireEvent.click(await screen.findByText("Подробнее"));
    fireEvent.click(screen.getByText("Далее"));
    await screen.findByText("Прервано");
    expect(request.mock.calls[2][1].signal.aborted).toBe(true);
    expect(request.mock.calls[3][0]).toBe("/api/admin/insight-attempts?slot=overall&cursor=next%2B");
    await act(async () => resolveDetail(Response.json({items: [{...entry,text:"secret"}]})));
    expect(screen.queryByText("secret")).toBeNull();
    fireEvent.click(screen.getByText("Назад"));
    expect(await screen.findByText(/Не удалось/)).toBeVisible();
    expect(screen.queryByText("private")).toBeNull();
  });

  it("never sends the selected admin schema and fails closed when disabled", async () => {
    window.history.replaceState({}, "", "/admin?lang=en");
    vi.spyOn(client, "getSession").mockResolvedValue({is_admin:true});
    vi.spyOn(ops,"listUsers").mockResolvedValue({users:[{username:"another", schema_name:"other",api_key_masked:"****",is_admin:false}]});
    const request = vi.fn().mockResolvedValue(new Response("private", {status:403}));
    vi.stubGlobal("fetch", request);
    render(<AdminPage />);
    await screen.findByRole("tab",{name:"another"});
    fireEvent.click(screen.getByRole("tab",{name:"Insight journal"}));
    expect(await screen.findByText(/Journal unavailable/)).toBeVisible();
    expect(request.mock.calls.at(-1)?.[0]).toBe("/api/admin/insight-attempts");
    expect(screen.queryByText("private")).toBeNull();
  });
});
