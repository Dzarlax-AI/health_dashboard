import { useEffect, useId, useRef, useState } from "react";

import { getExplanation, type ExplanationView } from "../../api/client";
import { translate, type Locale } from "../../i18n";
import { ExplanationBlocks } from "./ExplanationBlocks";

interface ExplanationPanelProps {
  locale: Locale;
  /** The explanation_key announced by the API. Nothing is rendered without it. */
  explanationKey?: string;
  date?: string;
  load?: typeof getExplanation;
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
export function ExplanationPanel({ locale, explanationKey, date, load = getExplanation }: ExplanationPanelProps) {
  const [open, setOpen] = useState(false);
  const [state, setState] = useState<LoadState>({ status: "idle" });
  const panelId = useId();

  const requestKey = `${explanationKey ?? ""}|${locale}|${date ?? ""}`;
  const fetchedKey = useRef<string | null>(null);

  useEffect(() => {
    if (!open || !explanationKey || fetchedKey.current === requestKey) return;
    const controller = new AbortController();
    let finished = false;
    fetchedKey.current = requestKey;
    setState({ status: "loading" });
    load(explanationKey, locale, controller.signal, date)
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
  }, [open, explanationKey, locale, date, load, requestKey]);

  if (!explanationKey) return null;

  return (
    <section className="explanation" aria-label={translate(locale, "whyTitle")}>
      <button
        type="button"
        className="explanation__toggle"
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((value) => !value)}
      >
        <span>{translate(locale, "whyTitle")}</span>
        <span aria-hidden="true" className="explanation__chevron">
          {open ? "▴" : "▾"}
        </span>
      </button>
      {open ? (
        <div id={panelId} className="explanation__body">
          {state.status === "ready" ? (
            <>
              <p className="explanation__headline">{state.view.title}</p>
              <ExplanationBlocks view={state.view} locale={locale} />
            </>
          ) : state.status === "error" ? (
            <p className="explanation__muted">{translate(locale, "whyError")}</p>
          ) : (
            <p className="explanation__muted">{translate(locale, "whyLoading")}</p>
          )}
        </div>
      ) : null}
    </section>
  );
}
