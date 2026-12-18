export type ScoreTone = "readiness" | "energy" | "sleep" | "activity" | "neutral";
export type ScoreSize = "hero" | "card";

interface ReadinessRingProps {
  value: number;
  label: string;
  status?: string;
  subline?: string;
  tone?: ScoreTone;
  size?: ScoreSize;
  /** Localised "of 100" suffix, e.g. "из 100". Scores are points, never percent. */
  outOfLabel?: string;
  /** Arc fill in percent, when the server computed it; defaults to the value. */
  fill?: number;
  /** Server text shown as is instead of the number, e.g. "146%"; the arc still follows the value. */
  valueText?: string;
}

/** A missing value is NaN, not 0: the ring shows an empty track and a dash. */
function clampScore(value: number): number {
  if (!Number.isFinite(value)) {
    return Number.NaN;
  }
  return Math.min(100, Math.max(0, Math.round(value)));
}

export function ReadinessRing({
  value,
  label,
  status,
  subline,
  tone = "readiness",
  size = "hero",
  outOfLabel,
  fill,
  valueText,
}: ReadinessRingProps) {
  const clamped = clampScore(value);
  const known = !Number.isNaN(clamped);
  const score = known ? clamped : 0;
  const arc = fill !== undefined && Number.isFinite(fill) ? Math.min(100, Math.max(0, Math.round(fill))) : score;
  const shown = valueText ?? (known ? String(clamped) : "—");
  const accessibleLabel = [label, valueText ?? (!known ? undefined : outOfLabel ? `${score} ${outOfLabel}` : `${score}/100`), status, subline].filter(Boolean).join(", ");

  return (
    <figure
      className={`score-gauge score-gauge--${tone} score-gauge--${size}`}
      data-score-gauge
      data-readiness-ring={tone === "readiness" ? true : undefined}
      data-score={known ? score : undefined}
      aria-label={accessibleLabel}
    >
      <div className="score-gauge__frame" data-gauge-frame>
        <svg
          className="score-gauge__svg"
          viewBox="0 0 120 120"
          preserveAspectRatio="xMidYMid meet"
          aria-hidden="true"
          focusable="false"
          data-gauge-svg
        >
          <circle className="score-gauge__track" cx="60" cy="60" r="50" />
          <circle
            className="score-gauge__progress"
            cx="60"
            cy="60"
            r="50"
            pathLength="100"
            strokeDasharray={`${arc} 100`}
            strokeLinecap={arc > 0 ? "round" : "butt"}
            strokeOpacity={arc > 0 ? undefined : 0}
            transform="rotate(-90 60 60)"
          />
        </svg>
        <div className="score-gauge__content" data-gauge-content aria-hidden="true">
          <span className="score-gauge__value">
            {shown}
            {known && valueText === undefined ? <small>{outOfLabel ?? "/100"}</small> : null}
          </span>
        </div>
      </div>
      <figcaption className="score-gauge__caption">
        <strong className="score-gauge__label">{label}</strong>
        {status ? <span className="score-gauge__status">{status}</span> : null}
        {subline ? <span className="score-gauge__subline">{subline}</span> : null}
      </figcaption>
    </figure>
  );
}
