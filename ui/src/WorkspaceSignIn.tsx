import { useState } from "react";
import { pb } from "./api";
import { op } from "./dropApi";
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

export default function WorkspaceSignIn({ request, account }: { request: Request; account: string }) {
  const [pending, setPending] = useState(false);
  const [failed, setFailed] = useState(false);

  async function authorize() {
    setPending(true);
    setFailed(false);
    const { state, ...parameters } = request;
    try {
      // The server checks the exact callback and current workspace owner.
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
    <>
      <h1>Sign in to your workspace</h1>
      <p>{new URL(request.redirect_uri).hostname}</p>
      {failed && <p role="alert" className="error">Drop couldn’t authorize this workspace. Return to the app to use an email code.</p>}
      <button className="primary" type="button" disabled={pending} onClick={() => void authorize()}>
        {pending ? "Signing in…" : "Continue with Drop"}
      </button>
    </>
  );
}
