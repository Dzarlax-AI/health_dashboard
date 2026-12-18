import { act, fireEvent, render, screen } from "@testing-library/react";

import { getPendingInboxPrompts } from "../api/client";
import { AppHeader } from "./AppHeader";
import { announceAdmin } from "./headerMemory";

vi.mock("../api/client", () => ({ getPendingInboxPrompts: vi.fn() }));

describe("AppHeader", () => {
  beforeEach(() => {
    vi.mocked(getPendingInboxPrompts).mockReset().mockResolvedValue({ prompts: [], unread_count: 0 });
  });

  afterEach(() => {
    window.sessionStorage.clear();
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

  it("reads the unread count itself on a page without one", async () => {
    vi.mocked(getPendingInboxPrompts).mockResolvedValue({ prompts: [], unread_count: 3 });
    render(<AppHeader locale="en" />);
    expect(await screen.findByLabelText("3 unread")).toBeInTheDocument();
  });

  it("keeps the last known admin link and unread count while the next page loads", () => {
    const { unmount } = render(<AppHeader locale="en" isAdmin inboxUnreadCount={4} />);
    unmount();
    const next = render(<AppHeader locale="en" inboxUnreadCount={null} />);

    expect(screen.getByRole("link", { name: "Admin" })).toBeInTheDocument();
    expect(screen.getByLabelText("4 unread")).toBeInTheDocument();
    expect(getPendingInboxPrompts).not.toHaveBeenCalled();

    next.rerender(<AppHeader locale="en" isAdmin={false} inboxUnreadCount={0} />);
    expect(screen.queryByRole("link", { name: "Admin" })).not.toBeInTheDocument();
    expect(screen.queryByLabelText("4 unread")).not.toBeInTheDocument();
  });

  it("keeps the last known unread count when the server could not count", async () => {
    render(<AppHeader locale="en" inboxUnreadCount={4} />).unmount();
    vi.mocked(getPendingInboxPrompts).mockResolvedValue({ prompts: [] });
    render(<AppHeader locale="en" />);
    await act(async () => {});
    expect(getPendingInboxPrompts).toHaveBeenCalled();
    expect(screen.getByLabelText("4 unread")).toBeInTheDocument();
  });

  it("shows the admin link once any request has read the session", () => {
    render(<AppHeader locale="en" inboxUnreadCount={null} />);
    expect(screen.queryByRole("link", { name: "Admin" })).not.toBeInTheDocument();
    act(() => announceAdmin(true));
    expect(screen.getByRole("link", { name: "Admin" })).toBeInTheDocument();
  });

  it("forgets the account on log out", () => {
    const { unmount } = render(<AppHeader locale="en" isAdmin inboxUnreadCount={4} />);
    const form = screen.getByRole("button", { name: "Log out" }).closest("form")!;
    form.addEventListener("submit", (event) => event.preventDefault());
    fireEvent.submit(form);
    unmount();

    render(<AppHeader locale="en" inboxUnreadCount={null} />);
    expect(screen.queryByRole("link", { name: "Admin" })).not.toBeInTheDocument();
  });
});
