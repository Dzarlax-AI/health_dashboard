import { fireEvent, render, screen } from "@testing-library/react";

import { supportedLocales, translate } from "../../i18n";
import { ReadinessWhy, type ReadinessExplanation } from "./ReadinessWhy";
import g1 from "./testdata/readiness_explanation_g1.json";
import g2 from "./testdata/readiness_explanation_g2.json";
import g3 from "./testdata/readiness_explanation_g3.json";

const as = (value: unknown) => value as ReadinessExplanation;

function open() {
  fireEvent.click(screen.getByRole("button", { name: /Why this score/ }));
}

describe("ReadinessWhy", () => {
  it("renders nothing when the explanation is absent", () => {
    const { container } = render(<ReadinessWhy locale="en" />);
    expect(container).toBeEmptyDOMElement();
  });

  it("is collapsed by default and expands locally", () => {
    render(<ReadinessWhy locale="en" explanation={as(g1)} />);
    const toggle = screen.getByRole("button", { name: /Why this score/ });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText(/Base 70/)).not.toBeInTheDocument();
    open();
    expect(toggle).toHaveAttribute("aria-expanded", "true");
  });

  it("explains G1: components, cap 56 to 46, no previous day", () => {
    render(<ReadinessWhy locale="en" explanation={as(g1)} />);
    open();
    expect(screen.getByText(/Base 70: HRV \+6\.4, Sleep -20\.3; cap: low sleep quality \(56 → 46\)\. Result: 46/)).toBeInTheDocument();
    const components = screen.getByRole("list", { name: "Components" });
    expect(components).toHaveTextContent("+6.4");
    expect(components).toHaveTextContent("-20.3");
    expect(components).toHaveTextContent("Resting heart rate");
    expect(components).toHaveTextContent("not enough history");
    expect(screen.getByRole("list", { name: "Limits" })).toHaveTextContent("56 → 46");
    expect(screen.getByText("Yesterday’s score is not available for comparison.")).toBeInTheDocument();
    expect(screen.getByText(/Vs your usual, 30 days: 70 → 46/)).toBeInTheDocument();
    expect(screen.getByText("-18.6")).toBeInTheDocument();
    expect(screen.getByText(/rounding and other/)).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/sleep_quality_low|rounding_and_nonlinearity/);
  });

  it("explains the neutral case in G2", () => {
    render(<ReadinessWhy locale="en" explanation={as(g2)} />);
    open();
    expect(screen.getByText(/Not enough data to calculate the components/)).toBeInTheDocument();
    expect(screen.getByRole("list", { name: "Limits" })).toHaveTextContent("70 → 65");
    expect(screen.queryByRole("list", { name: "Components" })).not.toBeInTheDocument();
  });

  it("shows only caps that lower the score and formats numbers per locale", () => {
    render(<ReadinessWhy locale="ru" explanation={as(g3)} />);
    fireEvent.click(screen.getByRole("button", { name: /Почему такая оценка/ }));
    const caps = screen.getByRole("list", { name: "Ограничения" });
    expect(caps.querySelectorAll("li")).toHaveLength(2);
    expect(caps).toHaveTextContent("высокое подозрение на болезнь");
    expect(screen.getByRole("list", { name: "Компоненты" })).toHaveTextContent("+6,4");
    expect(screen.getByRole("list", { name: "Компоненты" })).toHaveTextContent(/[-−]20,3/);
  });

  it("maps unknown reason codes to generic text", () => {
    const custom = structuredClone(as(g1));
    custom.steps.caps = [{ stage: "evidence", reason: "brand_new_code", before: 60, after: 50 }];
    render(<ReadinessWhy locale="en" explanation={custom} />);
    open();
    expect(document.body.textContent).not.toContain("brand_new_code");
    expect(screen.getByRole("list", { name: "Limits" })).toHaveTextContent("limit");
  });

  it("has ru/en/sr strings for every mapped code", () => {
    const codes = [
      "whyComp_hrv", "whyComp_rhr", "whyComp_sleep",
      "whyCap_sleep_quality_low", "whyCap_illness_suspicion_high", "whyCap_illness_suspicion_moderate",
      "whyCap_stress_headline", "whyCap_sleep_debt_headline", "whyCap_missing_same_day_evidence",
      "whyCap_hrv_provisional", "whyCap_hrv_sparse",
      "whyReason_missing_same_day_evidence", "whyReason_insufficient_observations",
      "whyLimit_previous_day_unavailable", "whyLimit_baseline_unavailable",
    ] as const;
    for (const locale of supportedLocales) {
      for (const code of codes) expect(translate(locale, code)).not.toBe("");
    }
  });
});
