import { useEffect, useState } from "react";
import CopyButton from "./CopyButton";
import "./releases.css";
import { op } from "./dropApi";
import { message } from "./errors";
import { productName, useCatalog } from "./Catalog";

type Submission = { commit_url: string; submitted_by: string };

function validCatalogPrefix(prefix: string) {
  return /^[a-z](?:[a-z0-9-]{0,14}[a-z0-9])?$/.test(prefix) && prefix !== "dev" && !prefix.startsWith("dev-");
}

export function OfficialReleases() {
  const { catalog, error: loadError, refresh } = useCatalog();
  const [product, setProduct] = useState("crew"),
    [version, setVersion] = useState(""),
    [upgrades, setUpgrades] = useState<Record<string, string[]>>({}),
    [url, setURL] = useState(""),
    [file, setFile] = useState<File>(),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [status, setStatus] = useState("");
  const [prefixes, setPrefixes] = useState<Record<string, string>>({});
  const [submissions, setSubmissions] = useState<Submission[]>([]);
  const [submissionsError, setSubmissionsError] = useState("");
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    let active = true;
    op<{ submissions: Submission[] }>("catalog.submissions", {})
      .then((result) => {
        if (active) {
          setSubmissions(result.submissions);
          setSubmissionsError("");
        }
      })
      .catch((e) => {
        if (active) setSubmissionsError(message(e));
      });
    return () => {
      active = false;
    };
  }, [revision]);

  async function act(fn: () => Promise<string>) {
    if (busy) return;
    setBusy(true);
    setError("");
    setStatus("");
    try {
      setStatus(await fn());
      refresh();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="release-page">
      <h2>Releases</h2>
      <form
        className="release-upload"
        onSubmit={(e) => {
          e.preventDefault();
          void act(async () => {
            if (!file) throw new Error("Choose a release file.");
            const { path } = await op<{ path: string }>("catalog.upload", {
              product,
              version,
              commit_url: url.trim(),
            });
            const res = await fetch(path, {
              method: "PUT",
              body: file,
              credentials: "omit",
              redirect: "error",
            });
            if (!res.ok) {
              const body = await res.json().catch(() => ({}));
              throw new Error(body.message || "The release check failed.");
            }
            setRevision((n) => n + 1);
            return "Admin build checked.";
          });
        }}
      >
        <h3>Stage a release</h3>
        <label>
          Reviewed GitHub commit
          <input type="url" required value={url} onChange={(e) => setURL(e.target.value)} />
        </label>
        <label>
          App
          <input value={product} required maxLength={32} onChange={(e) => setProduct(e.target.value)} />
        </label>
        <label>
          Version
          <input
            required
            placeholder="e.g. 0.45.5-drop.1"
            value={version}
            onChange={(e) => setVersion(e.target.value)}
            maxLength={80}
          />
        </label>
        <label>
          Linux executable or archive
          <span className="release-file">
            <span className="release-file-button" aria-hidden="true">
              Choose file
            </span>
            <span className="release-file-name" aria-hidden="true" title={file?.name}>
              {file?.name || "No file selected"}
            </span>
            <input
              aria-label="Linux executable"
              type="file"
              required
              onChange={(e) => setFile(e.target.files?.[0])}
            />
          </span>
        </label>
        <button className="primary" disabled={busy}>
          Upload reviewed build
        </button>
      </form>
      {(error || loadError) && <p role="alert">{error || loadError}</p>}
      {status && <p role="status">{status}</p>}
      {submissionsError && (
        <p role="alert">
          Could not load submitted releases. {submissionsError}{" "}
          <button className="link" onClick={() => setRevision((n) => n + 1)}>
            Retry
          </button>
        </p>
      )}
      {submissions?.length > 0 && (
        <section aria-labelledby="submitted-title">
          <h3 id="submitted-title">Submitted for review</h3>
          <ul className="release-list">
            {submissions.map((candidate) => (
              <li className="release-card" key={candidate.commit_url}>
                <a href={candidate.commit_url}>{candidate.commit_url}</a>
                <button onClick={() => setURL(candidate.commit_url)}>Use reviewed commit</button>
              </li>
            ))}
          </ul>
        </section>
      )}
      <ul className="release-list">
        {catalog?.releases.map((r) => (
          <li key={r.sha256} className="release-card">
            <div className="release-info">
              <h3>
                {productName(r.product)} {r.version}
              </h3>
              <p className="release-meta">
                <span className={r.published && !r.archived ? "release-state published" : "release-state"}>
                  {r.archived ? "Archived" : r.published ? "Published" : "Manifest checked"}
                </span>
                {(r.size_bytes / 1048576).toFixed(1)} MiB
              </p>
              <div className="release-digest">
                <code title={r.sha256}>
                  sha256: {r.sha256.slice(0, 8)}…{r.sha256.slice(-7)}
                </code>
                <CopyButton
                  text={r.sha256}
                  icon
                  label={`Copy SHA-256 for ${productName(r.product)} ${r.version}`}
                />
              </div>
            </div>
            <div className="release-actions">
              {r.commit_url && <a href={r.commit_url}>Reviewed commit</a>}
              {!r.published &&
                catalog.releases
                  .filter((old) => old.product === r.product && old.published)
                  .map((old) => (
                    <label key={old.sha256}>
                      <input
                        type="checkbox"
                        checked={(upgrades[r.sha256] ?? []).includes(old.sha256)}
                        onChange={(e) =>
                          setUpgrades({
                            ...upgrades,
                            [r.sha256]: e.target.checked
                              ? [...(upgrades[r.sha256] ?? []), old.sha256]
                              : (upgrades[r.sha256] ?? []).filter((d) => d !== old.sha256),
                          })
                        }
                      />
                      Allow upgrades from {old.version}
                    </label>
                  ))}
              {!!r.published && !r.archived && (
                <button
                  className="secondary release-archive"
                  disabled={busy}
                  onClick={() => {
                    if (
                      window.confirm(
                        `Archive ${productName(r.product)} ${r.version}? Existing apps keep their installed version.`,
                      )
                    )
                      void act(async () => {
                        await op("catalog.archive", { sha256: r.sha256 });
                        return "Release archived.";
                      });
                  }}
                >
                  Archive release
                </button>
              )}
              {!r.published && !r.prefix && (
                <label>
                  Catalog prefix
                  <input
                    value={prefixes[r.product] ?? r.product}
                    maxLength={16}
                    onChange={(e) => setPrefixes({ ...prefixes, [r.product]: e.target.value })}
                  />
                </label>
              )}
              {!r.published && (
                <p>
                  <button
                    className="primary"
                    disabled={
                      busy ||
                      !r.commit_url ||
                      (!r.prefix && !validCatalogPrefix(prefixes[r.product] ?? r.product))
                    }
                    onClick={() =>
                      void act(async () => {
                        await op("catalog.publish", {
                          sha256: r.sha256,
                          upgrade_from: upgrades[r.sha256] ?? [],
                          ...(!r.prefix && { prefix: prefixes[r.product] ?? r.product }),
                        });
                        return "Release published. Existing apps keep their installed versions.";
                      })
                    }
                  >
                    Publish release
                  </button>
                </p>
              )}
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}
