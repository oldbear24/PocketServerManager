import { ChevronRight, Download, File, Folder, Link2 } from "lucide-react";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { useToast } from "../components/toast";
import {
  Banner,
  Button,
  Card,
  Drawer,
  EmptyState,
  Field,
  ProgressBar,
  StatusPill,
  type Tone,
} from "../components/ui";
import { errorMessage } from "../lib/api";
import { formatMoment, type BackupJob, type RunStatus } from "../lib/backupJobs";
import {
  describePath,
  downloadable,
  inSnapshot,
  originalProblem,
  parentPath,
  pathCrumbs,
  restoreChanges,
  restoreGoing,
  restoresApi,
  restoreTotals,
  validRestoreDir,
  type BackupRestore,
  type RestoreKind,
  type Snapshot,
  type SnapshotFiles,
  type SnapshotList,
} from "../lib/backupRestores";
import { serverOption, type BackupTarget } from "../lib/backups";
import { validVolume } from "../lib/backupJobs";
import { formatBytes, formatDateTime, formatNumber } from "../lib/format";
import { useMounted } from "../lib/mounted";
import { pb } from "../lib/pb";
import { useLiveList, useLiveRecord } from "../lib/realtime";
import type { Command, Host } from "../lib/types";

/** What is being loaded, and how it went. */
type Loaded<T> = { loading: boolean; error: unknown; data: T | null };

const statusTone: Record<RunStatus, Tone> = {
  queued: "info",
  running: "info",
  succeeded: "ok",
  failed: "err",
  skipped: "warn",
  cancelled: "off",
};

/** A size, with 0 as 0 B. */
function size(bytes: number): string {
  return bytes > 0 ? formatBytes(bytes) : `${formatNumber(0)} B`;
}

/** The snapshots of a target, or of one job there, the newest first; admins
 * look into one, and restore or download what they choose of it (#30). */
export function SnapshotsDrawer({
  targets,
  jobs,
  hosts,
  job,
  isAdmin,
  onClose,
}: {
  targets: BackupTarget[];
  jobs: BackupJob[];
  hosts: Host[];
  /** the job whose snapshots are listed; none lists every snapshot */
  job?: BackupJob;
  isAdmin: boolean;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const mounted = useMounted();
  const choices = useMemo(
    () =>
      targets.filter(
        (target) =>
          target.status !== "pending" && (!job || (job.targets ?? []).includes(target.id)),
      ),
    [targets, job],
  );
  const [targetId, setTargetId] = useState(choices[0]?.id ?? "");
  const target = choices.find((item) => item.id === targetId);
  const [list, setList] = useState<Loaded<SnapshotList>>({
    loading: false,
    error: null,
    data: null,
  });
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);

  useEffect(() => {
    if (!targetId) {
      return;
    }
    setList({ loading: true, error: null, data: null });
    setSnapshot(null);
    restoresApi.snapshots(targetId, job?.id).then(
      (data) => mounted.current && setList({ loading: false, error: null, data }),
      (error: unknown) => mounted.current && setList({ loading: false, error, data: null }),
    );
  }, [targetId, job?.id, mounted]);

  const title = job
    ? t("backups.restore.snapshotsOf", { name: job.name })
    : t("backups.restore.snapshots");

  if (snapshot && target) {
    return (
      <SnapshotView
        snapshot={snapshot}
        target={target}
        jobs={jobs}
        hosts={hosts}
        onBack={() => setSnapshot(null)}
        onClose={onClose}
      />
    );
  }

  let body: ReactNode;
  if (choices.length === 0) {
    body = <p className="muted">{t("backups.restore.noTargets")}</p>;
  } else if (list.error) {
    body = <Banner tone="err">{errorMessage(list.error)}</Banner>;
  } else if (list.loading || !list.data) {
    body = <p className="muted">{t("backups.restore.reading")}</p>;
  } else if (list.data.snapshots.length === 0) {
    body = (
      <EmptyState title={t("backups.restore.noSnapshotsTitle")}>
        {t("backups.restore.noSnapshotsText")}
      </EmptyState>
    );
  } else {
    body = (
      <ul className="snapshot-list" aria-label={t("backups.restore.snapshots")}>
        {list.data.snapshots.map((item) => (
          <li key={item.id}>
            <div className="snapshot-main">
              <div>
                <span className="mono">{formatDateTime(item.time)}</span>
                <span className="faint mono">{` · ${item.short_id || item.id.slice(0, 8)}`}</span>
              </div>
              <div className="muted small">
                {[item.job_name ?? (item.job ? t("backups.restore.jobGone") : ""), item.hostname]
                  .filter(Boolean)
                  .join(" · ")}
              </div>
              <div className="small mono snapshot-paths" title={item.paths.join("\n")}>
                {item.paths.map(describePath).join(", ")}
              </div>
            </div>
            <div className="snapshot-side">
              {typeof item.size_bytes === "number" && (
                <span className="muted small">{size(item.size_bytes)}</span>
              )}
              {isAdmin && (
                <Button
                  size="small"
                  aria-label={t("backups.restore.openName", { time: formatDateTime(item.time) })}
                  onClick={() => setSnapshot(item)}
                >
                  {t("backups.restore.open")}
                </Button>
              )}
            </div>
          </li>
        ))}
      </ul>
    );
  }

  return (
    <Drawer
      title={title}
      onClose={onClose}
      actions={<Button onClick={onClose}>{t("common.close")}</Button>}
    >
      {choices.length > 1 && (
        <Field label={t("backups.restore.target")} htmlFor="snapshots-target">
          <select
            id="snapshots-target"
            className="input"
            value={targetId}
            onChange={(event) => setTargetId(event.target.value)}
          >
            {choices.map((item) => (
              <option key={item.id} value={item.id}>
                {item.name}
              </option>
            ))}
          </select>
        </Field>
      )}
      {list.data?.truncated && <p className="muted small">{t("backups.restore.truncated")}</p>}
      {body}
      {!isAdmin && choices.length > 0 && (
        <p className="muted small">{t("backups.restore.adminsRestore")}</p>
      )}
    </Drawer>
  );
}

