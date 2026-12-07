import { render, screen } from "@testing-library/react";

import { ReadinessRing } from "./ReadinessRing";

describe("ReadinessRing", () => {
  it("uses one fixed SVG coordinate system and accessible text", () => {
    const { container } = render(
      <ReadinessRing value={65} label="Readiness" status="Fair" />,
    );

    const figure = screen.getByLabelText("Readiness, 65/100, Fair");
    const svg = container.querySelector("[data-gauge-svg]");
    const progress = container.querySelector(".score-gauge__progress");

    expect(figure).toHaveAttribute("data-score", "65");
    expect(svg).toHaveAttribute("viewBox", "0 0 120 120");
    expect(svg).toHaveAttribute("preserveAspectRatio", "xMidYMid meet");
    expect(progress).toHaveAttribute("cx", "60");
    expect(progress).toHaveAttribute("cy", "60");
    expect(progress).toHaveAttribute("r", "50");
    expect(progress).toHaveAttribute("stroke-dasharray", "65 100");
  });

  it.each([
    [-12, "0"],
    [48.6, "49"],
    [125, "100"],
  ])("clamps score %s to %s", (value, expected) => {
    render(<ReadinessRing value={value} label="Readiness" />);
    expect(screen.getByLabelText(new RegExp(`Readiness, ${expected}/100`))).toHaveAttribute(
      "data-score",
      expected,
    );
  });

  it.each([Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY])(
    "shows a dash, never a fake 0, for the missing value %s",
    (value) => {
      const { container } = render(<ReadinessRing value={value} label="Readiness" />);
      expect(container.querySelector(".score-gauge__value")?.textContent).toBe("—");
      expect(container.querySelector("[data-score]")).toBeNull();
      expect(screen.getByLabelText("Readiness")).toBeInTheDocument();
    },
  );

  it("hides the rounded stroke cap dot when score is 0", () => {
    const { container } = render(<ReadinessRing value={0} label="Energy" tone="energy" />);
    const progress = container.querySelector(".score-gauge__progress");
    expect(progress).toHaveAttribute("stroke-dasharray", "0 100");
    expect(progress).toHaveAttribute("stroke-opacity", "0");
    expect(progress).toHaveAttribute("stroke-linecap", "butt");
  });

  it("shows the localised out-of label when supplied", () => {
    const { container } = render(<ReadinessRing value={74} label="Восстановление" outOfLabel="из 100" />);
    expect(container.querySelector(".score-gauge__value small")).toHaveTextContent("из 100");
    expect(screen.getByLabelText("Восстановление, 74 из 100")).toBeInTheDocument();
  });
});
