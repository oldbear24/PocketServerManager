import type { RecordModel } from "pocketbase";

import type { BackupJob, RunStatus } from "./backupJobs";
import { parseDate } from "./format";
import { pb } from "./pb";

/** A snapshot of a target's repository (#30), as the panel lists it: the
 * newest first, with the job that made it, where the panel knows it. */
export type Snapshot = {
  id: string;
  short_id: string;
  time: string;
  /** the server it was backed up from, by its name */
  hostname: string;
  /** what it backed up: /volumes/<name> for a volume, a directory of the
   * server at its own path, or /<file> for a database's dump */
  paths: string[];
  tags: string[];
  size_bytes?: number;
  added_bytes?: number;
  job?: string;
  job_name?: string;
};

export type SnapshotList = { snapshots: Snapshot[]; truncated: boolean };

/** A file or directory of a snapshot. */
export type SnapshotEntry = {
  name: string;
  type: "dir" | "file" | "symlink" | string;
  path: string;
  size: number;
  mtime: string;
};

/** A directory of a snapshot, as the panel lists it: the directories first. */
export type SnapshotFiles = {
  path: string;
  type: string;
  entries: SnapshotEntry[];
  truncated: boolean;
};

/** Where a restore goes: where the snapshot was backed up from, a volume or a
 * directory of any server, or a file to download. */
export type RestoreKind = "original" | "volume" | "path" | "download";

export const restoreKinds: RestoreKind[] = ["original", "volume", "path", "download"];

/** A part of a restore: what of the snapshot goes where. */
export type RestorePart = {
  source: string;
  include?: string[];
  volume?: string;
  path?: string;
};

/** A file a dry run would restore, overwrite or remove. */
export type RestoreChange = {
  action: "restored" | "updated" | "deleted";
  item: string;
  size: number;
};

/** What a part's restore did, or a dry run would do. */
export type RestorePartResult = {
  source: string;
  /** the destination held files before */
  occupied: boolean;
  total_files: number;
  total_bytes: number;
  files_restored: number;
  bytes_restored: number;
  files_skipped: number;
  updated: number;
  deleted: number;
  changes?: RestoreChange[];
};

export type RestoreResult = {
  parts?: RestorePartResult[];
  /** the containers that use the destination, stopped while it restores */
  containers?: string[];
  /** those of them that did not start again, with why */
  not_started?: string[];
  /** the destination held files, and the restore did not say it may
   * overwrite them */
  refused?: boolean;
  file_name?: string;
  size_bytes?: number;
  archive?: boolean;
};

/** A restore, a dry run or a download, as its record keeps it. */
export type BackupRestore = RecordModel & {
  created: string;
  target: string;
  job: string;
  snapshot_id: string;
  snapshot_time: string;
  kind: RestoreKind;
  host: string;
  parts: RestorePart[] | null;
  /** what a download sends */
  source: string;
  dry_run: boolean;
  overwrite: boolean;
  delete: boolean;
  status: RunStatus;
  command: string;
  started_at: string;
  finished_at: string;
  result: RestoreResult | null;
  error: string;
  log: string;
  file: string;
  size_bytes: number;
  expires_at: string;
};

/** A restore as the panel takes it. */
export type NewRestore = {
  target: string;
  snapshot: string;
  snapshot_time: string;
  paths: string[];
  job?: string;
  kind: RestoreKind;
  host?: string;
  volume?: string;
  path?: string;
  /** what is restored, of the snapshot's paths or in them; none is all */
  sources: string[];
  dry_run: boolean;
  overwrite: boolean;
};

export const restoresApi = {
  snapshots: (target: string, job?: string) =>
    pb.send<SnapshotList>(`/api/pc/backup-targets/${target}/snapshots`, {
      query: job ? { job } : {},
    }),

  files: (target: string, snapshot: string, path: string) =>
    pb.send<SnapshotFiles>(`/api/pc/backup-targets/${target}/snapshots/${snapshot}/files`, {
      query: { path },
    }),

  restore: (body: NewRestore) =>
    pb.send<BackupRestore>("/api/pc/backup-restores", { method: "POST", body }),

  cancel: (command: string) => pb.send(`/api/pc/commands/${command}/cancel`, { method: "POST" }),
};

