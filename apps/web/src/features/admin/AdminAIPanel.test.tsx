import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { AdminAISettingsPanel } from "./AdminAIPanel";

const names: Record<string, string> = { openai: "OpenAI", gemini: "Gemini", anthropic: "Claude", xai: "Grok", openrouter: "OpenRouter" };
const providers = Object.keys(names).map((id) => ({
  id, display_name: names[id], model: id + "-test", configured: id !== "anthropic",
  supports_reasoning: true, reasoning_efforts: ["default", "low"], reasoning_effort: "low",
}));
const initial = { provider: "openai", providers, max_output_tokens: 5000 };
const passed = { ok: true, reason: "ok", latency_ms: 1500, input_tokens: 10, output_tokens: 5, cost_usd: 0.000006 };

function stubFetch(...responses: unknown[]) {
  const fetch = vi.fn();
  for (const body of responses) {
    fetch.mockResolvedValueOnce(body instanceof Response ? body : Response.json(body));
  }
  vi.stubGlobal("fetch", fetch);
  return fetch;
}
const sent = (fetch: ReturnType<typeof stubFetch>, call: number) => JSON.parse(fetch.mock.calls[call]![1].body);
const choose = async (name: string) => fireEvent.click(await screen.findByRole("radio", { name: new RegExp(`^${name}`) }));
const make = () => screen.getByRole("button", { name: "Make active" });
const check = () => fireEvent.click(screen.getByRole("button", { name: "Check" }));

