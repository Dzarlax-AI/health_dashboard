import { render, screen } from "@testing-library/react";
import { WorkoutHistory } from "./WorkoutHistory";

it("opens and focuses the selected session even with two matches of the same sport", () => {
  const sessions = ["a","b"].map(id => ({
    id: id.repeat(64), sport: "Tennis", date: "2026-01-01",
    time: id === "a" ? "16:00" : "09:00", duration: "45 min", metrics: [],
  }));
  history.replaceState(null, "", "#workout-" + sessions[1]!.id);
  try {
    render(<WorkoutHistory expandLatest locale="en" feed={{ title: "Workouts", empty: "None", sessions }} />);
    const [later, earlier] = screen.getAllByText("Tennis");
    expect(later!.closest("details")!.open).toBe(false);
    expect(earlier!.closest("details")!.open).toBe(true);
    expect(screen.getByText("Previous workouts (1)").closest("details")!.open).toBe(true);
    expect(document.activeElement).toBe(earlier!.closest("summary"));
  } finally {
    history.replaceState(null, "", "/");
  }
});

it("keeps only the newest session outside the disclosure and preserves its state on refresh", () => {
  const sessions = ["Running", "Tennis", "Walking"].map((sport, i) => ({
    id: String(i).repeat(64), sport, date: "2026-01-01", time: "09:00", duration: "45 min", metrics: [],
  }));
  const view = (count: number) => <WorkoutHistory locale="ru" feed={{
    title: "Тренировки", empty: "Нет записей", sessions: sessions.slice(0, count),
  }} />;
  const { rerender } = render(view(0));
  expect(screen.getByText("Нет записей")).toBeVisible();
  rerender(view(1));
  expect(screen.queryByText(/Предыдущие/)).toBeNull();
  rerender(view(3));
  const history = screen.getByText("Предыдущие тренировки (2)").closest("details")!;
  expect(history.open).toBe(false);
  expect(history.contains(screen.getByText("Running"))).toBe(false);
  expect(history.contains(screen.getByText("Tennis"))).toBe(true);
  history.querySelector("summary")!.click();
  rerender(view(3));
  expect(history.open).toBe(true);
  history.querySelector("summary")!.click();
  expect(history.open).toBe(false);
});


it("expands only the latest session by default on the panel screen", () => {
  const sessions = ["Running","Walking"].map((sport,i) => ({
    id:String(i).repeat(64), sport, date:"2026-01-01", time:"09:00", duration:"30 min", metrics:[],
  }));
  render(<WorkoutHistory expandLatest locale="en" feed={{ title:"Workouts", empty:"None", sessions }}/>);
  expect(screen.getByText("Running").closest("details")!.open).toBe(true);
  expect(screen.getByText("Previous workouts (1)").closest("details")!.open).toBe(false);
});
