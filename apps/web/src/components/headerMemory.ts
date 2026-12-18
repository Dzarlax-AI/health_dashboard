/**
 * What the header last showed in this tab. Every navigation reloads the
 * document, so without it the admin link and the unread badge would appear
 * only after each page's own requests.
 */
export interface HeaderMemory {
  isAdmin: boolean;
  unread: number;
}

const storageKey = "health-header";

export function readHeaderMemory(): HeaderMemory {
  try {
    const stored: unknown = JSON.parse(window.sessionStorage.getItem(storageKey) ?? "{}");
    const { isAdmin, unread } = (stored ?? {}) as Partial<HeaderMemory>;
    return {
      isAdmin: isAdmin === true,
      unread: typeof unread === "number" && unread > 0 ? unread : 0,
    };
  } catch {
    return { isAdmin: false, unread: 0 };
  }
}

export function rememberHeader(next: HeaderMemory): void {
  try {
    window.sessionStorage.setItem(storageKey, JSON.stringify(next));
  } catch {
    // Without storage the header fills in after the page's requests.
  }
}

export function forgetHeader(): void {
  try {
    window.sessionStorage.removeItem(storageKey);
  } catch {
    // Nothing was stored.
  }
}

const adminEvent = "health-header-admin";

/** Called whenever a session was read, so the header need not wait for the page's data. */
export function announceAdmin(isAdmin: boolean): void {
  rememberHeader({ ...readHeaderMemory(), isAdmin });
  window.dispatchEvent(new CustomEvent(adminEvent, { detail: isAdmin }));
}

export function onAdminAnnounced(listener: (isAdmin: boolean) => void): () => void {
  const handle = (event: Event) => listener((event as CustomEvent<boolean>).detail);
  window.addEventListener(adminEvent, handle);
  return () => window.removeEventListener(adminEvent, handle);
}
