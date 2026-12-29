import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import {
  Activity,
  BarChart3,
  Bell,
  BookOpen,
  Clock,
  CreditCard,
  HardDriveDownload,
  Inbox,
  LayoutGrid,
  LifeBuoy,
  LogOut,
  Menu,
  Moon,
  Package,
  Plug,
  Server,
  Store,
  Sun,
  Users,
  Workflow,
  X,
} from "lucide-react";
import { api, pb, type PublishedLegal, type SignInOptions } from "./api";
import UserDirectory from "./UserDirectory";
import {
  CreateWorkspace,
  OfficialCatalog,
  OfficialReleases,
} from "./Catalog";
import AdminApps from "./AdminApps";
import AdminNodes from "./AdminNodes";
import Waitlist, { isWaitlistLeave, waitlistHash } from "./Waitlist";
import AppPage from "./AppPage";
import Apps from "./Apps";
import AccountMenu from "./AccountMenu";
import Brand from "./Brand";
import CopyButton from "./CopyButton";
import Credits from "./Credits";
import FlowPage from "./FlowPage";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import { computeRunway, formatCredits } from "./creditRunway";
import Backups from "./Backups";
import InboxPage from "./Inbox";
import Schedules from "./Schedules";
import Connect from "./Connect";
import PushNotifications, { PushQuickBanner } from "./PushNotifications";
import Guide from "./Guide";
import Support from "./Support";
import AdminSupport, { IncidentsPanel } from "./AdminSupport";
import { seedHelpPrefs } from "./helpPrefs";
import { dropApi, type EnterpriseDemoInfo, type Me, type Role } from "./dropApi";
import { message } from "./errors";
import Login from "./Login";
import WorkspaceSignIn, { workspaceSignInRequest } from "./WorkspaceSignIn";
import { LegalDocument, publishedLegalDocument } from "./LegalDocument";
import { useColorScheme } from "./theme";
import { Button } from "./components/ui/primitives";
import { AppToastRegion } from "./components/ui/toast";
import {
  appRouteFromHash,
  browserNavigation,
  catalogProductFromHash,
  catalogProductHash,
  inviteEmailFromHash,
  isSigninHash,
  oauthTargetFromHash,
  peekLoginReturn,
  readEmailLoginLink,
  takeLoginReturn,
  viewFromHash,
  viewHashes,
  type View,
} from "./routes";

function subscribe(change: () => void) {
  return pb.authStore.onChange(change);
}
function identity() {
  return pb.authStore.isValid && pb.authStore.record?.collectionName === "users"
    ? pb.authStore.record.id
    : "";
}
function accountEmail() {
  const email = pb.authStore.record?.email;
  return typeof email === "string" ? email : "";
}
const currentSigninHash = () =>
  isSigninHash(location.hash) ? location.hash : "";

function ThemeButton({
  scheme,
  onToggle,
  compact = false,
}: {
  scheme: "light" | "dark";
  onToggle: () => void;
  compact?: boolean;
}) {
  const label = scheme === "dark" ? "Switch to light theme" : "Switch to dark theme";
  return (
    <Button
      variant="ghost"
      size={compact ? "icon" : "sm"}
      onClick={onToggle}
      aria-label={label}
      title={label}
      className={compact ? "" : "w-full justify-start"}
    >
      {scheme === "dark" ? (
        <Sun size={15} aria-hidden="true" />
      ) : (
        <Moon size={15} aria-hidden="true" />
      )}
      {!compact && <span>{scheme === "dark" ? "Light theme" : "Dark theme"}</span>}
    </Button>
  );
}

function Status({ children }: { children: React.ReactNode }) {
  const [scheme, setScheme] = useColorScheme();
  return (
    <main className="sign-in">
      <div className="sign-in-theme-btn">
        <ThemeButton
          scheme={scheme}
          onToggle={() => setScheme(scheme === "dark" ? "light" : "dark")}
          compact
        />
      </div>
      <section className="card">
        <Brand />
        <div className="mt-4">{children}</div>
      </section>
    </main>
  );
}

/** Email sign-in on Drop. */
function SignInGate({
  hash,
  options,
}: {
  options: SignInOptions;
  hash: string;
}) {
  const slug = catalogProductFromHash(hash);
  const targetProduct =
    slug && options.targetProduct?.product === slug
      ? options.targetProduct
      : null;
  return (
    <Login
      documents={options.legal}
      waitlistEnabled={options.waitlistEnabled ?? true}
      edition={options.edition}
      enterpriseOrg={options.enterpriseOrg}
      enterpriseDomains={options.enterpriseDomains}
      enterpriseDemo={options.enterpriseDemo}
      initialEmail={inviteEmailFromHash(hash)}
      betaEnrollment={!!inviteEmailFromHash(hash)}
      targetProduct={targetProduct}
    />
  );
}

