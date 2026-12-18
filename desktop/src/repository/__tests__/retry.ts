import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect } from "vitest";
import { apiError, json } from "../test/fakeApi";

export function unavailable(data: unknown) {
  let failed = true;
  const message = "Could not read test data";
  return {
    reply: () => (failed ? apiError(503, "unavailable", message) : json(200, data)),
    async retry(scope: HTMLElement = document.body) {
      const view = within(scope);
      const button = await view.findByRole("button", { name: "Retry" });
      expect(button).toBeVisible();
      expect(button.closest('[role="alert"]')).toHaveTextContent(message);
      failed = false;
      await userEvent.click(button);
      await waitFor(() => expect(screen.queryAllByText(message)).toHaveLength(0));
    },
  };
}
