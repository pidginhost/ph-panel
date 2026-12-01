/**
 * TargetStep tests.
 *
 * The load-bearing assertion is the owner picker: on the reseller mount it is
 * absent rather than disabled, because the server forces the job's owner to
 * the caller regardless of what the body carries. A disabled control would
 * suggest the field exists and is merely unavailable.
 */

import { describe, expect, it, vi, beforeAll, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { TargetStep } from "@phpanel/core-shared/components/cpanel/TargetStep";

const onSelected = vi.fn();

const nodes = [{ id: "11111111-0000-4000-8000-000000000001", name: "node-a" }];
const plans = [{ id: "22222222-0000-4000-8000-000000000001", name: "starter" }];
const owners = [{ id: "33333333-0000-4000-8000-000000000001", name: "reseller-one" }];

beforeEach(() => onSelected.mockReset());

// Radix Select needs these in jsdom.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

describe("TargetStep", () => {
  it("offers the owning operator on the admin mount", () => {
    render(<TargetStep nodes={nodes} plans={plans} owners={owners} onSelected={onSelected} />);
    expect(screen.getByRole("combobox", { name: /owner/i })).toBeInTheDocument();
  });

  it("omits the owner field entirely on the reseller mount", () => {
    render(<TargetStep nodes={nodes} plans={plans} onSelected={onSelected} />);
    expect(screen.queryByRole("combobox", { name: /owner/i })).not.toBeInTheDocument();
    // Not merely disabled: a disabled control reads as "you may not set this",
    // when the truth is that the server sets it for you.
    expect(screen.queryByText(/owner/i)).not.toBeInTheDocument();
  });

  it("leaves placement to the panel when nothing is pinned", async () => {
    const user = userEvent.setup();
    render(<TargetStep nodes={nodes} plans={plans} onSelected={onSelected} />);

    await user.click(screen.getByRole("button", { name: /continue/i }));

    expect(onSelected).toHaveBeenCalledWith({ auto_apply: false });
  });

  it("defaults to pausing for a review of the parsed plan", async () => {
    const user = userEvent.setup();
    render(<TargetStep nodes={nodes} plans={plans} onSelected={onSelected} />);

    const auto = screen.getByLabelText(/apply without/i);
    expect(auto).not.toBeChecked();

    await user.click(auto);
    await user.click(screen.getByRole("button", { name: /continue/i }));

    expect(onSelected).toHaveBeenCalledWith({ auto_apply: true });
  });

  it("lets the operator step back to the source", async () => {
    const user = userEvent.setup();
    const onBack = vi.fn();
    render(<TargetStep nodes={nodes} plans={plans} onSelected={onSelected} onBack={onBack} />);

    await user.click(screen.getByRole("button", { name: /back/i }));
    expect(onBack).toHaveBeenCalled();
  });

  // The panel refuses a reseller job that names no plan.
  it("waits for a plan when one is required", async () => {
    const user = userEvent.setup();
    render(<TargetStep nodes={[]} plans={plans} planRequired onSelected={onSelected} />);

    expect(screen.getByRole("button", { name: /continue/i })).toBeDisabled();
    const plan = screen.getByRole("combobox", { name: "Plan" });
    expect(plan).toHaveTextContent("Choose a plan");
    await user.click(plan);
    expect(screen.queryByRole("option", { name: "No plan" })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: "starter" }));
    await user.click(screen.getByRole("button", { name: /continue/i }));

    expect(onSelected).toHaveBeenCalledWith({ plan_id: plans[0].id, auto_apply: false });
  });

  it("says to create a plan first when one is required and none exist", () => {
    render(<TargetStep nodes={[]} plans={[]} planRequired onSelected={onSelected} />);

    expect(screen.getByText(/create a plan first/i)).toBeInTheDocument();
    expect(screen.queryByRole("combobox", { name: "Plan" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /continue/i })).toBeDisabled();
  });

  it("shows no server picker when there is nothing to pick", () => {
    render(<TargetStep nodes={[]} plans={plans} onSelected={onSelected} />);
    expect(screen.queryByRole("combobox", { name: "Server" })).not.toBeInTheDocument();
  });

  it("locks its buttons while the job is being created", () => {
    render(<TargetStep nodes={nodes} plans={plans} busy onSelected={onSelected} onBack={() => {}} />);
    expect(screen.getByRole("button", { name: /continue/i })).toBeDisabled();
    expect(screen.getByRole("button", { name: /back/i })).toBeDisabled();
  });
});
