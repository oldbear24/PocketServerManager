import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";

import { ToastProvider } from "../components/toast";
import "../i18n";
import type { BackupJob } from "../lib/backupJobs";
import type { BackupRestore, Snapshot } from "../lib/backupRestores";
import type { BackupTarget } from "../lib/backups";
import { pb } from "../lib/pb";
import type { Host } from "../lib/types";
import { RestoresCard, SnapshotsDrawer } from "./BackupRestores";

const now = Date.parse("2026-11-09T12:00:00Z");

const live = vi.hoisted(() => ({
  lists: {} as Record<string, unknown[]>,
  records: {} as Record<string, unknown>,
}));
vi.mock("../lib/realtime", () => {
  const list = (collection: string) => {
    const items = live.lists[collection] ?? [];
    return { items, loading: false, error: null, total: items.length, reload: () => {} };
  };
  return {
    useLiveList: list,
    useLiveRecords: list,
    useNow: () => now,
    useLiveRecord: (_collection: string, id?: string) => ({
      record: (id && live.records[id]) || null,
      loading: false,
      error: null,
    }),
  };
});

beforeAll(() => {
  HTMLDialogElement.prototype.showModal = function showModal(this: HTMLDialogElement) {
    this.open = true;
  };
  HTMLDialogElement.prototype.close = function close(this: HTMLDialogElement) {
    this.open = false;
  };
});

afterEach(() => {
  vi.restoreAllMocks();
  live.lists = {};
  live.records = {};
});

const hosts = [
  { id: "h1", name: "pve-01", status: "online" },
  { id: "h2", name: "nas", status: "online" },
] as Host[];

const bucket = {
  id: "t1",
  name: "Backblaze B2",
  kind: "s3",
  host: "h1",
  status: "ok",
} as BackupTarget;
const disk = {
  id: "t2",
  name: "Panel disk",
  kind: "local",
  host: "h2",
  status: "ok",
} as BackupTarget;

const app = {
  id: "j1",
  name: "app",
  host: "h1",
  source_kind: "volume",
  targets: ["t1", "t2"],
} as BackupJob;
const db = {
  id: "j2",
  name: "db",
  host: "h1",
  source_kind: "db_dump",
  targets: ["t1"],
} as BackupJob;

const snapshot: Snapshot = {
  id: "f".repeat(64),
  short_id: "ffffffff",
  time: "2026-11-09T03:00:00Z",
  hostname: "pve-01",
  paths: ["/volumes/app_data"],
  tags: ["pocketcloud", "job:j1"],
  size_bytes: 2048,
  job: "j1",
  job_name: "app",
};

/** The panel as the drawer reads it: a target's snapshots, the files of one,
 * and the restores it is asked for. */
function panel(snapshots: Snapshot[] = [snapshot]) {
  return vi.spyOn(pb, "send").mockImplementation(async (url: string, options?: unknown) => {
    const body = (options as { body?: Record<string, unknown> } | undefined)?.body;
    if (url.endsWith("/snapshots")) {
      return { snapshots, truncated: false };
    }
    if (url.endsWith("/files")) {
      return {
        path: "/volumes/app_data",
        type: "dir",
        truncated: false,
        entries: [
          { name: "conf", type: "dir", path: "/volumes/app_data/conf", size: 0, mtime: "" },
          {
            name: "data.txt",
            type: "file",
            path: "/volumes/app_data/data.txt",
            size: 12,
            mtime: "",
          },
        ],
      };
    }
    if (url === "/api/pc/backup-restores") {
      return { id: body?.dry_run ? "dry1" : "r1" };
    }
    throw new Error(`unexpected ${url}`);
  });
}

function drawer(props: { job?: BackupJob; isAdmin?: boolean; jobs?: BackupJob[] } = {}) {
  const onClose = vi.fn();
  render(
    <MemoryRouter>
      <ToastProvider>
        <SnapshotsDrawer
          targets={[bucket, disk]}
          jobs={props.jobs ?? [app, db]}
          hosts={hosts}
          job={props.job}
          isAdmin={props.isAdmin ?? true}
          onClose={onClose}
        />
      </ToastProvider>
    </MemoryRouter>,
  );
  return onClose;
}

