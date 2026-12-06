import { useEffect, useState } from "react";
import { listMetrics, type MetricCatalogItem } from "../../api/operations";
import type { Locale } from "../../i18n";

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

export function useMetricCatalogIndex(locale: Locale): MetricCatalogIndex {
  const [loaded, setLoaded] = useState<{ locale: Locale; index: MetricCatalogIndex }>();
  useEffect(() => {
    let active = true;
    loadMetricCatalog(locale)
      .then((catalog) => {
        if (active) setLoaded({ locale, index: indexMetricCatalog(catalog) });
      })
      .catch(() => undefined);
    return () => {
      active = false;
    };
  }, [locale]);
  return loaded?.locale === locale ? loaded.index : EMPTY_INDEX;
}

const EMPTY_INDEX: MetricCatalogIndex = new Map();
