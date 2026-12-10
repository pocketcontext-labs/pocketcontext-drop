import { useEffect, useState, type FormEvent } from "react";
import { Moon, Sun } from "lucide-react";
import Brand from "./Brand";
import { useColorScheme } from "./theme";
import { Button } from "./components/ui/primitives";

export const waitlistVersion = "2026-11-26-waitlist";
export const legalBase = "#/legal/" + waitlistVersion;
export const waitlistHash = "#/waitlist";

export async function submitWaitlist(
  action: "request" | "verify" | "leave",
  payload: Record<string, string>,
) {
  const reply = await fetch("/api/drop/waitlist/" + action, {
    method: "POST",
    redirect: "error",
    credentials: "omit",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
  if (reply.ok) return;
  if (reply.status === 429)
    throw new Error("Too many attempts. Please try again later.");
  if (action === "verify" && [400, 409, 410].includes(reply.status))
    throw new Error(
      "This code is incorrect or has expired. Check it or request a new code.",
    );
  if (action === "leave" && [400, 404, 410].includes(reply.status))
    throw new Error(
      "This link is invalid or has expired. Use the latest link from your waitlist email.",
    );
  throw new Error("Drop could not complete the request. Please try again.");
}

export function isWaitlistLeave(hash: string) {
  return /^#\/waitlist\/leave(?:\?|$)/.test(hash);
}

export default function Waitlist({
  hash,
  initialEmail = "",
  onReturn,
  waitlistEnabled = true,
}: {
  hash: string;
  initialEmail?: string;
  onReturn?: () => void;
  waitlistEnabled?: boolean;
}) {
  const [scheme, setScheme] = useColorScheme();
  const leave = isWaitlistLeave(hash);
  const [token] = useState(() => {
    const values = new URLSearchParams(hash.split("?")[1]).getAll("token");
    return values.length === 1 ? values[0] : "";
  });
  useEffect(() => {
    if (leave && location.hash.includes("?"))
      history.replaceState(
        null,
        "",
        location.pathname + location.search + waitlistHash + "/leave",
      );
  }, [leave]);
  const [step, setStep] = useState<"email" | "code" | "done">("email");
  const [address, setAddress] = useState(initialEmail);
  const [code, setCode] = useState("");
  const [accepted, setAccepted] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [status, setStatus] = useState("");

  async function run(action: "request" | "verify" | "leave") {
    if (busy) return;
    setBusy(true);
    setStatus("");
    setError("");
    try {
      if (action === "request") {
        if (!accepted) return;
        await submitWaitlist(action, {
          email: address.trim(),
          terms_version: waitlistVersion,
        });
        if (step === "code") setStatus("Check your inbox for the latest code.");
        setCode("");
        setStep("code");
      } else {
        await submitWaitlist(
          action,
          action === "leave" ? { token } : { email: address.trim(), code },
        );
        setStep("done");
      }
    } catch (e) {
      setError(
        e instanceof Error && !(e instanceof TypeError)
          ? e.message
          : "Check your connection and try again.",
      );
    } finally {
      setBusy(false);
    }
  }

  function onSubmit(event: FormEvent) {
    event.preventDefault();
    void run(leave ? "leave" : step === "code" ? "verify" : "request");
  }
  return (
    <main className="sign-in">
      <div className="fixed top-4 right-4 z-10">
        <Button
          variant="ghost"
          size="icon"
          aria-label={scheme === "dark" ? "Switch to light theme" : "Switch to dark theme"}
          title={scheme === "dark" ? "Switch to light theme" : "Switch to dark theme"}
          onClick={() => setScheme(scheme === "dark" ? "light" : "dark")}
        >
          {scheme === "dark" ? <Sun size={16} aria-hidden="true" /> : <Moon size={16} aria-hidden="true" />}
        </Button>
      </div>
      <section className="card waitlist-card">
        <Brand />
        {step === "done" ? (
          leave ? (
            <>
              <h1>You left the waitlist</h1>
              <p>Your waitlist entry has been removed.</p>
              {onReturn && <button className="link" onClick={onReturn}>Use a different email</button>}
            </>
          ) : (
            <>
              <div className="status-row">
                <span className="status-pill" role="status">✓ Email verified</span>
              </div>
              <h1>You’re on the waitlist</h1>
              <p>
                We’ve saved <strong>{address.trim()}</strong>. There’s nothing else you need to do right now.
              </p>
              <div className="info-box">
                <div className="info-box-title">What happens next</div>
                <p>
                  We admit people in batches as capacity opens. When a spot is ready for you, we’ll send an invitation email from{" "}
                  <strong>PocketContext Drop</strong> with a link to get started.
                </p>
              </div>
              {onReturn && <button className="link" onClick={onReturn}>Use a different email</button>}
            </>
          )
        ) : leave ? (
          <>
            <h1>Leave the waitlist</h1>
            {token ? (
              <form onSubmit={onSubmit}>
                <p>
                  Remove the waitlist entry linked to this email. You can join
                  again later.
                </p>
                <button className="primary" disabled={busy}>
                  Confirm and leave
                </button>
              </form>
            ) : (
              <p role="alert">Open the leave link from your waitlist email.</p>
            )}
          </>
        ) : !leave && !waitlistEnabled ? (
          <>
            <h1>No waitlist right now</h1>
            <p>
              PocketContext Drop is open for sign-in. Enter your email to receive a 6-digit sign-in code and get started right away.
            </p>
            <a className="button primary" href="#/login">
              Sign in with email
            </a>
          </>
        ) : step === "code" ? (
          <>
            <h1>Check your inbox</h1>
            <p>
              We sent a 6-digit verification code to{" "}
              <strong>{address.trim()}</strong>. It expires in 10 minutes.
            </p>
            <p className="hint">
              Copy the code from the email from PocketContext Drop and enter it here to finish joining the waitlist.
            </p>
            <form className="stack" onSubmit={onSubmit}>
              <label>
                Verification code
                <input
                  className="login-code"
                  autoFocus
                  autoComplete="one-time-code"
                  inputMode="numeric"
                  type="text"
                  maxLength={6}
                  value={code}
                  onChange={(e) =>
                    setCode(e.target.value.replace(/\D/g, "").slice(0, 6))
                  }
                  required
                  pattern="[0-9]{6}"
                />
              </label>
              <button className="primary" disabled={busy || code.length !== 6}>
                Verify and join the waitlist
              </button>
            </form>
            <div className="waitlist-actions">
              <button
                className="link"
                disabled={busy}
                onClick={() => void run("request")}
              >
                Resend code
              </button>
              <button
                className="link"
                disabled={busy}
                onClick={() => {
                  setStep("email");
                  setAccepted(false);
                  setCode("");
                  setStatus("");
                  setError("");
                }}
              >
                Change email
              </button>
            </div>
          </>
        ) : (
          <>
            <h1>Join the waitlist</h1>
            <p>Request an invitation to PocketContext Drop Beta.</p>
            <form className="stack" onSubmit={onSubmit}>
              <label>
                Email
                <input
                  required
                  autoFocus
                  type="email"
                  autoComplete="email"
                  maxLength={254}
                  readOnly={busy}
                  value={address}
                  onChange={(e) => setAddress(e.target.value)}
                />
              </label>
              <label className="check">
                <input
                  type="checkbox"
                  required
                  checked={accepted}
                  disabled={busy}
                  onChange={(e) => setAccepted(e.target.checked)}
                />
                <span>
                  I accept the{" "}
                  <a
                    href={legalBase + "/terms"}
                    target="_blank"
                    rel="noreferrer"
                  >
                    Waitlist Terms
                  </a>
                  .
                </span>
              </label>
              <p className="hint">
                The{" "}
                <a
                  href={legalBase + "/privacy"}
                  target="_blank"
                  rel="noreferrer"
                >
                  Waitlist Privacy Notice
                </a>{" "}
                explains how Drop uses your email.
              </p>
              <button className="primary" disabled={busy || !accepted}>
                Send verification code
              </button>
            </form>
          </>
        )}
        {status && <p role="status">{status}</p>}
        {error && (
          <p role="alert" className="error">
            {error}
          </p>
        )}
        <p>
          Already have an account or invitation? <a href="#/account">Sign in to Drop</a>.
        </p>
        <p>
          <a href="#/">Back to Drop</a>
        </p>
      </section>
    </main>
  );
}
