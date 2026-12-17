import { render, screen } from "@testing-library/react";

import { AppHeader } from "./AppHeader";

describe("AppHeader", () => {
  afterEach(() => {
    window.history.replaceState({}, "", "/");
  });

  it("logs out with the server-required POST request", () => {
    render(<AppHeader locale="en" />);

    const button = screen.getByRole("button", { name: "Log out" });
    expect(button.closest("form")).toHaveAttribute("method", "post");
    expect(button.closest("form")).toHaveAttribute("action", "/logout");
  });

  it("preserves query parameters independently for each locale link", () => {
    window.history.replaceState({}, "", "/?fixture=partial&lang=en");
    render(<AppHeader locale="en" />);

    expect(screen.getByRole("link", { name: "RU" })).toHaveAttribute(
      "href",
      "/?fixture=partial&lang=ru",
    );
    expect(screen.getByRole("link", { name: "SR" })).toHaveAttribute(
      "href",
      "/?fixture=partial&lang=sr",
    );
  });

  it("marks the active primary nav route with aria-current", () => {
    window.history.replaceState({}, "", "/metrics/step_count?lang=en");
    render(<AppHeader locale="en" isAdmin />);

    expect(screen.getByRole("link", { name: "Metrics" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    expect(screen.getByRole("link", { name: "Settings" })).not.toHaveAttribute(
      "aria-current",
    );
    expect(screen.getByRole("link", { name: "Admin" })).not.toHaveAttribute(
      "aria-current",
    );
    expect(screen.getByRole("link", { name: "Trends" })).not.toHaveAttribute(
      "aria-current",
    );
  });

  it("links the trends overview and marks it current on /trends", () => {
    window.history.replaceState({}, "", "/trends?days=90&lang=ru");
    render(<AppHeader locale="ru" />);

    const link = screen.getByRole("link", { name: "Тренды" });
    expect(link).toHaveAttribute("href", "/trends?days=30&lang=ru");
    expect(link).toHaveAttribute("aria-current", "page");
  });
});
