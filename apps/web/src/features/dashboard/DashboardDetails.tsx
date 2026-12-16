import { withDay } from "./dated";
import type {
  AIBriefingResponse,
  EnergyHistoryDayResponse,
  ReadinessHistoryResponse,
} from "../../api/client";
import { ArrowRight } from "lucide-react";
import { HealthSectionIcon } from "../../components/HealthSectionIcon";
import { Surface } from "../../components/Surface";
import { StatusBadge } from "../../components/StatusBadge";
import { LazyTrendChart } from "../../components/charts/LazyTrendChart";
import type { TrendPoint } from "../../components/charts/TrendChart";
import { translate, type Locale } from "../../i18n";
import { tp } from "../../i18n/pages";
import type { DashboardViewModel } from "./model";

interface DashboardDetailsProps {
  locale: Locale;
  model: DashboardViewModel;
  ai?: AIBriefingResponse;
  hideLegacyAI?: boolean;
  /** The v2 Today screen replaces the metric cards with the health monitor. */
  hideTodayMetrics?: boolean;
  readinessHistory?: ReadinessHistoryResponse;
  energyHistory?: EnergyHistoryDayResponse;
}

function dayLabel(date: string, locale: Locale): string {
  const parsed = new Date(`${date}T12:00:00`);
  return Number.isNaN(parsed.valueOf())
    ? date
    : new Intl.DateTimeFormat(locale, { day: "numeric", month: "short" }).format(parsed);
}

