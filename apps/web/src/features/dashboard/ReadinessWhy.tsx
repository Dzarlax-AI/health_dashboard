import { useId, useState } from "react";

import type { HealthBriefingResponse } from "../../api/client";
import { hasMessage, translate, type Locale } from "../../i18n";

export type ReadinessExplanation = NonNullable<HealthBriefingResponse["readiness_explanation"]>;

interface ReadinessWhyProps {
  locale: Locale;
  explanation?: ReadinessExplanation;
}

type Mover = NonNullable<ReadinessExplanation["movers_vs_baseline"]>[number];

const COMPONENT_ORDER = ["hrv", "rhr", "sleep"];
// Bar full-scale in score points; larger contributions saturate at the edge.
const BAR_SCALE_POINTS = 25;
const RESIDUAL_MIN_POINTS = 0.5;
const TOP_MOVERS = 3;

function intlLocale(locale: Locale): string {
  return locale === "sr" ? "sr-Latn" : locale;
}

function fill(template: string, values: Record<string, string>): string {
  return template.replace(/\{(\w+)\}/g, (_, name: string) => values[name] ?? "");
}

function lookup(locale: Locale, prefix: string, code: string | undefined, generic: string): string {
  const key = `${prefix}_${code ?? ""}`;
  return hasMessage(locale, key) ? translate(locale, key) : translate(locale, generic as never);
}

function componentLabel(locale: Locale, key: string): string {
  return lookup(locale, "whyComp", key, "whyCompGeneric");
}

function capLabel(locale: Locale, reason: string): string {
  return lookup(locale, "whyCap", reason, "whyCapGeneric");
}

function moverLabel(locale: Locale, mover: Mover): string {
  if (mover.kind === "component") return componentLabel(locale, mover.key);
  if (mover.kind === "cap") return capLabel(locale, mover.key);
  return translate(locale, "whyRounding");
}

