import { useEffect, useRef } from "react";
import type { SectionResponse } from "../../api/client";
import { translate, type Locale } from "../../i18n";

type Feed = NonNullable<SectionResponse["workouts"]>;

export function WorkoutHistory({feed, locale}: {feed: Feed; locale: Locale}) {
  const root = useRef<HTMLElement>(null);
  useEffect(() => {
    const showSession = () => {
      const target = window.location.hash.slice(1);
      if (!/^workout-[a-f0-9]{64}$/.test(target)) return;
      const row = root.current?.querySelector<HTMLDetailsElement>("#" + target);
      if (!row) return;
      row.open = true;
      row.querySelector("summary")?.focus({preventScroll:true});
      row.scrollIntoView?.({block:"start"});
    };
    showSession();
    window.addEventListener("hashchange", showSession);
    return () => window.removeEventListener("hashchange", showSession);
  }, [feed.sessions]);
  return (
    <section className="health-detail-section surface workout-history" ref={root}>
      <h2>{feed.title}</h2>
      {!feed.sessions?.length ? <p>{feed.empty}</p> : feed.sessions.map(w => (
        <details key={w.id} id={"workout-" + w.id}>
          <summary>
            <span><strong>{w.sport}</strong>
              <time dateTime={w.date}>{new Intl.DateTimeFormat(locale, {day:"numeric", month:"short",year:"numeric",timeZone:"UTC"}).format(new Date(w.date+"T00:00:00Z"))} · {w.time}</time>
            </span>
            <b>{w.duration}</b>
          </summary>
          {w.analysis && <p><strong>{translate(locale,"aiInsight")}</strong> · {w.analysis}</p>}
          {w.comparison && <p>{w.comparison}</p>}
          {[w.metrics, w.zones].map((group,i) => group?.length ? (
            <dl key={i}>{group.map(m => <div key={m.label}><dt>{m.label}</dt><dd>{m.value}</dd></div>)}</dl>
          ) : null)}
        </details>
      ))}
    </section>
  );
}
