import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { ExplanationView } from "../../api/client";
import { ExplanationBlocks } from "./ExplanationBlocks";
import { ExplanationPanel } from "./ExplanationPanel";

const view = {
  key: "readiness",
  date: "2026-11-20",
  rule_version: "readiness_score:3",
  lang: "en",
  title: "Why this score: 46",
  value: { text: "46", band: "low" },
  status: "calculated",
  blocks: [
    {
      type: "equation",
      terms: [
        { label: "Base", text: "70" },
        { label: "HRV", text: "+6.4", tone: "positive" },
        { label: "Result", text: "46", result: true },
      ],
    },
    {
      type: "contributions",
      title: "Components",
      scale: 25,
      items: [
        { label: "HRV", text: "+6.4", value: 6.4, tone: "positive" },
        { label: "Resting heart rate", text: "not enough history" },
      ],
    },
    { type: "hologram", title: "Future block", text: "must never be drawn", items: [{ text: "ghost item" }] },
    { type: "notes", tone: "warning", items: [{ text: "cap: low sleep quality (56 → 46)", tone: "warning" }] },
    { type: "text", text: "Plain paragraph." },
  ],
} as unknown as ExplanationView;

describe("ExplanationBlocks", () => {
  it("skips unknown block types and ignores unknown fields", () => {
    const withUnknownField = {
      blocks: [...(view.blocks ?? []), { type: "facts", items: [{ label: "n", text: "23", surprise: true }], future: 1 }],
    } as unknown as ExplanationView;
    const { container } = render(<ExplanationBlocks view={withUnknownField} />);
    expect(screen.queryByText("must never be drawn")).not.toBeInTheDocument();
    expect(screen.queryByText("ghost item")).not.toBeInTheDocument();
    expect(screen.queryByText("Future block")).not.toBeInTheDocument();
    expect(container.querySelector('[data-block-type="hologram"]')).toBeNull();
    const rendered = [...container.querySelectorAll("[data-block-type]")].map((el) => el.getAttribute("data-block-type"));
    expect(rendered).toEqual(["equation", "contributions", "notes", "text", "facts"]);
  });

  it("shows server text verbatim and never computes", () => {
    render(<ExplanationBlocks view={view} />);
    expect(screen.getAllByText("+6.4").length).toBeGreaterThan(0);
    expect(screen.getByText("not enough history")).toBeInTheDocument();
    expect(screen.getByText("cap: low sleep quality (56 → 46)")).toBeInTheDocument();
    expect(screen.getByText("Plain paragraph.")).toBeInTheDocument();
  });

  it("does not treat inherited object keys as block types", () => {
    const { container } = render(
      <ExplanationBlocks view={{ blocks: [{ type: "constructor" }, { type: "toString" }] } as unknown as ExplanationView} />,
    );
    expect(container).toBeEmptyDOMElement();
  });
});

describe("ExplanationBlocks layers", () => {
  const layered = {
    blocks: [
      { type: "summary", level: 1, text: "Recovery is low today.", action: "Keep it easy today.", tone: "warning" },
      { type: "contributions", level: 2, title: "Main factors", scale: 10, items: [{ label: "Sleep", text: "-4", value: -4 }] },
      { type: "equation", level: 3, terms: [{ label: "Base", text: "70" }, { label: "Result", text: "46", result: true }] },
      { type: "facts", level: 3, items: [{ label: "z-score", text: "-1.2" }] },
    ],
  } as unknown as ExplanationView;

  it("renders the summary first with its action and tone", () => {
    const { container } = render(<ExplanationBlocks view={layered} />);
    const first = container.querySelector("[data-block-type]");
    expect(first?.getAttribute("data-block-type")).toBe("summary");
    expect(screen.getByText("Recovery is low today.")).toHaveClass("explanation__tone--warning");
    expect(screen.getByText("Keep it easy today.")).toHaveClass("explanation__action", "explanation__tone--warning");
  });

  it("omits the action line when there is none", () => {
    const { container } = render(<ExplanationBlocks view={{ blocks: [{ type: "summary", level: 1, text: "Fine." }] } as unknown as ExplanationView} />);
    expect(container.querySelector(".explanation__action")).toBeNull();
  });

  it("keeps level 3 blocks inside a collapsed details and level 1-2 outside", () => {
    const { container } = render(<ExplanationBlocks view={layered} />);
    const details = container.querySelector("details");
    expect(details).not.toBeNull();
    expect(details).not.toHaveAttribute("open");
    expect(details?.querySelector("summary")).toHaveTextContent("More details");
    const inside = [...(details?.querySelectorAll("[data-block-type]") ?? [])].map((el) => el.getAttribute("data-block-type"));
    expect(inside).toEqual(["equation", "facts"]);
    expect(details?.contains(screen.getByText("Main factors"))).toBe(false);
    expect(details?.contains(screen.getByText("Keep it easy today."))).toBe(false);
  });

  it("localizes the details label", () => {
    const { container } = render(<ExplanationBlocks view={layered} locale="ru" />);
    expect(container.querySelector("summary")).toHaveTextContent("Подробнее");
  });

  it("treats blocks without a level as visible and adds no details", () => {
    const { container } = render(<ExplanationBlocks view={view} />);
    expect(container.querySelector("details")).toBeNull();
    expect(container.querySelector('[data-block-type="equation"]')).not.toBeNull();
  });

  it("still skips unknown block types in either layer", () => {
    const mixed = { blocks: [{ type: "hologram", level: 3, text: "ghost" }, { type: "hologram", text: "ghost2" }] } as unknown as ExplanationView;
    const { container } = render(<ExplanationBlocks view={mixed} />);
    expect(container.querySelector("details")).toBeNull();
    expect(screen.queryByText(/ghost/)).not.toBeInTheDocument();
  });
});

