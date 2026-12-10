import { useEffect, useState } from "react";
import { pb } from "./api";
import { dropApi, op } from "./dropApi";
import { browserNavigation } from "./routes";

export function workspaceSignInRequest(query: URLSearchParams) {
  const values = (name: string) => {
    const matches = query.getAll(name);
    return matches.length === 1 ? matches[0] : "";
  };
  if (values("response_type") !== "code" || values("scope") !== "openid" ||
      values("code_challenge_method") !== "S256" || values("response_mode") !== "fragment") return null;
  const client_id = values("client_id");
  const redirect_uri = values("redirect_uri");
  const code_challenge = values("code_challenge");
  const nonce = values("nonce");
  const state = values("state");
  if (!/^[a-z0-9]{15}$/.test(client_id) || !/^[A-Za-z0-9_-]{43}$/.test(code_challenge) ||
      !/^[A-Za-z0-9_-]{43}$/.test(nonce) || !/^[A-Za-z0-9_-]{43}$/.test(state)) return null;
  try {
    const callback = new URL(redirect_uri);
    if (callback.protocol !== "https:" || callback.username || callback.password ||
        callback.search || callback.hash || callback.origin === location.origin) return null;
  } catch {
    return null;
  }
  return { client_id, redirect_uri, code_challenge, nonce, state };
}

type Request = NonNullable<ReturnType<typeof workspaceSignInRequest>>;

export default function WorkspaceSignIn({
  request,
  account,
  email = "",
}: {
  request: Request;
  account: string;
  email?: string;
}) {
  const [pending, setPending] = useState(false);
  const [failed, setFailed] = useState(false);
  const [appName, setAppName] = useState("");
  const hostname = new URL(request.redirect_uri).hostname;

  useEffect(() => {
    let active = true;
    setAppName("");
    dropApi.getApp(request.client_id).then(
      (detail) => {
        const candidate = detail?.app;
        if (active && candidate?.name && (!candidate.hostname || candidate.hostname === hostname)) {
          setAppName(candidate.name);
        }
      },
      () => {},
    );
    return () => {
      active = false;
    };
  }, [request.client_id, hostname]);

  async function authorize() {
    setPending(true);
    setFailed(false);
    const { state, ...parameters } = request;
    try {
      // The server checks the exact callback and current app owner.
      const { code } = await op<{ code: string }>("identity.authorize", parameters);
      if (pb.authStore.record?.id !== account) return;
      const callback = new URL(parameters.redirect_uri);
      callback.hash = new URLSearchParams({ code, state }).toString();
      browserNavigation.replace(callback.href);
    } catch {
      setFailed(true);
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="space-y-3">
      <div className="space-y-1.5">
        <h1 className="!mt-2 !mb-0">Confirm app sign-in</h1>
        <p className="text-sm text-[var(--pc-text-muted)] m-0">
          Continue to sign in to this app using your Drop account:
        </p>
      </div>
      <div className="signin-summary">
        <div className="signin-summary-row">
          <span className="signin-summary-label">App</span>
          {appName && <span className="signin-summary-value">{appName}</span>}
          <span className="signin-summary-mono">{hostname}</span>
        </div>
        {email && (
          <div className="signin-summary-row">
            <span className="signin-summary-label">Signed in as</span>
            <span className="signin-summary-email">{email}</span>
          </div>
        )}
      </div>
      <p className="hint leading-relaxed m-0">
        <strong className="text-[var(--pc-text)]">Why am I seeing this?</strong> For security, each app runs separately from Drop and asks you to confirm before signing you in. You won’t need another email code.
      </p>
      {failed && (
        <p role="alert" className="error m-0">
          Drop couldn’t authorize this app. Return to the app to use an email code.
        </p>
      )}
      <button
        className="primary signin-submit !mt-4"
        type="button"
        disabled={pending}
        onClick={() => void authorize()}
      >
        {pending ? "Signing in…" : "Continue to app"}
      </button>
      <div className="signin-secondary !mt-2">
        <button
          className="link"
          type="button"
          disabled={pending}
          onClick={() => browserNavigation.replace(location.pathname + "#/")}
        >
          Cancel and return to Drop
        </button>
      </div>
    </div>
  );
}
