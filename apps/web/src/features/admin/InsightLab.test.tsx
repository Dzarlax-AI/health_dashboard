import { fireEvent, render, screen } from "@testing-library/react";
import { InsightLab } from "./InsightLab";

const author = { provider: "openai", model: "gpt-6-luna", effort: "medium" };
const pair = { author, reviewer: author };
const initial = {
  config: {
    enabled: false,
    routes: ["default", "overall"].map((slot) => ({ slot, pair })),
    rules: [],
  },
  configured: ["openai"],
  today: "2026-12-15",
  decisions: [],
};
describe("Owner insight lab", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("keeps key writes separate and runs only on explicit action", async () => {
    const request = vi
      .fn()
      .mockImplementation(() => Promise.resolve(Response.json(initial)));
    vi.stubGlobal("fetch", request);
    render(<InsightLab />);
    expect(request).not.toHaveBeenCalled();
    fireEvent.click(screen.getByText("Открыть лабораторию"));
    fireEvent.change(await screen.findByPlaceholderText("Новый ключ"), {
      target: { value: "synthetic-key" },
    });
    fireEvent.click(screen.getByText("Сохранить ключ"));
    await screen.findByText(/Ключ сохранён/);
    expect(JSON.parse(request.mock.calls[1][1].body)).toEqual({
      action: "key",
      provider: "anthropic",
      key: "synthetic-key",
    });
    expect(screen.getByPlaceholderText("Новый ключ")).toHaveValue("");
    const provider = screen.getAllByLabelText("Автор").at(-1)!;
    fireEvent.change(provider, { target: { value: "gemini" } });
    const effort = screen.getAllByLabelText("Автор · рассуждение").at(-1)!;
    expect(effort.textContent).toBe("lowhigh");
    const model = screen.getAllByLabelText("Автор · модель").at(-1)!;
    fireEvent.change(model, { target: { value: "gemini-3.8-flash" } });
    fireEvent.change(effort, { target: { value: "medium" } });
    fireEvent.change(model, { target: { value: "gemini-4-hydrogen" } });
    expect(effort).toHaveValue("low");
    fireEvent.change(provider, { target: { value: "openai" } });
    fireEvent.click(screen.getByText("Добавить вариант"));
    expect(request).toHaveBeenCalledTimes(2);
    const stage = { ms: 23, model: "test" };
    request.mockResolvedValueOnce(
      Response.json({
        ...initial,
        results: [
          {
            pair,
            status: "failed",
            attempts: [
              {
                number: 1,
                text: "Rejected draft",
                excerpt: "draft",
                author: stage,
                review: stage,
              },
            ],
          },
        ],
      }),
    );
    fireEvent.click(screen.getByText("Сравнить без публикации"));
    await screen.findByText("Rejected draft");
    const q = JSON.parse(request.mock.calls[2][1].body);
    expect(q.pairs).toHaveLength(2);
    expect(q.action).toBe("compare");
    expect(q.key).toBeUndefined();
    expect(request.mock.calls[2][0]).toBe("/api/admin/insight-lab");
  });
});