function NotFound({ admin = false }: { admin?: boolean }) {
  return (
    <section className="panel space-y-2" aria-labelledby="not-found-title">
      <h2 id="not-found-title">Not found</h2>
      <p className="text-sm text-[var(--pc-text-muted)] m-0">
        This page does not exist.{" "}
        <a href={admin ? viewHashes["admin-users"] : viewHashes.apps}>
          {admin ? "Go to Users" : "Go to your apps"}
        </a>
        .
      </p>
    </section>
  );
}

const DEMO_ROLE_OPTIONS: { value: Role; label: string }[] = [
  { value: "user", label: "User" },
  { value: "builder", label: "Builder" },
  { value: "admin", label: "Admin" },
];

const ADMIN_ONLY_VIEWS = new Set<View>([
  "admin-apps",
  "admin-releases",
  "admin-waitlist",
  "admin-users",
  "admin-nodes",
  "admin-support",
  "admin-incidents",
]);

const CUSTOMER_ONLY_VIEWS = new Set<View>([
  "apps",
  "inbox",
  "app",
  "catalog",
  "developer",
  "custom-new",
  "backups",
  "schedules",
  "support",
  "incidents",
]);

function DemoRoleBar({
  me,
  demo,
  switching,
  switchError,
  onSwitchRole,
}: {
  me: Me;
  demo: EnterpriseDemoInfo;
  switching: boolean;
  switchError: string;
  onSwitchRole: (role: Role) => void;
}) {
  const domainList = (demo.domains ?? []).map((d) => `@${d}`).join(", ");
  const label = demo.org_name
    ? `${demo.org_name}${domainList ? ` · ${domainList}` : ""}`
    : domainList || "Demo";
  return (
    <div className="demo-topbar" role="region" aria-label="Enterprise Demo controls">
      <div className="demo-topbar-meta">
        <span className="demo-badge">Enterprise Demo</span>
        <span className="demo-topbar-org">{label}</span>
      </div>
      <div className="demo-topbar-actions">
        {demo.can_switch_role && (
          <div
            className="demo-role-switcher"
            role="group"
            aria-label="Switch demo role"
          >
            {DEMO_ROLE_OPTIONS.map((item) => {
              const active = me.role === item.value;
              return (
                <button
                  key={item.value}
                  type="button"
                  className={`demo-role-btn${active ? " is-active" : ""}`}
                  aria-pressed={active}
                  disabled={switching || active}
                  onClick={() => onSwitchRole(item.value)}
                >
                  {item.label}
                </button>
              );
            })}
          </div>
        )}
        {switchError && (
          <span role="alert" className="demo-switch-error">
            {switchError}
          </span>
        )}
      </div>
    </div>
  );
}