describe("Service AI", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("isolates credentials and ignores late model lists on provider change", async () => {
    let resolve!: (response: Response) => void;
    const delayed = new Promise<Response>((done) => { resolve = done; });
    const fetch = vi.fn().mockResolvedValueOnce(Response.json(initial)).mockReturnValueOnce(delayed);
    vi.stubGlobal("fetch", fetch);
    render(<AdminAISettingsPanel locale="en" />);
    expect(await screen.findAllByRole("radio")).toHaveLength(5);
    const key = document.querySelector("#cfg-ai-key")!;
    fireEvent.change(key, { target: { value: "test-only" } });
    fireEvent.click(screen.getByText("Load models"));
    await choose("Claude");
    expect(key).toHaveValue("");
    expect(fetch.mock.calls[1]![1].signal.aborted).toBe(true);
    resolve(Response.json({ models: [{ id: "stale" }] }));
    await delayed;
    expect(screen.queryByText("stale")).toBeNull();
    expect(make()).toBeDisabled();
    expect(fetch).toHaveBeenCalledTimes(2);
  });

  it("searches models and offers the levels of the chosen one", async () => {
    stubFetch(initial, { models: [{ id: "alpha", reasoning_options: ["default", "high"] }, { id: "beta" }] });
    render(<AdminAISettingsPanel locale="en" />);
    await choose("OpenRouter");
    fireEvent.click(screen.getByText("Load models"));
    fireEvent.change(await screen.findByLabelText("Search models"), { target: { value: "alp" } });
    expect(screen.queryByRole("option", { name: "beta" })).toBeNull();
    fireEvent.change(screen.getByLabelText("Available models"), { target: { value: "alpha" } });
    expect(screen.getByLabelText("Reasoning effort")).toHaveValue("default");
    expect(screen.getByRole("option", { name: "high" })).toBeInTheDocument();
  });

  it("activates only a checked choice, resets on edit and confirms the company", async () => {
    const fetch = stubFetch(initial, passed, passed, { status: "ok" }, { ...initial, provider: "openrouter" });
    render(<AdminAISettingsPanel locale="en" />);
    await choose("OpenRouter");
    expect(make()).toBeDisabled();
    expect(screen.getByText(/Check this exact choice first/)).toBeVisible();
    check();
    expect(await screen.findByText(/The model answered/)).toBeVisible();
    expect(screen.getByText(/less than \$0.0001/)).toBeVisible();
    expect(make()).toBeEnabled();
    fireEvent.change(screen.getByLabelText("Reasoning effort"), { target: { value: "default" } });
    expect(make()).toBeDisabled();
    expect(screen.queryByText(/The model answered/)).toBeNull();
    check();
    await waitFor(() => expect(make()).toBeEnabled());
    expect(sent(fetch, 2)).toEqual({ provider: "openrouter", model: "openrouter-test", reasoning_effort: "default" });
    fireEvent.click(make());
    expect(screen.getByRole("alertdialog")).toHaveTextContent(/all profiles without their own provider will be sent to OpenRouter.*other companies/);
    expect(fetch).toHaveBeenCalledTimes(3);
    fireEvent.click(screen.getByRole("button", { name: /Send the data to OpenRouter/ }));
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(5));
    expect(sent(fetch, 3)).toMatchObject({ provider: "openrouter", confirm_provider_change: true });
  });

  it("saves a token limit for the active choice without a check", async () => {
    const fetch = stubFetch(initial, { status: "ok" }, initial);
    render(<AdminAISettingsPanel locale="en" />);
    fireEvent.change(await screen.findByLabelText("Max output tokens"), { target: { value: "6000" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(3));
    expect(sent(fetch, 1)).toMatchObject({ provider: "openai", max_output_tokens: 6000 });
    expect(sent(fetch, 1)).not.toHaveProperty("api_key");
    expect(sent(fetch, 1)).not.toHaveProperty("confirm_provider_change");
  });

  it("explains a failed check and a refused save", async () => {
    stubFetch(
      { ...initial, providers: providers.map((p) => ({ ...p, checked: true })) },
      Response.json({ error: "server text", code: "ai_check_required" }, { status: 409 }),
      initial,
      { ...passed, ok: false, reason: "unauthorized", latency_ms: 0 },
    );
    render(<AdminAISettingsPanel locale="en" />);
    await choose("Gemini");
    fireEvent.click(make());
    fireEvent.click(screen.getByRole("button", { name: /Send the data to Gemini/ }));
    await waitFor(() => expect(make()).toBeDisabled());
    check();
    expect(await screen.findByText(/did not accept the key/)).toBeVisible();
    expect(make()).toBeDisabled();
  });

  it("warns about Grok until its check passes", async () => {
    stubFetch(initial, passed);
    render(<AdminAISettingsPanel locale="en" />);
    await choose("Grok");
    expect(screen.getByText(/not been tried live/)).toBeVisible();
    check();
    await screen.findByText(/The model answered/);
    expect(screen.queryByText(/not been tried live/)).toBeNull();
  });

  it("names the model that writes the card and the profile overrides", async () => {
    stubFetch({
      ...initial,
      card_model: { provider: "openai", model: "letter-model", reasoning_effort: "medium" },
      profile_overrides: [{ profile: "maria", settings: ["provider", "api_key"] }, { profile: "offline", unavailable: true }],
    });
    render(<AdminAISettingsPanel locale="en" />);
    expect(await screen.findByText(/written by OpenAI, model letter-model/)).toBeVisible();
    expect(screen.getByText("maria").closest("li")).toHaveTextContent("maria: provider, API key");
    expect(screen.getByText("offline").closest("li")).toHaveTextContent("could not be read");
  });

  it("lets a stale tab confirm once, on the real active company", async () => {
    const moved = { ...initial, provider: "xai", providers: providers.map((p) => ({ ...p, checked: true })) };
    const fetch = stubFetch(
      initial,
      Response.json({ error: "server text", code: "ai_provider_confirmation_required" }, { status: 409 }),
      moved,
      { status: "ok" },
      { ...initial, provider: "openai" },
    );
    render(<AdminAISettingsPanel locale="en" />);
    fireEvent.change(await screen.findByLabelText("Max output tokens"), { target: { value: "6000" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("OpenAI");
    expect(screen.getByRole("radio", { name: /^Grok.*Active now/ })).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: /^OpenAI/ })).toBeChecked();
    expect(screen.getByLabelText("Max output tokens")).toHaveValue(6000);
    fireEvent.click(screen.getByRole("button", { name: /Send the data to OpenAI/ }));
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(5));
    expect(sent(fetch, 3)).toMatchObject({ provider: "openai", max_output_tokens: 6000, confirm_provider_change: true });
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("removes a key only while the choice stays the same", async () => {
    stubFetch(initial);
    render(<AdminAISettingsPanel locale="en" />);
    fireEvent.click(await screen.findByLabelText("Clear saved API key"));
    expect(screen.getByRole("button", { name: "Save" })).toBeEnabled();
    fireEvent.change(screen.getByLabelText("Model"), { target: { value: "another" } });
    expect(screen.getByRole("button", { name: /Save|Make active/ })).toBeDisabled();
    expect(screen.getByText(/A key can be removed only/)).toBeVisible();
  });

  it("keeps a passed check after a passing failure and drops it after a real one", async () => {
    const failed = (reason: string) => ({ ...passed, ok: false, reason });
    stubFetch(initial, passed, failed("timeout"), failed("unauthorized"));
    render(<AdminAISettingsPanel locale="en" />);
    await choose("Gemini");
    check();
    await waitFor(() => expect(make()).toBeEnabled());
    check();
    expect(await screen.findByText(/did not answer in time/)).toBeVisible();
    expect(make()).toBeEnabled();
    check();
    expect(await screen.findByText(/did not accept the key/)).toBeVisible();
    expect(make()).toBeDisabled();
  });

  it("closes the confirmation with Escape and returns to the button", async () => {
    stubFetch({ ...initial, providers: providers.map((p) => ({ ...p, checked: true })) });
    render(<AdminAISettingsPanel locale="en" />);
    await choose("Gemini");
    fireEvent.click(make());
    fireEvent.keyDown(screen.getByRole("alertdialog"), { key: "Escape" });
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(make()).toHaveFocus();
  });

  it("says when the choice does not reach the main card", async () => {
    stubFetch({
      ...initial,
      providers: providers.map((p) => (p.id === "openai" ? { ...p, card_model: "letter-model" } : p)),
      card_model: { provider: "openai", model: "letter-model", reasoning_effort: "medium" },
    });
    render(<AdminAISettingsPanel locale="en" />);
    const warning = await screen.findByText(/written by OpenAI, model letter-model/);
    expect(warning).toHaveAttribute("role", "status");
    expect(warning).toHaveTextContent(/does not affect it yet/);
    fireEvent.change(screen.getByLabelText("Model"), { target: { value: "newer" } });
    expect(warning).toHaveTextContent(/does not affect it yet/);
    await choose("Gemini");
    expect(screen.getByText(/written by OpenAI/)).not.toHaveTextContent(/does not affect/);
  });

  it("shows a server failure in the reader's language with its code", async () => {
    stubFetch(initial, new Response("provider model discovery failed", { status: 502 }));
    render(<AdminAISettingsPanel locale="ru" />);
    fireEvent.click(await screen.findByText("Загрузить модели"));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/список моделей.*502/);
    expect(alert).not.toHaveTextContent("discovery");
  });
});
