import { Lock, MessageSquare, ShieldCheck } from "lucide-react";
import { formatDate } from "./Apps";
import type { SupportMessage } from "./dropApi";

function authorInitials(value: string): string {
  const local = (value || "").split("@")[0].trim();
  const parts = local.split(/[._+\-\s]+/).filter(Boolean);
  if (parts.length >= 2) {
    return `${parts[0][0]}${parts[1][0]}`.toUpperCase();
  }
  if (parts.length === 1 && parts[0].length >= 2) {
    return parts[0].slice(0, 2).toUpperCase();
  }
  if (parts.length === 1 && parts[0].length === 1) {
    return parts[0].toUpperCase();
  }
  return "U";
}

function sameSpeaker(a: SupportMessage | undefined, b: SupportMessage): boolean {
  if (!a) return false;
  return (
    a.author === b.author &&
    a.author_role === b.author_role &&
    Boolean(a.internal_note) === Boolean(b.internal_note)
  );
}

export default function SupportThread({
  messages,
  perspective,
}: {
  messages: SupportMessage[];
  perspective: "admin" | "user";
}) {
  const participantKeys = new Set(
    messages.map((m) => `${m.author_role}:${m.author || m.author_email || ""}`),
  );
  const participantCount = participantKeys.size;

  return (
    <section
      aria-label="Ticket conversation"
      className="rounded-2xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)]/55 overflow-hidden"
    >
      <div className="flex items-center justify-between gap-2 flex-wrap px-4 py-2.5 border-b border-[var(--pc-border)] bg-[var(--pc-surface)]/80 text-xs">
        <div className="flex items-center gap-2 text-[var(--pc-text)] font-medium">
          <MessageSquare size={14} className="text-[var(--pc-accent)] shrink-0" aria-hidden="true" />
          <span>Conversation</span>
          <span className="text-[var(--pc-text-muted)] font-normal">
            · {messages.length} {messages.length === 1 ? "message" : "messages"}
            {participantCount > 1 ? ` · ${participantCount} participants` : ""}
          </span>
        </div>
        {perspective === "admin" && (
          <div className="flex items-center gap-3 text-[11px] text-[var(--pc-text-muted)]">
            <span className="inline-flex items-center gap-1.5">
              <span className="w-2 h-2 rounded-full bg-[var(--pc-info)]" aria-hidden="true" />
              Customer
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="w-2 h-2 rounded-full bg-[var(--pc-accent)]" aria-hidden="true" />
              Support
            </span>
          </div>
        )}
      </div>

      <div className="p-4 sm:p-5 flex flex-col">
        {messages.length === 0 ? (
          <p className="text-xs text-[var(--pc-text-muted)] m-0 text-center py-4">
            No messages yet.
          </p>
        ) : (
          messages.map((m, idx) => {
            const prev = idx > 0 ? messages[idx - 1] : undefined;
            const isContinuation = sameSpeaker(prev, m);
            const spacingClass = idx === 0 ? "" : isContinuation ? "mt-1.5" : "mt-4";
            const timestamp = formatDate(m.created);
            const prevTimestamp = prev ? formatDate(prev.created) : "";

            if (m.internal_note) {
              const authorLabel = m.author_email || m.author;
              return (
                <article
                  key={m.id}
                  aria-label={`Internal note by ${authorLabel}`}
                  className={`${spacingClass} w-full max-w-2xl mx-auto rounded-xl border border-dashed border-[var(--pc-warn)]/50 bg-[var(--pc-warn-soft)]/80 px-4 py-3 flex flex-col gap-1.5`}
                >
                  <div className="flex items-center justify-between gap-2 text-xs flex-wrap">
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="pc-chip pc-chip--warn">
                        <Lock size={11} aria-hidden="true" />
                        Internal note
                      </span>
                      <span className="font-medium text-[var(--pc-text)]">{authorLabel}</span>
                      <span className="text-[11px] text-[var(--pc-text-muted)]">
                        Hidden from customer
                      </span>
                    </div>
                    <span className="text-[11px] text-[var(--pc-text-muted)]">{timestamp}</span>
                  </div>
                  <div className="text-sm text-[var(--pc-text)] whitespace-pre-wrap break-words leading-relaxed">
                    {m.body}
                  </div>
                </article>
              );
            }

            const isSupport = m.author_role === "admin";
            const isRight = perspective === "admin" ? isSupport : !isSupport;
            const authorLabel =
              perspective === "admin"
                ? m.author_email || m.author
                : isSupport
                  ? "PocketContext Drop Support"
                  : "You";
            const roleLabel = isSupport ? "Support" : "Customer";

            const bubbleRadius = isRight
              ? isContinuation
                ? "rounded-2xl rounded-r-md"
                : "rounded-2xl rounded-tr-sm"
              : isContinuation
                ? "rounded-2xl rounded-l-md"
                : "rounded-2xl rounded-tl-sm";

            const bubbleTone = isSupport
              ? "border-[var(--pc-accent)]/35 bg-[var(--pc-accent-soft)]"
              : "border-[var(--pc-border)] bg-[var(--pc-surface)] shadow-2xs";

            return (
              <div
                key={m.id}
                className={`${spacingClass} flex items-start gap-2.5 ${isRight ? "flex-row-reverse" : "flex-row"}`}
              >
                {!isContinuation ? (
                  <div
                    aria-hidden="true"
                    className={`w-8 h-8 rounded-full shrink-0 flex items-center justify-center text-[11px] font-semibold mt-0.5 ${
                      isSupport
                        ? "bg-[var(--pc-accent)] text-[var(--pc-accent-text)]"
                        : "bg-[var(--pc-info-soft)] text-[var(--pc-info)] border border-[var(--pc-info)]/25"
                    }`}
                  >
                    {isSupport ? (
                      <ShieldCheck size={15} aria-hidden="true" />
                    ) : (
                      authorInitials(m.author_email || m.author)
                    )}
                  </div>
                ) : (
                  <div className="w-8 shrink-0" aria-hidden="true" />
                )}

                <div
                  className={`flex flex-col gap-1 min-w-0 max-w-[min(42rem,85%)] ${
                    isRight ? "items-end" : "items-start"
                  }`}
                >
                  {!isContinuation && (
                    <div
                      className={`flex items-center gap-1.5 text-xs flex-wrap px-1 ${
                        isRight ? "justify-end" : "justify-start"
                      }`}
                    >
                      {perspective === "admin" ? (
                        <>
                          <span className={`pc-chip ${isSupport ? "pc-chip--accent" : "pc-chip--info"}`}>
                            {roleLabel}
                          </span>
                          <span className="font-medium text-[var(--pc-text)]">{authorLabel}</span>
                        </>
                      ) : (
                        <>
                          <span className="font-semibold text-[var(--pc-text)]">{authorLabel}</span>
                          {isSupport && <span className="pc-chip pc-chip--accent">Support</span>}
                        </>
                      )}
                      <span className="text-[11px] text-[var(--pc-text-muted)]">· {timestamp}</span>
                    </div>
                  )}

                  <article
                    aria-label={`${roleLabel} message from ${authorLabel}`}
                    className={`border px-4 py-2.5 max-w-full ${bubbleRadius} ${bubbleTone}`}
                  >
                    <div className="text-sm text-[var(--pc-text)] whitespace-pre-wrap break-words leading-relaxed">
                      {m.body}
                    </div>
                    {isContinuation && timestamp !== prevTimestamp && (
                      <div className="text-[10px] text-[var(--pc-text-muted)] mt-1 text-right">
                        {timestamp}
                      </div>
                    )}
                  </article>
                </div>
              </div>
            );
          })
        )}
      </div>
    </section>
  );
}