function DemoOnboardingBanner({
  me,
  demo,
  dismissed,
  onDismiss,
}: {
  me: Me;
  demo: EnterpriseDemoInfo;
  dismissed: boolean;
  onDismiss: () => void;
}) {
  const domainList = (demo.domains ?? []).map((d) => `@${d}`).join(", ");
  const demoUrl = typeof window !== "undefined" ? window.location.origin : "";
  return (
    <div className="demo-banners">
      {me.admin && demo.can_switch_role && (
        <div className="panel demo-admin-notice" role="status">
          <strong>Admin view</strong>
          <span>
            {" · "}
            Admins inspect and govern the fleet rather than creating new apps. Your existing apps keep running and appear in Apps below — switch to <strong>Builder</strong> or <strong>User</strong> above to create or manage your own apps.
          </span>
        </div>
      )}
      {!dismissed && (
        <div className="panel demo-onboarding-banner" role="region" aria-label="Enterprise Demo guide">
          <div className="demo-onboarding-copy">
            <div className="demo-onboarding-header">
              <strong>
                {demo.org_name ? `${demo.org_name} · Drop Enterprise Demo` : "Drop Enterprise Demo"}
              </strong>
              {domainList && (
                <span className="quiet">
                  Colleagues with <code>{domainList}</code> can sign in instantly with a 6-digit code. Evaluation demo — not for production data.
                </span>
              )}
            </div>
            <div className="demo-onboarding-roles">
              <span><strong>User:</strong> install catalog apps</span>
              <span><strong>Builder:</strong> deploy custom Flow workflows &amp; apps</span>
              <span><strong>Admin:</strong> inspect fleet, suspend apps, triage incidents &amp; review fleet usage</span>
            </div>
          </div>
          <div className="demo-onboarding-actions">
            {demoUrl && <CopyButton text={demoUrl} label="Copy demo link" />}
            <button
              type="button"
              className="secondary demo-dismiss-btn"
              aria-label="Dismiss Enterprise Demo guide"
              onClick={onDismiss}
            >
              Hide
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

function Workspace({
  fromSignIn,
  view,
  hash,
  legal,
  scheme,
  onToggleScheme,
}: {
  fromSignIn: boolean;
  view: View;
  hash: string;
  legal?: PublishedLegal;
  scheme: "light" | "dark";
  onToggleScheme: () => void;
}) {
  const email = accountEmail();
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [me, setMe] = useState<Me | null>(null);
  const [meFailed, setMeFailed] = useState(false);
  const [switchingRole, setSwitchingRole] = useState(false);
  const [switchRoleError, setSwitchRoleError] = useState("");
  const [demoBannerDismissed, setDemoBannerDismissed] = useState(false);
  const drawerCloseRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    setDrawerOpen(false);
  }, [hash]);

  useEffect(() => {
    if (!drawerOpen) return;
    drawerCloseRef.current?.focus();
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setDrawerOpen(false);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [drawerOpen]);

  useEffect(() => {
    let active = true;
    dropApi.me().then(
      (value) => {
        if (!active) return;
        seedHelpPrefs(value.hidden_help);
        if (fromSignIn && value.admin) location.hash = viewHashes["admin-users"];
        setMe(value);
      },
      () => {
        if (active) setMeFailed(true);
      },
    );
    return () => {
      active = false;
    };
  }, [fromSignIn]);

  useEffect(() => {
    if (!me) return;
    let active = true;
    let debounceTimer: ReturnType<typeof setTimeout> | undefined;
    const stops: Array<() => void> = [];
    const update = () => {
      void dropApi
        .me()
        .then((next) => {
          if (active) setMe(next);
        })
        .catch(() => {});
    };
    const scheduleUpdate = () => {
      if (!active || document.hidden) return;
      clearTimeout(debounceTimer);
      debounceTimer = setTimeout(() => {
        if (active) update();
      }, 300);
    };
    const onVisibility = () => {
      if (active && !document.hidden) update();
    };
    if (!me.admin && typeof api.watchInbox === "function") {
      void api
        .watchInbox(scheduleUpdate)
        .then((stop) => {
          if (active) stops.push(stop);
          else stop();
        })
        .catch(() => {});
    }
    const timer = window.setInterval(() => {
      if (!document.hidden) update();
    }, 30_000);
    window.addEventListener("drop-credits-changed", update);
    window.addEventListener("drop-badges-changed", update);
    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("online", onVisibility);
    const topics: Array<"drop_support" | "drop_incidents"> =
      me.admin || me.role === "builder"
        ? ["drop_support", "drop_incidents"]
        : ["drop_support"];
    if (typeof api.watchCustomTopic === "function") {
      for (const topic of topics) {
        void api
          .watchCustomTopic(topic, scheduleUpdate)
          .then((stop) => {
            if (active) stops.push(stop);
            else stop();
          })
          .catch(() => {});
      }
    }
    return () => {
      active = false;
      clearTimeout(debounceTimer);
      window.clearInterval(timer);
      window.removeEventListener("drop-credits-changed", update);
      window.removeEventListener("drop-badges-changed", update);
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("online", onVisibility);
      for (const stop of stops) stop();
    };
  }, [me?.id, me?.admin, me?.role]);

  const handleSwitchDemoRole = async (nextRole: Role) => {
    if (!me?.enterprise_demo?.can_switch_role || switchingRole || me.role === nextRole) return;
    setSwitchingRole(true);
    setSwitchRoleError("");
    try {
      const res = await dropApi.demoSetRole(nextRole);
      setMe(res.me);
      void api.refreshSession(true).catch(() => {});
      if (nextRole === "admin" && CUSTOMER_ONLY_VIEWS.has(view)) {
        location.hash = viewHashes["admin-apps"];
      } else if (nextRole !== "admin" && ADMIN_ONLY_VIEWS.has(view)) {
        location.hash = viewHashes.apps;
      } else if (nextRole === "user" && (view === "custom-new" || view === "incidents")) {
        location.hash = viewHashes.apps;
      }
    } catch (e) {
      setSwitchRoleError(message(e));
    } finally {
      setSwitchingRole(false);
    }
  };

  if (!me) {
    return (
      <Status>
        {meFailed ? (
          <p role="alert" className="error m-0">
            Could not load your account. Reload the page to retry.
          </p>
        ) : (
          <p role="status" className="text-sm text-[var(--pc-text-muted)] m-0">
            Loading account…
          </p>
        )}
      </Status>
    );
  }

  const defaultPage =
    ["", "#/", "#/login", "#/account"].includes(hash) ||
    hash.startsWith("#/invite?");
  let page;
  const developer = me.role === "builder";
  const metered = me.billing_mode === "metered";
  const app = view === "app" ? appRouteFromHash(hash) : null;
  if (me.admin) {
    if (view === "admin-releases") page = <OfficialReleases />;
    else if (view === "admin-apps") page = <AdminApps billingMode={me.billing_mode} />;
    else if (defaultPage || view === "admin-waitlist" || view === "admin-users")
      page = <UserDirectory me={me} waiting={view === "admin-waitlist"} />;
    else if (view === "admin-nodes")
      page = <AdminNodes demoAdmin={Boolean(me.enterprise_demo?.demo_admin)} />;
    else if (view === "admin-support") page = <AdminSupport hash={hash} initialTab="tickets" badges={me.badges} />;
    else if (view === "admin-incidents") page = <AdminSupport hash={hash} initialTab="incidents" badges={me.badges} />;
    else if (view === "credits")
      page = <Credits admin legal={legal} enterpriseDemo={me.enterprise_demo} billingMode={me.billing_mode} />;
    else if (view === "connect") page = <Connect />;
    else if (view === "notifications") page = <PushNotifications role={me.role} />;
    else if (view === "guide") page = <Guide hash={hash} billingMode={me.billing_mode} admin />;
    else page = <NotFound admin />;
  } else if (
    view === "admin-apps" ||
    view === "admin-releases" ||
    view === "admin-waitlist" ||
    view === "admin-users" ||
    view === "admin-nodes" ||
    view === "admin-support" ||
    view === "admin-incidents"
  ) {
    page = <NotFound />;
  } else if (view === "incidents") {
    const incParams = new URLSearchParams(hash.split("?")[1]);
    page = developer ? (
      <section className="flex flex-col gap-4" aria-labelledby="dev-incidents-title">
        <div>
          <div className="flex items-center gap-1.5">
            <h1 id="dev-incidents-title" className="m-0">Custom app incidents</h1>
            <Help topic="incidents" />
          </div>
          <p className="quiet m-0 mt-1">
            Runtime, memory, storage, and schedule incidents detected for your custom apps.
          </p>
        </div>
        <PageExplainer
          id={helpIds.page("incidents")}
          topic="incidents"
          title="How Incidents work"
        />
        <PushQuickBanner context="incidents" />
        <IncidentsPanel
          mode="builder"
          focusIncidentId={incParams.get("incident") || ""}
        />
      </section>
    ) : (
      <NotFound />
    );
  } else if (view === "support") {
    page = <Support hash={hash} billingMode={me.billing_mode} />;
  } else if (view === "guide") {
    page = <Guide hash={hash} billingMode={me.billing_mode} />;
  } else if (view === "custom-new") {
    page = developer ? (
      <CreateWorkspace privateBuild credits={me.credits} />
    ) : (
      <NotFound />
    );
  } else if (view === "developer") {
    page = (
      <FlowPage
        builder={developer}
        edition={me.edition}
        billingMode={me.billing_mode}
        enterpriseDemo={me.enterprise_demo}
        onSwitchRole={(nextRole) => void handleSwitchDemoRole(nextRole)}
      />
    );
  } else if (view === "inbox") {
    const inboxParams = new URLSearchParams(hash.split("?")[1]);
    page = (
      <InboxPage
        initialApp={inboxParams.get("app") || ""}
        initialItem={inboxParams.get("item") || ""}
        developer={developer}
        enterprise={me.edition === "enterprise" || me.edition === "enterprise_demo" || me.billing_mode === "metered"}
      />
    );
  } else if (view === "backups") {
    page = (
      <Backups
        key={hash}
        initialApp={new URLSearchParams(hash.split("?")[1]).get("app") || ""}
        developer={developer}
        billingMode={me.billing_mode}
      />
    );
  } else if (view === "schedules") {
    page = (
      <Schedules
        key={hash}
        initialApp={new URLSearchParams(hash.split("?")[1]).get("app") || ""}
        developer={developer}
        enterprise={me.edition === "enterprise" || me.edition === "enterprise_demo" || me.billing_mode === "metered"}
      />
    );
  } else if (view === "credits") {
    page = <Credits admin={false} legal={legal} enterpriseDemo={me.enterprise_demo} billingMode={me.billing_mode} />;
  } else if (view === "connect") {
    page = <Connect />;
  } else if (view === "notifications") {
    page = <PushNotifications role={me.role} />;
  } else if (view === "catalog") {
    const selectedProduct = catalogProductFromHash(hash);
    page = (
      <OfficialCatalog
        releaseSelection={developer}
        credits={me.credits}
        enterprise={me.edition === "enterprise" || me.edition === "enterprise_demo" || me.billing_mode === "metered"}
        selectedProduct={selectedProduct}
        onSelectProduct={(product, replace) => {
          const nextHash = product
            ? catalogProductHash(product)
            : viewHashes.catalog;
          if (location.hash === nextHash) return;
          if (replace) {
            history.replaceState(
              null,
              "",
              location.pathname + location.search + nextHash,
            );
            window.dispatchEvent(new Event("hashchange"));
          } else {
            location.hash = nextHash;
          }
        }}
      />
    );
  } else if (app) {
    page = (
      <AppPage
        key={app.id}
        id={app.id}
        tab={app.tab}
        canDeployBinary={developer}
        billingMode={me.billing_mode}
      />
    );
  } else {
    page = (
      <Apps
        developer={developer}
        credits={me.credits}
        enterpriseDemo={me.enterprise_demo}
        billingMode={me.billing_mode}
      />
    );
  }

  const navItems: {
    href: string;
    label: string;
    active: boolean;
    icon: React.ReactNode;
    badge?: number;
    badgeTone?: "accent" | "alert" | "review";
    pill?: string;
  }[] = me.admin
    ? [
        {
          href: viewHashes["admin-users"],
          label: "Users",
          active:
            view === "admin-users" || defaultPage || view === "admin-waitlist",
          icon: <Users size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes["admin-apps"],
          label: "Apps",
          active: view === "admin-apps",
          icon: <LayoutGrid size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes["admin-releases"],
          label: "Releases",
          active: view === "admin-releases",
          icon: <Package size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes["admin-nodes"],
          label: "Nodes",
          active: view === "admin-nodes",
          icon: <Server size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes["admin-support"],
          label: "Support",
          active: view === "admin-support",
          icon: <LifeBuoy size={16} aria-hidden="true" />,
          badge: me.badges?.support_open ?? 0,
        },
        {
          href: viewHashes["admin-incidents"],
          label: "Incidents",
          active: view === "admin-incidents",
          icon: <Activity size={16} aria-hidden="true" />,
          badge: me.badges?.incidents_open ?? 0,
          badgeTone: "alert",
        },
        {
          href: viewHashes.credits,
          label: metered ? "Usage" : "Credits",
          active: view === "credits",
          icon: metered ? (
            <BarChart3 size={16} aria-hidden="true" />
          ) : (
            <CreditCard size={16} aria-hidden="true" />
          ),
        },
        {
          href: viewHashes.connect,
          label: "Connect",
          active: view === "connect",
          icon: <Plug size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes.notifications,
          label: "Notifications",
          active: view === "notifications",
          icon: <Bell size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes.guide,
          label: "Guide",
          active: view === "guide",
          icon: <BookOpen size={16} aria-hidden="true" />,
        },
      ]
    : [
        {
          href: viewHashes.apps,
          label: "Apps",
          active: view === "apps" || view === "app" || view === "custom-new",
          icon: <LayoutGrid size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes.inbox,
          label: "Inbox",
          active: view === "inbox",
          icon: <Inbox size={16} aria-hidden="true" />,
          badge: me.badges?.inbox_open ?? 0,
          badgeTone: "review",
        },
        {
          href: viewHashes.catalog,
          label: "Catalog",
          active: view === "catalog",
          icon: <Store size={16} aria-hidden="true" />,
        },
        ...(!developer
          ? [
              {
                href: viewHashes.developer,
                label: "Flow",
                active: view === "developer",
                icon: <Workflow size={16} aria-hidden="true" />,
                pill: "n8n → AI",
              },
            ]
          : []),
        {
          href: viewHashes.credits,
          label: metered ? "Usage" : "Credits",
          active: view === "credits",
          icon: metered ? (
            <BarChart3 size={16} aria-hidden="true" />
          ) : (
            <CreditCard size={16} aria-hidden="true" />
          ),
        },
        {
          href: viewHashes.backups,
          label: "Backups",
          active: view === "backups",
          icon: <HardDriveDownload size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes.schedules,
          label: "Schedules",
          active: view === "schedules",
          icon: <Clock size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes.connect,
          label: "Connect",
          active: view === "connect",
          icon: <Plug size={16} aria-hidden="true" />,
        },
        {
          href: viewHashes.notifications,
          label: "Notifications",
          active: view === "notifications",
          icon: <Bell size={16} aria-hidden="true" />,
        },
        ...(developer
          ? [
              {
                href: viewHashes.incidents,
                label: "Incidents",
                active: view === "incidents",
                icon: <Activity size={16} aria-hidden="true" />,
                badge: me.badges?.incidents_open ?? 0,
                badgeTone: "alert" as const,
              },
            ]
          : []),
        {
          href: viewHashes.support,
          label: "Support",
          active: view === "support",
          icon: <LifeBuoy size={16} aria-hidden="true" />,
          badge: me.badges?.support_waiting_on_user ?? 0,
        },
        {
          href: viewHashes.guide,
          label: "Guide",
          active: view === "guide",
          icon: <BookOpen size={16} aria-hidden="true" />,
        },
      ];

  const totalBadges = navItems.reduce((sum, item) => sum + (item.badge ?? 0), 0);
  const hasAlertBadge = navItems.some(
    (item) => item.badgeTone === "alert" && (item.badge ?? 0) > 0,
  );
  const formatBadge = (n: number) => (n > 99 ? "99+" : String(n));

  const resolvedEmail = email || me.email || "";

  const renderNav = (onSelect?: () => void) => (
    <nav className="flex flex-col gap-1" aria-label="Pages">
      {navItems.map((item) => (
        <a
          key={item.href}
          href={item.href}
          className="drop-nav-item"
          aria-current={item.active ? "page" : undefined}
          onClick={onSelect}
        >
          {item.icon}
          <span>{item.label}</span>
          {item.pill && !(item.badge && item.badge > 0) && (
            <span className="drop-nav-pill">{item.pill}</span>
          )}
          {(item.badge ?? 0) > 0 && (
            <span
              className={`drop-nav-badge${
                item.badgeTone === "alert"
                  ? " drop-nav-badge--alert"
                  : item.badgeTone === "review"
                    ? " drop-nav-badge--review"
                    : ""
              }`}
              aria-label={`${item.badge} pending`}
            >
              {formatBadge(item.badge!)}
            </span>
          )}
        </a>
      ))}
    </nav>
  );

  return (
    <div className="app">
      {/* Desktop Sticky Sidebar (hidden immediately via CSS on narrow viewports) */}
      <aside className="drop-sidebar hidden md:flex md:flex-col">
        <div className="p-4 border-b border-[var(--pc-border)] flex items-center justify-between">
          <Brand />
        </div>
        <div className="flex-1 overflow-y-auto p-3">{renderNav()}</div>
        <div className="p-3 border-t border-[var(--pc-border)] space-y-1.5">
          <ThemeButton scheme={scheme} onToggle={onToggleScheme} />
          <AccountMenu
            email={resolvedEmail}
            role={me.role}
            enterpriseDemo={me.enterprise_demo}
            switchingRole={switchingRole}
            onSwitchRole={(nextRole) => void handleSwitchDemoRole(nextRole)}
          />
        </div>
      </aside>

      {/* Mobile Slide-Over Navigation Drawer */}
      {drawerOpen && (
        <div
          className="md:hidden fixed inset-0 z-50 flex"
          data-pc-scroll-lock="true"
          role="dialog"
          aria-modal="true"
          aria-label="Navigation menu"
        >
          <div
            className="fixed inset-0 bg-black/50 backdrop-blur-[2px]"
            onClick={() => setDrawerOpen(false)}
          />
          <aside className="relative z-10 w-72 max-w-[85vw] h-full bg-[var(--pc-surface)] border-r border-[var(--pc-border)] flex flex-col shadow-2xl">
            <div className="p-4 border-b border-[var(--pc-border)] flex items-center justify-between gap-2">
              <Brand />
              <button
                ref={drawerCloseRef}
                type="button"
                className="pc-btn pc-btn--ghost pc-btn--icon"
                aria-label="Close navigation"
                onClick={() => setDrawerOpen(false)}
              >
                <X size={16} aria-hidden="true" />
              </button>
            </div>
            <div className="flex-1 overflow-y-auto p-3">
              {renderNav(() => setDrawerOpen(false))}
            </div>
            <div className="p-3 border-t border-[var(--pc-border)] space-y-2">
              <ThemeButton scheme={scheme} onToggle={onToggleScheme} />
              {resolvedEmail && (
                <div className="px-2.5 pt-1 text-xs text-[var(--pc-text-muted)] break-all">
                  {resolvedEmail}
                </div>
              )}
              <Button
                variant="secondary"
                size="sm"
                className="w-full"
                onClick={() => {
                  setDrawerOpen(false);
                  api.logout();
                }}
              >
                <LogOut size={14} aria-hidden="true" />
                Sign out
              </Button>
            </div>
          </aside>
        </div>
      )}

      {/* Main Column */}
      <div className="drop-main-column">
        {/* Mobile Sticky Top Bar */}
        <header className="drop-mobile-topbar md:hidden">
          <div className="flex items-center gap-2 min-w-0">
            <span className="relative inline-flex">
              <Button
                variant="ghost"
                size="icon"
                aria-label="Open navigation"
                aria-expanded={drawerOpen}
                onClick={() => setDrawerOpen(true)}
              >
                <Menu size={18} aria-hidden="true" />
              </Button>
              {totalBadges > 0 && (
                <span
                  className={`drop-menu-badge${hasAlertBadge ? " drop-menu-badge--alert" : ""}`}
                  aria-hidden="true"
                >
                  {formatBadge(totalBadges)}
                </span>
              )}
            </span>
            <Brand />
          </div>
          <div className="flex items-center gap-1 shrink-0">
            <ThemeButton scheme={scheme} onToggle={onToggleScheme} compact />
          </div>
        </header>

        {me.enterprise_demo?.enabled && (
          <DemoRoleBar
            me={me}
            demo={me.enterprise_demo}
            switching={switchingRole}
            switchError={switchRoleError}
            onSwitchRole={(nextRole) => void handleSwitchDemoRole(nextRole)}
          />
        )}

        <main className="content">
          {me.enterprise_demo?.enabled && (
            <DemoOnboardingBanner
              me={me}
              demo={me.enterprise_demo}
              dismissed={demoBannerDismissed}
              onDismiss={() => setDemoBannerDismissed(true)}
            />
          )}
          {view !== "credits" &&
            !me.admin &&
            !metered &&
            me.credits &&
            (!me.enterprise_demo?.enabled || me.credits.blocked || me.credits.balance < 0) &&
            (() => {
              const c = me.credits;
              const runway = computeRunway(c);
              const floorLabel = `${c.overdraft_limit.toLocaleString()} credits`;
              if (c.blocked) {
                return (
                  <div
                    className="panel credit-banner credit-banner-alert"
                    role="alert"
                  >
                    <div className="credit-banner-body">
                      <strong>Apps paused · −{floorLabel} limit reached</strong>
                      <span>
                        {" · "}
                        Balance is {formatCredits(c.balance)} credits. Running
                        apps are paused while S3 storage continues to accrue
                        daily. Add credits to bring your balance above 0 credits
                        to resume.
                      </span>
                    </div>
                    <a className="credit-banner-action" href={viewHashes.credits}>
                      Add credits
                    </a>
                  </div>
                );
              }
              if (c.balance < 0) {
                return (
                  <div
                    className="panel credit-banner credit-banner-warn"
                    role="status"
                  >
                    <div className="credit-banner-body">
                      <strong>
                        Negative balance: {formatCredits(c.balance)} credits
                      </strong>
                      <span>
                        {" · "}
                        {formatCredits(runway.availableMicrocredits)} credits
                        left before apps pause at −{floorLabel}
                        {runway.label ? (
                          <>
                            {" "}
                            · <strong>{runway.label}</strong>
                          </>
                        ) : null}
                        . Any negative balance is deducted from your next top-up.
                      </span>
                    </div>
                    <a className="credit-banner-action" href={viewHashes.credits}>
                      Add credits
                    </a>
                  </div>
                );
              }
              if (c.balance === 0 && c.overdraft_limit > 0) {
                return (
                  <div className="panel credit-banner" role="status">
                    <div className="credit-banner-body">
                      <strong>Balance: 0 credits</strong>
                      <span>
                        {" · "}
                        You can try Drop with up to {floorLabel} of negative
                        balance before buying credits
                        {runway.label ? (
                          <>
                            {" "}
                            · <strong>{runway.label}</strong>
                          </>
                        ) : null}
                        . Any amount used is deducted from your first top-up.
                      </span>
                    </div>
                    <a className="credit-banner-action" href={viewHashes.credits}>
                      Buy or manage credits
                    </a>
                  </div>
                );
              }
              if (runway.label) {
                return (
                  <div className="panel credit-banner" role="status">
                    <div className="credit-banner-body">
                      <strong>{runway.label}</strong>
                      <span>
                        {" · "}
                        Balance: {formatCredits(c.balance)} credits
                        {c.overdraft_limit > 0
                          ? ` + ${floorLabel} negative balance allowance`
                          : ""}
                        .
                      </span>
                    </div>
                    <a className="credit-banner-action" href={viewHashes.credits}>
                      Manage credits
                    </a>
                  </div>
                );
              }
              return null;
            })()}
          {page}
        </main>
      </div>
    </div>
  );
}

export default function App() {
  const [scheme, setScheme] = useColorScheme();
  const toggleScheme = () => setScheme(scheme === "dark" ? "light" : "dark");

  const signedIn = useSyncExternalStore(subscribe, identity, () => "");
  const initialIdentity = useRef(signedIn);
  useEffect(() => {
    if (!signedIn) initialIdentity.current = "";
  }, [signedIn]);
  const [emailLink, setEmailLink] = useState(() => readEmailLoginLink());
  const [view, setView] = useState(() => viewFromHash(location.hash));
  const [hash, setHash] = useState(() => location.hash);
  const [signinHash, setSigninHash] = useState(currentSigninHash);
  const [returning, setReturning] = useState(false);
  const [checkFailed, setCheckFailed] = useState(false);
  const [checkAttempt, setCheckAttempt] = useState(0);
  const oauthTarget = signinHash ? oauthTargetFromHash(signinHash) : null;
  const unauthDeepLinkSlug = signedIn
    ? ""
    : emailLink
      ? catalogProductFromHash(peekLoginReturn() || "")
      : catalogProductFromHash(hash);

  const [options, setOptions] = useState<SignInOptions | null>(null);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let active = true;
    setFailed(false);
    const load = unauthDeepLinkSlug
      ? api.loginMode(unauthDeepLinkSlug)
      : api.loginMode();
    load.then(
      (value) => {
        if (active) setOptions(value);
      },
      () => {
        if (active) setFailed(true);
      },
    );
    return () => {
      active = false;
    };
  }, [attempt, unauthDeepLinkSlug]);
  useEffect(() => {
    const receive = () => {
      const link = readEmailLoginLink();
      if (link) setEmailLink(link);
      setSigninHash(currentSigninHash());
      setView(viewFromHash(location.hash));
      setHash(location.hash);
    };
    window.addEventListener("hashchange", receive);
    const onSWMessage = (event: MessageEvent) => {
      const data = event.data as { type?: unknown; hash?: unknown } | null;
      if (data?.type === "drop-navigate" && typeof data.hash === "string" && data.hash.startsWith("#/")) {
        if (location.hash !== data.hash) {
          location.hash = data.hash;
        }
      }
    };
    const sw = typeof navigator !== "undefined" ? navigator.serviceWorker : undefined;
    sw?.addEventListener?.("message", onSWMessage);
    let lastSWUpdate = 0;
    const checkSWUpdate = () => {
      if (!sw?.getRegistration || document.visibilityState === "hidden") return;
      const now = Date.now();
      if (now - lastSWUpdate < 60_000) return;
      lastSWUpdate = now;
      void sw
        .getRegistration()
        .then((reg) => reg?.update?.())
        .catch(() => {});
    };
    checkSWUpdate();
    const onVisibility = () => {
      if (document.visibilityState === "visible") checkSWUpdate();
    };
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      window.removeEventListener("hashchange", receive);
      sw?.removeEventListener?.("message", onSWMessage);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, []);
  // The link's credentials never stay in the address bar.
  useEffect(() => {
    if (emailLink)
      history.replaceState(
        null,
        "",
        location.pathname + location.search + "#/login",
      );
  }, [emailLink]);
  // Opening the reader, or coming back to it, renews the sign-in (throttled);
  // a rejected token signs out, as any other request would.
  useEffect(() => {
    if (!signedIn || emailLink || oauthTarget) return;
    const renew = () => void api.refreshSession().catch(() => {});
    renew();
    window.addEventListener("focus", renew);
    return () => window.removeEventListener("focus", renew);
  }, [signedIn, emailLink, oauthTarget]);
  // An unusable return target is ignored, never followed.
  useEffect(() => {
    if (!signinHash || oauthTarget) return;
    history.replaceState(null, "", location.pathname + location.search + "#/");
    setSigninHash("");
  }, [signinHash, oauthTarget]);
  // The stored token only looks valid until the server agrees; without this
  // check a rejected token would bounce between consent and this route.
  useEffect(() => {
    if (!oauthTarget || !signedIn || emailLink) return;
    let active = true;
    setCheckFailed(false);
    api.refreshSession(true).then(
      () => {
        if (active) browserNavigation.replace(oauthTarget);
      },
      () => {
        if (active) setCheckFailed(true);
      },
    );
    return () => {
      active = false;
    };
  }, [oauthTarget, signedIn, emailLink, checkAttempt]);

  const legalDocument = publishedLegalDocument(hash);
  let body: React.ReactNode;
  if (legalDocument) {
    body = <LegalDocument html={legalDocument} />;
  } else if (!options) {
    body = (
      <Status>
        {failed ? (
          <div className="space-y-3">
            <p role="alert" className="error m-0">
              Unable to load sign-in options. Please try again.
            </p>
            <Button
              variant="primary"
              onClick={() => setAttempt((value) => value + 1)}
            >
              Try again
            </Button>
          </div>
        ) : (
          <p role="status" className="text-sm text-[var(--pc-text-muted)] m-0">
            Loading sign-in options…
          </p>
        )}
      </Status>
    );
  } else if (hash === waitlistHash || isWaitlistLeave(hash)) {
    body = (
      <Waitlist
        key={hash}
        hash={hash}
        waitlistEnabled={options.waitlistEnabled ?? true}
      />
    );
  } else if (returning) {
    body = (
      <Status>
        <p role="status" className="text-sm text-[var(--pc-text-muted)] m-0">
          Returning to the connection request…
        </p>
      </Status>
    );
  } else if (emailLink) {
    const pendingReturn = peekLoginReturn();
    const pendingSlug = pendingReturn ? catalogProductFromHash(pendingReturn) : "";
    const targetProduct =
      pendingSlug && options.targetProduct?.product === pendingSlug
        ? options.targetProduct
        : null;
    body = (
      <Login
        key={emailLink.otpId}
        emailLink={emailLink}
        documents={options.legal}
        targetProduct={targetProduct}
        onComplete={() => {
          const target = takeLoginReturn();
          const oauth = target && oauthTargetFromHash(target);
          if (oauth) {
            setReturning(true);
            browserNavigation.replace(oauth);
            return;
          }
          history.replaceState(null, "", location.pathname + (target ?? "#/"));
          setView(viewFromHash(target ?? ""));
          setHash(target ?? "");
          setEmailLink(null);
        }}
      />
    );
  } else if (!signedIn) {
    body = <SignInGate options={options} hash={hash} />;
  } else {
    const workspaceRequest = workspaceSignInRequest(
      new URLSearchParams(location.search),
    );
    if (workspaceRequest && !oauthTarget) {
      body = (
        <Status>
          <WorkspaceSignIn
            key={signedIn}
            request={workspaceRequest}
            account={signedIn}
            email={accountEmail()}
          />
        </Status>
      );
    } else if (oauthTarget) {
      body = (
        <Status>
          {checkFailed ? (
            <div className="space-y-3">
              <p role="alert" className="error m-0">
                Unable to check your sign-in. Please try again.
              </p>
              <Button
                variant="primary"
                onClick={() => setCheckAttempt((value) => value + 1)}
              >
                Try again
              </Button>
            </div>
          ) : (
            <p role="status" className="text-sm text-[var(--pc-text-muted)] m-0">
              Returning to the connection request…
            </p>
          )}
        </Status>
      );
    } else {
      // Remount per session so no state survives a change of identity.
      body = (
        <Workspace
          key={signedIn}
          fromSignIn={signedIn !== initialIdentity.current}
          view={view}
          hash={hash}
          legal={options.legal}
          scheme={scheme}
          onToggleScheme={toggleScheme}
        />
      );
    }
  }

  return (
    <>
      {body}
      <AppToastRegion />
    </>
  );
}
