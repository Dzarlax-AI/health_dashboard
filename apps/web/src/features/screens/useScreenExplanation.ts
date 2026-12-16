import { useCallback } from "react";
import { getExplanation, type ExplanationView } from "../../api/client";
import type { PanelScreen } from "./scoreData";

export function useScreenExplanation(view: ExplanationView, data?: PanelScreen) {
  return useCallback<typeof getExplanation>((key, lang, signal, date) => {
    const embedded = view.key === key ? view : data?.panels.find(p => p.key === key);
    return embedded && embedded.lang === lang && embedded.date === date
      ? Promise.resolve(embedded)
      : getExplanation(key, lang, signal, date);
  }, [view, data]);
}