export function ReadinessWhy({ locale, explanation }: ReadinessWhyProps) {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  if (!explanation) return null;

  const tag = intlLocale(locale);
  const signed = new Intl.NumberFormat(tag, {
    minimumFractionDigits: 1,
    maximumFractionDigits: 1,
    signDisplay: "exceptZero",
  });
  const whole = new Intl.NumberFormat(tag, { maximumFractionDigits: 0 });

  const neutral = explanation.status === "neutral_no_components";
  const components = explanation.components ?? [];
  const limitations = explanation.limitations ?? [];
  const caps = (explanation.steps.caps ?? []).filter((cap) => cap.after < cap.before);
  const capText = (cap: (typeof caps)[number]) =>
    `${capLabel(locale, cap.reason)} (${whole.format(cap.before)} → ${whole.format(cap.after)})`;

  const missing = limitations.filter((item) => item.code === "component_unavailable");
  const keys = [
    ...COMPONENT_ORDER,
    ...components.map((c) => c.key).filter((key) => !COMPONENT_ORDER.includes(key)),
  ].filter(
    (key) => components.some((c) => c.key === key) || missing.some((m) => m.component === key),
  );

  const headline = [
    fill(translate(locale, "whyBase"), { n: whole.format(explanation.steps.intercept) }),
    components.length
      ? `: ${[...components]
          .sort((a, b) => COMPONENT_ORDER.indexOf(a.key) - COMPONENT_ORDER.indexOf(b.key))
          .map((c) => `${componentLabel(locale, c.key)} ${signed.format(c.points)}`)
          .join(", ")}`
      : "",
    caps.length ? `; ${translate(locale, "whyCapLead")}: ${caps.map(capText).join(", ")}` : "",
    `. ${translate(locale, "whyResult")}: ${whole.format(explanation.displayed)}`,
  ].join("");

  const moverRows = (movers: ReadinessExplanation["movers_vs_baseline"]) => {
    const list = movers ?? [];
    const top = list
      .filter((m) => m.kind !== "residual")
      .sort((a, b) => Math.abs(b.delta_points) - Math.abs(a.delta_points))
      .slice(0, TOP_MOVERS);
    const residual = list.find(
      (m) => m.kind === "residual" && Math.abs(m.delta_points) >= RESIDUAL_MIN_POINTS,
    );
    return residual ? [...top, residual] : top;
  };

  const renderMovers = (movers: ReadinessExplanation["movers_vs_baseline"]) => {
    const rows = moverRows(movers);
    if (!rows.length) {
      return <p className="readiness-why__muted">{translate(locale, "whyNoChange")}</p>;
    }
    return (
      <ul className="readiness-why__list">
        {rows.map((mover) => {
          const note =
            mover.note === "absent_today"
              ? translate(locale, "whyMoverAbsentToday")
              : mover.note === "absent_before"
                ? translate(locale, "whyMoverAbsentBefore")
                : "";
          return (
            <li key={`${mover.kind}:${mover.key}`}>
              <span>
                {moverLabel(locale, mover)}
                {note ? <span className="readiness-why__muted"> ({note})</span> : null}
              </span>
              <strong>{signed.format(mover.delta_points)}</strong>
            </li>
          );
        })}
      </ul>
    );
  };

  const previous = explanation.previous_day;
  const baseline = explanation.baseline;
  const limitText = (code: "previous_day_unavailable" | "baseline_unavailable") =>
    limitations.some((item) => item.code === code) ? translate(locale, `whyLimit_${code}`) : "";
  const prevMissing = limitText("previous_day_unavailable");
  const baseMissing = limitText("baseline_unavailable");

  return (
    <section className="readiness-why" aria-label={translate(locale, "whyTitle")}>
      <button
        type="button"
        className="readiness-why__toggle"
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((value) => !value)}
      >
        <span>{translate(locale, "whyTitle")}</span>
        <span aria-hidden="true" className="readiness-why__chevron">
          {open ? "▴" : "▾"}
        </span>
      </button>
      {open ? (
        <div id={panelId} className="readiness-why__body">
          {neutral ? (
            <p className="readiness-why__headline">
              {fill(translate(locale, "whyNeutral"), {
                caps: caps.length ? translate(locale, "whyNeutralCaps") : "",
              })}
            </p>
          ) : (
            <p className="readiness-why__headline">{headline}</p>
          )}

          {!neutral && keys.length ? (
            <ul className="readiness-why__list" aria-label={translate(locale, "whyComponents")}>
              {keys.map((key) => {
                const component = components.find((c) => c.key === key);
                if (!component) {
                  const reason = missing.find((m) => m.component === key)?.reason;
                  return (
                    <li key={key} className="readiness-why__row readiness-why__row--muted">
                      <span>{componentLabel(locale, key)}</span>
                      <span className="readiness-why__muted">
                        {lookup(locale, "whyReason", reason, "whyReasonGeneric")}
                      </span>
                    </li>
                  );
                }
                const share = Math.min(Math.abs(component.points) / BAR_SCALE_POINTS, 1) * 50;
                const negative = component.points < 0;
                return (
                  <li key={key} className="readiness-why__row">
                    <span>{componentLabel(locale, key)}</span>
                    <span className="readiness-why__bar" aria-hidden="true">
                      <span
                        className={`readiness-why__fill${negative ? " readiness-why__fill--neg" : ""}`}
                        style={negative ? { right: "50%", width: `${share}%` } : { left: "50%", width: `${share}%` }}
                      />
                    </span>
                    <strong>{signed.format(component.points)}</strong>
                  </li>
                );
              })}
            </ul>
          ) : null}

          {caps.length ? (
            <ul className="readiness-why__list" aria-label={translate(locale, "whyCaps")}>
              {caps.map((cap) => (
                <li key={`${cap.stage}:${cap.reason}`}>
                  <span>{translate(locale, "whyCapLead")}: {capLabel(locale, cap.reason)}</span>
                  <strong>
                    {whole.format(cap.before)} → {whole.format(cap.after)}
                  </strong>
                </li>
              ))}
            </ul>
          ) : null}

          <h4 className="readiness-why__subtitle">{translate(locale, "whyChanges")}</h4>
          {previous ? (
            <>
              <p className="readiness-why__line">
                {fill(translate(locale, "whyVsYesterday"), {
                  a: whole.format(previous.displayed),
                  b: whole.format(explanation.displayed),
                })}
              </p>
              {renderMovers(explanation.movers_vs_previous_day)}
            </>
          ) : prevMissing ? (
            <p className="readiness-why__muted">{prevMissing}</p>
          ) : null}
          {baseline ? (
            <>
              <p className="readiness-why__line">
                {fill(translate(locale, "whyVsBaseline"), {
                  a: whole.format(baseline.displayed),
                  b: whole.format(explanation.displayed),
                })}
              </p>
              {renderMovers(explanation.movers_vs_baseline)}
            </>
          ) : baseMissing ? (
            <p className="readiness-why__muted">{baseMissing}</p>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}
