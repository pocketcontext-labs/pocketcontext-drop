import { useEffect, useRef, useState } from "react";
import { ChevronUp, LogOut, RotateCcw, Workflow } from "lucide-react";
import { api } from "./api";
import type { EnterpriseDemoInfo, Role } from "./dropApi";
import { Button } from "./components/ui/primitives";
import { showAllHelp, useHelpPrefs } from "./helpPrefs";
import { roleLabel } from "./AccountRoles";
import { viewHashes } from "./routes";

const DEMO_ROLES: { value: Role; label: string }[] = [
  { value: "user", label: "User" },
  { value: "builder", label: "Builder" },
  { value: "admin", label: "Admin" },
];

export default function AccountMenu({
  email,
  role,
  enterpriseDemo,
  switchingRole = false,
  onSwitchRole,
}: {
  email: string;
  role?: string;
  enterpriseDemo?: EnterpriseDemoInfo;
  switchingRole?: boolean;
  onSwitchRole?: (role: Role) => void;
}) {
  const [open, setOpen] = useState(false);
  const [resettingHelp, setResettingHelp] = useState(false);
  const prefs = useHelpPrefs();
  const container = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const words =
    email
      .split("@")[0]
      .split("+")[0]
      .match(/[\p{L}\p{N}]+/gu) || [];
  const initials = (
    words.length > 1
      ? words
          .slice(0, 1)
          .concat(words.slice(-1))
          .map((word) => word.charAt(0))
          .join("")
      : words[0]?.slice(0, 2) || "ME"
  ).toLocaleUpperCase();

  const handle = email.split("@")[0] || "Account";

  useEffect(() => {
    if (!open) return;
    function dismiss(event: PointerEvent) {
      if (!container.current?.contains(event.target as Node)) setOpen(false);
    }
    document.addEventListener("pointerdown", dismiss);
    return () => document.removeEventListener("pointerdown", dismiss);
  }, [open]);

  return (
    <div
      className="account-menu relative"
      ref={container}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) setOpen(false);
      }}
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          setOpen(false);
          trigger.current?.focus();
        }
      }}
    >
      <button
        type="button"
        className="account-trigger w-full flex items-center gap-2.5 px-2.5 py-2 rounded-lg border border-transparent bg-transparent text-left cursor-pointer hover:bg-[var(--pc-surface-subtle)] transition-colors"
        aria-label="Account menu"
        aria-expanded={open}
        ref={trigger}
        onClick={() => setOpen(!open)}
      >
        <span className="account-avatar w-8 h-8 rounded-full bg-[var(--pc-accent-soft)] text-[var(--pc-accent)] text-xs font-semibold inline-flex items-center justify-center shrink-0">
          {initials}
        </span>
        <span className="min-w-0 flex-1 leading-tight">
          <span className="block text-xs font-medium text-[var(--pc-text)] truncate">
            {handle}
          </span>
          {role && (
            <span className="block text-[11px] text-[var(--pc-text-muted)]">
              {roleLabel(role)}
              {enterpriseDemo?.enabled ? " · Demo" : ""}
            </span>
          )}
        </span>
        <ChevronUp
          size={14}
          aria-hidden="true"
          className={`shrink-0 text-[var(--pc-text-muted)] transition-transform ${open ? "rotate-180" : ""}`}
        />
      </button>
      {open && (
        <div className="account-dropdown absolute left-0 right-0 bottom-full mb-1.5 z-40 rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface)] p-3 shadow-lg space-y-2.5">
          <div className="text-[11px] text-[var(--pc-text-muted)] truncate" title={email}>
            {email}
          </div>
          {enterpriseDemo?.can_switch_role && onSwitchRole && (
            <div className="space-y-1.5 border-t border-[var(--pc-border)] pt-2">
              <div className="text-[11px] font-medium text-[var(--pc-text-muted)]">
                Enterprise Demo role
              </div>
              <div className="demo-role-switcher demo-role-switcher--menu" role="group" aria-label="Switch demo role in account menu">
                {DEMO_ROLES.map((item) => {
                  const active = role === item.value;
                  return (
                    <button
                      key={item.value}
                      type="button"
                      className={`demo-role-btn${active ? " is-active" : ""}`}
                      aria-pressed={active}
                      disabled={switchingRole || active}
                      onClick={() => {
                        setOpen(false);
                        onSwitchRole(item.value);
                      }}
                    >
                      {item.label}
                    </button>
                  );
                })}
              </div>
            </div>
          )}
          {role === "user" && !enterpriseDemo?.enabled && (
            <a
              href={viewHashes.developer}
              onClick={() => setOpen(false)}
              className="pc-btn pc-btn--secondary pc-btn--sm w-full no-underline"
            >
              <Workflow size={14} aria-hidden="true" />
              Flow &amp; Drop Enterprise
            </a>
          )}
          <Button
            variant="secondary"
            size="sm"
            className="w-full"
            disabled={resettingHelp}
            onClick={async () => {
              setResettingHelp(true);
              try {
                await showAllHelp();
                setOpen(false);
              } finally {
                setResettingHelp(false);
              }
            }}
          >
            <RotateCcw size={14} aria-hidden="true" />
            {prefs.hiddenHelp.length > 0
              ? `Reset help tips (${prefs.hiddenHelp.length})`
              : "Reset help tips"}
          </Button>
          <Button
            variant="secondary"
            size="sm"
            className="w-full"
            onClick={() => api.logout()}
          >
            <LogOut size={14} aria-hidden="true" />
            Sign out
          </Button>
        </div>
      )}
    </div>
  );
}
