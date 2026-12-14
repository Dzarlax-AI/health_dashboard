import { render, screen } from "@testing-library/react";
import { WorkoutHistory } from "./WorkoutHistory";

it("opens and focuses the selected session even with two matches of the same sport", () => {
  const sessions = ["a","b"].map(id => ({
    id: id.repeat(64), sport: "Tennis", date: "2026-01-01",
    time: id === "a" ? "16:00" : "09:00", duration: "45 min", metrics: [],
  }));
  history.replaceState(null, "", "#workout-" + sessions[1]!.id);
  try {
    render(<WorkoutHistory locale="en" feed={{ title: "Workouts", empty: "None", sessions }} />);
    const [later, earlier] = screen.getAllByText("Tennis");
    expect(later!.closest("details")!.open).toBe(false);
    expect(earlier!.closest("details")!.open).toBe(true);
    expect(document.activeElement).toBe(earlier!.closest("summary"));
  } finally {
    history.replaceState(null, "", "/");
  }
});
