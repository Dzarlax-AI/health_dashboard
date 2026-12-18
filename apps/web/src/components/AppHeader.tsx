import { LogOut } from "lucide-react";
import { useEffect, useState } from "react";

import { getPendingInboxPrompts } from "../api/client";
import { supportedLocales, translate, type Locale } from "../i18n";
import { forgetHeader, onAdminAnnounced, readHeaderMemory, rememberHeader } from "./headerMemory";
import { ThemeSwitcher } from "./ThemeSwitcher";

interface AppHeaderProps {
  locale: Locale;
  /** Undefined while the page does not know it: the last known value stays. */
  isAdmin?: boolean;
  /**
   * The page's own unread count; null while the page is still loading it.
   * Undefined: the page has none, and the header reads it itself.
   */
  inboxUnreadCount?: number | null;
}

function localizedHref(path: string, locale: Locale): string {
  const separator = path.includes("?") ? "&" : "?";
  return `${path}${separator}lang=${locale}`;
}

/** The one header of every screen: same items, same order, same height. */
export function AppHeader({ locale, isAdmin, inboxUnreadCount }: AppHeaderProps) {
  const [memory] = useState(readHeaderMemory);
  const [loadedUnread, setLoadedUnread] = useState<number>();
  const [sessionAdmin, setSessionAdmin] = useState(memory.isAdmin);
  const admin = isAdmin ?? sessionAdmin;
  const unread = inboxUnreadCount ?? loadedUnread ?? memory.unread;
  const readsUnread = inboxUnreadCount === undefined;

  useEffect(() => onAdminAnnounced(setSessionAdmin), []);

  useEffect(() => {
    if (!readsUnread) return;
    const controller = new AbortController();
    getPendingInboxPrompts(locale, controller.signal)
      .then((res) => {
        // Absent when the server could not count: keep the last known number.
        if (!controller.signal.aborted) setLoadedUnread(res.unread_count ?? undefined);
      })
      .catch(() => undefined);
    return () => controller.abort();
  }, [locale, readsUnread]);

  useEffect(() => rememberHeader({ isAdmin: admin, unread }), [admin, unread]);

  const params = new URLSearchParams(window.location.search);
  const currentPath = window.location.pathname;
  const unreadLabel = unread > 99 ? "99+" : String(unread);

  return (
    <header className="app-header">
      <a className="app-header__brand" href={localizedHref("/", locale)}>
        {translate(locale, "appTitle")}
      </a>
      <nav className="app-header__links" aria-label={translate(locale, "primaryNav")}>
        <a
          href={localizedHref("/inbox", locale)}
          className="app-header__inbox-link"
          aria-current={
            currentPath === "/inbox" || currentPath.startsWith("/inbox/")
              ? "page"
              : undefined
          }
        >
          <span>{translate(locale, "inbox")}</span>
          {unread > 0 ? (
            <span
              className="nav-unread-badge"
              aria-label={`${unread} ${translate(locale, "inboxUnread")}`}
            >
              {unreadLabel}
            </span>
          ) : null}
        </a>
        <a
          href={localizedHref("/metrics", locale)}
          aria-current={
            currentPath === "/metrics" || currentPath.startsWith("/metrics/")
              ? "page"
              : undefined
          }
        >
          {translate(locale, "metrics")}
        </a>
        <a
          href={localizedHref("/trends?days=30", locale)}
          aria-current={currentPath === "/trends" ? "page" : undefined}
        >
          {translate(locale, "navTrends")}
        </a>
        <a
          href={localizedHref("/settings", locale)}
          aria-current={currentPath === "/settings" ? "page" : undefined}
        >
          {translate(locale, "settings")}
        </a>
        {admin ? (
          <a
            href={localizedHref("/admin", locale)}
            aria-current={currentPath === "/admin" ? "page" : undefined}
          >
            {translate(locale, "admin")}
          </a>
        ) : null}
      </nav>
      <ThemeSwitcher locale={locale} />
      <nav className="locale-switcher" aria-label={translate(locale, "languageNav")}>
        {supportedLocales.map((candidate) => {
          const candidateParams = new URLSearchParams(params);
          candidateParams.set("lang", candidate);
          return (
            <a
              key={candidate}
              href={`${currentPath}?${candidateParams.toString()}`}
              aria-current={candidate === locale ? "page" : undefined}
            >
              {candidate.toUpperCase()}
            </a>
          );
        })}
      </nav>
      <form method="post" action="/logout" className="logout-form" onSubmit={forgetHeader}>
        <button type="submit" title={translate(locale, "logout")}>
          <LogOut aria-hidden="true" size={16} strokeWidth={1.9} />
          <span>{translate(locale, "logout")}</span>
        </button>
      </form>
    </header>
  );
}
