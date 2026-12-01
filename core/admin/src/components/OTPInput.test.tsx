import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { OTPInput } from "@phpanel/core-shared/components/OTPInput";
import i18n from "@phpanel/core-shared/i18n";

describe("OTPInput", () => {
  it("drops the digits after a deleted middle digit instead of shifting them left", () => {
    const onChange = vi.fn();
    render(<OTPInput value="123456" onChange={onChange} />);

    fireEvent.keyDown(screen.getByLabelText("Digit 3"), { key: "Backspace" });

    expect(onChange).toHaveBeenCalledWith("12");
  });

  it("deletes the previous digit when Backspace is pressed on an empty box", () => {
    const onChange = vi.fn();
    render(<OTPInput value="123" onChange={onChange} />);

    fireEvent.keyDown(screen.getByLabelText("Digit 4"), { key: "Backspace" });

    expect(onChange).toHaveBeenCalledWith("12");
    expect(screen.getByLabelText("Digit 3")).toHaveFocus();
  });

  it("moves focus back to the first box when a rejected code is cleared", () => {
    const { rerender } = render(<OTPInput value="123456" onChange={() => {}} disabled />);

    rerender(<OTPInput value="" onChange={() => {}} />);

    expect(screen.getByLabelText("Digit 1")).toHaveFocus();
  });

  it("names the boxes in the panel language", async () => {
    await i18n.changeLanguage("ro");
    try {
      render(<OTPInput value="" onChange={() => {}} />);
      expect(screen.getByRole("group", { name: "Cod de verificare" })).toBeInTheDocument();
      expect(screen.getByLabelText("Cifra 6")).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