/** The directory that holds a path of a snapshot; / for one at the top. */
export function parentPath(path: string): string {
  const at = path.lastIndexOf("/");
  return at <= 0 ? "/" : path.slice(0, at);
}

/** The directories down to a path, for its breadcrumbs: /, then each one. */
export function pathCrumbs(path: string): { name: string; path: string }[] {
  const crumbs = [{ name: "/", path: "/" }];
  let at = "";
  for (const name of path.split("/").filter(Boolean)) {
    at += `/${name}`;
    crumbs.push({ name, path: at });
  }
  return crumbs;
}

/** Whether a path is a snapshot's path, or in one. */
export function inSnapshot(path: string, paths: string[]): boolean {
  return paths.some((root) => root === "/" || path === root || path.startsWith(`${root}/`));
}

/** What a snapshot backed up, as a person reads it: a volume by its name. */
export function describePath(path: string): string {
  return path.startsWith("/volumes/") ? path.slice("/volumes/".length) : path;
}

/** Why a snapshot cannot go back where it was backed up from, or "" when it
 * can: that needs its job, which knows the server, and no database's dump. */
export function originalProblem(
  snapshot: Pick<Snapshot, "job">,
  jobs: Pick<BackupJob, "id" | "source_kind">[],
): "" | "noJob" | "dump" {
  const job = jobs.find((item) => item.id === snapshot.job);
  if (!job) {
    return "noJob";
  }
  return job.source_kind === "db_dump" ? "dump" : "";
}

/** Whether a directory is one the panel restores into: absolute and clean,
 * not /, and not the kernel's or the Docker Engine's own. */
export function validRestoreDir(path: string): boolean {
  const value = path.trim();
  if (!value.startsWith("/") || value === "/" || value.endsWith("/")) {
    return false;
  }
  const parts = value.slice(1).split("/");
  if (parts.some((part) => part === "" || part === "." || part === "..")) {
    return false;
  }
  const owned = ["proc", "sys", "dev", "run"];
  if (owned.includes(parts[0])) {
    return false;
  }
  return !(
    parts[0] === "var" &&
    parts[1] === "lib" &&
    (parts[2] === "docker" || parts[2] === "containerd")
  );
}

/** What a restore's parts did, or would do, added up. */
export type RestoreTotals = {
  restored: number;
  updated: number;
  deleted: number;
  unchanged: number;
  bytes: number;
  /** some destination held files before */
  occupied: boolean;
};

export function restoreTotals(parts: RestorePartResult[] | undefined): RestoreTotals {
  const totals: RestoreTotals = {
    restored: 0,
    updated: 0,
    deleted: 0,
    unchanged: 0,
    bytes: 0,
    occupied: false,
  };
  for (const part of parts ?? []) {
    // restic counts what it overwrites among what it restores
    totals.restored += Math.max(0, (part.files_restored || 0) - (part.updated || 0));
    totals.updated += part.updated || 0;
    totals.deleted += part.deleted || 0;
    totals.unchanged += part.files_skipped || 0;
    totals.bytes += part.bytes_restored || 0;
    totals.occupied ||= Boolean(part.occupied);
  }
  return totals;
}

/** The files a dry run would change, of every part, overwrites and removals
 * first. */
export function restoreChanges(parts: RestorePartResult[] | undefined): RestoreChange[] {
  const rank: Record<string, number> = { deleted: 0, updated: 1, restored: 2 };
  return (parts ?? [])
    .flatMap((part) => part.changes ?? [])
    .sort((a, b) => (rank[a.action] ?? 3) - (rank[b.action] ?? 3) || a.item.localeCompare(b.item));
}

/** Whether a restore is still to end. */
export function restoreGoing(restore: Pick<BackupRestore, "status">): boolean {
  return restore.status === "queued" || restore.status === "running";
}

/** Whether a download can still be downloaded. */
export function downloadable(
  restore: Pick<BackupRestore, "file" | "expires_at">,
  now: number,
): boolean {
  if (!restore.file) {
    return false;
  }
  const expires = parseDate(restore.expires_at);
  return !expires || expires.getTime() > now;
}
