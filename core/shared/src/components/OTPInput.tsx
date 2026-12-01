import { useEffect, useRef, useCallback, type KeyboardEvent, type ClipboardEvent } from "react";
import { useTranslation } from "react-i18next";

interface OTPInputProps {
  length?: number;
  value: string;
  onChange: (value: string) => void;
  onComplete?: (value: string) => void;
  disabled?: boolean;
  autoFocus?: boolean;
}

export function OTPInput({
  length = 6,
  value,
  onChange,
  onComplete,
  disabled = false,
  autoFocus = true,
}: OTPInputProps) {
  const { t } = useTranslation();
  const inputRefs = useRef<(HTMLInputElement | null)[]>([]);

  const digits = value.split("").concat(Array(length).fill("")).slice(0, length);

  const focusInput = useCallback(
    (index: number) => {
      const clamped = Math.max(0, Math.min(index, length - 1));
      inputRefs.current[clamped]?.focus();
    },
    [length],
  );

  // A caller empties the code after a rejected attempt: put the cursor back in the first box.
  const previous = useRef({ value, disabled });
  useEffect(() => {
    const was = previous.current;
    previous.current = { value, disabled };
    if (value === "" && !disabled && (was.value !== "" || was.disabled)) focusInput(0);
  }, [value, disabled, focusInput]);

  const handleChange = useCallback(
    (index: number, digit: string) => {
      if (!/^\d$/.test(digit)) return;

      const arr = value.split("").concat(Array(length).fill("")).slice(0, length);
      arr[index] = digit;
      const next = arr.join("").replace(/\s/g, "");
      onChange(next);

      if (next.length === length) {
        onComplete?.(next);
      } else if (index < length - 1) {
        focusInput(index + 1);
      }
    },
    [value, length, onChange, onComplete, focusInput],
  );

  const handleKeyDown = useCallback(
    (index: number, e: KeyboardEvent<HTMLInputElement>) => {
      if (e.key === "Backspace") {
        e.preventDefault();
        // Cut the code at the deleted box: closing the gap would shift later digits into wrong boxes.
        if (index < value.length) {
          onChange(value.slice(0, index));
        } else if (index > 0) {
          onChange(value.slice(0, index - 1));
          focusInput(index - 1);
        }
      } else if (e.key === "ArrowLeft" && index > 0) {
        e.preventDefault();
        focusInput(index - 1);
      } else if (e.key === "ArrowRight" && index < length - 1) {
        e.preventDefault();
        focusInput(index + 1);
      }
    },
    [value, length, onChange, focusInput],
  );

  const handlePaste = useCallback(
    (e: ClipboardEvent<HTMLInputElement>) => {
      e.preventDefault();
      const pasted = e.clipboardData.getData("text").replace(/\D/g, "").slice(0, length);
      if (pasted.length > 0) {
        onChange(pasted);
        if (pasted.length === length) {
          onComplete?.(pasted);
        } else {
          focusInput(pasted.length);
        }
      }
    },
    [length, onChange, onComplete, focusInput],
  );

  return (
    <div className="flex items-center justify-center gap-2.5" role="group" aria-label={t("twoFactor.codeLabel")}>
      {digits.map((digit, i) => (
        <input
          key={i}
          ref={(el) => {
            inputRefs.current[i] = el;
          }}
          type="text"
          inputMode="numeric"
          autoComplete="one-time-code"
          maxLength={1}
          value={digit === " " ? "" : digit}
          disabled={disabled}
          autoFocus={autoFocus && i === 0}
          aria-label={t("twoFactor.digitLabel", { position: i + 1 })}
          className="h-12 w-10 rounded-lg border border-input bg-background text-center text-lg font-semibold
            tabular-nums tracking-widest
            transition-[border-color,box-shadow] duration-150
            placeholder:text-muted-foreground/30
            focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:border-transparent
            disabled:opacity-50 disabled:cursor-not-allowed"
          onChange={(e) => {
            const val = e.target.value;
            if (val.length === 1) {
              handleChange(i, val);
            }
          }}
          onKeyDown={(e) => handleKeyDown(i, e)}
          onPaste={handlePaste}
          onFocus={(e) => e.target.select()}
        />
      ))}
    </div>
  );
}