export function DashboardDetails({
  locale,
  model,
  ai,
  hideLegacyAI = false,
  hideTodayMetrics = false,
  readinessHistory,
  energyHistory,
}: DashboardDetailsProps) {
  const readinessPoints: TrendPoint[] = (readinessHistory?.points ?? []).map((point) => ({
    label: dayLabel(point.date, locale),
    value: point.score,
  }));
  const energyToday = model.today;
  const energyPoints: TrendPoint[] = (energyHistory?.points ?? []).map((point) => ({
    label: point.date === energyToday ? translate(locale, "today") : dayLabel(point.date, locale),
    value: point.current_eod,
    secondary: point.capacity,
  }));
  const energyHasToday = (energyHistory?.points ?? []).some((point) => point.date === energyToday);
  const aiSections = ai?.sections ?? [];

  return (
    <>
      {model.degradedResources.length > 0 ? (
        <Surface className="content-card degraded-card">
          <StatusBadge tone="warn">{translate(locale, "partiallyAvailable")}</StatusBadge>
          <p>{translate(locale, "optionalDataUnavailable")}</p>
        </Surface>
      ) : null}

      {model.illness ? (
        <Surface className="content-card alert-card">
          <div className="section-heading">
            <div>
              <p>{translate(locale, "attention")}</p>
              <h2>{translate(locale, "illnessSignal")}</h2>
            </div>
            <StatusBadge
              tone={model.illness.confidence === "high" ? "danger" : "warn"}
            >
              {translate(
                locale,
                model.illness.confidence === "high"
                  ? "confidenceHigh"
                  : "confidenceModerate",
              )}
            </StatusBadge>
          </div>
          {/* The server's localized reason already names the pattern; the raw pattern key is not reader copy. */}
          <p>{model.illness.reason}</p>
        </Surface>
      ) : null}

      {model.alerts && model.alerts.length > 0 ? (
        <Surface className="content-card alert-card">
          <div className="section-heading">
            <div>
              <p>{translate(locale, "attention")}</p>
              <h2>{translate(locale, "alerts")}</h2>
            </div>
          </div>
          <ul className="plain-list">
            {model.alerts.map((alert) => (
              <li key={`${alert.metric}-${alert.text}`}>
                <StatusBadge tone={alert.severity === "high" ? "danger" : "warn"}>
                  {alert.metric}
                </StatusBadge>
                <span>{alert.text}</span>
              </li>
            ))}
          </ul>
        </Surface>
      ) : null}

      {!hideLegacyAI && !ai?.disabled && (aiSections.length > 0 || ai?.insight || ai?.previous?.text) ? (
        <Surface className="content-card insight-card">
          <div className="section-heading">
            <div>
              <p>{translate(locale, "personalInsight")}</p>
              <h2>{translate(locale, "whatMatters")}</h2>
            </div>
            {ai?.generating ? (
              <StatusBadge>{translate(locale, "updating")}</StatusBadge>
            ) : null}
          </div>
          {ai?.previous ? (
            <div>
              <p role="status">{translate(locale, "aiInsightPrevious")} · {ai.previous.source_date} · {translate(locale, ai.generating ? "updating" : "aiInsightPreviousContext")}</p>
              <p>{ai.previous.text}</p>
            </div>
          ) : aiSections.length > 0 ? (
            <div className="insight-card__sections">
              {aiSections.map((section) => (
                <article
                  data-insight-section={section.key.toLowerCase()}
                  key={section.key}
                >
                  <h3>{section.header}</h3>
                  <p>{section.body}</p>
                </article>
              ))}
            </div>
          ) : (
            <p>{ai?.insight}</p>
          )}
        </Surface>
      ) : null}

      <p className="trends-entry">
        <a href={`/trends?days=30&lang=${locale}`}>{tp(locale, "trendsWhatChanged")}</a>
      </p>
      <section className="trend-grid" aria-label={translate(locale, "trends")}>
        <Surface as="article" className="content-card trend-card">
          <div className="section-heading">
            <h2>{translate(locale, "readinessTrend")}</h2>
            <a href={`/metrics/readiness?lang=${locale}`}>{translate(locale, "openDetails")}</a>
          </div>
          <LazyTrendChart
            ariaLabel={translate(locale, "readinessTrend")}
            data={readinessPoints}
            tone="readiness"
          />
          {readinessPoints.length < 2 ? (
            <p className="empty-note">{translate(locale, "historyAccruing")}</p>
          ) : null}
        </Surface>
        <Surface as="article" className="content-card trend-card">
          <div className="section-heading">
            <h2>{translate(locale, "energyTrend")}</h2>
            <a href={`/energy?lang=${locale}`}>{translate(locale, "openDetails")}</a>
          </div>
          <LazyTrendChart
            ariaLabel={translate(locale, "energyTrend")}
            data={energyPoints}
            tone="energy"
            kind="bar"
            valueLabel={translate(locale, "energySeriesEndOfDay")}
            secondaryLabel={translate(locale, "energySeriesMorning")}
          />
          {energyPoints.length >= 2 && energyHasToday ? (
            <p className="trend-chart__note">{translate(locale, "energyTodaySoFar")}</p>
          ) : null}
          {energyPoints.length < 2 ? (
            <p className="empty-note">{translate(locale, "historyAccruing")}</p>
          ) : null}
        </Surface>
      </section>

      {model.sections && model.sections.length > 0 ? (
        <section className="section-grid" aria-label={translate(locale, "healthSections")}>
          {model.sections.map((section) => (
            <a
              className="section-link"
              data-section={section.key}
              href={`/${encodeURIComponent(section.key)}?lang=${locale}`}
              key={section.key}
            >
              <HealthSectionIcon sectionKey={section.key} />
              <div className="section-link__content">
                <strong>{section.title}</strong>
                <p>{section.summary}</p>
              </div>
              <ArrowRight
                aria-hidden="true"
                className="section-link__arrow"
                size={20}
                strokeWidth={1.8}
              />
            </a>
          ))}
        </section>
      ) : null}

      {!hideTodayMetrics && model.metricCards && model.metricCards.length > 0 ? (
        <section className="metric-grid" aria-label={translate(locale, "metrics")}>
          {model.metricCards.slice(0, 6).map((metric) => (
            <a
              className="metric-card"
              href={`/metrics/${encodeURIComponent(metric.metric)}?lang=${locale}`}
              key={metric.metric}
            >
              <span>{withDay(metric.name, metric.as_of, model.today, locale)}</span>
              <strong>
                {metric.value} <small>{metric.unit}</small>
              </strong>
              <em>{metric.trend_label}</em>
            </a>
          ))}
        </section>
      ) : null}
    </>
  );
}
