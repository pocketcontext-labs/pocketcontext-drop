import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import { useEffect, useState } from "react";
import { api, type ConnectedApp, type Connection } from "./api";
import CopyButton from "./CopyButton";

const dateFormat = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" });

function ConnectedApps() {
  const [apps, setApps] = useState<ConnectedApp[] | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const load = () =>
    api
      .connectedApps()
      .then((list) => {
        setApps(list);
        setError("");
      })
      .catch(() =>
        setError("Could not load connected apps. Refresh to try again."),
      );
  useEffect(() => {
    void load();
  }, []);
  const revoke = async (app: ConnectedApp) => {
    if (!window.confirm(`Disconnect ${app.name}? It loses access right away.`))
      return;
    setBusy(app.id);
    try {
      await api.revokeConnectedApp(app.id);
      await load();
    } catch {
      setError(`Could not disconnect ${app.name}. Try again.`);
    } finally {
      setBusy("");
    }
  };
  return (
    <section aria-labelledby="connected-title">
      <h3 id="connected-title" className="inline-flex items-center gap-1.5">
        Connected apps <Help topic="connected-apps" />
      </h3>
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {apps && !apps.length && !error && (
        <p className="empty">No apps connected yet.</p>
      )}
      {apps && apps.length > 0 && (
        <ul className="apps" aria-label="Connected apps">
          {apps.map((app) => (
            <li key={app.id} className="row">
              <p>
                <span>{app.name}</span>{" "}
                <span className="quiet">
                  connected {dateFormat.format(new Date(app.created * 1000))}
                </span>
              </p>
              <button
                type="button"
                className="secondary"
                disabled={busy === app.id}
                onClick={() => void revoke(app)}
              >
                Disconnect
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

/** How to connect an assistant to Drop through remote MCP. */
export default function Connect() {
  const [connection, setConnection] = useState<Connection | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let active = true;
    api.connection().then(
      (value) => {
        if (active) setConnection(value);
      },
      () => {
        if (active) setFailed(true);
      },
    );
    return () => {
      active = false;
    };
  }, []);
  return (
    <section className="panel connect-guide flex flex-col gap-4" aria-labelledby="connect-title">
      <div className="flex items-center gap-1">
        <h2 id="connect-title" className="m-0">Connect an assistant</h2>
        <Help topic="mcp" />
      </div>
      <PageExplainer id={helpIds.page("connect")} topic="connect" />
      {!connection && !failed && (
        <p role="status" className="quiet">
          Checking how this Drop is set up…
        </p>
      )}
      {failed && (
        <p role="alert" className="error">
          Could not check how this Drop is set up. Refresh to try again.
        </p>
      )}
      {connection && (
        <div className="connect-setup">
          <ol>
            <li>
              <strong>Add this address to your assistant</strong>{" "}
              <Help topic="mcp" />
              <p>Use it wherever your assistant asks for an MCP server.</p>
              <CopyButton text={connection.url} label="Copy MCP address" showAddress />
              <p className="quiet">
                Need multiple Drop accounts in an assistant that stores one login per URL? Append any short label such as{" "}
                <code>{connection.url}/work</code> or <code>{connection.url}/personal</code> (lowercase letters, digits, hyphens). The label only separates logins — permissions still come from the account you sign in with.
              </p>
            </li>
            <li>
              <strong>Approve the connection</strong>
              <p>Your assistant will open Drop. Sign in with the account you want to use, then approve access.</p>
            </li>
            <li>
              <strong>Try it in your assistant</strong>
              <p>Go back to your chat and ask, “Which Drop apps do I have?”</p>
            </li>
          </ol>
          <ConnectedApps />
        </div>
      )}
    </section>
  );
}
