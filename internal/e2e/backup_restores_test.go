package e2e

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/oldbear24/PocketServerManager/internal/agent"
	"github.com/oldbear24/PocketServerManager/internal/dockerapi/fakedocker"
	"github.com/oldbear24/PocketServerManager/internal/schema"
	"github.com/oldbear24/PocketServerManager/internal/testutil"
	"github.com/oldbear24/PocketServerManager/internal/testutil/fakerestic"
)

// Restores (#30) end to end: the panel's routes and finisher with real
// agents, whose engines run the restores with the backup tool and the fake
// restic, which restores into the volumes and directories the job mounts.

// isRestore tells a restore's job from the others.
func isRestore(job fakedocker.Job) bool {
	return len(job.Cmd) > 1 && job.Cmd[0] == "backup-tool" && (job.Cmd[1] == "restore" || job.Cmd[1] == "dump")
}

// restoreEnded waits until a restore has ended.
func (j *jobsHarness) restoreEnded(id string) *core.Record {
	j.t.Helper()
	var restore *core.Record
	j.waitFor("the restore "+id+" to end", func() bool {
		found, err := j.app.FindRecordById(schema.BackupRestores, id)
		if err != nil {
			return false
		}
		restore = found
		status := found.GetString("status")
		return status != schema.RestoreQueued && status != schema.RestoreRunning
	})
	return restore
}

// restore asks for a restore as the admin, and waits until it has ended.
func (j *jobsHarness) restore(body map[string]any) *core.Record {
	j.t.Helper()
	status, out := j.send(http.MethodPost, "/api/pc/backup-restores", j.admin, body)
	if status != http.StatusCreated {
		j.t.Fatalf("the restore: %d %v", status, out)
	}
	return j.restoreEnded(out["id"].(string))
}

// restoreParts are what a restore's result says of its parts.
func restoreParts(t *testing.T, restore *core.Record) []map[string]any {
	t.Helper()
	var result struct {
		Parts []map[string]any `json:"parts"`
	}
	raw, _ := json.Marshal(restore.Get("result"))
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result.Parts
}

// with is a copy of a body with a change.
func with(body map[string]any, key string, value any) map[string]any {
	changed := maps.Clone(body)
	changed[key] = value
	return changed
}

