import { useCallback, useEffect, useRef, useState } from "react";
import { formatDate } from "./Apps";
import CopyButton from "./CopyButton";
import {
  DEFAULT_UPLOAD_CHUNK_BYTES,
  MAX_RELEASE_BYTES,
  MAX_SINGLE_UPLOAD_BYTES,
  op,
  uploadChunked,
  type InspectedBuild,
  type PresignedUpload,
  type PrivateBuildStatus,
  type UploadLink,
} from "./dropApi";
import { message } from "./errors";

export type Build = {
  product: string;
  version: string;
  sha256: string;
  minimum_multiplier: number;
};

function mib(bytes: number): string {
  return `${(bytes / 1048576).toFixed(1)} MiB`;
}

function directCurlCommand(direct: PresignedUpload): string {
  const headerFlags = Object.entries(direct.headers ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([k, v]) => `-H '${k}: ${v}'`)
    .join(" ");
  return `curl -fsS ${headerFlags ? headerFlags + " " : ""}-T ./path/to/binary "${direct.url}"`;
}

export default function PrivateBuildSource({
  onChange,
  disabled,
}: {
  onChange: (build?: Build) => void;
  disabled: boolean;
}) {
  const [source, setSource] = useState("file");
  const [file, setFile] = useState<File>();
  const [url, setURL] = useState("");
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState<{ loaded: number; total: number } | null>(null);
  const [error, setError] = useState("");
  const [cliLink, setCliLink] = useState<{
    path: string;
    max_bytes: number;
    single_max_bytes: number;
    upload_id: string;
    direct_upload?: PresignedUpload;
    expires_at: string;
  } | null>(null);
  const [cliMode, setCliMode] = useState<"proxy" | "direct">("proxy");
  const [cliState, setCliState] = useState<"idle" | "waiting" | "ready">("idle");
  const [cliChecking, setCliChecking] = useState(false);
  const [cliNotice, setCliNotice] = useState("");
  const [cliBuild, setCliBuild] = useState<InspectedBuild | null>(null);
  const mounted = useRef(true);
  const pollInFlight = useRef(false);
  const onChangeRef = useRef(onChange);
  onChangeRef.current = onChange;

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const clearCli = useCallback(() => {
    setCliLink(null);
    setCliMode("proxy");
    setCliState("idle");
    setCliNotice("");
    setCliBuild(null);
  }, []);

  async function inspect(file?: File) {
    setFile(file);
    onChange();
    setError("");
    setProgress(null);
    setBusy(true);
    try {
      let build: Build;
      if (file) {
        const link = await op<UploadLink>("developer.build_upload", {});
        const maxBytes = link.max_bytes || MAX_RELEASE_BYTES;
        if (file.size > maxBytes) {
          throw new Error(`The build file size limit is ${mib(maxBytes)}.`);
        }
        const chunkBytes = link.chunk_bytes || DEFAULT_UPLOAD_CHUNK_BYTES;
        if (file.size > chunkBytes || file.size > MAX_SINGLE_UPLOAD_BYTES) {
          setProgress({ loaded: 0, total: file.size });
          build = await uploadChunked<Build>(
            link.path,
            file,
            (loaded, total) => {
              if (mounted.current) setProgress({ loaded, total });
            },
            chunkBytes,
            { credentials: "omit", redirect: "error" },
          );
        } else {
          const response = await fetch(link.path, {
            method: "PUT",
            body: file,
            credentials: "omit",
            redirect: "error",
          });
          const result = await response.json();
          if (!response.ok)
            throw new Error(result.message || "Could not check the executable.");
          build = result;
        }
      } else {
        build = await op<Build>("developer.build_import", { url: url.trim() });
      }
      if (!build.sha256 || !build.product || !build.version)
        throw new Error("The build did not return a valid Drop manifest.");
      onChange(build);
    } catch (err) {
      setError(message(err));
    } finally {
      if (mounted.current) {
        setBusy(false);
        setProgress(null);
      }
    }
  }

  async function generateCliLink() {
    onChange();
    setError("");
    setCliNotice("");
    setCliBuild(null);
    setBusy(true);
    try {
      const link = await op<UploadLink>("developer.build_upload", {});
      if (!link.path) throw new Error("The server did not return an upload path.");
      if (mounted.current) {
        const maxBytes = link.max_bytes || MAX_RELEASE_BYTES;
        setCliLink({
          path: link.path,
          max_bytes: maxBytes,
          single_max_bytes: link.single_max_bytes || Math.min(maxBytes, MAX_SINGLE_UPLOAD_BYTES),
          upload_id: link.upload_id ?? "",
          direct_upload: link.direct_upload,
          expires_at: link.expires_at ?? "",
        });
        setCliMode("proxy");
        setCliState("waiting");
        setCliNotice("Waiting for upload… Run curl on your host, then return here or click Check uploaded build.");
      }
    } catch (err) {
      if (mounted.current) setError(message(err));
    } finally {
      if (mounted.current) setBusy(false);
    }
  }

  async function completeDirectBuild() {
    if (!cliLink?.upload_id) return;
    setCliChecking(true);
    setError("");
    try {
      const build = await op<Build>("developer.build_complete", {
        upload_id: cliLink.upload_id,
      });
      if (!build.sha256 || !build.product || !build.version) {
        throw new Error("The build did not return a valid Drop manifest.");
      }
      if (mounted.current) {
        setCliLink(null);
        setCliMode("proxy");
        setCliState("ready");
        setCliBuild({
          product: build.product,
          version: build.version,
          sha256: build.sha256,
          size_bytes: 0,
          minimum_multiplier: build.minimum_multiplier,
          inspected_at: "",
          expires_at: "",
        });
        setCliNotice("");
        onChangeRef.current(build);
      }
    } catch (err) {
      if (mounted.current) setError(message(err));
    } finally {
      if (mounted.current) setCliChecking(false);
    }
  }

  const checkCliBuild = useCallback(
    async (manual: boolean) => {
      if (pollInFlight.current) return;
      pollInFlight.current = true;
      if (manual) {
        setCliChecking(true);
        setError("");
      }
      try {
        const status = await op<PrivateBuildStatus>("developer.build_status", {});
        if (!mounted.current) return;
        if (status.pending_upload) {
          if (manual) {
            setCliNotice("Still waiting for upload… Complete the curl PUT on your host and check again.");
          }
          return;
        }
        if (status.build && status.build.sha256 && status.build.product && status.build.version) {
          // One-time link is spent: drop the capability URL from memory.
          setCliLink(null);
          setCliMode("proxy");
          setCliState("ready");
          setCliBuild(status.build);
          setCliNotice("");
          onChangeRef.current({
            product: status.build.product,
            version: status.build.version,
            sha256: status.build.sha256,
            minimum_multiplier: status.build.minimum_multiplier,
          });
          return;
        }
        setCliState("idle");
        setCliNotice("No inspected build found. If the one-time link expired, generate a new one.");
      } catch (err) {
        if (mounted.current && manual) setError(message(err));
      } finally {
        pollInFlight.current = false;
        if (mounted.current && manual) setCliChecking(false);
      }
    },
    [],
  );

  useEffect(() => {
    if (source !== "cli" || cliState !== "waiting" || !cliLink || cliMode === "direct") return;
    const timer = window.setInterval(() => {
      void checkCliBuild(false);
    }, 3000);
    const onFocus = () => {
      void checkCliBuild(false);
    };
    window.addEventListener("focus", onFocus);
    return () => {
      window.clearInterval(timer);
      window.removeEventListener("focus", onFocus);
    };
  }, [source, cliState, cliLink, cliMode, checkCliBuild]);

  const hasDirect = Boolean(cliLink?.direct_upload?.url && cliLink?.upload_id);
  const usingDirect = hasDirect && cliMode === "direct";
  const cliUrl = cliLink
    ? usingDirect
      ? cliLink.direct_upload!.url
      : `${window.location.origin}${cliLink.path}`
    : "";
  const cliCurl = cliLink
    ? usingDirect
      ? directCurlCommand(cliLink.direct_upload!)
      : `curl -fsS -T ./path/to/binary "${cliUrl}"`
    : "";
  const percent = progress && progress.total > 0 ? Math.round((progress.loaded / progress.total) * 100) : 0;

  return (
    <fieldset aria-label="Build source" className="stack" disabled={disabled || busy}>
      <label>
        Source
        <select
          value={source}
          onChange={(e) => {
            setSource(e.target.value);
            setFile(undefined);
            clearCli();
            onChange();
            setError("");
          }}
        >
          <option value="file">Executable file</option>
          <option value="url">Download URL</option>
          <option value="cli">One-time upload URL (CLI)</option>
        </select>
      </label>
      {source === "file" ? (
        <div>
          <label htmlFor="private-file">Linux executable</label>
          <div className="private-file-row"
            onDragOver={e => e.preventDefault()}
            onDrop={e => {
              e.preventDefault();
              const dropped = e.dataTransfer.files[0];
              if (dropped && !disabled && !busy) void inspect(dropped);
            }}>
            <svg aria-hidden="true" width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6">
              <path d="M12 16V3m-5 5 5-5 5 5M4 16v4h16v-4" />
            </svg>
            <span>{file ? <><code>{file.name}</code><small>{file.size < 1024 ? file.size + " B" : file.size < 1048576 ? (file.size / 1024).toFixed(1) + " KiB" : (file.size / 1048576).toFixed(1) + " MiB"}</small></> : "Drop your executable here"}</span>
            <span className="file-action">{file ? "Change" : "Choose file"}</span>
            <input id="private-file" type="file" onChange={e => {
              const chosen = e.target.files?.[0];
              if (chosen) void inspect(chosen);
              e.target.value = "";
            }} />
          </div>
          {progress && (
            <p className="progress">
              <progress value={progress.loaded} max={progress.total || 1} aria-label="Build upload progress" />{" "}
              <span className="quiet">{percent}%</span>
            </p>
          )}
        </div>
      ) : source === "url" ? (
        <>
          <label>
            Executable URL
            <input
              type="url"
              placeholder="https://"
              value={url}
              onChange={(e) => {
                setURL(e.target.value);
                onChange();
                setError("");
              }}
            />
          </label>
          <div>
            <button
              className="secondary"
              type="button"
              disabled={!url.trim()}
              onClick={() => void inspect()}
            >
              Check build
            </button>
          </div>
        </>
      ) : (
        <div className="private-cli-box">
          {!cliLink && (
            <div className="private-cli-actions">
              <button
                className="secondary"
                type="button"
                onClick={() => void generateCliLink()}
              >
                {cliState === "ready" ? "Generate new upload URL" : "Generate one-time upload URL"}
              </button>
            </div>
          )}
          {cliLink && (
            <div className="private-cli-result" role="region" aria-label="One-time build upload URL details">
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
              <p className="quiet private-cli-meta">
                <strong>One-time link</strong> · max {mib(usingDirect ? cliLink.max_bytes : cliLink.single_max_bytes)}
                {cliLink.expires_at ? ` · expires ${formatDate(cliLink.expires_at)}` : ""}
              </p>
              {usingDirect && (
                <p className="quiet private-cli-meta">
                  Uploads directly to S3 (bypasses Cloudflare&apos;s 100 MB request cap). After <code>curl</code> finishes, click <strong>Finish &amp; inspect upload</strong> below.
                </p>
              )}
              {!hasDirect && cliLink.max_bytes > cliLink.single_max_bytes && (
                <p className="quiet private-cli-meta">
                  Single <code>curl -T</code> supports up to {Math.floor(cliLink.single_max_bytes / 1048576)} MiB; for larger binaries (up to {Math.floor(cliLink.max_bytes / 1048576)} MiB), use Executable file (automatic 16 MiB chunks) or chunked <code>Content-Range</code> PUTs.
                </p>
              )}
              <div className="private-cli-field">
                <span className="private-cli-label">{usingDirect ? "Direct S3 upload URL" : "Upload URL"}</span>
                <code className="private-cli-code" aria-label="One-time build upload URL">
                  {cliUrl}
                </code>
              </div>
              <div className="private-cli-field">
                <span className="private-cli-label">Command</span>
                <code className="private-cli-code" aria-label="Build upload curl command">
                  {cliCurl}
                </code>
              </div>
              <div className="private-cli-actions">
                <CopyButton text={cliUrl} label="Copy URL" showIcon />
                <CopyButton text={cliCurl} label="Copy curl command" showIcon />
                {usingDirect ? (
                  <button
                    type="button"
                    className="primary"
                    disabled={disabled || cliChecking}
                    onClick={() => void completeDirectBuild()}
                  >
                    {cliChecking ? "Inspecting…" : "Finish & inspect upload"}
                  </button>
                ) : (
                  <button
                    type="button"
                    className="secondary"
                    disabled={disabled || cliChecking}
                    onClick={() => void checkCliBuild(true)}
                  >
                    {cliChecking ? "Checking…" : "Check uploaded build"}
                  </button>
                )}
                <button
                  type="button"
                  className="secondary"
                  onClick={() => void generateCliLink()}
                >
                  Generate new URL
                </button>
                <button
                  type="button"
                  className="secondary"
                  onClick={clearCli}
                >
                  Hide URL
                </button>
              </div>
            </div>
          )}
          {cliState === "ready" && cliBuild && (
            <p role="status" className="quiet private-cli-ready">
              Uploaded build inspected (<code>{cliBuild.sha256.slice(0, 12)}</code>)
              {cliBuild.expires_at ? ` · ready until ${formatDate(cliBuild.expires_at)}` : ""}. Complete the form below to create your app.
            </p>
          )}
          {cliNotice && !usingDirect && <p role="status" className="quiet private-cli-meta">{cliNotice}</p>}
        </div>
      )}
      <small className="quiet">
        Choose a Linux executable or a .tar.gz archive containing one executable (up to {Math.floor(MAX_RELEASE_BYTES / 1048576)} MiB). The executable must support <code>--drop-manifest</code>. Your app opens at a public <code>dev-</code> hostname. The executable controls any app sign-in.
      </small>
      {busy && <span role="status">{source === "cli" ? "Generating upload URL…" : "Checking build…"}</span>}
      {error && <span role="alert">{error}</span>}
    </fieldset>
  );
}
