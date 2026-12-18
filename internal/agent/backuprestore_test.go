package agent

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/oldbear24/PocketServerManager/gen/go/pocketcloud/agent/v1"
	"github.com/oldbear24/PocketServerManager/internal/testutil/fakerestic"
)

// backedUp backs up a volume with files to a remote repository, and returns
// the snapshot's id.
func (r *runAgent) backedUp(t *testing.T, repo *agentv1.BackupRepository, volume string, files map[string]string) string {
	t.Helper()
	r.volume(t, volume, files)
	result, err := r.handleBackupRun(context.Background(), runCommand(&agentv1.BackupRun{
		RunId: "r1", Repository: repo, Volumes: []string{volume}, Tags: []string{"pocketcloud", "job:j1"}, HostName: "nas",
	}), &Reporter{})
	if err != nil {
		t.Fatalf("%v: %v", err, result)
	}
	return result["snapshot_id"].(string)
}

// quietReporter is a reporter whose progress goes nowhere.
func quietReporter() *Reporter {
	return &Reporter{executor: &Executor{log: slog.New(slog.DiscardHandler)}}
}

func restoreCommand(restore *agentv1.BackupRestore) *agentv1.Command {
	return &agentv1.Command{Type: "backup.restore", Payload: &agentv1.Command_BackupRestore{BackupRestore: restore}}
}

