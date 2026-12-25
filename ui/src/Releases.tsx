import { useCallback, useEffect, useRef, useState, type DragEvent } from "react";
import { formatDate } from "./Apps";
import CopyButton from "./CopyButton";
import {
  dropApi,
  op,
  type PresignedUpload,
  type UploadLink,
  type UploadResult,
  MAX_RELEASE_BYTES,
  MAX_SINGLE_UPLOAD_BYTES,
  releaseFileProblem,
  type App,
  type Release,
} from "./dropApi";
import { message } from "./errors";
import Help from "./Help";

function mib(bytes: number): string {
  return `${(bytes / 1048576).toFixed(1)} MiB`;
}

function fullUploadUrl(path: string): string {
  return `${window.location.origin}${path}`;
}

function directCurlCommand(direct: PresignedUpload): string {
  const headerFlags = Object.entries(direct.headers ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([k, v]) => `-H '${k}: ${v}'`)
    .join(" ");
  return `curl -fsS ${headerFlags ? headerFlags + " " : ""}-T ./path/to/binary "${direct.url}"`;
}

/**
 * An app's Releases tab: drag and drop (or choose) a linux/amd64 executable
 * (auto-chunked over 16 MiB up to 512 MiB), generate a one-time CLI upload URL
 * (proxy PUT or direct S3 presigned PUT), and list releases with Deploy.
 */
