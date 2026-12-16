import { useEffect, useRef } from "react";
import type { SectionResponse } from "../../api/client";
import { translate, type Locale } from "../../i18n";

type Feed = NonNullable<SectionResponse["workouts"]>;

export function WorkoutHistory({feed, locale, expandLatest = false}: {feed: Feed; locale: Locale; expandLatest?: boolean}) {
  const root = useRef<HTMLElement>(null);
  const lastTarget = useRef("");
  useEffect(() => {
    const showSession = () => {
      const target = window.location.hash.slice(1);
      if (target === lastTarget.current) return;
      if (!/^workout-[a-f0-9]{64}$/.test(target)) return;
      const row = root.current?.querySelector<HTMLDetailsElement>("#" + target);
      if (!row) return;
      lastTarget.current = target;
      const history = row.parentElement?.closest("details");
      if (history) history.open = true;
      row.open = true;
      row.querySelector("summary")?.focus({preventScroll:true});
      row.scrollIntoView?.({block:"start"});
    };
    showSession();
    const onHashChange = () => { lastTarget.current = ""; showSession(); };
    window.addEventListener("hashchange", onHashChange);
    return () => window.removeEventListener("hashchange", onHashChange);
  }, [feed.sessions]);
  const rows = feed.sessions?.map((w,i) => (
    <details key={w.id} open={expandLatest && i === 0 && !window.location.hash.startsWith("#workout-")} id={"workout-" + w.id}>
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
  )) ?? [];
  return (
    <section className="health-detail-section surface workout-history" ref={root}>
      <h2>{feed.title}</h2>
      {rows[0] ?? <p>{feed.empty}</p>}
      {rows.length > 1 && (
        <details className="workout-previous">
          <summary><span>{translate(locale, "previousWorkouts")} ({rows.length - 1})</span></summary>
          {rows.slice(1)}
        </details>
      )}
    </section>
  );
}
