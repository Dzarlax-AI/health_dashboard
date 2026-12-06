import { ReadinessRing } from "../../components/ReadinessRing";
import { Surface } from "../../components/Surface";
import type { Locale } from "../../i18n";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import type { DashboardScore } from "./model";

interface ScoreSummaryCardProps {
  score: DashboardScore;
  fallbackLabel: string;
  displayStatus?: string;
  href?: string;
  locale?: Locale;
}

export function ScoreSummaryCard({
  score,
  fallbackLabel,
  displayStatus,
  href,
  locale,
}: ScoreSummaryCardProps) {
  const card = (
    <Surface as="article" className="summary-card">
      {score.value !== undefined ? (
        <ReadinessRing
          value={score.value}
          label={fallbackLabel}
          status={displayStatus || score.label || score.status}
          subline={score.detail}
          tone={score.tone}
          size="card"
        />
      ) : (
        <div className="summary-card__text">
          <p className="summary-card__eyebrow">{fallbackLabel}</p>
          <strong>{score.detail}</strong>
          <span>{score.status}</span>
        </div>
      )}
    </Surface>
  );
  const linked = href ? <a className="summary-card-link" href={href}>{card}</a> : card;
  // The panel stays outside the link: a button inside an anchor is invalid and unreachable.
  if (!locale || !score.explanationKey) return linked;
  return (
    <div className="summary-card-wrap">
      {linked}
      <ExplanationPanel locale={locale} explanationKey={score.explanationKey} subject={fallbackLabel} />
    </div>
  );
}