export default function Releases({
  app,
  onChange,
}: {
  app: App;
  onChange: () => void;
}) {
  const [releases, setReleases] = useState<Release[] | null>(null);
  const [file, setFile] = useState<File | null>(null);
  const [problem, setProblem] = useState("");
  const [note, setNote] = useState("");
  const [deployOnUpload, setDeployOnUpload] = useState(false);
  const [cliLink, setCliLink] = useState<{
    path: string;
    max_bytes: number;
    single_max_bytes: number;
    upload_id: string;
    direct_upload?: PresignedUpload;
    expires_at: string;
    activate: boolean;
  } | null>(null);
  const [cliMode, setCliMode] = useState<"proxy" | "direct">("proxy");
  const [generatingLink, setGeneratingLink] = useState(false);
  const [completingDirect, setCompletingDirect] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [progress, setProgress] = useState<{ loaded: number; total: number } | null>(null);
  const [dragging, setDragging] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [status, setStatus] = useState("");
  const input = useRef<HTMLInputElement>(null);
  const mounted = useRef(true);
  const load = useCallback(async () => {
    try {
      const list = await dropApi.listReleases(app.id);
      if (mounted.current) setReleases(list.releases);
    } catch (e) {
      if (mounted.current) setError(message(e));
    }
  }, [app.id]);
  useEffect(() => {
    mounted.current = true;
    void load();
    return () => {
      mounted.current = false;
    };
  }, [load, app.current_release]);

  // Never carry a one-time capability link across different apps.
  useEffect(() => {
    setCliLink(null);
    setCliMode("proxy");
  }, [app.id]);

  const refreshReleases = useCallback(
    async (silent = false) => {
      if (!silent) {
        setRefreshing(true);
        setError("");
      }
      try {
        await load();
        onChange();
      } finally {
        if (mounted.current && !silent) setRefreshing(false);
      }
    },
    [load, onChange],
  );

  // Refresh automatically when returning to this tab after running curl remotely.
  useEffect(() => {
    if (!cliLink) return;
    const onFocus = () => {
      void refreshReleases(true);
    };
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [cliLink, refreshReleases]);

  const choose = async (chosen: File | undefined) => {
    setError("");
    setStatus("");
    setProgress(null);
    if (!chosen) return;
    setFile(chosen);
    try {
      setProblem(await releaseFileProblem(chosen));
    } catch (e) {
      setProblem(message(e));
    }
  };
  const drop = (event: DragEvent<HTMLDivElement>) => {
    event.preventDefault();
    setDragging(false);
    if (!busy && !app.archived) void choose(event.dataTransfer.files[0]);
  };
  const upload = async () => {
    if (!file || problem) return;
    setBusy(true);
    setError("");
    setStatus("");
    setProgress({ loaded: 0, total: file.size });
    try {
      const link = await op<UploadLink>("developer.upload_link", { app: app.id, note: note.trim() });
      if (file.size > link.max_bytes) {
        setError(`The app file size limit is ${mib(link.max_bytes)}.`);
        return;
      }
      const onProg = (loaded: number, total: number) => {
        if (mounted.current) setProgress({ loaded, total });
      };
      const result = link.chunk_bytes && file.size > link.chunk_bytes
        ? await dropApi.uploadRelease(link.path, file, onProg, link.chunk_bytes)
        : await dropApi.uploadRelease(link.path, file, onProg);
      const short = result.release.sha256.slice(0, 12);
      setStatus(
        (result.created ? `Uploaded ${short}.` : `Already uploaded as ${short}.`) +
          (result.deployed ? ` Deployed: new deployment ${result.deployment_id}.` : ""),
      );
      setFile(null);
      setNote("");
      if (input.current) input.current.value = "";
      await load();
      onChange();
    } catch (e) {
      setError(message(e));
    } finally {
      if (mounted.current) setBusy(false);
    }
  };
  const generateUploadLink = async () => {
    setGeneratingLink(true);
    setError("");
    setStatus("");
    try {
      const link = await op<UploadLink>("developer.upload_link", {
        app: app.id,
        note: note.trim(),
        ...(deployOnUpload && { activate: true }),
      });
      if (!link.path) throw new Error("The server did not return an upload path.");
      if (mounted.current) {
        setCliLink({
          path: link.path,
          max_bytes: link.max_bytes || MAX_RELEASE_BYTES,
          single_max_bytes: link.single_max_bytes || Math.min(link.max_bytes || MAX_RELEASE_BYTES, MAX_SINGLE_UPLOAD_BYTES),
          upload_id: link.upload_id ?? "",
          direct_upload: link.direct_upload,
          expires_at: link.expires_at ?? "",
          activate: Boolean(link.activate ?? deployOnUpload),
        });
        setCliMode("proxy");
      }
    } catch (e) {
      if (mounted.current) setError(message(e));
    } finally {
      if (mounted.current) setGeneratingLink(false);
    }
  };
  const completeDirectUpload = async () => {
    if (!cliLink?.upload_id) return;
    setCompletingDirect(true);
    setError("");
    setStatus("");
    try {
      const result = await op<UploadResult>("developer.upload_complete", {
        upload_id: cliLink.upload_id,
      });
      const short = result.release.sha256.slice(0, 12);
      if (mounted.current) {
        setCliLink(null);
        setStatus(
          (result.created ? `Uploaded ${short}.` : `Already uploaded as ${short}.`) +
            (result.deployed ? ` Deployed: new deployment ${result.deployment_id}.` : ""),
        );
      }
      await load();
      onChange();
    } catch (e) {
      if (mounted.current) setError(message(e));
    } finally {
      if (mounted.current) setCompletingDirect(false);
    }
  };
  const deploy = async (release: Release) => {
    setBusy(true);
    setError("");
    setStatus("");
    try {
      const result = await op<{ deployment_bumped: boolean; deployment_id: string }>(
        "developer.deploy",
        { app: app.id, release: release.id },
      );
      setStatus(
        result.deployment_bumped
          ? `Deployed ${release.sha256.slice(0, 12)}: new deployment ${result.deployment_id}.`
          : "That release is already current.",
      );
      await load();
      onChange();
    } catch (e) {
      setError(message(e));
    } finally {
      if (mounted.current) setBusy(false);
    }
  };

  const disabled = busy || generatingLink || completingDirect || app.archived;
  const percent = progress && progress.total > 0 ? Math.round((progress.loaded / progress.total) * 100) : 0;
  const hasDirect = Boolean(cliLink?.direct_upload?.url && cliLink?.upload_id);
  const usingDirect = hasDirect && cliMode === "direct";
  const cliUrl = cliLink
    ? usingDirect
      ? cliLink.direct_upload!.url
      : fullUploadUrl(cliLink.path)
    : "";
  const cliCurl = cliLink
    ? usingDirect
      ? directCurlCommand(cliLink.direct_upload!)
      : `curl -fsS -T ./path/to/binary "${cliUrl}"`
    : "";

  return (
    <section className="dev-releases" aria-labelledby="releases-title">
      <div className="inline-flex items-center gap-1.5">
        <h3 id="releases-title" style={{ margin: 0 }}>Releases</h3>
        <Help topic="app-releases" />
      </div>
      <p className="quiet dev-releases-hint">
        Upload a static Linux (amd64) ELF executable up to {Math.floor(MAX_RELEASE_BYTES / 1048576)} MiB (e.g.{" "}
        <code>CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build</code>). Runs as{" "}
        <code>{app.executable_name}</code> on port {app.http_port}.
      </p>
      <div
        className={dragging ? "dropzone dev-releases-dropzone dragging" : "dropzone dev-releases-dropzone"}
        aria-disabled={disabled}
        onDragOver={(event) => {
          event.preventDefault();
          if (!disabled) setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={drop}
      >
        <p>
          {file ? (
            <>
              <code>{file.name}</code> <span className="quiet">{mib(file.size)}</span>
            </>
          ) : (
            "Drop the app file here, or"
          )}
        </p>
        <label className="button secondary">
          {file ? "Choose another app file" : "Choose an app file"}
          <input
            ref={input}
            className="visually-hidden"
            type="file"
            aria-label="App file"
            disabled={disabled}
            onChange={(event) => void choose(event.target.files?.[0])}
          />
        </label>
      </div>
      {problem && (
        <p role="alert" className="error">
          {problem}
        </p>
      )}
      <fieldset disabled={disabled} className="dev-release-upload-fieldset">
        <div className="dev-release-upload-bar">
          <label className="dev-release-note-field">
            <span>Note (optional)</span>
            <input
              name="release_note"
              value={note}
              maxLength={500}
              onChange={(event) => setNote(event.target.value)}
              placeholder="e.g. v1.2.0 or short change summary"
            />
          </label>
          <button
            type="button"
            className="primary"
            disabled={disabled || !file || problem !== ""}
            onClick={() => void upload()}
          >
            Upload app file
          </button>
        </div>
      </fieldset>
      <div className="dev-release-cli" aria-labelledby="cli-upload-title">
        <div className="dev-release-cli-head">
          <div>
            <h4 id="cli-upload-title">Upload from CLI / remote host</h4>
            <p className="quiet">
              Generate a one-time <code>PUT</code> link to push directly from SSH or CI (uses the optional note above).
            </p>
          </div>
          <button
            type="button"
            className="secondary"
            disabled={disabled}
            onClick={() => void generateUploadLink()}
          >
            {generatingLink
              ? "Generating…"
              : cliLink
                ? "Generate new URL"
                : "Generate one-time upload URL"}
          </button>
        </div>
        <label className="dev-release-cli-check">
          <input
            type="checkbox"
            checked={deployOnUpload}
            disabled={disabled}
            onChange={(event) => setDeployOnUpload(event.target.checked)}
          />
          <span>Deploy immediately on upload</span>
        </label>
        {cliLink && (
          <div className="dev-release-cli-result" role="region" aria-label="One-time upload URL details">
            {hasDirect && (
              <div className="dev-release-cli-modes" role="group" aria-label="Upload transport">
                <button
                  type="button"
                  className={cliMode === "proxy" ? "dev-release-cli-mode active" : "dev-release-cli-mode"}
                  onClick={() => setCliMode("proxy")}
                >
                  Standard (≤ {Math.floor(cliLink.single_max_bytes / 1048576)} MiB)
                </button>
                <button
                  type="button"
                  className={cliMode === "direct" ? "dev-release-cli-mode active" : "dev-release-cli-mode"}
                  onClick={() => setCliMode("direct")}
                >
                  Direct S3 (&gt; {Math.floor(cliLink.single_max_bytes / 1048576)} MiB, up to {Math.floor(cliLink.max_bytes / 1048576)} MiB)
                </button>
              </div>
            )}
            <p className="dev-release-cli-meta quiet">
              <strong>One-time link</strong> · max {mib(usingDirect ? cliLink.max_bytes : cliLink.single_max_bytes)}
              {cliLink.expires_at ? ` · expires ${formatDate(cliLink.expires_at)}` : ""} ·{" "}
              {cliLink.activate ? "Deploys immediately on upload" : "Upload only (deploy from list below)"}
            </p>
            {usingDirect && (
              <p className="dev-release-cli-meta quiet">
                Uploads directly to S3 (bypasses Cloudflare&apos;s 100 MB request cap). After <code>curl</code> finishes, click <strong>Finish &amp; verify upload</strong> below.
              </p>
            )}
            {!hasDirect && cliLink.max_bytes > cliLink.single_max_bytes && (
              <p className="dev-release-cli-meta quiet">
                Single <code>curl -T</code> supports up to {Math.floor(cliLink.single_max_bytes / 1048576)} MiB; for larger binaries (up to {Math.floor(cliLink.max_bytes / 1048576)} MiB), use the browser file picker above or chunked <code>Content-Range</code> PUTs.
              </p>
            )}
            <div className="dev-release-cli-block">
              <span className="dev-release-cli-label">{usingDirect ? "Direct S3 upload URL" : "Upload URL"}</span>
              <code className="dev-release-cli-code" aria-label="One-time upload URL">
                {cliUrl}
              </code>
            </div>
            <div className="dev-release-cli-block">
              <span className="dev-release-cli-label">Command</span>
              <code className="dev-release-cli-code" aria-label="Upload curl command">
                {cliCurl}
              </code>
            </div>
            <div className="dev-release-cli-actions">
              <CopyButton text={cliUrl} label="Copy URL" showIcon />
              <CopyButton text={cliCurl} label="Copy curl command" showIcon />
              {usingDirect ? (
                <button
                  type="button"
                  className="primary"
                  disabled={disabled}
                  onClick={() => void completeDirectUpload()}
                >
                  {completingDirect ? "Verifying…" : "Finish & verify upload"}
                </button>
              ) : (
                <button
                  type="button"
                  className="secondary"
                  disabled={refreshing}
                  onClick={() => void refreshReleases(false)}
                >
                  {refreshing ? "Refreshing…" : "Refresh releases"}
                </button>
              )}
              <button
                type="button"
                className="secondary"
                onClick={() => setCliLink(null)}
              >
                Hide URL
              </button>
            </div>
          </div>
        )}
      </div>
      {progress && (
        <p className="progress">
          <progress value={progress.loaded} max={progress.total || 1} aria-label="App file upload progress" />{" "}
          <span className="quiet">{percent}%</span>
        </p>
      )}
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {status && (
        <p role="status" className="quiet dev-releases-status">
          {status}
        </p>
      )}
      {releases === null ? (
        !error && <p className="quiet">Loading the releases…</p>
      ) : releases.length === 0 ? (
        <p className="empty">No releases yet.</p>
      ) : (
        <ul className="dev-release-list" aria-label="Releases">
          {releases.map((release) => (
            <li key={release.id} className={release.current ? "dev-release-item current" : "dev-release-item"}>
              <div className="dev-release-meta">
                <div className="dev-release-primary">
                  <code className="dev-release-sha" title={release.sha256}>
                    {release.sha256.slice(0, 12)}
                  </code>
                  {release.note && <span className="dev-release-note">{release.note}</span>}
                </div>
                <div className="dev-release-sub quiet">
                  {mib(release.size_bytes)} · uploaded {formatDate(release.created)}
                </div>
              </div>
              <div className="dev-release-action">
                {release.current ? (
                  <span className="badge">Current</span>
                ) : (
                  <button
                    type="button"
                    className="secondary"
                    disabled={disabled}
                    onClick={() => void deploy(release)}
                  >
                    Deploy
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
