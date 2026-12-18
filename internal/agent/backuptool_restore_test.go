package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// restoreTool runs an op of the backup tool and decodes its result into result.
func restoreTool(t *testing.T, env map[string]string, result any, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := BackupTool(context.Background(), args, env, nil, &stdout, &stderr)
	if stdout.Len() > 0 && result != nil {
		if decodeErr := json.Unmarshal(lastLine(stdout.Bytes()), result); decodeErr != nil {
			t.Fatalf("the result %q: %v", stdout.String(), decodeErr)
		}
	}
	return stderr.String(), err
}

// TestTheBackupToolListsSnapshotsAndTheirFiles (#30): the snapshots op lists
// the newest first; ls says what a path is and lists a directory, the
// directories first, and refuses what the snapshot does not hold, and a
// snapshot that is gone.
func TestTheBackupToolListsSnapshotsAndTheirFiles(t *testing.T) {
	env, _ := backupRepository(t)
	dir := filepath.Join(t.TempDir(), "srv")
	writeFiles(t, dir, map[string]string{"b.txt": "bee", "a/inner.txt": "in", "c.txt": "sea"})
	for range 2 {
		if _, _, err := runBackup(t, env, nil, "--host", "nas", "--tag", "job:j1", "--path", dir); err != nil {
			t.Fatal(err)
		}
	}
	var listed snapshotsResult
	if _, err := restoreTool(t, env, &listed, "snapshots", "--tag", "job:j1"); err != nil || len(listed.Snapshots) != 2 {
		t.Fatalf("the snapshots: %+v %v", listed, err)
	}
	newest := listed.Snapshots[0]
	if newest.Hostname != "nas" || newest.Paths[0] != dir || listed.Truncated {
		t.Errorf("the newest: %+v", newest)
	}

	var files listResult
	if _, err := restoreTool(t, env, &files, "ls", "--snapshot", newest.ID[:8], "--source", dir); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range files.Entries {
		names = append(names, entry.Name+":"+entry.Type)
	}
	if files.Type != "dir" || strings.Join(names, ",") != "a:dir,b.txt:file,c.txt:file" {
		t.Errorf("the files: %+v", files)
	}
	if _, err := restoreTool(t, env, &files, "ls", "--snapshot", newest.ID, "--source", dir+"/b.txt"); err != nil || files.Type != "file" || len(files.Entries) != 0 {
		t.Errorf("a file: %+v %v", files, err)
	}
	for args, want := range map[[2]string]string{
		{newest.ID, dir + "/none"}:       "the snapshot holds no " + dir + "/none",
		{strings.Repeat("e", 8), dir}:    "the repository holds no such snapshot: the retention may have removed it",
		{newest.ID, "srv"}:               "a path of a snapshot is absolute and clean",
		{"not-an-id", dir}:               "\"not-an-id\" is not a snapshot's id",
		{newest.ID, dir + "/../etc"}:     "a path of a snapshot is absolute and clean",
		{newest.ID[:7], dir + "/b.txt"}:  "is not a snapshot's id",
		{newest.ID, dir + "/a/inner.no"}: "the snapshot holds no",
	} {
		if _, err := restoreTool(t, env, nil, "ls", "--snapshot", args[0], "--source", args[1]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ls %v: %v, want %q", args, err, want)
		}
	}
}

// TestTheBackupToolDumpsUpToItsLimit (#30): a directory dumps as a tar
// archive, a file as it is; one larger than the limit is refused, and its
// partial file removed.
func TestTheBackupToolDumpsUpToItsLimit(t *testing.T) {
	env, _ := backupRepository(t)
	dir := filepath.Join(t.TempDir(), "srv")
	writeFiles(t, dir, map[string]string{"small.txt": "tiny", "big.txt": strings.Repeat("x", 4096)})
	run, _, err := runBackup(t, env, nil, "--host", "nas", "--path", dir)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "download")

	var dumped dumpResult
	if _, err := restoreTool(t, env, &dumped, "dump", "--snapshot", run.SnapshotID, "--source", dir+"/small.txt", "--out", out, "--limit", "1000"); err != nil {
		t.Fatal(err)
	}
	if content, _ := os.ReadFile(out); dumped.Archive || dumped.Size != 4 || string(content) != "tiny" { //nolint:gosec // the test's own
		t.Errorf("a file: %+v %q", dumped, content)
	}
	if _, err := restoreTool(t, env, &dumped, "dump", "--snapshot", run.SnapshotID, "--source", dir, "--out", out, "--limit", "100000"); err != nil || !dumped.Archive || dumped.Size < 4100 {
		t.Errorf("a directory: %+v %v", dumped, err)
	}
	_, err = restoreTool(t, env, nil, "dump", "--snapshot", run.SnapshotID, "--source", dir+"/big.txt", "--out", out, "--limit", "1000")
	if err == nil || err.Error() != dir+"/big.txt is larger than 1000 B: restore it to a directory of a server instead" {
		t.Errorf("a file over the limit: %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("the partial file is left: %v", err)
	}
	if _, err := restoreTool(t, env, nil, "dump", "--snapshot", run.SnapshotID, "--source", dir); err == nil {
		t.Error("a dump without --out and --limit ran")
	}
}