describe("ExplanationPanel", () => {
  it("opens the compact explanation in a modal dialog that the close button dismisses", async () => {
    const load = vi.fn().mockResolvedValue(view);
    const { container } = render(<ExplanationPanel locale="en" explanationKey="readiness" subject="Energy" load={load} compact />);
    expect(container.querySelector("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Why this score/ }));
    const dialog = container.querySelector("dialog");
    expect(dialog).not.toBeNull();
    expect(dialog).toHaveAttribute("open");
    expect(await screen.findByText("Why this score: 46")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(container.querySelector("dialog")).toBeNull());
  });

  it("renders nothing without an explanation key", () => {
    const { container } = render(<ExplanationPanel locale="en" />);
    expect(container).toBeEmptyDOMElement();
  });

  it("is collapsed by default and fetches the explanation on first expand", async () => {
    const load = vi.fn().mockResolvedValue(view);
    render(<ExplanationPanel locale="en" explanationKey="readiness" load={load} />);
    const toggle = screen.getByRole("button", { name: /Why this score/ });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(load).not.toHaveBeenCalled();
    fireEvent.click(toggle);
    expect(await screen.findByText("Why this score: 46")).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(1);
    expect(load.mock.calls[0][0]).toBe("readiness");
    expect(load.mock.calls[0][1]).toBe("en");
    fireEvent.click(toggle);
    fireEvent.click(toggle);
    expect(await screen.findByText("Why this score: 46")).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(1);
  });

  it("shows a message when loading fails", async () => {
    const load = vi.fn().mockRejectedValue(new Error("boom"));
    render(<ExplanationPanel locale="en" explanationKey="readiness" load={load} />);
    fireEvent.click(screen.getByRole("button", { name: /Why this score/ }));
    await waitFor(() => expect(screen.getByText("Could not load the explanation.")).toBeInTheDocument());
  });
});

describe("linked explanation rows", () => {
  const readiness = {
    key: "readiness",
    title: "Readiness: 46",
    blocks: [
      {
        type: "contributions",
        title: "Components",
        scale: 25,
        items: [
          { label: "HRV", text: "+6.4", value: 6.4, explanation_key: "hrv" },
          { label: "Sleep", text: "-2", value: -2 },
          { label: "Resting heart rate", text: "no history", explanation_key: "resting_hr" },
        ],
      },
    ],
  } as unknown as ExplanationView;
  const hrv = { key: "hrv", title: "HRV explained", blocks: [{ type: "text", text: "HRV detail." }] } as unknown as ExplanationView;

  it("renders linked rows as buttons and leaves other rows as plain text", () => {
    render(<ExplanationBlocks view={readiness} onOpenExplanation={() => undefined} />);
    expect(screen.getByRole("button", { name: "HRV" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Resting heart rate" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Sleep" })).not.toBeInTheDocument();
    expect(screen.getByText("Sleep")).toBeInTheDocument();
  });

  it("renders no buttons when the host cannot open explanations", () => {
    render(<ExplanationBlocks view={readiness} />);
    expect(screen.queryAllByRole("button")).toHaveLength(0);
    expect(screen.getByText("HRV")).toBeInTheDocument();
  });

  it("opens the linked explanation in the same panel and goes back", async () => {
    const load = vi.fn((key: string) => Promise.resolve(key === "hrv" ? hrv : readiness));
    render(<ExplanationPanel locale="en" explanationKey="readiness" load={load as never} />);
    fireEvent.click(screen.getByRole("button", { name: /Why this score/ }));
    expect(await screen.findByText("Readiness: 46")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Back/ })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "HRV" }));
    const headline = await screen.findByText("HRV explained");
    expect(load.mock.calls.map((call) => call[0])).toEqual(["readiness", "hrv"]);
    expect(screen.getByText("HRV detail.")).toBeInTheDocument();
    await waitFor(() => expect(headline).toHaveFocus());

    fireEvent.click(screen.getByRole("button", { name: /Back/ }));
    expect(await screen.findByText("Readiness: 46")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Back/ })).not.toBeInTheDocument();
  });
});
