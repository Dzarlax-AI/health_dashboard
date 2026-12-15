import { fireEvent, render, screen } from "@testing-library/react";
import { InsightLabel } from "./InsightLabel";

it("only explains an explicit partial flag and supports Escape", () => {
  const {rerender} = render(<InsightLabel locale="ru" />);
  expect(screen.queryByRole("button")).toBeNull();
  rerender(<InsightLabel locale="ru" partial />);
  const button = screen.getByRole("button", {name: "Неполные данные для инсайта"});
  fireEvent.click(button);
  expect(screen.getByText(/ИИ мог упустить/)).toBeVisible();
  fireEvent.keyDown(button, {key: "Escape"});
  expect(screen.getByText(/ИИ мог упустить/)).not.toBeVisible();
  rerender(<InsightLabel locale="ru" partial={false} />);
  expect(screen.queryByRole("button")).toBeNull();
});
