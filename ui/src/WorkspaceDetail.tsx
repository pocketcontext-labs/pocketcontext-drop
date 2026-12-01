import { useEffect, useState } from "react";
import { AppBackupSetting } from "./Backups";
import { op, type App } from "./dropApi";
import { message } from "./errors";
import { RuntimeBadge, useRuntimeStatus } from "./RuntimeState";
import AppAddress, { appOpenURL, appURL } from "./AppAddress";
import OpenArrow from "./OpenArrow";
import { DeleteApp } from "./AppDeletion";
import { productName, Size, useCatalog, type Published } from "./Catalog";

export function OfficialWorkspace({
  app,
  reload,
}: {
  app: App;
  reload: () => void;
}) {
  const { catalog, error: loadError } = useCatalog();
  const latest = catalog?.releases.find((r) => r.product === app.product);
  return <WorkspaceDetail app={app} reload={reload} latest={latest} loadError={loadError} />;
}

export function WorkspaceDetail({
  app,
  reload,
  latest,
  loadError,
  children,
  showSettings = true,
}: {
  app: App;
  reload: () => void;
  latest?: Published;
  loadError?: string;
  children?: React.ReactNode;
  showSettings?: boolean;
}) {
  const [size, setSize] = useState(app.memory_mib / 256),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [review, setReview] = useState(false);
  const status = useRuntimeStatus(app.id, app.deployment_id);
  const resizing = app.disk_resize?.outcome === "pending";
  useEffect(() => setSize(app.memory_mib / 256), [app.id, app.memory_mib]);
  async function mutate(fn: () => Promise<unknown>) {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await fn();
      setReview(false);
      reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="workspace-detail">
      <section className="panel app-status-card">
        <a className="status-back" href="#/apps">
          ← Apps
        </a>
        <header className="status-header">
          <div className="status-identity">
            <h1>{app.name}</h1>
            <RuntimeBadge status={status} />
            {app.developer_private && <span className="custom-app-label">Custom</span>}
          </div>
          {appURL(app.hostname) && (
            <a className="button primary" href={appOpenURL(app)} target="_blank" rel="noreferrer">
              Open app <OpenArrow />
            </a>
          )}
        </header>
        <AppAddress hostname={app.hostname} />
        {showSettings && app.desired_state === "on-request" && !app.archived && (
          <p className="quiet">
            HTTP traffic wakes this app automatically. Compute charges pause while it sleeps. Stored replicas can
            still use the app’s S3 allowance.
          </p>
        )}
      </section>
      {showSettings ? <section className="panel official-page">
        <h2>App settings</h2>
        <p>
          {app.current_release || app.product ? (
            <>
              Installed · {productName(app.product || app.executable_name)}{" "}
              {app.installed_version || (app.product ? "· awaiting first healthy deployment" : "")}
            </>
          ) : (
            "Upload a release to run this app."
          )}
        </p>
        {latest &&
          latest.upgrade_from?.includes(app.target_sha256 ?? "") &&
          !resizing &&
          (!review ? (
            <button className="secondary" onClick={() => setReview(true)}>
              Review upgrade to {latest.version}
            </button>
          ) : (
            <div>
              <p>
                Install {productName(latest.product)} {latest.version} at {app.hostname}? Your app will restart on
                its existing volume.
              </p>
              <button
                className="primary"
                disabled={busy}
                onClick={() =>
                  void mutate(() =>
                    op("app.upgrade", {
                      app: app.id,
                      sha256: latest.sha256,
                    }),
                  )
                }
              >
                Install upgrade
              </button>{" "}
              <button className="secondary" onClick={() => setReview(false)}>
                Defer
              </button>
            </div>
          ))}
        {resizing && (
          <p role="status">
            Resizing the disk for {app.disk_resize?.multiplier}× resources. Your current configuration stays in
            effect until the node confirms the change.
          </p>
        )}
        {app.disk_resize?.outcome === "refused" && (
          <p role="alert">
            The node could not resize the disk for {app.disk_resize.multiplier}× resources. Your original disk and
            resources are intact.
          </p>
        )}
        {(app.product || app.private_tiered) && (
          <>
            <Size
              value={size}
              recommended={app.minimum_multiplier || 4}
              diskMiB={app.disk_resize_supported ? undefined : app.disk_mib}
              onChange={setSize}
            />
            <button
              className="secondary"
              disabled={
                busy ||
                app.archived ||
                resizing ||
                (size === app.memory_mib / 256 &&
                  (!app.disk_resize_supported || size * 2048 === app.disk_mib))
              }
              onClick={() => void mutate(() => op("app.resize", { app: app.id, multiplier: size }))}
            >
              Save resources
            </button>
          </>
        )}
        {app.archived && app.developer_private && (
          <button
            className="secondary"
            disabled={busy}
            onClick={() => void mutate(() => op("app.restore", { app: app.id }))}
          >
            Restore app
          </button>
        )}
        {(error || loadError) && <p role="alert">{error || loadError}</p>}
        {app.product === "crew" && !app.archived && <AppBackupSetting app={app.id} />}
        <div className="workspace-delete">
          <DeleteApp app={app} status={status} />
        </div>
      </section> : (
        <section className="panel">
          <DeleteApp app={app} status={status} />
        </section>
      )}
      {children}
    </div>
  );
}
