import { useEffect, useState } from "react";
import { Check, Copy } from "lucide-react";
import { Button } from "./components/ui/primitives";

/** Copies the displayed value with zero-layout-shift feedback. */
export default function CopyButton({
  text,
  label = "Copy",
  icon = false,
  showAddress = false,
  size,
}: {
  text: string;
  label?: string;
  icon?: boolean;
  showAddress?: boolean;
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

  return (
    <>
      <Button
        variant="secondary"
        size={icon && !showAddress ? "icon" : (size ?? "sm")}
        className={showAddress ? "connect-address" : ""}
        aria-label={copied ? "Copied" : label}
        title={copied ? "Copied" : label}
        onClick={() => void copy()}
      >
        {showAddress && <code className="truncate">{text}</code>}
        {icon || showAddress ? (
          copied ? (
            <Check size={15} aria-hidden="true" className="shrink-0 text-[var(--pc-accent)]" />
          ) : (
            <Copy size={15} aria-hidden="true" className="shrink-0" />
          )
        ) : (
          <span className="drop-copy-label">
            <span data-hidden={copied ? "true" : undefined} aria-hidden={copied || undefined}>
              {label}
            </span>
            <span data-hidden={!copied ? "true" : undefined} aria-hidden={!copied || undefined}>
              Copied
            </span>
          </span>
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
