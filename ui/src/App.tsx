import { closeOnBackdropClick } from "./dialog";
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, pb, type PublishedLegal, type SignInOptions } from "./api";
import UserDirectory from "./UserDirectory";
import {CreateWorkspace,OfficialCatalog,OfficialReleases} from "./Catalog";
import AdminNodes from "./AdminNodes";
import Waitlist, {isWaitlistLeave, waitlistHash} from "./Waitlist";
import AppPage from "./AppPage";
import Apps from "./Apps";
import AccountMenu from "./AccountMenu";
import Brand from "./Brand";
import Credits from "./Credits";
import { computeRunway, formatCredits, formatEuro } from "./creditRunway";
import Backups from "./Backups";
import Schedules from "./Schedules";
import Connect from "./Connect";
import { dropApi, type Me } from "./dropApi";
import Login from "./Login";
import WorkspaceSignIn, { workspaceSignInRequest } from "./WorkspaceSignIn";
import { LegalDocument, publishedLegalDocument } from "./LegalDocument";
import {
  appRouteFromHash,
  browserNavigation,
  inviteEmailFromHash,
  isSigninHash,
  oauthTargetFromHash,
  readEmailLoginLink,
  takeLoginReturn,
  viewFromHash,
  viewHashes,
  type View,
} from "./routes";

function NavIcon({ path }: { path: string }) {
  return <svg className="nav-icon" aria-hidden="true" viewBox="0 0 24 24"
    fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
    <path d={path} />
  </svg>;
}

const mobileNav = window.matchMedia?.("(max-width: 640px)");
function subscribeMobileNav(notify: () => void) {
  mobileNav?.addEventListener("change", notify);
  return () => mobileNav?.removeEventListener("change", notify);
}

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

