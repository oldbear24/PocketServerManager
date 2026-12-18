import { describe, expect, it } from "vitest";

import {
  describePath,
  downloadable,
  inSnapshot,
  originalProblem,
  parentPath,
  pathCrumbs,
  restoreChanges,
  restoreTotals,
  validRestoreDir,
  type RestorePartResult,
} from "./backupRestores";

describe("the paths of a snapshot", () => {
  it("go up, and down in crumbs", () => {
    expect(parentPath("/volumes/data/conf")).toBe("/volumes/data");
    expect(parentPath("/volumes")).toBe("/");
    expect(parentPath("/")).toBe("/");
    expect(pathCrumbs("/volumes/data")).toEqual([
      { name: "/", path: "/" },
      { name: "volumes", path: "/volumes" },
      { name: "data", path: "/volumes/data" },
    ]);
    expect(pathCrumbs("/")).toEqual([{ name: "/", path: "/" }]);
  });

  it("are chosen only within what the snapshot backed up", () => {
    const paths = ["/volumes/data", "/srv/app"];
    expect(inSnapshot("/volumes/data", paths)).toBe(true);
    expect(inSnapshot("/volumes/data/x.db", paths)).toBe(true);
    expect(inSnapshot("/volumes", paths)).toBe(false);
    expect(inSnapshot("/volumes/database", paths)).toBe(false);
    expect(inSnapshot("/etc/anything", ["/"])).toBe(true);
    expect(describePath("/volumes/data")).toBe("data");
    expect(describePath("/srv/app")).toBe("/srv/app");
  });
});

describe("a restore", () => {
  it("goes back where it was backed up from only with its job, and no dump", () => {
    const jobs = [
      { id: "j1", source_kind: "volume" as const },
      { id: "j2", source_kind: "db_dump" as const },
    ];
    expect(originalProblem({ job: "j1" }, jobs)).toBe("");
    expect(originalProblem({ job: "j2" }, jobs)).toBe("dump");
    expect(originalProblem({ job: "gone" }, jobs)).toBe("noJob");
    expect(originalProblem({}, jobs)).toBe("noJob");
  });

  it("goes into a directory that is not the kernel's or the Engine's", () => {
    for (const dir of ["/srv/restore", "/home/me/restored", "/var/lib/dockerish"]) {
      expect(validRestoreDir(dir), dir).toBe(true);
    }
    for (const dir of [
      "",
      "/",
      "srv",
      "/srv/",
      "/srv/../etc",
      "/proc/1",
      "/run/x",
      "/var/lib/docker/volumes/x",
      "/var/lib/containerd",
    ]) {
      expect(validRestoreDir(dir), dir).toBe(false);
    }
  });

  it("adds up what its parts did, overwrites and removals first", () => {
    const part = (fields: Partial<RestorePartResult>): RestorePartResult => ({
      source: "/volumes/data",
      occupied: false,
      total_files: 0,
      total_bytes: 0,
      files_restored: 0,
      bytes_restored: 0,
      files_skipped: 0,
      updated: 0,
      deleted: 0,
      ...fields,
    });
    const parts = [
      part({
        files_restored: 3,
        updated: 1,
        files_skipped: 2,
        bytes_restored: 100,
        changes: [
          { action: "restored", item: "/b", size: 1 },
          { action: "updated", item: "/a", size: 1 },
        ],
      }),
      part({
        occupied: true,
        deleted: 2,
        bytes_restored: 20,
        changes: [{ action: "deleted", item: "/z", size: 0 }],
      }),
    ];
    expect(restoreTotals(parts)).toEqual({
      restored: 2,
      updated: 1,
      deleted: 2,
      unchanged: 2,
      bytes: 120,
      occupied: true,
    });
    expect(restoreChanges(parts).map((change) => change.item)).toEqual(["/z", "/a", "/b"]);
    expect(restoreTotals(undefined).restored).toBe(0);
  });

  it("downloads until it expires", () => {
    const now = Date.parse("2026-11-09T12:00:00Z");
    expect(downloadable({ file: "a.tar", expires_at: "2026-11-10 12:00:00.000Z" }, now)).toBe(true);
    expect(downloadable({ file: "a.tar", expires_at: "2026-11-09 11:00:00.000Z" }, now)).toBe(
      false,
    );
    expect(downloadable({ file: "", expires_at: "2026-11-10 12:00:00.000Z" }, now)).toBe(false);
  });
});
