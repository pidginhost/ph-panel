import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";

it("retries without submitting the form around it", async () => {
  const onRetry = vi.fn();
  const onSubmit = vi.fn((e: React.FormEvent) => e.preventDefault());
  render(
    <form onSubmit={onSubmit}>
      <ErrorBanner message="Could not load plans" onRetry={onRetry} />
    </form>,
  );

  expect(screen.getByRole("alert")).toHaveTextContent("Could not load plans");
  await userEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(onRetry).toHaveBeenCalledTimes(1);
  expect(onSubmit).not.toHaveBeenCalled();
});
