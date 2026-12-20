import { useEffect, useState } from "react";
import { Check, Copy } from "lucide-react";
import { Button, type ButtonVariant } from "./components/ui/primitives";

/** Copies the displayed value with zero-layout-shift feedback. */
export default function CopyButton({
  text,
  label = "Copy",
  ariaLabel,
  title,
  icon = false,
  showIcon = false,
  showAddress = false,
  variant = "secondary",
  size,
}: {
  text: string;
  label?: string;
  ariaLabel?: string;
  title?: string;
  icon?: boolean;
  showIcon?: boolean;
  showAddress?: boolean;
  variant?: ButtonVariant;
  size?: "sm" | "md";
}) {
  const [result, setResult] = useState<{ value: string; copied: boolean }>();
  useEffect(() => {
    if (!result?.copied) return;
    const timer = window.setTimeout(() => setResult(undefined), 1500);
    return () => window.clearTimeout(timer);
  }, [result]);

  async function copy() {
    let copied = false;
    try {
      await navigator.clipboard.writeText(text);
      copied = true;
    } catch {
      // The browser can deny clipboard permission or lack the Clipboard API.
    }
    setResult({ value: text, copied });
  }

  const current = result?.value === text ? result : undefined;
  const copied = Boolean(current?.copied);
  const resolvedAriaLabel = copied ? "Copied" : (ariaLabel ?? label);
  const resolvedTitle = copied ? "Copied" : (title ?? ariaLabel ?? label);

  return (
    <>
      <Button
        variant={variant}
        size={icon && !showAddress ? "icon" : (size ?? "sm")}
        className={showAddress ? "connect-address" : ""}
        aria-label={resolvedAriaLabel}
        title={resolvedTitle}
        onClick={() => void copy()}
      >
        {showAddress && <code>{text}</code>}
        {icon || showAddress ? (
          copied ? (
            <Check size={15} aria-hidden="true" className="shrink-0 text-[var(--pc-accent)]" />
          ) : (
            <Copy size={15} aria-hidden="true" className="shrink-0" />
          )
        ) : (
          <>
            {showIcon && (
              copied ? (
                <Check size={13} aria-hidden="true" className="shrink-0 text-[var(--pc-accent)]" />
              ) : (
                <Copy size={13} aria-hidden="true" className="shrink-0" />
              )
            )}
            <span className="drop-copy-label">
              <span data-hidden={copied ? "true" : undefined} aria-hidden={copied || undefined}>
                {label}
              </span>
              <span data-hidden={!copied ? "true" : undefined} aria-hidden={!copied || undefined}>
                Copied
              </span>
            </span>
          </>
        )}
      </Button>
      {current && !current.copied && (
        <span role="status" className="text-xs text-[var(--pc-text-muted)]">
          Clipboard unavailable. Select and copy the text manually.
        </span>
      )}
    </>
  );
}
