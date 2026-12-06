import { useEffect, useState } from "react";
import { listMetrics, type MetricCatalogItem } from "../../api/operations";
import { translate, type Locale } from "../../i18n";

// Reader-facing metric names come from the server presentation catalog
// (/api/metrics). When the catalog has no entry the machine id is shown.

const cache = new Map<Locale, Promise<MetricCatalogItem[]>>();

/** Loads /api/metrics once per locale; failures are not cached. */
export function loadMetricCatalog(locale: Locale): Promise<MetricCatalogItem[]> {
  let pending = cache.get(locale);
  if (!pending) {
    pending = listMetrics(locale);
    cache.set(locale, pending);
    pending.catch(() => {
      if (cache.get(locale) === pending) cache.delete(locale);
    });
  }
  return pending;
}

export function resetMetricCatalogCache(): void {
  cache.clear();
}

export type MetricCatalogIndex = ReadonlyMap<string, MetricCatalogItem>;

export function indexMetricCatalog(
  catalog: readonly MetricCatalogItem[] | undefined,
): MetricCatalogIndex {
  return new Map((catalog ?? []).map((item) => [item.name, item]));
}

/** Full name: display_name, falling back to the machine id. */
export function metricFullName(index: MetricCatalogIndex, id: string): string {
  return index.get(id)?.display_name || id;
}

/** Compact name for legends and chart captions: short_name, then display_name, then id. */
export function metricShortName(index: MetricCatalogIndex, id: string): string {
  const item = index.get(id);
  return item?.short_name || item?.display_name || id;
}

const STAGE_I18N = {
  sleep_deep: "sleepPhase_deep",
  sleep_core: "sleepPhase_core",
  sleep_rem: "sleepPhase_rem",
  sleep_unspecified: "sleepPhase_unspecified",
  sleep_awake: "sleepPhase_awake",
} as const;

/**
 * Sleep stage name: catalog name when present, otherwise the localized stage
 * label (the catalog lists only metrics with data, e.g. coarse sleep sources
 * have no deep/core/REM). Other metrics fall back to the id.
 */
export function sleepStageName(
  index: MetricCatalogIndex,
  id: keyof typeof STAGE_I18N,
  locale: Locale,
): string {
  const item = index.get(id);
  return item?.short_name || item?.display_name || translate(locale, STAGE_I18N[id]);
}

export interface MetricCatalogState {
  items: MetricCatalogItem[];
  index: MetricCatalogIndex;
  /** True once the first fetch finished, successfully or not. Show ids only then. */
  loaded: boolean;
}

export const CATALOG_RETRY_DELAYS_MS = [2000, 5000, 10000] as const;

const NO_ITEMS: MetricCatalogItem[] = [];
const EMPTY_INDEX: MetricCatalogIndex = new Map();

/**
 * Loads the catalog. After a failure it retries with backoff (2s/5s/10s) and
 * again on window focus until a fetch succeeds.
 */
export function useMetricCatalog(locale: Locale, enabled = true): MetricCatalogState {
  const [state, setState] = useState<{
    locale: Locale;
    items: MetricCatalogItem[];
    index: MetricCatalogIndex;
  }>();
  const [failed, setFailed] = useState<Locale>();
  const [attempt, setAttempt] = useState(0);

  // Fetch (re-run on each retry attempt).
  useEffect(() => {
    if (!enabled) return;
    let active = true;
    loadMetricCatalog(locale)
      .then((items) => {
        if (!active) return;
        setState({ locale, items, index: indexMetricCatalog(items) });
        setFailed(undefined);
      })
      .catch(() => {
        if (!active) return;
        setState((prev) =>
          prev?.locale === locale ? prev : { locale, items: NO_ITEMS, index: EMPTY_INDEX },
        );
        setFailed(locale);
      });
    return () => {
      active = false;
    };
  }, [locale, enabled, attempt]);

  // Retry schedule while failed.
  useEffect(() => {
    if (failed !== locale) return;
    const timers: ReturnType<typeof setTimeout>[] = [];
    let elapsed = 0;
    for (const delay of CATALOG_RETRY_DELAYS_MS) {
      elapsed += delay;
      timers.push(setTimeout(() => setAttempt((n) => n + 1), elapsed));
    }
    const onFocus = () => setAttempt((n) => n + 1);
    window.addEventListener("focus", onFocus);
    return () => {
      timers.forEach(clearTimeout);
      window.removeEventListener("focus", onFocus);
    };
  }, [failed, locale]);

  return state?.locale === locale
    ? { items: state.items, index: state.index, loaded: true }
    : { items: NO_ITEMS, index: EMPTY_INDEX, loaded: false };
}

export function useMetricCatalogIndex(locale: Locale): MetricCatalogState {
  return useMetricCatalog(locale);
}