// TestARestoreIntoADirectoryGoesWhereItLeads (#30): a directory to restore
// into is followed through the server's symbolic links, as a backup's is,
// and what is missing at its end is made by the Engine; the kernel's
// directories and the Docker Engine's own are refused before any job.
func TestARestoreIntoADirectoryGoesWhereItLeads(t *testing.T) {
	r := newRunAgent(t)
	repo := r.remote(t)
	snapshot := r.backedUp(t, repo, "app_data", map[string]string{"data.txt": "saved", "conf/app.ini": "x=1"})
	root := t.TempDir()
	r.Config.HostRoot = root
	disk := filepath.Join(t.TempDir(), "disk")
	if err := os.MkdirAll(filepath.Join(root, disk), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "srv"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(disk, filepath.Join(root, "srv", "disk")); err != nil {
		t.Fatal(err)
	}
	restore := func(dir string, include ...string) (map[string]any, error) {
		return r.handleBackupRestore(context.Background(), restoreCommand(&agentv1.BackupRestore{
			Repository: repo, SnapshotId: snapshot,
			Parts: []*agentv1.BackupRestorePart{{Source: "/volumes/app_data", Include: include, Path: dir}},
		}), quietReporter())
	}

	jobs := r.jobCount()
	for dir, want := range map[string]string{
		"/":                         "nothing is restored into the whole of /",
		"srv/restored":              "a directory to restore into is absolute and clean",
		"/srv/../etc":               "a directory to restore into is absolute and clean",
		"/proc/1":                   "nothing is restored under /proc",
		"/var/lib/docker/volumes/x": "nothing is restored under /var/lib/docker",
	} {
		if _, err := restore(dir); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v, want %q", dir, err, want)
		}
	}
	if r.jobCount() != jobs {
		t.Errorf("%d jobs ran", r.jobCount()-jobs)
	}

	result, err := restore("/srv/disk/restored", "/conf")
	if err != nil {
		t.Fatalf("%v: %v", err, result)
	}
	want := disk + "/restored"
	job := r.lastJob(t)
	mount := mountsOf(job)["/restore/0"]
	if options, _ := mount["BindOptions"].(map[string]any); mount["Type"] != "bind" || mount["Source"] != want || mount["ReadOnly"] == true ||
		options["CreateMountpoint"] != true {
		t.Errorf("the destination's mount: %v", mount)
	}
	if !slices.Equal(anyStrings(job.Host["CapAdd"]), []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID"}) ||
		!slices.Equal(anyStrings(job.Host["CapDrop"]), []string{"ALL"}) {
		t.Errorf("host config: %v", job.Host)
	}
	if content, err := os.ReadFile(filepath.Join(want, "conf", "app.ini")); err != nil || string(content) != "x=1" {
		t.Errorf("the restored file: %q %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(want, "data.txt")); !os.IsNotExist(err) {
		t.Errorf("what was not chosen was restored: %v", err)
	}
	if log, _ := result["log"].(string); !strings.Contains(log, "Restoring /volumes/app_data of snapshot "+snapshot[:8]+" into "+want) {
		t.Errorf("the log:\n%s", log)
	}
}

// TestARestoreStartsWhatItStoppedWhateverHappens (#30): a restore stops the
// containers that use its destination, with the rest of their Compose
// projects but never the agent's own nor a job, and starts them again also
// when the restore fails; a dry run stops nothing, mounts nothing that is
// missing, and makes no volume.
func TestARestoreStartsWhatItStoppedWhateverHappens(t *testing.T) {
	r := newRunAgent(t)
	repo := r.remote(t)
	snapshot := r.backedUp(t, repo, "app_data", map[string]string{"data.txt": "saved"})
	dir := t.TempDir()
	r.engine.AddContainer("app-web-1", "nginx", map[string]string{"com.docker.compose.project": "app"})
	r.engine.SetHostConfig("app-web-1", map[string]any{"Mounts": []any{map[string]any{"Type": "volume", "Source": "app_data", "Target": "/data"}}})
	r.engine.AddContainer("app-worker-1", "worker", map[string]string{"com.docker.compose.project": "app"})
	// one that mounts a directory that holds the destination
	r.engine.AddContainer("files-1", "files", nil)
	r.engine.SetHostConfig("files-1", map[string]any{"Binds": []any{filepath.Dir(dir) + ":/srv"}})
	r.engine.AddContainer("old-job", "job", map[string]string{"pocketcloud.role": "job"})
	r.engine.SetHostConfig("old-job", map[string]any{"Mounts": []any{map[string]any{"Type": "volume", "Source": "app_data", "Target": "/volumes/app_data"}}})

	// a dry run into a volume that is not there
	result, err := r.handleBackupRestore(context.Background(), restoreCommand(&agentv1.BackupRestore{
		Repository: repo, SnapshotId: snapshot, DryRun: true,
		Parts: []*agentv1.BackupRestorePart{{Source: "/volumes/app_data", Volume: "brand_new"}},
	}), quietReporter())
	if err != nil {
		t.Fatalf("%v: %v", err, result)
	}
	if mounts := mountsOf(r.lastJob(t)); len(mounts) != 1 || mounts["/cache"] == nil {
		t.Errorf("a dry run mounted: %v", mounts)
	}
	if r.engine.Called("/volumes/create") || r.engine.Called("/stop") {
		t.Error("a dry run made a volume, or stopped a container")
	}
	if parts, _ := result["parts"].([]any); len(parts) != 1 || parts[0].(map[string]any)["occupied"] != false ||
		parts[0].(map[string]any)["files_restored"] != float64(1) {
		t.Errorf("the dry run's parts: %v", result["parts"])
	}

	// a restore whose snapshot is gone fails, and starts all again
	result, err = r.handleBackupRestore(context.Background(), restoreCommand(&agentv1.BackupRestore{
		Repository: repo, SnapshotId: strings.Repeat("e", 64), Overwrite: true, Delete: true,
		Parts: []*agentv1.BackupRestorePart{{Source: "/volumes/app_data", Volume: "app_data"}, {Source: "/volumes/app_data", Path: dir}},
	}), quietReporter())
	if err == nil || err.Error() != "the repository holds no such snapshot: the retention may have removed it" {
		t.Errorf("a restore of a snapshot that is gone: %v", err)
	}
	if !slices.Equal(anyStrings(result["containers"]), []string{"app-web-1", "files-1", "app-worker-1"}) {
		t.Errorf("the containers it stopped: %v", result["containers"])
	}
	for _, name := range []string{"app-web-1", "app-worker-1", "files-1", "old-job", "pocketcloud-agent"} {
		if status := r.engine.Find(name).Status; status != "running" {
			t.Errorf("%s is %s", name, status)
		}
	}
	for _, name := range []string{"app-web-1", "app-worker-1", "files-1"} {
		if !r.engine.Called("/containers/"+r.engine.Find(name).ID+"/stop") || !r.engine.Called("/containers/"+r.engine.Find(name).ID+"/start") {
			t.Errorf("%s was not stopped and started", name)
		}
	}
	for _, name := range []string{"old-job", "pocketcloud-agent"} {
		if r.engine.Called("/containers/" + r.engine.Find(name).ID + "/stop") {
			t.Errorf("%s was stopped", name)
		}
	}
	log, _ := result["log"].(string)
	if !strings.Contains(log, "Stopping app-web-1, which uses what is restored") ||
		!strings.Contains(log, "Stopping app-worker-1: its Compose project app uses what is restored") || !strings.Contains(log, "Starting app-worker-1 again") {
		t.Errorf("the log:\n%s", log)
	}
	if snapshots := fakerestic.Snapshots(t, r.root, repo.GetUrl()); len(snapshots) != 1 {
		t.Errorf("%d snapshots", len(snapshots))
	}
}

// TestARestoreRefusesWhatHoldsFilesUnlessConfirmed (#30): a destination
// that holds files is restored into only once the restore says it may
// overwrite them; refused, nothing of any part is restored.
func TestARestoreRefusesWhatHoldsFilesUnlessConfirmed(t *testing.T) {
	r := newRunAgent(t)
	repo := r.remote(t)
	snapshot := r.backedUp(t, repo, "app_data", map[string]string{"data.txt": "saved"})
	empty, full := t.TempDir(), t.TempDir()
	writeFiles(t, full, map[string]string{"data.txt": "newer", "keep.txt": "mine"})
	parts := []*agentv1.BackupRestorePart{{Source: "/volumes/app_data", Path: empty}, {Source: "/volumes/app_data", Path: full}}

	result, err := r.handleBackupRestore(context.Background(), restoreCommand(&agentv1.BackupRestore{Repository: repo, SnapshotId: snapshot, Parts: parts}), quietReporter())
	if err == nil || err.Error() != "the destination of /volumes/app_data holds files already: confirm that the restore overwrites them" || result["refused"] != true {
		t.Errorf("an unconfirmed restore: %v %v", err, result)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Errorf("the empty destination got %d files", len(entries))
	}

	result, err = r.handleBackupRestore(context.Background(), restoreCommand(&agentv1.BackupRestore{Repository: repo, SnapshotId: snapshot, Parts: parts, Overwrite: true}), quietReporter())
	if err != nil {
		t.Fatalf("%v: %v", err, result)
	}
	for file, want := range map[string]string{filepath.Join(empty, "data.txt"): "saved", filepath.Join(full, "data.txt"): "saved", filepath.Join(full, "keep.txt"): "mine"} {
		if content, err := os.ReadFile(file); err != nil || string(content) != want { //nolint:gosec // the test's own
			t.Errorf("%s: %q %v", file, content, err)
		}
	}
}
