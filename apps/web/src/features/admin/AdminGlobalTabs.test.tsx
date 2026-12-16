import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { AdminAISettingsPanel } from "./AdminGlobalTabs";

const providers = ["openai", "gemini", "anthropic"].map((id) => ({
  id, display_name: id, model: id + "-test", configured: id !== "anthropic",
  supports_reasoning: true, reasoning_efforts: ["low"], reasoning_effort: "low",
}));
const initial = {provider: "openai", providers, max_output_tokens: 5000};
describe("Service AI", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("isolates credentials and ignores late model lists on provider change", async () => {
    let resolve!: (response: Response) => void;
    const delayed = new Promise<Response>((done) => { resolve = done; });
    const fetch = vi.fn().mockResolvedValueOnce(Response.json(initial)).mockReturnValueOnce(delayed);
    vi.stubGlobal("fetch", fetch);
    render(<AdminAISettingsPanel locale="en" />);
    expect(await screen.findAllByRole("radio")).toHaveLength(3);
    const key = document.querySelector("#cfg-ai-key")!;
    fireEvent.change(key, {target: {value: "test-only"}});
    fireEvent.click(screen.getByText("Load models"));
    fireEvent.click(screen.getByText("anthropic"));
    expect(key).toHaveValue("");
    expect(fetch.mock.calls[1][1].signal.aborted).toBe(true);
    resolve(Response.json({models:[{id:"stale"}]}));
    await delayed;
    expect(screen.queryByText("stale")).toBeNull();
    expect(screen.getByText("Save")).toBeDisabled();
    expect(fetch).toHaveBeenCalledTimes(2);
  });
  it("saves only the selected model and reloads the service default", async () => {
    const fetch = vi.fn().mockResolvedValueOnce(Response.json(initial))
      .mockResolvedValueOnce(Response.json({models:[{id:"gemini-new"}]}))
      .mockResolvedValueOnce(Response.json({status:"ok"}))
      .mockResolvedValueOnce(Response.json({...initial, provider:"gemini",
        providers:providers.map(p=>p.id==="gemini"?{...p,model:"gemini-new"}:p)}));
    vi.stubGlobal("fetch", fetch);
    render(<AdminAISettingsPanel locale="en" />);
    fireEvent.click(await screen.findByText("gemini"));
    fireEvent.click(screen.getByText("Load models"));
    fireEvent.change(await screen.findByLabelText("Available models"),{target:{value:"gemini-new"}});
    fireEvent.click(screen.getByText("Save"));
    await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(4));
    const saved = JSON.parse(fetch.mock.calls[2][1].body);
    expect(saved).toMatchObject({provider:"gemini",model:"gemini-new"});
    expect(saved).not.toHaveProperty("api_key");
    expect(await screen.findByText(/Service default · gemini-new/)).toBeVisible();
  });
});