/** A snapshot's files, of which what is chosen is restored or downloaded. */
function SnapshotView({
  snapshot,
  target,
  jobs,
  hosts,
  onBack,
  onClose,
}: {
  snapshot: Snapshot;
  target: BackupTarget;
  jobs: BackupJob[];
  hosts: Host[];
  onBack: () => void;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const mounted = useMounted();
  const [dir, setDir] = useState(snapshot.paths.length === 1 ? snapshot.paths[0] : "/");
  const [files, setFiles] = useState<Loaded<SnapshotFiles>>({
    loading: true,
    error: null,
    data: null,
  });
  const [chosen, setChosen] = useState<string[]>([]);
  const [restoring, setRestoring] = useState(false);

  useEffect(() => {
    setFiles((current) => ({ ...current, loading: true, error: null }));
    restoresApi.files(target.id, snapshot.id, dir).then(
      (data) => mounted.current && setFiles({ loading: false, error: null, data }),
      (error: unknown) => mounted.current && setFiles({ loading: false, error, data: null }),
    );
  }, [target.id, snapshot.id, dir, mounted]);

  const toggle = (path: string) =>
    setChosen((current) =>
      current.includes(path) ? current.filter((item) => item !== path) : [...current, path],
    );

  if (restoring) {
    return (
      <RestoreForm
        snapshot={snapshot}
        target={target}
        jobs={jobs}
        hosts={hosts}
        sources={chosen}
        onBack={() => setRestoring(false)}
        onDone={onClose}
      />
    );
  }

  const crumbs = pathCrumbs(dir);
  let body: ReactNode;
  if (files.error) {
    body = <Banner tone="err">{errorMessage(files.error)}</Banner>;
  } else if (!files.data) {
    body = <p className="muted">{t("backups.restore.reading")}</p>;
  } else if (files.data.entries.length === 0) {
    body = <p className="muted">{t("backups.restore.emptyDir")}</p>;
  } else {
    body = (
      <ul className="snapshot-files" aria-label={t("backups.restore.filesOf", { path: dir })}>
        {files.data.entries.map((entry) => {
          const choosable = inSnapshot(entry.path, snapshot.paths);
          const Icon = entry.type === "dir" ? Folder : entry.type === "symlink" ? Link2 : File;
          return (
            <li key={entry.path}>
              <label className="checkbox">
                <input
                  type="checkbox"
                  disabled={!choosable}
                  checked={chosen.includes(entry.path)}
                  aria-label={t("backups.restore.choose", { name: entry.name })}
                  onChange={() => toggle(entry.path)}
                />
              </label>
              <Icon size={15} aria-hidden="true" />
              {entry.type === "dir" ? (
                <button
                  type="button"
                  className="link-button mono"
                  onClick={() => setDir(entry.path)}
                >
                  {entry.name}
                </button>
              ) : (
                <span className="mono">{entry.name}</span>
              )}
              <span className="faint small">{entry.type === "file" ? size(entry.size) : ""}</span>
            </li>
          );
        })}
      </ul>
    );
  }

  return (
    <Drawer
      title={t("backups.restore.snapshotTitle", { time: formatDateTime(snapshot.time) })}
      onClose={onClose}
      actions={
        <>
          <Button onClick={onBack}>{t("common.back")}</Button>
          <Button variant="primary" onClick={() => setRestoring(true)}>
            {chosen.length > 0
              ? t("backups.restore.restoreChosen", { count: chosen.length })
              : t("backups.restore.restoreAll")}
          </Button>
        </>
      }
    >
      <dl className="facts">
        <dt>{t("backups.restore.target")}</dt>
        <dd>{target.name}</dd>
        <dt>{t("backups.restore.from")}</dt>
        <dd>
          {[snapshot.job_name, snapshot.hostname].filter(Boolean).join(" · ")}
          <span className="faint mono">{` · ${snapshot.id.slice(0, 8)}`}</span>
        </dd>
        <dt>{t("backups.restore.paths")}</dt>
        <dd className="mono">{snapshot.paths.join(", ")}</dd>
      </dl>
      <nav className="snapshot-crumbs mono" aria-label={t("backups.restore.where")}>
        {crumbs.map((crumb, index) => (
          <span key={crumb.path}>
            {index > 1 && <ChevronRight size={12} aria-hidden="true" />}
            {index === crumbs.length - 1 ? (
              <span aria-current="location">{crumb.name}</span>
            ) : (
              <button type="button" className="link-button" onClick={() => setDir(crumb.path)}>
                {crumb.name}
              </button>
            )}
          </span>
        ))}
        {dir !== "/" && (
          <button type="button" className="link-button up" onClick={() => setDir(parentPath(dir))}>
            {t("backups.restore.up")}
          </button>
        )}
      </nav>
      {files.data?.truncated && <p className="muted small">{t("backups.restore.manyFiles")}</p>}
      {body}
      <p className="muted small">
        {chosen.length > 0
          ? t("backups.restore.chosenNote", { count: chosen.length })
          : t("backups.restore.nothingChosen")}
      </p>
    </Drawer>
  );
}

/** Where what was chosen of a snapshot goes, a dry run of it, and the
 * restore, which overwrites only once confirmed. */
function RestoreForm({
  snapshot,
  target,
  jobs,
  hosts,
  sources,
  onBack,
  onDone,
}: {
  snapshot: Snapshot;
  target: BackupTarget;
  jobs: BackupJob[];
  hosts: Host[];
  sources: string[];
  onBack: () => void;
  onDone: () => void;
}) {
  const { t } = useTranslation();
  const toast = useToast();
  const mounted = useMounted();
  const problem = originalProblem(snapshot, jobs);
  const local = target.kind === "local";
  const [kind, setKind] = useState<RestoreKind>(
    problem === "" ? "original" : local ? "path" : "volume",
  );
  const origin = hosts.find((host) => host.name === snapshot.hostname);
  const [host, setHost] = useState(local ? target.host : (origin?.id ?? target.host));
  const volumes = snapshot.paths.filter((path) => path.startsWith("/volumes/"));
  const [volume, setVolume] = useState(volumes.length === 1 ? describePath(volumes[0]) : "");
  const [dir, setDir] = useState("");
  const [overwrite, setOverwrite] = useState(false);
  const [busy, setBusy] = useState(false);
  const [dryRun, setDryRun] = useState<string | null>(null);
  const dry = useLiveRecord<BackupRestore>("backup_restores", dryRun ?? undefined);

  const kinds: RestoreKind[] = ["original", "volume", "path", "download"];
  const unavailable = (item: RestoreKind): string => {
    if (item === "original" && problem) {
      return t(`backups.restore.original.${problem}`);
    }
    if (item === "download" && sources.length > 1) {
      return t("backups.restore.downloadOne");
    }
    return "";
  };
  const destinationReady =
    kind === "original" ||
    kind === "download" ||
    (kind === "volume" && validVolume(volume) && host !== "") ||
    (kind === "path" && validRestoreDir(dir) && host !== "");
  const needsConfirm = kind === "original";

  const body = (dryRunning: boolean) => ({
    target: target.id,
    snapshot: snapshot.id,
    snapshot_time: snapshot.time,
    paths: snapshot.paths,
    job: snapshot.job,
    kind,
    host: kind === "volume" || kind === "path" ? host : undefined,
    volume: kind === "volume" ? volume.trim() : undefined,
    path: kind === "path" ? dir.trim() : undefined,
    sources,
    dry_run: dryRunning,
    overwrite: !dryRunning && overwrite,
  });

  const send = async (dryRunning: boolean) => {
    setBusy(true);
    try {
      const restore = await restoresApi.restore(body(dryRunning));
      if (!mounted.current) {
        return;
      }
      if (dryRunning) {
        setDryRun(restore.id);
      } else {
        toast.success(
          kind === "download" ? t("backups.restore.downloadStarted") : t("backups.restore.started"),
        );
        onDone();
      }
    } catch (err) {
      toast.error(err);
    } finally {
      if (mounted.current) {
        setBusy(false);
      }
    }
  };

  const dryRecord = dry.record;
  const dryGoing = dryRun !== null && (!dryRecord || restoreGoing(dryRecord));
  return (
    <Drawer
      title={t("backups.restore.title")}
      onClose={onDone}
      actions={
        <>
          <Button onClick={onBack}>{t("common.back")}</Button>
          {kind !== "download" && (
            <Button
              disabled={busy || dryGoing || !destinationReady}
              onClick={() => void send(true)}
            >
              {dryGoing ? t("backups.restore.dryRunning") : t("backups.restore.dryRun")}
            </Button>
          )}
          <Button
            variant={kind === "download" ? "primary" : "danger"}
            disabled={
              busy || !destinationReady || unavailable(kind) !== "" || (needsConfirm && !overwrite)
            }
            onClick={() => void send(false)}
          >
            {kind === "download" ? (
              <>
                <Download size={15} aria-hidden="true" /> {t("backups.restore.download")}
              </>
            ) : (
              t("backups.restore.restore")
            )}
          </Button>
        </>
      }
    >
      <p className="muted small">
        {sources.length > 0
          ? t("backups.restore.what", { list: sources.join(", ") })
          : t("backups.restore.whatAll", { list: snapshot.paths.join(", ") })}
      </p>
      <fieldset className="dialog-fieldset" disabled={busy}>
        <legend className="drawer-heading">{t("backups.restore.whereTo")}</legend>
        <div className="choice-grid">
          {kinds.map((item) => {
            const why = unavailable(item);
            return (
              <button
                key={item}
                type="button"
                className={`choice${kind === item ? " active" : ""}`}
                aria-pressed={kind === item}
                disabled={why !== ""}
                title={why || undefined}
                onClick={() => {
                  setKind(item);
                  setDryRun(null);
                  setOverwrite(false);
                }}
              >
                <span className="choice-title">{t(`backups.restore.kind.${item}`)}</span>
                <span className="choice-note">{why || t(`backups.restore.kindNote.${item}`)}</span>
              </button>
            );
          })}
        </div>

        {(kind === "volume" || kind === "path") && (
          <Field label={t("backups.server")} htmlFor="restore-host">
            <select
              id="restore-host"
              className="input"
              value={host}
              disabled={local}
              onChange={(event) => {
                setHost(event.target.value);
                setDryRun(null);
              }}
            >
              {hosts.map((item) => (
                <option key={item.id} value={item.id}>
                  {serverOption(item, t("backups.serverOffline"))}
                </option>
              ))}
            </select>
            {local && <p className="muted small">{t("backups.restore.localHere")}</p>}
          </Field>
        )}
        {kind === "volume" && (
          <Field
            label={t("backups.restore.volume")}
            htmlFor="restore-volume"
            error={
              volume.trim() !== "" && !validVolume(volume)
                ? t("backups.job.volumeInvalid")
                : undefined
            }
          >
            <input
              id="restore-volume"
              className="input mono"
              autoComplete="off"
              spellCheck={false}
              value={volume}
              onChange={(event) => {
                setVolume(event.target.value);
                setDryRun(null);
              }}
            />
            <p className="muted small">{t("backups.restore.volumeNote")}</p>
          </Field>
        )}
        {kind === "path" && (
          <Field
            label={t("backups.restore.dir")}
            htmlFor="restore-dir"
            error={
              dir.trim() !== "" && !validRestoreDir(dir)
                ? t("backups.restore.dirInvalid")
                : undefined
            }
          >
            <input
              id="restore-dir"
              className="input mono"
              autoComplete="off"
              spellCheck={false}
              placeholder="/srv/restore"
              value={dir}
              onChange={(event) => {
                setDir(event.target.value);
                setDryRun(null);
              }}
            />
            <p className="muted small">{t("backups.restore.dirNote")}</p>
          </Field>
        )}
        {kind === "download" && <p className="muted small">{t("backups.restore.downloadNote")}</p>}

        {kind !== "download" && (
          <label className="checkbox restore-confirm">
            <input
              type="checkbox"
              checked={overwrite}
              onChange={(event) => setOverwrite(event.target.checked)}
            />
            <span>
              {kind === "original"
                ? t("backups.restore.confirmOriginal")
                : t("backups.restore.confirmOverwrite")}
            </span>
          </label>
        )}
      </fieldset>

      {dryRun && <DryRunResult restore={dryRecord} error={dry.error} />}
    </Drawer>
  );
}

/** What a dry run says a restore would do. */
function DryRunResult({ restore, error }: { restore: BackupRestore | null; error: unknown }) {
  const { t } = useTranslation();
  if (error) {
    return <Banner tone="err">{errorMessage(error)}</Banner>;
  }
  if (!restore || restoreGoing(restore)) {
    return <p className="muted">{t("backups.restore.dryRunning")}</p>;
  }
  if (restore.status !== "succeeded") {
    return <Banner tone="err">{restore.error || t(`backups.runStatus.${restore.status}`)}</Banner>;
  }
  const parts = restore.result?.parts;
  const totals = restoreTotals(parts);
  const changes = restoreChanges(parts);
  const containers = restore.result?.containers ?? [];
  return (
    <section className="dry-run" aria-label={t("backups.restore.dryRunResult")}>
      <h3 className="drawer-heading">{t("backups.restore.dryRunResult")}</h3>
      <ul className="dry-run-totals">
        <li>{t("backups.restore.totals.restored", { count: totals.restored })}</li>
        <li className={totals.updated > 0 ? "warn-text" : undefined}>
          {t("backups.restore.totals.updated", { count: totals.updated })}
        </li>
        <li className={totals.deleted > 0 ? "warn-text" : undefined}>
          {t("backups.restore.totals.deleted", { count: totals.deleted })}
        </li>
        <li>{t("backups.restore.totals.unchanged", { count: totals.unchanged })}</li>
      </ul>
      {totals.occupied && restore.kind !== "original" && (
        <Banner tone="warn">{t("backups.restore.occupied")}</Banner>
      )}
      {containers.length > 0 ? (
        <p className="small">
          {t("backups.restore.stops", { count: containers.length, list: containers.join(", ") })}
        </p>
      ) : (
        <p className="muted small">{t("backups.restore.stopsNone")}</p>
      )}
      {changes.length > 0 && (
        <ul className="dry-run-changes mono small">
          {changes.map((change) => (
            <li key={`${change.action}${change.item}`} className={`change-${change.action}`}>
              <span>{t(`backups.restore.change.${change.action}`)}</span> {change.item}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

/** How far a restore that runs got, as its command says. */
function RestoreProgress({ command }: { command: string }) {
  const { t } = useTranslation();
  const { record } = useLiveRecord<Command>("commands", command || undefined);
  const percent = record?.progress?.percent;
  if (typeof percent !== "number" || percent < 0) {
    return null;
  }
  return (
    <ProgressBar value={percent} label={t("backups.restore.progress")} warnAt={101} errAt={101} />
  );
}

/** The restores, dry runs and downloads of the last weeks, the newest
 * first: how each went, the download while it is kept, and a way to stop one
 * that runs. */
export function RestoresCard({
  targets,
  hosts,
  now,
}: {
  targets: BackupTarget[];
  hosts: Host[];
  now: number;
}) {
  const { t } = useTranslation();
  const toast = useToast();
  const restores = useLiveList<BackupRestore>("backup_restores", { sort: "-created", perPage: 20 });

  const download = async (restore: BackupRestore) => {
    try {
      const token = await pb.files.getToken();
      window.location.href = pb.files.getURL(restore, restore.file, { token, download: true });
    } catch (err) {
      toast.error(err);
    }
  };
  const cancel = async (restore: BackupRestore) => {
    try {
      await restoresApi.cancel(restore.command);
    } catch (err) {
      toast.error(err);
    }
  };

  const where = (restore: BackupRestore) => {
    const server = hosts.find((host) => host.id === restore.host)?.name ?? "–";
    const part = restore.parts?.[0];
    switch (restore.kind) {
      case "original":
        return t("backups.restore.to.original", { server });
      case "volume":
        return t("backups.restore.to.volume", { name: part?.volume ?? "", server });
      case "path":
        return t("backups.restore.to.path", { path: part?.path ?? "", server });
      default:
        return t("backups.restore.to.download");
    }
  };

  let body: ReactNode;
  if (restores.error) {
    body = (
      <div className="card-pad">
        <Banner tone="err">{errorMessage(restores.error)}</Banner>
      </div>
    );
  } else if (restores.loading && restores.items.length === 0) {
    body = <p className="card-pad muted">{t("common.loading")}</p>;
  } else if (restores.items.length === 0) {
    body = <p className="card-pad muted">{t("backups.restore.none")}</p>;
  } else {
    body = (
      <ul className="restore-list">
        {restores.items.map((restore) => {
          const target = targets.find((item) => item.id === restore.target)?.name ?? "–";
          const totals = restoreTotals(restore.result?.parts);
          const notStarted = restore.result?.not_started ?? [];
          const what =
            restore.kind === "download"
              ? restore.source
              : (restore.parts ?? []).map((part) => part.source).join(", ");
          return (
            <li key={restore.id}>
              <div className="restore-main">
                <div>
                  <StatusPill tone={statusTone[restore.status]}>
                    {restore.dry_run
                      ? t("backups.restore.dryRunStatus", {
                          status: t(`backups.runStatus.${restore.status}`),
                        })
                      : t(`backups.runStatus.${restore.status}`)}
                  </StatusPill>{" "}
                  <span>{where(restore)}</span>
                </div>
                <div className="muted small">
                  {t("backups.restore.of", {
                    what: what || "/",
                    snapshot: restore.snapshot_id.slice(0, 8),
                    target,
                  })}
                  {` · ${formatMoment(restore.created, now)}`}
                </div>
                {restore.status === "running" && <RestoreProgress command={restore.command} />}
                {restore.status === "succeeded" && restore.kind !== "download" && (
                  <div className="small">
                    {restore.dry_run
                      ? t("backups.restore.wouldSummary", {
                          restored: totals.restored + totals.updated,
                          deleted: totals.deleted,
                        })
                      : t("backups.restore.summary", {
                          restored: totals.restored + totals.updated,
                          deleted: totals.deleted,
                          size: size(totals.bytes),
                        })}
                  </div>
                )}
                {restore.error && <div className="err-text small">{restore.error}</div>}
                {notStarted.length > 0 && (
                  <Banner tone="err">
                    {t("backups.restore.notStarted", { list: notStarted.join("; ") })}
                  </Banner>
                )}
                {restore.log && (
                  <details>
                    <summary className="small">{t("backups.restore.log")}</summary>
                    <pre className="restore-log mono small">{restore.log}</pre>
                  </details>
                )}
              </div>
              <div className="row-actions">
                {restore.kind === "download" && downloadable(restore, now) && (
                  <Button
                    size="small"
                    aria-label={t("backups.restore.downloadName", { name: restore.file })}
                    onClick={() => void download(restore)}
                  >
                    <Download size={14} aria-hidden="true" />{" "}
                    {t("backups.restore.downloadSize", { size: size(restore.size_bytes) })}
                  </Button>
                )}
                {restore.kind === "download" && restore.file && !downloadable(restore, now) && (
                  <span className="faint small">{t("backups.restore.expired")}</span>
                )}
                {restoreGoing(restore) && restore.command && (
                  <Button size="small" variant="danger" onClick={() => void cancel(restore)}>
                    {t("common.cancel")}
                  </Button>
                )}
              </div>
            </li>
          );
        })}
      </ul>
    );
  }

  return (
    <Card title={t("backups.restore.historyTitle")} flush>
      {body}
    </Card>
  );
}