function Status({ children }: { children: React.ReactNode }) {
  return (
    <main className="sign-in">
      <section className="card">
        <Brand />
        {children}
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
  return (
    <Login
      documents={options.legal}
      waitlistEnabled={options.waitlistEnabled ?? true}
      initialEmail={inviteEmailFromHash(hash)}
      betaEnrollment={!!inviteEmailFromHash(hash)}
    />
  );
}

function NotFound({admin = false}: {admin?: boolean}) {
  return (
    <section className="panel" aria-labelledby="not-found-title">
      <h2 id="not-found-title">Not found</h2>
      <p>
        This page does not exist. <a href={admin ? viewHashes["admin-users"] : viewHashes.apps}>{admin ? "Go to Users" : "Go to your apps"}</a>.
      </p>
    </section>
  );
}

function Workspace({
  fromSignIn,
  view,
  hash,
  legal,
}: {
  fromSignIn: boolean;
  view: View;
  hash: string;
  legal?: PublishedLegal;
}) {
  const email = accountEmail();
  // The account's role decides which pages it has; the server checks it on
  // every operation regardless.
  const moreSheet = useRef<HTMLDialogElement>(null);
  const mobile = useSyncExternalStore(subscribeMobileNav, () => mobileNav?.matches ?? false);
  const [me, setMe] = useState<Me | null>(null);
  const [meFailed, setMeFailed] = useState(false);
  useEffect(() => {
    let active = true;
    dropApi.me().then(
      (value) => {
        if (!active) return;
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
    const update = () => { void dropApi.me().then(next => { if (active) setMe(next); }).catch(() => {}); };
    const timer = window.setInterval(() => { if (!document.hidden) update(); }, 30_000);
    window.addEventListener("drop-credits-changed", update);
    return () => { active = false; window.clearInterval(timer); window.removeEventListener("drop-credits-changed", update); };
  }, [me?.id, me?.admin]);
  if (!me) return <Status>{meFailed ? <p role="alert">Could not load your account. Reload the page to retry.</p> : <p role="status">Loading account…</p>}</Status>;
  const defaultPage = ["", "#/", "#/login", "#/account"].includes(hash) || hash.startsWith("#/invite?");
  let page;
  const developer = me.role === "developer";
  const app = view === "app" ? appRouteFromHash(hash) : null;
  if (me.admin) {
    if (view === "admin-releases") page = <OfficialReleases />;
    else if (defaultPage || view === "admin-waitlist" || view === "admin-users")
      page = <UserDirectory me={me} waiting={view === "admin-waitlist"} />;
    else if (view === "admin-nodes") page = <AdminNodes />;
    else if (view === "credits") page = <Credits admin legal={legal} />;
    else if (view === "connect") page = <Connect />;
    else page = <NotFound admin />;
  } else if (view === "admin-releases" || view === "admin-waitlist" || view === "admin-users" || view === "admin-nodes") {
    page = <NotFound />;
  } else if (view === "custom-new") {
    page = developer ? <CreateWorkspace privateBuild credits={me.credits} /> : <NotFound />;
  } else if (view === "backups") {
    page = <Backups key={hash} initialApp={new URLSearchParams(hash.split("?")[1]).get("app") || ""} developer={developer} />;
  } else if (view === "schedules") {
    page = <Schedules key={hash} initialApp={new URLSearchParams(hash.split("?")[1]).get("app") || ""} />;
  } else if (view === "credits") {
    page = <Credits admin={false} legal={legal} />;
  } else if (view === "connect") {
    page = <Connect />;
  } else if (view === "catalog") {
    page = <OfficialCatalog releaseSelection={developer} credits={me.credits} />;
  } else if (app) {
    page = <AppPage key={app.id} id={app.id} tab={app.tab} canDeployBinary={developer} />;
  } else {
    page = <Apps developer={developer} credits={me.credits} />;
  }
  return (
    <div className="app">
      <header className="navbar-surface"><div className="topbar">
        <Brand />
        <nav className="nav" aria-label="Pages">
          {!me.admin && <a
            href={viewHashes.apps}
            aria-current={
              view === "apps" || view === "app" || view === "custom-new"
                ? "page"
                : undefined
            }
          >
            <NavIcon path="M3 10l9-7 9 7v10h-6v-7H9v7H3z" />Apps
          </a>}
          {!me.admin && (
            <a href={viewHashes.catalog} aria-current={view === "catalog" ? "page" : undefined}><NavIcon path="M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z" />Catalog</a>
          )}
          {me.admin && (
            <a
              href={viewHashes["admin-users"]}
              aria-current={view === "admin-users" || defaultPage || view === "admin-waitlist" ? "page" : undefined}
            >
              <NavIcon path="M16 21v-2a6 6 0 0 0-12 0v2 M14 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0 M18 5a4 4 0 0 1 0 7 M18 15a5 5 0 0 1 3 5" />Users
            </a>
          )}
          {me.admin && <a href={viewHashes["admin-releases"]} aria-current={view === "admin-releases" ? "page" : undefined}><NavIcon path="M3 7l9-4 9 4-9 4z M3 7v10l9 4 9-4V7 M12 11v10" />Releases</a>}
          {me.admin && (
            <a
              href={viewHashes["admin-nodes"]}
              aria-current={view === "admin-nodes" ? "page" : undefined}
            >
              <NavIcon path="M3 3h18v7H3z M3 14h18v7H3z M6 7h2 M6 18h2" />Nodes
            </a>
          )}
          <a href={viewHashes.credits} aria-current={view === "credits" ? "page" : undefined}><NavIcon path="M3 5h18v14H3z M3 10h18 M6 15h4" />Credits</a>
          {!me.admin && (
            <a href={viewHashes.backups} aria-current={view === "backups" ? "page" : undefined}><NavIcon path="M3 4h18v4H3z M5 8v12h14V8 M10 12h4" />Backups</a>
          )}
          {!mobile && !me.admin && (
            <a href={viewHashes.schedules} aria-current={view === "schedules" ? "page" : undefined}><NavIcon path="M12 6v6l4 2 M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0z" />Schedules</a>
          )}
          {!mobile && <a
            href={viewHashes.connect}
            aria-current={view === "connect" ? "page" : undefined}
          >
            <NavIcon path="M8 8H5v4a7 7 0 0 0 14 0V8h-3 M9 4v5 M15 4v5 M12 19v3" />Connect
          </a>}
          <button
            className="mobile-more"
            type="button"
            aria-haspopup="dialog"
            aria-controls="mobile-account"
            aria-current={mobile && (view === "schedules" || view === "connect") ? "page" : undefined}
            onClick={() => {
              moreSheet.current?.showModal();
              moreSheet.current?.querySelector<HTMLElement>("#more-title")?.focus();
            }}
          >
            <svg aria-hidden="true" viewBox="0 0 24 24" width="20" height="20" fill="currentColor">
              <circle cx="4" cy="12" r="2" /><circle cx="12" cy="12" r="2" /><circle cx="20" cy="12" r="2" />
            </svg>
            More
          </button>
        </nav>
        {mobile ? (
          <dialog id="mobile-account" ref={moreSheet} aria-labelledby="more-title"
            onClick={closeOnBackdropClick}>
            <div className="sheet-heading">
              <h2 id="more-title" tabIndex={-1}>More</h2>
              <button type="button" className="primary" onClick={() => moreSheet.current?.close()}>Done</button>
            </div>
            {!me.admin && <a href={viewHashes.schedules} aria-current={view === "schedules" ? "page" : undefined} onClick={() => moreSheet.current?.close()}>Schedules</a>}
            <a href={viewHashes.connect} aria-current={view === "connect" ? "page" : undefined} onClick={() => moreSheet.current?.close()}>Connect an assistant</a>
            <button className="secondary" type="button" onClick={() => api.logout()}>Sign out</button>
            {email && <p>{email}</p>}
          </dialog>
        ) : (
          <AccountMenu email={email || me.email || ""} />
        )}
      </div></header>
      <main className="content">
        {view !== "credits" && !me.admin && me.credits && (() => {
          const c = me.credits;
          const runway = computeRunway(c);
          const balEuro = formatEuro(c.balance, c.euro_micros_per_credit);
          const availEuro = formatEuro(runway.availableMicrocredits, c.euro_micros_per_credit);
          const floorEuro = formatEuro(c.overdraft_limit * 1_000_000, c.euro_micros_per_credit);
          if (c.blocked) {
            return <div className="panel credit-banner credit-banner-alert" role="alert">
              <div className="credit-banner-body">
                <strong>Apps paused · −{floorEuro} limit reached</strong>
                <span>
                  {" "}Balance is {formatCredits(c.balance)} credits ({balEuro}). Running apps are paused while S3 storage continues to accrue daily. Add credits to bring your balance above {formatEuro(0, c.euro_micros_per_credit)} to resume.
                </span>
              </div>
              <a className="credit-banner-action" href={viewHashes.credits}>Add credits</a>
            </div>;
          }
          if (c.balance < 0) {
            return <div className="panel credit-banner credit-banner-warn" role="status">
              <div className="credit-banner-body">
                <strong>Negative balance: {formatCredits(c.balance)} credits ({balEuro})</strong>
                <span>
                  {" "}{formatCredits(runway.availableMicrocredits)} credits ({availEuro}) left before apps pause at −{floorEuro}
                  {runway.label ? <> · <strong>{runway.label}</strong></> : null}
                  . Any negative balance is deducted from your next top-up.
                </span>
              </div>
              <a className="credit-banner-action" href={viewHashes.credits}>Add credits</a>
            </div>;
          }
          if (c.balance === 0 && c.overdraft_limit > 0) {
            return <div className="panel credit-banner" role="status">
              <div className="credit-banner-body">
                <strong>Balance: 0 credits ({formatEuro(0, c.euro_micros_per_credit)})</strong>
                <span>
                  {" "}You can try Drop with up to {c.overdraft_limit.toLocaleString()} credits ({floorEuro}) of negative balance before buying credits
                  {runway.label ? <> · <strong>{runway.label}</strong></> : null}
                  . Any amount used is deducted from your first top-up.
                </span>
              </div>
              <a className="credit-banner-action" href={viewHashes.credits}>Buy or manage credits</a>
            </div>;
          }
          if (runway.label) {
            return <div className="panel credit-banner" role="status">
              <div className="credit-banner-body">
                <strong>{runway.label}</strong>
                <span>
                  {" "}Balance: {formatCredits(c.balance)} credits ({balEuro})
                  {c.overdraft_limit > 0 ? ` + ${floorEuro} negative balance allowance` : ""}.
                </span>
              </div>
              <a className="credit-banner-action" href={viewHashes.credits}>Manage credits</a>
            </div>;
          }
          return null;
        })()}
        {page}
      </main>
    </div>
  );
}

export default function App() {
  const [options, setOptions] = useState<SignInOptions | null>(null);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let active = true;
    setFailed(false);
    api.loginMode().then(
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
  }, [attempt]);

  const signedIn = useSyncExternalStore(subscribe, identity, () => "");
  const initialIdentity = useRef(signedIn);
  useEffect(() => { if (!signedIn) initialIdentity.current = ""; }, [signedIn]);
  const [emailLink, setEmailLink] = useState(() => readEmailLoginLink());
  const [view, setView] = useState(() => viewFromHash(location.hash));
  const [hash, setHash] = useState(() => location.hash);
  const [signinHash, setSigninHash] = useState(currentSigninHash);
  const [returning, setReturning] = useState(false);
  const [checkFailed, setCheckFailed] = useState(false);
  const [checkAttempt, setCheckAttempt] = useState(0);
  const oauthTarget = signinHash ? oauthTargetFromHash(signinHash) : null;
  useEffect(() => {
    const receive = () => {
      const link = readEmailLoginLink();
      if (link) setEmailLink(link);
      setSigninHash(currentSigninHash());
      setView(viewFromHash(location.hash));
      setHash(location.hash);
    };
    window.addEventListener("hashchange", receive);
    return () => window.removeEventListener("hashchange", receive);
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
  if (legalDocument) return <LegalDocument html={legalDocument} />;
  if (!options) {
    return (
      <Status>
        {failed ? (
          <>
            <p role="alert" className="error">
              Unable to load sign-in options. Please try again.
            </p>
            <button
              className="primary"
              onClick={() => setAttempt((value) => value + 1)}
            >
              Try again
            </button>
          </>
        ) : (
          <p role="status">Loading sign-in options…</p>
        )}
      </Status>
    );
  }
  if (hash === waitlistHash || isWaitlistLeave(hash))
    return <Waitlist key={hash} hash={hash} waitlistEnabled={options.waitlistEnabled ?? true} />;
  if (returning)
    return (
      <Status>
        <p role="status">Returning to the connection request…</p>
      </Status>
    );
  if (emailLink)
    return (
      <Login
        key={emailLink.otpId}
        emailLink={emailLink}
        documents={options.legal}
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
  if (!signedIn)
    return <SignInGate options={options} hash={hash} />;
  const workspaceRequest = workspaceSignInRequest(new URLSearchParams(location.search));
  if (workspaceRequest && !oauthTarget)
    return <Status><WorkspaceSignIn key={signedIn} request={workspaceRequest} account={signedIn} email={accountEmail()} /></Status>;
  if (oauthTarget)
    return (
      <Status>
        {checkFailed ? (
          <>
            <p role="alert" className="error">
              Unable to check your sign-in. Please try again.
            </p>
            <button
              className="primary"
              onClick={() => setCheckAttempt((value) => value + 1)}
            >
              Try again
            </button>
          </>
        ) : (
          <p role="status">Returning to the connection request…</p>
        )}
      </Status>
    );
  // Remount per session so no state survives a change of identity.
  return <Workspace key={signedIn} fromSignIn={signedIn !== initialIdentity.current} view={view} hash={hash} legal={options.legal} />;
}
