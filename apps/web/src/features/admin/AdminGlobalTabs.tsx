import { useState, type FormEvent } from "react";

import {
  createUser,
  getUserAPIKey,
  type AdminUser,
} from "../../api/operations";
import type { Locale } from "../../i18n";
import { tp } from "../../i18n/pages";

export function AdminUsersPanel({
  locale,
  users,
  onReloadUsers,
}: {
  locale: Locale;
  users: AdminUser[];
  onReloadUsers: () => Promise<void>;
}) {
  const [revealedKeys, setRevealedKeys] = useState<Record<string, string>>({});
  const [username, setUsername] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [isAdmin, setIsAdmin] = useState(false);
  const [creating, setCreating] = useState(false);
  const [notice, setNotice] = useState<{ tone: "good" | "danger"; text: string } | null>(null);

  const toggleReveal = async (targetUser: string) => {
    if (revealedKeys[targetUser]) {
      setRevealedKeys((prev) => {
        const next = { ...prev };
        delete next[targetUser];
        return next;
      });
      return;
    }
    try {
      const res = await getUserAPIKey(targetUser);
      setRevealedKeys((prev) => ({ ...prev, [targetUser]: res.api_key }));
    } catch (error: unknown) {
      setNotice({
        tone: "danger",
        text: error instanceof Error ? error.message : tp(locale, "errorGeneric"),
      });
    }
  };

  const handleCreateUser = async (event: FormEvent) => {
    event.preventDefault();
    if (!username.trim()) {
      setNotice({ tone: "danger", text: tp(locale, "adminUsersRequired") });
      return;
    }
    setCreating(true);
    setNotice(null);
    try {
      const res = await createUser({
        username: username.trim(),
        email: email.trim() || undefined,
        password: password || undefined,
        IsAdmin: isAdmin,
      });
      const createdKey = res.user.APIKey || res.user.api_key;
      setNotice({
        tone: "good",
        text: createdKey
          ? `${tp(locale, "adminUsersCreated")} API key: ${createdKey}`
          : tp(locale, "adminUsersCreated"),
      });
      setUsername("");
      setEmail("");
      setPassword("");
      setIsAdmin(false);
      await onReloadUsers();
    } catch (error: unknown) {
      setNotice({
        tone: "danger",
        text: error instanceof Error ? error.message : tp(locale, "errorGeneric"),
      });
    } finally {
      setCreating(false);
    }
  };

  return (
    <section className="panel" aria-labelledby="admin-users-heading">
      <div className="panel__header">
        <h2 className="panel__title" id="admin-users-heading">
          {tp(locale, "adminUsersTitle")}
        </h2>
        <button
          type="button"
          className="btn btn--small"
          onClick={() => void onReloadUsers()}
        >
          {tp(locale, "refresh")}
        </button>
      </div>

      {users.length === 0 ? (
        <p className="subpage__muted">{tp(locale, "adminUsersEmpty")}</p>
      ) : (
        <div className="table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <th>{tp(locale, "adminUsersColUsername")}</th>
                <th>{tp(locale, "adminUsersColEmail")}</th>
                <th>{tp(locale, "adminUsersColSchema")}</th>
                <th>{tp(locale, "adminUsersColApiKey")}</th>
                <th>{tp(locale, "adminUsersColRole")}</th>
              </tr>
            </thead>
            <tbody>
              {users.map((user) => (
                <tr key={user.username}>
                  <td>{user.username}</td>
                  <td>{user.email || "—"}</td>
                  <td>
                    <code>{user.schema_name}</code>
                  </td>
                  <td>
                    <div className="btn-row">
                      <code>
                        {revealedKeys[user.username] || user.api_key_masked || "—"}
                      </code>
                      <button
                        type="button"
                        className="btn btn--small"
                        onClick={() => void toggleReveal(user.username)}
                      >
                        {revealedKeys[user.username]
                          ? tp(locale, "adminUsersHide")
                          : tp(locale, "adminUsersReveal")}
                      </button>
                    </div>
                  </td>
                  <td>
                    <span className={user.is_admin ? "pill pill--good" : "pill"}>
                      {user.is_admin
                        ? tp(locale, "adminUsersRoleAdmin")
                        : tp(locale, "adminUsersRoleUser")}
                    </span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <hr style={{ border: 0, borderTop: "1px solid var(--border)" }} />

      <form className="field-grid" onSubmit={handleCreateUser}>
        <strong>{tp(locale, "adminUsersAddTitle")}</strong>
        <div className="field-grid field-grid--two">
          <div className="field">
            <label className="field__label" htmlFor="new-username">
              {tp(locale, "adminUsersUsername")}
            </label>
            <input
              id="new-username"
              className="field__input"
              autoComplete="off"
              placeholder="alice"
              value={username}
              onChange={(event) => setUsername(event.target.value)}
            />
          </div>
          <div className="field">
            <label className="field__label" htmlFor="new-email">
              {tp(locale, "adminUsersEmail")}
            </label>
            <input
              id="new-email"
              type="email"
              className="field__input"
              autoComplete="off"
              placeholder="alice@example.com"
              value={email}
              onChange={(event) => setEmail(event.target.value)}
            />
          </div>
        </div>
        <div className="field-grid field-grid--two">
          <div className="field">
            <label className="field__label" htmlFor="new-password">
              {tp(locale, "adminUsersPassword")}
            </label>
            <input
              id="new-password"
              type="password"
              className="field__input"
              autoComplete="new-password"
              value={password}
              onChange={(event) => setPassword(event.target.value)}
            />
          </div>
          <div className="field" style={{ justifyContent: "flex-end" }}>
            <label className="field__checkbox">
              <input
                type="checkbox"
                checked={isAdmin}
                onChange={(event) => setIsAdmin(event.target.checked)}
              />
              {tp(locale, "adminUsersIsAdmin")}
            </label>
          </div>
        </div>
        <div className="btn-row">
          <button
            type="submit"
            className="btn btn--primary btn--small"
            disabled={creating}
          >
            {creating ? tp(locale, "saving") : tp(locale, "adminUsersAddBtn")}
          </button>
        </div>
        {notice ? (
          <div className={`notice notice--${notice.tone}`}>{notice.text}</div>
        ) : null}
      </form>
    </section>
  );
}
