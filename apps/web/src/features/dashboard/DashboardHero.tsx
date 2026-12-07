import { ReadinessRing } from "../../components/ReadinessRing";
import { InsightPair } from "../../components/InsightPair";
import { StatusPanel } from "../../components/StatusPanel";
import { Surface } from "../../components/Surface";
import { StatusBadge } from "../../components/StatusBadge";
import { ExplanationPanel } from "../explanations/ExplanationPanel";
import { translate, type Locale } from "../../i18n";
import { withDay } from "./dated";
import type { DashboardViewModel } from "./model";

interface DashboardHeroProps {
  locale: Locale;
  model: DashboardViewModel;
}

export function DashboardHero({ locale, model }: DashboardHeroProps) {
  const parsedDate = model.date ? new Date(`${model.date}T12:00:00`) : undefined;
  const dateLabel =
    parsedDate && !Number.isNaN(parsedDate.valueOf())
      ? new Intl.DateTimeFormat(locale, {
          day: "numeric",
          month: "long",
          weekday: "long",
        }).format(parsedDate)
      : translate(locale, "today");

  if (!model.readiness) {
    return (
      <Surface tone="glass" className="today-hero">
        <p className="today-hero__date">{dateLabel}</p>
        <div className="today-hero__layout">
          <StatusPanel
            state="unavailable"
            title={translate(locale, "unavailableTitle")}
            detail={model.detail || translate(locale, "unavailableDetail")}
          />
        </div>
      </Surface>
    );
  }

  const badgeTone = model.state === "ready" ? "good" : "warn";
  const primary = model.todayInsights?.primary;
  const stateLabel = {
    ready: translate(locale, "state_ready"),
    partial: translate(locale, "state_partial"),
    stale: translate(locale, "state_stale"),
    unavailable: translate(locale, "state_unavailable"),
  }[model.state];

  return (
    <Surface tone="glass" className="today-hero">
      <p className="today-hero__date">{dateLabel}</p>
      <div className="today-hero__layout">
        <ReadinessRing
          value={model.readiness.value ?? Number.NaN}
          label={withDay(translate(locale, "readiness"), model.readiness.asOf, model.today, locale)}
          status={model.readiness.label}
          outOfLabel={translate(locale, "scoreOutOf")}
        />
        <div className="today-hero__recommendation" data-resource-state={model.state}>
          <StatusBadge tone={badgeTone}>
            {stateLabel}
          </StatusBadge>
          <InsightPair
            locale={locale}
            title={primary?.observation || model.title}
            observation={primary?.meaning || model.detail}
            action={primary?.next_step?.text}
            ai={model.todayInsights?.ai_insight}
            state={model.todayInsights?.generation.slots?.find((slot) => slot.key === "overall")?.state}
            reasonCode={model.todayInsights?.generation.slots?.find((slot) => slot.key === "overall")?.reason_code}
          />
          <ExplanationPanel locale={locale} explanationKey={model.readinessExplanationKey} />
          {model.checkinAnswer ? (
            <p className="today-hero__checkin">
              {translate(locale, "checkin")}: {model.checkinAnswer}
            </p>
          ) : null}
        </div>
      </div>
    </Surface>
  );
}
