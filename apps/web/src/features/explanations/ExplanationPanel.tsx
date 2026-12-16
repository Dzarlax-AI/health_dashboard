import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { getExplanation, type ExplanationView } from "../../api/client";
import { translate, type Locale } from "../../i18n";
import { ExplanationBlocks } from "./ExplanationBlocks";

interface ExplanationPanelProps {
  locale: Locale;
  /** The explanation_key announced by the API. Nothing is rendered without it. */
  explanationKey?: string;
  /** Names what is explained (e.g. "Energy") so several panels on one page stay distinguishable. */
  subject?: string;
  date?: string;
  load?: typeof getExplanation;
  /** Renders only a small "?" toggle that opens the explanation in a modal dialog instead of the inline text link. */
  compact?: boolean;
  preview?: (openLinked: (key: string) => void) => ReactNode;
}

type LoadState =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "error" }
  | { status: "ready"; view: ExplanationView };

/**
 * Collapsed "Why?" disclosure. The explanation is fetched from the canonical
 * /api/explanations/{key} operation on first expand and drawn by the generic
 * block renderer; this component knows nothing about any particular metric.
 */
export function ExplanationPanel({ locale, explanationKey, subject, date, load = getExplanation, compact = false, preview }: ExplanationPanelProps) {
  const [open, setOpen] = useState(false);
  // Linked rows replace the shown explanation; `trail` holds the ones to go back to.
  // Navigation made for another root key is stale and ignored.
  const [nav, setNav] = useState<{ root?: string; trail: string[]; linked?: string }>({ trail: [] });
  const current = nav.root === explanationKey ? nav : { trail: [] as string[], linked: undefined };
  const { trail } = current;
  const headlineRef = useRef<HTMLParagraphElement>(null);
  const focusHeadline = useRef(false);
  const activeKey = current.linked ?? explanationKey;
  const [state, setState] = useState<LoadState>({ status: "idle" });
  const panelId = useId();
  const dialogRef = useRef<HTMLDialogElement>(null);

  const requestKey = `${activeKey ?? ""}|${locale}|${date ?? ""}`;
  const fetchedKey = useRef<string | null>(null);

  useEffect(() => {
    if (!open || !activeKey || fetchedKey.current === requestKey) return;
    const controller = new AbortController();
    let finished = false;
    fetchedKey.current = requestKey;
    setState({ status: "loading" });
    load(activeKey, locale, controller.signal, date)
      .then((view) => {
        finished = true;
        setState({ status: "ready", view });
      })
      .catch(() => {
        if (controller.signal.aborted) return;
        fetchedKey.current = null; // allow a retry on the next expand
        setState({ status: "error" });
      });
    return () => {
      if (finished) return;
      controller.abort();
      if (fetchedKey.current === requestKey) fetchedKey.current = null;
    };
  }, [open, activeKey, locale, date, load, requestKey]);

  useEffect(() => {
    if (state.status === "ready" && focusHeadline.current) {
      focusHeadline.current = false;
      headlineRef.current?.focus();
    }
  }, [state]);

  // Compact mode shows the explanation in a native modal: focus trap, Esc and the backdrop come from the browser.
  useEffect(() => {
    const dialog = dialogRef.current;
    if (!compact || !open || !dialog || dialog.open) return;
    if (typeof dialog.showModal === "function") dialog.showModal();
    else dialog.setAttribute("open", "");
  }, [compact, open]);

  if (!explanationKey) return null;

  const openLinked = (key: string) => {
    if (!activeKey) return;
    focusHeadline.current = true;
    setNav({ root: explanationKey, trail: [...trail, activeKey], linked: key });
  };
  const goBack = () => {
    const previous = trail[trail.length - 1];
    if (previous === undefined) return;
    focusHeadline.current = true;
    setNav({ root: explanationKey, trail: trail.slice(0, -1), linked: trail.length > 1 ? previous : undefined });
  };

  const closeDialog = () => {
    const dialog = dialogRef.current;
    if (dialog && typeof dialog.close === "function") dialog.close();
    else setOpen(false);
  };

  const body = (
    <>
      {trail.length ? (
        <button type="button" className="explanation__back" onClick={goBack}>
          <span aria-hidden="true">←</span> {translate(locale, "whyBack")}
        </button>
      ) : null}
      {state.status === "ready" ? (
        <>
          <p className="explanation__headline" ref={headlineRef} tabIndex={-1}>
            {state.view.title}
          </p>
          <ExplanationBlocks view={state.view} locale={locale} onOpenExplanation={openLinked} />
        </>
      ) : state.status === "error" ? (
        <p className="explanation__muted">{translate(locale, "whyError")}</p>
      ) : (
        <p className="explanation__muted">{translate(locale, "whyLoading")}</p>
      )}
    </>
  );

  return (
    <section
      className={compact ? "explanation explanation--compact" : "explanation"}
      aria-label={subject ? `${translate(locale, "whyTitle")}: ${subject}` : translate(locale, "whyTitle")}
    >
      <button
        type="button"
        className={compact ? "explanation__toggle explanation__toggle--compact" : "explanation__toggle"}
        aria-label={compact ? translate(locale, "whyTitle") : undefined}
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => { if (preview) setNav({ trail: [] }); setOpen((value) => !value); }}
      >
        {compact ? (
          <span aria-hidden="true">?</span>
        ) : (
          <>
            <span>{translate(locale, "whyTitle")}</span>
            <span aria-hidden="true" className="explanation__chevron">
              {open ? "▴" : "▾"}
            </span>
          </>
        )}
      </button>
      {preview?.(key => {
        setNav({ root: explanationKey, trail: [explanationKey], linked: key });
        setOpen(true);
      })}
      {open && compact ? (
        <dialog
          ref={dialogRef}
          id={panelId}
          className="explanation__dialog"
          aria-label={subject ? `${translate(locale, "whyTitle")}: ${subject}` : translate(locale, "whyTitle")}
          onClose={() => setOpen(false)}
          onClick={(event) => {
            // A click on the backdrop lands on the dialog element itself.
            if (event.target === event.currentTarget) closeDialog();
          }}
        >
          <div className="explanation__body">
            <button
              type="button"
              className="explanation__close"
              aria-label={translate(locale, "whyClose")}
              onClick={closeDialog}
            >
              <span aria-hidden="true">×</span>
            </button>
            {body}
          </div>
        </dialog>
      ) : open ? (
        <div id={panelId} className="explanation__body">
          {body}
        </div>
      ) : null}
    </section>
  );
}