// readFile is a file's content, or what is wrong.
func readFile(t *testing.T, file string) string {
	t.Helper()
	content, err := os.ReadFile(file) //nolint:gosec // the test's own
	if errors.Is(err, os.ErrNotExist) {
		return "(none)"
	} else if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// TestARestoreBringsAVolumeBackToItsSnapshot (#30): operators see a
// target's snapshots with their job, admins look into one; a dry run of a
// restore where the snapshot was backed up from says what it would restore,
// overwrite and remove, and which containers it would stop, and changes
// nothing. The restore overwrites only once confirmed: the containers that
// use the volume, and the others of their Compose project, are stopped while
// restic restores, and started again; the volume is then as the snapshot
// has it, without what was added since.
func TestARestoreBringsAVolumeBackToItsSnapshot(t *testing.T) {
	j := newJobsHarness(t, func(engine *fakedocker.Engine) {
		addVolume(t, engine, "app_data", "data.txt", "conf.ini")
		engine.AddContainer("app-web-1", "nginx", map[string]string{"com.docker.compose.project": "app"})
		engine.SetHostConfig("app-web-1", map[string]any{"NetworkMode": "bridge",
			"Mounts": []any{map[string]any{"Type": "volume", "Source": "app_data", "Target": "/data"}}})
		engine.AddContainer("app-db-1", "postgres", map[string]string{"com.docker.compose.project": "app"})
		engine.AddContainer("other-1", "redis", map[string]string{"com.docker.compose.project": "other"})
	})
	id := j.addJob(map[string]any{"name": "app", "source_kind": "volume", "source": "app_data"})["id"].(string)
	if run := j.runNow(id)[0]; run.GetString("status") != schema.RunSucceeded {
		t.Fatalf("the backup: %v", run.FieldsData())
	}
	snapshot := j.snapshotsOf(id)[0]

	// the application changes after the backup
	dir := j.docker.VolumeDir("app_data")
	if err := os.WriteFile(filepath.Join(dir, "data.txt"), []byte("changed since"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "conf.ini")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("added since"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, operator := testutil.NewUser(t, j.app, "operator@example.com", schema.RoleOperator)
	_, viewer := testutil.NewUser(t, j.app, "viewer@example.com", schema.RoleViewer)
	snapshotsURL := "/api/pc/backup-targets/" + j.disk.Id + "/snapshots"
	if status, _ := j.send(http.MethodGet, snapshotsURL, viewer, nil); status != http.StatusForbidden {
		t.Errorf("a viewer's list: %d", status)
	}
	status, out := j.send(http.MethodGet, snapshotsURL+"?job="+id, operator, nil)
	listed, _ := out["snapshots"].([]any)
	if status != http.StatusOK || len(listed) != 1 {
		t.Fatalf("the snapshots: %d %v", status, out)
	}
	first := listed[0].(map[string]any)
	if first["id"] != snapshot.ID || first["job"] != id || first["job_name"] != "app" || first["hostname"] != "backup-node" ||
		!slices.Equal(anyStrings(first["paths"]), []string{"/volumes/app_data"}) {
		t.Errorf("the snapshot: %v", first)
	}
	if count, err := j.app.CountRecords(schema.Commands, dbx.HashExp{"type": "backup.snapshots"}); err != nil || count != 0 {
		t.Errorf("%d lists kept as commands: %v", count, err)
	}

	filesURL := snapshotsURL + "/" + snapshot.ID[:8] + "/files?path=/volumes/app_data"
	if status, _ := j.send(http.MethodGet, filesURL, operator, nil); status != http.StatusForbidden {
		t.Errorf("an operator looked into a snapshot: %d", status)
	}
	status, out = j.send(http.MethodGet, filesURL, j.admin, nil)
	var names []string
	for _, raw := range out["entries"].([]any) {
		entry := raw.(map[string]any)
		names = append(names, entry["name"].(string)+":"+entry["type"].(string))
	}
	if status != http.StatusOK || out["type"] != "dir" || strings.Join(names, ",") != "conf.ini:file,data.txt:file" {
		t.Errorf("the files: %d %v", status, out)
	}
	if status, out := j.send(http.MethodGet, snapshotsURL+"/"+snapshot.ID+"/files?path=/volumes/nope", j.admin, nil); status != http.StatusBadGateway ||
		out["message"] != "The snapshot holds no /volumes/nope." {
		t.Errorf("a path it does not hold: %d %v", status, out)
	}

	var mu sync.Mutex
	during := map[string]string{}
	run := j.docker.OnJob
	j.docker.OnJob = func(job fakedocker.Job) fakedocker.JobResult {
		if isRestore(job) {
			mu.Lock()
			for _, name := range []string{"app-web-1", "app-db-1", "other-1"} {
				during[name] = j.docker.Find(name).Status
			}
			mu.Unlock()
		}
		return run(job)
	}
	body := map[string]any{"target": j.disk.Id, "snapshot": snapshot.ID, "snapshot_time": snapshot.Time, "paths": snapshot.Paths,
		"job": id, "kind": schema.RestoreOriginal}

	// a dry run changes nothing, and says what would change
	dry := j.restore(with(body, "dry_run", true))
	parts := restoreParts(t, dry)
	if dry.GetString("status") != schema.RestoreSucceeded || len(parts) != 1 {
		t.Fatalf("the dry run: %v", dry.FieldsData())
	}
	changes := []string{}
	for _, raw := range parts[0]["changes"].([]any) {
		change := raw.(map[string]any)
		changes = append(changes, change["action"].(string)+" "+change["item"].(string))
	}
	slices.Sort(changes)
	if parts[0]["occupied"] != true || parts[0]["updated"] != 1.0 || parts[0]["deleted"] != 1.0 || parts[0]["files_restored"] != 2.0 ||
		strings.Join(changes, ",") != "deleted /new.txt,restored /conf.ini,updated /data.txt" {
		t.Errorf("what the dry run says: %v", parts[0])
	}
	var result map[string]any
	raw, _ := json.Marshal(dry.Get("result"))
	_ = json.Unmarshal(raw, &result)
	if !slices.Equal(anyStrings(result["containers"]), []string{"app-web-1", "app-db-1"}) {
		t.Errorf("the containers it would stop: %v", result["containers"])
	}
	if readFile(t, filepath.Join(dir, "data.txt")) != "changed since" || readFile(t, filepath.Join(dir, "new.txt")) != "added since" {
		t.Error("the dry run changed the volume")
	}
	if mount := mounts(j.ranJobs()[len(j.ranJobs())-1])["/restore/0"]; mount["Source"] != "app_data" || mount["ReadOnly"] != true {
		t.Errorf("the dry run's mount: %v", mount)
	}
	if during["app-web-1"] != "running" || during["app-db-1"] != "running" {
		t.Errorf("the dry run stopped containers: %v", during)
	}

	// it overwrites once confirmed, by an admin
	for token, want := range map[string]int{operator: http.StatusForbidden, j.admin: http.StatusBadRequest} {
		if status, out := j.send(http.MethodPost, "/api/pc/backup-restores", token, body); status != want ||
			(want == http.StatusBadRequest && out["message"] != "Confirm that the restore replaces what is there now.") {
			t.Errorf("a restore without confirmation: %d %v", status, out)
		}
	}
	done := j.restore(with(body, "overwrite", true))
	if done.GetString("status") != schema.RestoreSucceeded || !done.GetBool("delete") || done.GetString("host") != j.host.Id {
		t.Fatalf("the restore: %v", done.FieldsData())
	}
	for file, want := range map[string]string{"data.txt": "what app_data holds", "conf.ini": "what app_data holds", "new.txt": "(none)"} {
		if got := readFile(t, filepath.Join(dir, file)); got != want {
			t.Errorf("%s holds %q, not %q", file, got, want)
		}
	}
	if during["app-web-1"] != "exited" || during["app-db-1"] != "exited" || during["other-1"] != "running" {
		t.Errorf("while restoring: %v", during)
	}
	for _, name := range []string{"app-web-1", "app-db-1", "other-1"} {
		if status := j.docker.Find(name).Status; status != "running" {
			t.Errorf("%s is %s after the restore", name, status)
		}
	}
	if mount := mounts(j.ranJobs()[len(j.ranJobs())-1])["/restore/0"]; mount["Source"] != "app_data" || mount["ReadOnly"] == true {
		t.Errorf("the restore's mount: %v", mount)
	}
	j.waitFor("the restore's event", func() bool {
		_, err := j.app.FindFirstRecordByFilter(schema.Events, "kind='backup.restored' && host={:host}", dbx.Params{"host": j.host.Id})
		return err == nil
	})
	if log := done.GetString("log"); !strings.Contains(log, "Stopping app-web-1") || !strings.Contains(log, "Starting app-db-1 again") ||
		!strings.Contains(log, "Restored /volumes/app_data: 2 files") {
		t.Errorf("the log:\n%s", log)
	}
}

// TestARestoreGoesToAnotherServer (#30): a snapshot is restored on a server
// other than the one it was backed up from, into a volume or a directory
// there, which the restore makes; the target's secrets go to that server's
// job. A local target is a directory of its own server: no other server
// restores from it.
func TestARestoreGoesToAnotherServer(t *testing.T) {
	j := newJobsHarness(t, func(engine *fakedocker.Engine) { addVolume(t, engine, "app_data", "data.txt") })
	b2 := j.addS3("b2", "b2-secret-key")
	id := j.addJob(map[string]any{"name": "app", "source_kind": "volume", "source": "app_data", "targets": []string{j.disk.Id, b2.Id}})["id"].(string)
	for _, run := range j.runNow(id) {
		if run.GetString("status") != schema.RunSucceeded {
			t.Fatalf("a backup: %v", run.FieldsData())
		}
	}

	spare := fakedocker.New(t)
	spare.AddImage("sha256:"+strings.Repeat("a", 64), nil)
	spare.AddContainer("pocketcloud-agent", "ghcr.io/oldbear24/pocketcloud-agent:dev", map[string]string{"pocketcloud.role": "agent"})
	spare.VolumeRoot = t.TempDir()
	fakerestic.RunJobs(spare, agent.BackupTool)
	var mu sync.Mutex
	var spareJobs []fakedocker.Job
	run := spare.OnJob
	spare.OnJob = func(job fakedocker.Job) fakedocker.JobResult {
		mu.Lock()
		spareJobs = append(spareJobs, job)
		mu.Unlock()
		return run(job)
	}
	config := j.agentConfig("spare-node", j.token("spare-node", schema.HostRoleDocker))
	config.DockerHost = spare.Host()
	config.HostRoot = fakeHostRoot(t)
	j.start(config)
	var host *core.Record
	j.waitFor("the spare server to connect", func() bool {
		found, err := j.app.FindFirstRecordByData(schema.Hosts, "name", "spare-node")
		if err != nil || !found.GetBool("stream_open") {
			return false
		}
		host = found
		return true
	})

	status, out := j.send(http.MethodGet, "/api/pc/backup-targets/"+b2.Id+"/snapshots", j.admin, nil)
	listed, _ := out["snapshots"].([]any)
	if status != http.StatusOK || len(listed) != 1 {
		t.Fatalf("the snapshots of b2: %d %v", status, out)
	}
	snapshot := listed[0].(map[string]any)
	body := map[string]any{"target": b2.Id, "snapshot": snapshot["id"], "snapshot_time": snapshot["time"], "paths": snapshot["paths"],
		"kind": schema.RestoreVolume, "host": host.Id, "volume": "app_data"}

	restore := j.restore(body)
	if restore.GetString("status") != schema.RestoreSucceeded || restore.GetString("host") != host.Id {
		t.Fatalf("the restore to a volume: %v", restore.FieldsData())
	}
	if got := readFile(t, filepath.Join(spare.VolumeDir("app_data"), "data.txt")); got != "what app_data holds" {
		t.Errorf("the spare server's volume holds %q", got)
	}
	mu.Lock()
	job := spareJobs[len(spareJobs)-1]
	mu.Unlock()
	if !isRestore(job) || !slices.Contains(job.Env, "AWS_SECRET_ACCESS_KEY=b2-secret-key") {
		t.Errorf("the spare server's job: %q %q", job.Cmd, job.Env)
	}
	if strings.Contains(restore.GetString("log"), "b2-secret-key") {
		t.Error("the log holds the target's secret")
	}

	// a volume that holds files is overwritten only once confirmed
	again := j.restore(body)
	if again.GetString("status") != schema.RestoreFailed ||
		again.GetString("error") != "The destination of /volumes/app_data holds files already: confirm that the restore overwrites them." {
		t.Errorf("a restore into a volume that holds files: %v", again.FieldsData())
	}

	// into a directory, which it makes
	dir := filepath.Join(t.TempDir(), "restored")
	restore = j.restore(map[string]any{"target": b2.Id, "snapshot": snapshot["id"], "paths": snapshot["paths"],
		"kind": schema.RestorePath, "host": host.Id, "path": dir, "sources": []string{"/volumes/app_data/data.txt"}})
	if restore.GetString("status") != schema.RestoreSucceeded {
		t.Fatalf("the restore to a directory: %v", restore.FieldsData())
	}
	if got := readFile(t, filepath.Join(dir, "data.txt")); got != "what app_data holds" {
		t.Errorf("the directory holds %q", got)
	}

	// the local target is the backup server's own
	local := j.snapshotsOf(id)[0]
	if status, out := j.send(http.MethodPost, "/api/pc/backup-restores", j.admin, map[string]any{"target": j.disk.Id, "snapshot": local.ID,
		"paths": local.Paths, "kind": schema.RestoreVolume, "host": host.Id, "volume": "copy"}); status != http.StatusBadRequest ||
		out["message"] != "A local target is a directory of its own server: restore it on that server, or download it." {
		t.Errorf("a local target restored elsewhere: %d %v", status, out)
	}
}

// TestASnapshotIsDownloaded (#30): a directory of a snapshot downloads as a
// tar archive, a file as it is; the panel keeps the download on the restore
// for two days, for admins.
func TestASnapshotIsDownloaded(t *testing.T) {
	j := newJobsHarness(t, func(engine *fakedocker.Engine) { addVolume(t, engine, "app_data", "data.txt", "conf.ini") })
	id := j.addJob(map[string]any{"name": "app", "source_kind": "volume", "source": "app_data"})["id"].(string)
	j.runNow(id)
	snapshot := j.snapshotsOf(id)[0]
	body := map[string]any{"target": j.disk.Id, "snapshot": snapshot.ID, "paths": snapshot.Paths, "kind": schema.RestoreDownload}

	fileToken := func(token string) string {
		status, out := j.send(http.MethodPost, "/api/files/token", token, nil)
		if status != http.StatusOK {
			t.Fatalf("file token: %d %v", status, out)
		}
		return out["token"].(string)
	}
	download := func(restore *core.Record, token string) (int, string) {
		url := "/api/files/" + schema.BackupRestores + "/" + restore.Id + "/" + restore.GetString("file") + "?token=" + fileToken(token)
		return testutil.Do(t, j.handler, testutil.Request{Method: http.MethodGet, URL: url})
	}

	archive := j.restore(with(body, "sources", []string{"/volumes/app_data"}))
	if archive.GetString("status") != schema.RestoreSucceeded || archive.GetString("file") == "" || archive.GetInt("size_bytes") == 0 {
		t.Fatalf("the download: %v", archive.FieldsData())
	}
	if expires := time.Until(archive.GetDateTime("expires_at").Time()); expires < 47*time.Hour || expires > 49*time.Hour {
		t.Errorf("it expires in %v", expires)
	}
	if !strings.HasPrefix(archive.GetString("file"), "app_data") || !strings.HasSuffix(archive.GetString("file"), ".tar") {
		t.Errorf("the file's name: %s", archive.GetString("file"))
	}
	status, content := download(archive, j.admin)
	if status != http.StatusOK {
		t.Fatalf("the admin's download: %d", status)
	}
	files := map[string]string{}
	reader := tar.NewReader(strings.NewReader(content))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			read, _ := io.ReadAll(reader)
			files[strings.TrimPrefix(header.Name, "./")] = string(read)
		}
	}
	if len(files) != 2 || files["data.txt"] != "what app_data holds" || files["conf.ini"] != "what app_data holds" {
		t.Errorf("the archive holds %v", files)
	}
	_, operator := testutil.NewUser(t, j.app, "operator@example.com", schema.RoleOperator)
	if status, _ := download(archive, operator); status == http.StatusOK {
		t.Error("an operator downloaded it")
	}

	file := j.restore(with(body, "sources", []string{"/volumes/app_data/data.txt"}))
	if status, content := download(file, j.admin); file.GetString("status") != schema.RestoreSucceeded || status != http.StatusOK ||
		content != "what app_data holds" || !strings.HasPrefix(file.GetString("file"), "data") {
		t.Errorf("a file's download: %d %q %v", status, content, file.FieldsData())
	}

	if status, out := j.send(http.MethodPost, "/api/pc/backup-restores", j.admin, with(body, "dry_run", true)); status != http.StatusBadRequest ||
		out["message"] != "A download changes nothing: it has no dry run." {
		t.Errorf("a download's dry run: %d %v", status, out)
	}
}

// anyStrings is a JSON list of strings.
func anyStrings(value any) []string {
	list, _ := value.([]any)
	strings := make([]string, 0, len(list))
	for _, item := range list {
		text, _ := item.(string)
		strings = append(strings, text)
	}
	return strings
}
