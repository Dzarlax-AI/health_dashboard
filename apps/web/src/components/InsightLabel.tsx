import { CircleAlert } from "lucide-react";
import { useId, useState } from "react";
import { translate, type Locale } from "../i18n";

export function InsightLabel({locale, partial}: {locale: Locale; partial?: boolean}) {
  const id = useId();
  const [open, setOpen] = useState(false);
  return (
    <span className="insight-heading">
      <span className="insight-pair__label">{translate(locale, "aiInsight")}</span>
      {partial && <>
        <button type="button" className="insight-evidence"
          aria-label={translate(locale, "partialInsight")} aria-expanded={open}
          aria-controls={id} aria-describedby={open ? id : undefined}
          onClick={() => setOpen(value => !value)}
          onBlur={() => setOpen(false)}
          onKeyDown={event => { if (event.key === "Escape") setOpen(false); }}>
          <CircleAlert size={18} aria-hidden="true" />
        </button>
        <span id={id} className="insight-explanation" hidden={!open}>
          {translate(locale, "partialExplanation")}
        </span>
      </>}
    </span>
  );
}
