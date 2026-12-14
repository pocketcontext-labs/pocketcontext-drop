import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { guideHash, helpContent, type HelpTopic } from "./helpContent";

const edge = 8;
const gap = 6;

/**
 * Crew-style "?" help button that opens a viewport-clamped popover with a
 * plain-language explanation and a "Learn more" link straight to the Guide.
 * Portaled to document.body (or the enclosing modal <dialog>) so ancestors
 * with container-type / overflow / transform never hijack position: fixed.
 */
export default function Help({ topic }: { topic: HelpTopic }) {
  const entry = helpContent[topic];
  const [open, setOpen] = useState(false);
  const id = useId();
  const root = useRef<HTMLSpanElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const popover = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => {
    if (!open) return;
    const place = () => {
      const anchor = button.current?.getBoundingClientRect();
      const box = popover.current?.getBoundingClientRect();
      if (!anchor || !box || !popover.current) return;
      const vw = window.innerWidth;
      const vh = window.innerHeight;
      const left = Math.max(
        edge,
        Math.min(anchor.left + anchor.width / 2 - box.width / 2, vw - box.width - edge),
      );
      const below = anchor.bottom + gap;
      const above = anchor.top - box.height - gap;
      const preferredTop =
        below + box.height <= vh - edge
          ? below
          : above >= edge
            ? above
            : vh - box.height - edge;
      const top = Math.max(edge, Math.min(preferredTop, vh - box.height - edge));
      popover.current.style.left = `${left}px`;
      popover.current.style.top = `${top}px`;
    };
    place();
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (
        target &&
        (root.current?.contains(target) || popover.current?.contains(target))
      ) {
        return;
      }
      setOpen(false);
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
      button.current?.focus();
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown, true);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown, true);
    };
  }, [open]);

  const dialog = open ? root.current?.closest("dialog") ?? null : null;
  const inDialog = Boolean(dialog);
  const portalTarget = dialog ?? (typeof document !== "undefined" ? document.body : null);

  return (
    <span className="drop-help" ref={root}>
      <button
        ref={button}
        type="button"
        className="drop-help-button"
        aria-label={entry.question}
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={(e) => {
          e.preventDefault();
          e.stopPropagation();
          setOpen((v) => !v);
        }}
      >
        <span aria-hidden="true">?</span>
      </button>
      {open &&
        portalTarget &&
        createPortal(
          <div
            id={id}
            ref={popover}
            className="drop-help-popover"
            role="group"
            aria-label={entry.name}
          >
            <div className="font-semibold text-[var(--pc-text)]">{entry.name}</div>
            <p>{entry.what}</p>
            <p className="text-[var(--pc-text-muted)]">{entry.action}</p>
            <a
              href={guideHash(topic)}
              onClick={() => setOpen(false)}
              {...(inDialog
                ? {
                    target: "_blank",
                    rel: "noopener",
                    "aria-label": "Learn more (opens in a new tab)",
                  }
                : {})}
            >
              Learn more in Guide
            </a>
          </div>,
          portalTarget,
        )}
    </span>
  );
}