describe("SnapshotsDrawer", () => {
  it("lists a job's snapshots in its targets, which operators cannot open", async () => {
    const send = panel();
    drawer({ job: app, isAdmin: false });
    expect(await screen.findByText("pve-01", { exact: false })).toBeInTheDocument();
    expect(send).toHaveBeenCalledWith("/api/pc/backup-targets/t1/snapshots", {
      query: { job: "j1" },
    });
    expect(screen.getByText("app_data")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Open the snapshot/ })).not.toBeInTheDocument();
    expect(screen.getByText("Admins look into snapshots and restore them.")).toBeInTheDocument();

    // the job's other target
    fireEvent.change(screen.getByLabelText("Target"), { target: { value: "t2" } });
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/backup-targets/t2/snapshots", {
        query: { job: "j1" },
      }),
    );
  });

  it("restores where it was backed up from after a dry run, once confirmed", async () => {
    const send = panel();
    const onClose = drawer({ job: app });
    fireEvent.click(await screen.findByRole("button", { name: /Open the snapshot/ }));
    expect(send).toHaveBeenCalledWith(`/api/pc/backup-targets/t1/snapshots/${snapshot.id}/files`, {
      query: { path: "/volumes/app_data" },
    });
    fireEvent.click(await screen.findByLabelText("Choose data.txt"));
    fireEvent.click(screen.getByRole("button", { name: "Restore 1 chosen…" }));

    const dialog = screen.getByRole("dialog", { name: "Restore" });
    expect(
      within(dialog).getByRole("button", { name: /Where it was backed up from/ }),
    ).toHaveAttribute("aria-pressed", "true");
    const restore = within(dialog).getByRole("button", { name: "Restore" });
    expect(restore).toBeDisabled();

    // what it would do, before anything is changed
    live.records.dry1 = {
      id: "dry1",
      kind: "original",
      status: "succeeded",
      dry_run: true,
      result: {
        containers: ["app-web-1", "app-db-1"],
        parts: [
          {
            source: "/volumes/app_data",
            occupied: true,
            total_files: 2,
            total_bytes: 24,
            files_restored: 1,
            bytes_restored: 12,
            files_skipped: 1,
            updated: 1,
            deleted: 1,
            changes: [
              { action: "updated", item: "/data.txt", size: 12 },
              { action: "deleted", item: "/new.txt", size: 0 },
            ],
          },
        ],
      },
    } as unknown as BackupRestore;
    fireEvent.click(within(dialog).getByRole("button", { name: "Dry run" }));
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/backup-restores", {
        method: "POST",
        body: expect.objectContaining({
          target: "t1",
          snapshot: snapshot.id,
          job: "j1",
          kind: "original",
          sources: ["/volumes/app_data/data.txt"],
          paths: ["/volumes/app_data"],
          dry_run: true,
          overwrite: false,
        }),
      }),
    );
    const result = await within(dialog).findByRole("region", { name: "What the restore would do" });
    expect(within(result).getByText("1 file overwritten")).toBeInTheDocument();
    expect(within(result).getByText("1 file removed")).toBeInTheDocument();
    expect(
      within(result).getByText(
        "It stops app-web-1, app-db-1 while it restores, and starts them again after.",
      ),
    ).toBeInTheDocument();
    expect(within(result).getByText("/new.txt", { exact: false })).toBeInTheDocument();

    // it overwrites only once confirmed
    fireEvent.click(
      within(dialog).getByLabelText(
        "Replace what is there now: files the snapshot does not hold are removed.",
      ),
    );
    expect(restore).toBeEnabled();
    fireEvent.click(restore);
    await waitFor(() =>
      expect(send).toHaveBeenLastCalledWith("/api/pc/backup-restores", {
        method: "POST",
        body: expect.objectContaining({ kind: "original", dry_run: false, overwrite: true }),
      }),
    );
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  it("restores a dump elsewhere only, and a local target on its own server", async () => {
    const send = panel([{ ...snapshot, job: "j2", job_name: "db", paths: ["/shop-db.pgdump"] }]);
    drawer({ job: db });
    fireEvent.click(await screen.findByRole("button", { name: /Open the snapshot/ }));
    await screen.findByLabelText("Choose data.txt");
    fireEvent.click(screen.getByRole("button", { name: "Restore all…" }));
    const dialog = screen.getByRole("dialog", { name: "Restore" });
    expect(
      within(dialog).getByRole("button", { name: /Where it was backed up from/ }),
    ).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: /A volume/ })).toHaveAttribute(
      "aria-pressed",
      "true",
    );

    // a download needs no confirmation
    fireEvent.click(within(dialog).getByRole("button", { name: /Download.*tar archive/ }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Download" }));
    await waitFor(() =>
      expect(send).toHaveBeenLastCalledWith("/api/pc/backup-restores", {
        method: "POST",
        body: expect.objectContaining({ kind: "download", sources: [], dry_run: false }),
      }),
    );
  });

  it("keeps a local target's restore on its own server", async () => {
    panel();
    drawer({ job: { ...app, targets: ["t2"] } });
    fireEvent.click(await screen.findByRole("button", { name: /Open the snapshot/ }));
    fireEvent.click(await screen.findByRole("button", { name: "Restore all…" }));
    const dialog = screen.getByRole("dialog", { name: "Restore" });
    fireEvent.click(within(dialog).getByRole("button", { name: /A directory/ }));
    const server = within(dialog).getByLabelText("Server");
    expect(server).toBeDisabled();
    expect(server).toHaveValue("h2");
    const dir = within(dialog).getByLabelText("Directory");
    fireEvent.change(dir, { target: { value: "/var/lib/docker/x" } });
    expect(within(dialog).getByText(/An absolute directory such as/)).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Dry run" })).toBeDisabled();
    fireEvent.change(dir, { target: { value: "/srv/restored" } });
    expect(within(dialog).getByRole("button", { name: "Dry run" })).toBeEnabled();
  });
});

describe("RestoresCard", () => {
  it("shows how restores went, their downloads, and stops one that runs", async () => {
    live.lists.backup_restores = [
      {
        id: "r1",
        collectionId: "backup_restores",
        collectionName: "backup_restores",
        created: "2026-11-09 11:00:00.000Z",
        target: "t1",
        snapshot_id: snapshot.id,
        kind: "original",
        host: "h1",
        parts: [{ source: "/volumes/app_data", volume: "app_data" }],
        status: "succeeded",
        dry_run: false,
        result: {
          parts: [{ files_restored: 3, updated: 1, deleted: 2, bytes_restored: 2048 }],
          not_started: ["app-web-1: port is taken"],
        },
        error: "",
        log: "Stopping app-web-1",
        file: "",
      },
      {
        id: "r2",
        collectionId: "backup_restores",
        collectionName: "backup_restores",
        created: "2026-11-09 11:30:00.000Z",
        target: "t1",
        snapshot_id: snapshot.id,
        kind: "download",
        host: "h1",
        source: "/volumes/app_data",
        status: "succeeded",
        result: {},
        error: "",
        log: "",
        file: "app_data_x1.tar",
        size_bytes: 4096,
        expires_at: "2026-11-11 11:30:00.000Z",
      },
      {
        id: "r3",
        collectionId: "backup_restores",
        collectionName: "backup_restores",
        created: "2026-11-09 11:50:00.000Z",
        target: "t2",
        snapshot_id: snapshot.id,
        kind: "volume",
        host: "h2",
        parts: [{ source: "/volumes/app_data", volume: "copy" }],
        status: "queued",
        command: "c3",
        result: null,
        error: "",
        log: "",
        file: "",
      },
    ];
    const send = vi.spyOn(pb, "send").mockResolvedValue(undefined);
    render(
      <MemoryRouter>
        <ToastProvider>
          <RestoresCard targets={[bucket, disk]} hosts={hosts} now={now} />
        </ToastProvider>
      </MemoryRouter>,
    );
    expect(screen.getByText("Back where it was, on pve-01")).toBeInTheDocument();
    expect(screen.getByText("Restored 3 · removed 2 · 2 kB", { exact: false })).toBeInTheDocument();
    expect(
      screen.getByText("Not started again after the restore: app-web-1: port is taken"),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Download app_data_x1.tar" })).toBeInTheDocument();
    expect(screen.getByText("Into the volume copy on nas")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/commands/c3/cancel", { method: "POST" }),
    );
  });
});
