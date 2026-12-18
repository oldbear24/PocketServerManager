package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/pocketbase/pocketbase/tools/types"

	agentv1 "github.com/oldbear24/PocketServerManager/gen/go/pocketcloud/agent/v1"
	"github.com/oldbear24/PocketServerManager/internal/audit"
	"github.com/oldbear24/PocketServerManager/internal/backup"
	"github.com/oldbear24/PocketServerManager/internal/commands"
	"github.com/oldbear24/PocketServerManager/internal/events"
	"github.com/oldbear24/PocketServerManager/internal/schema"
)

// Restores (#30). The snapshots of a target, and the files of one, are read
// by the agent of the target's server, as its checks are: a command the
// panel waits for, and removes once answered, as no history. A restore is a
// backup.restore command for the agent of the server it restores on, which
// may be any server that reaches the target: a local target only its own.
// It restores what was chosen of a snapshot to where it was backed up from,
// to a volume, or to a directory, or sends it to the panel to download, as a
// tar archive when it is a directory. Its record in backup_restores is its
// history; a download's file stays for downloadLifetime.
//
// A restore to where the snapshot was backed up from needs the snapshot's
// job: its server, and that it backed up volumes or directories, not a
// database's dump. It replaces what is there, and removes what the snapshot
// does not hold, within what it restores: the application is back as the
// snapshot has it. That overwrites, and is only done once confirmed; a dry
// run says beforehand what it would change, and which containers it would
// stop while it restores.

const (
	// lookWait is how long the panel waits for the snapshots of a target, or
	// the files of a snapshot.
	lookWait = 2 * time.Minute
	// restoreQueue is how long a restore may wait for its server, and for
	// the restore before it there.
	restoreQueue = time.Hour
	// downloadLifetime is how long the panel keeps a download.
	downloadLifetime = 48 * time.Hour
	// keepRestores is how long restores stay as history.
	keepRestores = 60 * 24 * time.Hour
	// maxRestoreSources is how many files and directories one restore
	// restores.
	maxRestoreSources = 100
	// maxRestoreLog is how much of the end of a restore's output its record
	// keeps.
	maxRestoreLog = 32000
	// artifactRestore is the kind of a download's upload.
	artifactRestore = "restore"
)

// snapshotID is a snapshot's id as restic prints it, whole or short.
var snapshotID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

func (p *Panel) registerBackupRestores() {
	p.Commands.OnStart("backup.restore", p.restoreStarted)
	p.Commands.OnFinish("backup.restore", p.restoreFinished)
	p.App.Cron().MustAdd("pocketcloud_backup_restores_retention", "40 4 * * *", p.pruneRestores)
}

func (p *Panel) bindBackupRestoreRoutes(group *router.RouterGroup[*core.RequestEvent]) {
	admins := requireRole(schema.RoleAdmin)
	operators := requireRole(schema.RoleOperator, schema.RoleAdmin)
	group.GET("/backup-targets/{id}/snapshots", p.handleSnapshots).BindFunc(operators)
	group.GET("/backup-targets/{id}/snapshots/{snapshot}/files", p.handleSnapshotFiles).BindFunc(admins)
	group.POST("/backup-restores", p.handleRestore).BindFunc(admins)
}

// handleSnapshots lists the snapshots of a target, the newest first, or of
// one job there, with the job each comes from.
func (p *Panel) handleSnapshots(e *core.RequestEvent) error {
	target, err := p.readableTarget(e)
	if err != nil {
		return err
	}
	payload := &agentv1.BackupSnapshots{Repository: &agentv1.BackupRepository{TargetId: target.Id}}
	if job := strings.TrimSpace(e.Request.URL.Query().Get("job")); job != "" {
		payload.Tags = []string{"job:" + job}
	}
	result, err := p.lookAtTarget(e, target, "Snapshots of "+target.GetString("name"),
		&agentv1.Command{Payload: &agentv1.Command_BackupSnapshots{BackupSnapshots: payload}})
	if err != nil {
		return err
	}
	// each snapshot names its job, as the panel knows it
	jobs := map[string]string{}
	records, _ := p.App.FindAllRecords(schema.BackupJobs)
	for _, job := range records {
		jobs[job.Id] = job.GetString("name")
	}
	snapshots, _ := result["snapshots"].([]any)
	for _, raw := range snapshots {
		snapshot, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		tags, _ := snapshot["tags"].([]any)
		for _, tag := range tags {
			id, ok := strings.CutPrefix(fmt.Sprint(tag), "job:")
			if !ok {
				continue
			}
			snapshot["job"] = id
			if name, known := jobs[id]; known {
				snapshot["job_name"] = name
			}
		}
	}
	if snapshots == nil {
		result["snapshots"] = []any{}
	}
	return e.JSON(http.StatusOK, result)
}

// handleSnapshotFiles lists a directory of a snapshot: what it holds, the
// directories first.
func (p *Panel) handleSnapshotFiles(e *core.RequestEvent) error {
	target, err := p.readableTarget(e)
	if err != nil {
		return err
	}
	snapshot := e.Request.PathValue("snapshot")
	if !snapshotID.MatchString(snapshot) {
		return e.BadRequestError("That is not a snapshot's id.", nil)
	}
	dir := e.Request.URL.Query().Get("path")
	if dir == "" {
		dir = "/"
	}
	if !snapshotPath(dir) {
		return e.BadRequestError("A path of a snapshot is absolute, such as /volumes/data.", nil)
	}
	result, err := p.lookAtTarget(e, target, cutText("Files of snapshot "+snapshot[:8]+" at "+dir, 255),
		&agentv1.Command{Payload: &agentv1.Command_BackupBrowse{BackupBrowse: &agentv1.BackupBrowse{
			Repository: &agentv1.BackupRepository{TargetId: target.Id}, SnapshotId: snapshot, Path: dir,
		}}})
	if err != nil {
		return err
	}
	if result["entries"] == nil {
		result["entries"] = []any{}
	}
	return e.JSON(http.StatusOK, result)
}

// readableTarget is the target of a route that reads it: one that was added.
func (p *Panel) readableTarget(e *core.RequestEvent) (*core.Record, error) {
	target, err := e.App.FindRecordById(schema.BackupTargets, e.Request.PathValue("id"))
	if err != nil {
		return nil, e.NotFoundError("The target does not exist.", err)
	}
	if target.GetString("status") == schema.TargetPending {
		return nil, e.Error(http.StatusConflict, "The target is still being added.", nil)
	}
	return target, nil
}

// lookAtTarget has the agent of a target's server read the target, and
// waits for its answer; the command is no history once answered.
func (p *Panel) lookAtTarget(e *core.RequestEvent, target *core.Record, label string, command *agentv1.Command) (map[string]any, error) {
	host, err := e.App.FindRecordById(schema.Hosts, target.GetString("host"))
	if err != nil {
		return nil, e.Error(http.StatusConflict, "The server of the target is gone.", nil)
	}
	if !p.Commands.Connected(host.Id) {
		return nil, e.Error(http.StatusConflict, fmt.Sprintf("The server %s is offline: its agent reads the target.", host.GetString("name")), nil)
	}
	requestedBy, requester := requester(e)
	ctx := context.WithoutCancel(e.Request.Context())
	created, err := p.Commands.Create(ctx, commands.Options{Host: host.Id, Label: label, Command: command, RequestedBy: requestedBy, Requester: requester})
	if err != nil {
		return nil, e.BadRequestError(capitalize(err.Error())+".", nil)
	}
	done := p.waitForCommand(e.Request.Context(), created.Id, lookWait)
	if done == nil {
		_ = p.Commands.Cancel(created.Id, "The panel stopped waiting for it.")
		return nil, e.Error(http.StatusGatewayTimeout, "The server did not answer in time.", nil)
	}
	defer func() {
		if err := p.App.Delete(done); err != nil {
			p.Log.Warn("failed to remove a look at a backup target", "command", done.Id, "error", err)
		}
	}()
	if done.GetString("status") != schema.CommandSucceeded {
		message := done.GetString("error")
		if message == "" {
			message = "the command " + done.GetString("status")
		}
		message = backup.Redact(message, p.targetSecretValues(target)...)
		return nil, e.Error(http.StatusBadGateway, capitalize(sentenceText(message)), nil)
	}
	result := map[string]any{}
	raw, _ := json.Marshal(done.Get("result"))
	_ = json.Unmarshal(raw, &result)
	return result, nil
}

// snapshotPath tells whether a path names something in a snapshot: absolute
// and clean.
func snapshotPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && !strings.ContainsAny(p, "\n\r\x00")
}

// restoreBody is a restore as the route takes it.
type restoreBody struct {
	Target   string `json:"target"`
	Snapshot string `json:"snapshot"`
	// SnapshotTime and Paths are the snapshot's, as its list says: the
	// directories and files it backed up.
	SnapshotTime string   `json:"snapshot_time"`
	Paths        []string `json:"paths"`
	// Job is the snapshot's job, which a restore to where it was backed up
	// from needs.
	Job  string `json:"job"`
	Kind string `json:"kind"`
	// Host is the server a restore to a volume or a directory goes to.
	Host   string `json:"host"`
	Volume string `json:"volume"`
	Path   string `json:"path"`
	// Sources are what is restored, of the snapshot's paths or in them;
	// none restores the whole snapshot. A download takes one, or the whole
	// snapshot.
	Sources   []string `json:"sources"`
	DryRun    bool     `json:"dry_run"`
	Overwrite bool     `json:"overwrite"`
}

// restorePart is a part of a restore as its record keeps it, and its command
// sends it.
type restorePart struct {
	Source  string   `json:"source"`
	Include []string `json:"include,omitempty"`
	Volume  string   `json:"volume,omitempty"`
	Path    string   `json:"path,omitempty"`
}

// handleRestore restores a snapshot, or says what it would do, or sends it to
// the panel to download.
func (p *Panel) handleRestore(e *core.RequestEvent) error {
	var body restoreBody
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid body.", err)
	}
	target, err := e.App.FindRecordById(schema.BackupTargets, strings.TrimSpace(body.Target))
	if err != nil {
		return e.BadRequestError("The target does not exist.", nil)
	}
	if target.GetString("status") == schema.TargetPending {
		return e.Error(http.StatusConflict, "The target is still being added.", nil)
	}
	if !snapshotID.MatchString(body.Snapshot) {
		return e.BadRequestError("Choose a snapshot.", nil)
	}
	plan, problem := p.planRestore(target, body)
	if problem != "" {
		return e.BadRequestError(problem, nil)
	}
	host, err := e.App.FindRecordById(schema.Hosts, plan.host)
	if err != nil {
		return e.BadRequestError("The server does not exist.", nil)
	}
	if target.GetString("kind") == backup.KindLocal && target.GetString("host") != host.Id {
		return e.BadRequestError("A local target is a directory of its own server: restore it on that server, or download it.", nil)
	}
	secrets, err := p.targetSecretsOf(target)
	if err != nil {
		p.secretsMissing(target, err)
		return e.Error(http.StatusConflict, secretsMissingMessage, nil)
	}
	repo, err := backup.Locate(secrets.kind, secrets.config, secrets.creds)
	if err != nil {
		return e.BadRequestError(capitalize(sentence(err)), nil)
	}

	collection, err := e.App.FindCachedCollectionByNameOrId(schema.BackupRestores)
	if err != nil {
		return e.InternalServerError("", err)
	}
	requestedBy, requester := requester(e)
	restore := core.NewRecord(collection)
	restore.Load(map[string]any{
		"target": target.Id, "snapshot_id": body.Snapshot, "kind": body.Kind, "host": host.Id,
		"parts": plan.parts, "source": plan.download, "dry_run": body.DryRun, "overwrite": plan.overwrite, "delete": plan.delete,
		"status": schema.RestoreQueued, "requested_by": requestedBy,
	})
	if plan.job != "" {
		restore.Set("job", plan.job)
	}
	if at, err := types.ParseDateTime(body.SnapshotTime); err == nil && !at.IsZero() {
		restore.Set("snapshot_time", at)
	}
	ctx := audit.WithActor(context.WithoutCancel(e.Request.Context()), audit.ActorFromRequest(e))
	if err := e.App.SaveWithContext(ctx, restore); err != nil {
		return e.BadRequestError("The restore could not be saved: "+saveErrorText(err), nil)
	}

	payload := &agentv1.BackupRestore{
		RestoreId:  restore.Id,
		Repository: &agentv1.BackupRepository{TargetId: target.Id, Url: repo.URL},
		SnapshotId: body.Snapshot, DryRun: body.DryRun, Overwrite: plan.overwrite, Delete: plan.delete,
	}
	if body.Kind == schema.RestoreDownload {
		payload.Download = &agentv1.BackupDownload{Source: plan.download, FileName: downloadName(target, body.Snapshot, plan.download)}
	}
	for _, part := range plan.parts {
		payload.Parts = append(payload.Parts, &agentv1.BackupRestorePart{Source: part.Source, Include: part.Include, Volume: part.Volume, Path: part.Path})
	}
	command, err := p.Commands.Create(ctx, commands.Options{
		Host: host.Id, Label: restoreLabel(target, body, plan), RequestedBy: requestedBy, Requester: requester, QueueTimeout: restoreQueue,
		Command: &agentv1.Command{Payload: &agentv1.Command_BackupRestore{BackupRestore: payload}},
	})
	if err != nil {
		p.setFields(restore, map[string]any{"status": schema.RestoreFailed, "error": cutText(sentence(err), 4096), "finished_at": types.NowDateTime()})
		return e.BadRequestError(capitalize(sentence(err)), nil)
	}
	p.setFields(restore, map[string]any{"command": command.Id})
	return e.JSON(http.StatusCreated, restore)
}

// restorePlan is what a restore restores, and where.
type restorePlan struct {
	host, job string
	parts     []restorePart
	// download is what a download sends
	download          string
	overwrite, delete bool
}

// planRestore checks a restore and says what it restores where, or what is
// wrong, as a sentence.
func (p *Panel) planRestore(target *core.Record, body restoreBody) (restorePlan, string) {
	plan := restorePlan{host: strings.TrimSpace(body.Host), overwrite: body.Overwrite}
	if len(body.Sources) > maxRestoreSources {
		return plan, fmt.Sprintf("A restore restores at most %d files and directories: restore their directory.", maxRestoreSources)
	}
	for _, source := range append(slices.Clone(body.Sources), body.Paths...) {
		if !snapshotPath(source) {
			return plan, fmt.Sprintf("%q is no path of a snapshot.", source)
		}
	}
	if job := strings.TrimSpace(body.Job); job != "" {
		if _, err := p.App.FindRecordById(schema.BackupJobs, job); err == nil {
			plan.job = job
		}
	}

	if body.Kind == schema.RestoreDownload {
		switch len(body.Sources) {
		case 0:
			plan.download = "/"
		case 1:
			plan.download = body.Sources[0]
		default:
			return plan, "A download sends one file or directory: choose their directory."
		}
		if body.DryRun {
			return plan, "A download changes nothing: it has no dry run."
		}
		plan.host = target.GetString("host")
		return plan, ""
	}

	roots, problem := restoreRoots(body.Paths, body.Sources)
	if problem != "" {
		return plan, problem
	}
	switch body.Kind {
	case schema.RestoreOriginal:
		job, err := p.App.FindRecordById(schema.BackupJobs, strings.TrimSpace(body.Job))
		if err != nil {
			return plan, "The job of the snapshot is gone, and with it where the snapshot was backed up from: restore it to a volume or a directory of a server."
		}
		if job.GetString("source_kind") == schema.SourceDump {
			return plan, "A database's dump is not restored where it was backed up from: download it, or restore it to a directory, and load it into the database."
		}
		if !body.Overwrite && !body.DryRun {
			return plan, "Confirm that the restore replaces what is there now."
		}
		plan.host, plan.job, plan.delete = job.GetString("host"), job.Id, true
		for _, root := range roots {
			part := restorePart{Source: root.path, Include: root.include}
			if volume, ok := strings.CutPrefix(root.path, "/volumes/"); ok && dockerVolume.MatchString(volume) {
				part.Volume = volume
			} else if strings.HasPrefix(root.path, "/volumes/") || root.path == "/" {
				return plan, fmt.Sprintf("%s was not backed up from a volume or a directory of the server: restore it to one.", root.path)
			} else {
				part.Path = root.path
			}
			plan.parts = append(plan.parts, part)
		}
	case schema.RestoreVolume:
		volume := strings.TrimSpace(body.Volume)
		switch {
		case !dockerVolume.MatchString(volume):
			return plan, "Name the volume to restore into: letters, digits, '_', '.' and '-'."
		case len(roots) != 1:
			return plan, "A volume takes one directory of the snapshot: restore the others to their own volumes."
		}
		plan.parts = []restorePart{{Source: roots[0].path, Include: roots[0].include, Volume: volume}}
	case schema.RestorePath:
		dir := strings.TrimSpace(body.Path)
		if problem := checkRestoreDir(dir); problem != "" {
			return plan, problem
		}
		// each of several goes to a directory of its own, named after it
		names := map[string]bool{}
		for _, root := range roots {
			part := restorePart{Source: root.path, Include: root.include, Path: dir}
			if len(roots) > 1 {
				name := path.Base(root.path)
				if names[name] {
					return plan, fmt.Sprintf("Two of what is restored are named %s: restore them one at a time.", name)
				}
				names[name] = true
				part.Path = path.Join(dir, name)
			}
			plan.parts = append(plan.parts, part)
		}
	default:
		return plan, "Choose where it is restored: where it was backed up from, a volume, a directory, or a download."
	}
	if plan.host == "" {
		return plan, "Choose the server to restore on."
	}
	return plan, ""
}

// restoreRoot is a path the snapshot backed up, and what of it is restored:
// none of include restores all of it.
type restoreRoot struct {
	path    string
	include []string
}

// restoreRoots groups what is restored by the path of the snapshot that holds
// it, the deepest: the restore keeps the layout under it. Nothing chosen is
// every path of the snapshot.
func restoreRoots(paths, sources []string) ([]restoreRoot, string) {
	if len(paths) == 0 {
		return nil, "The snapshot backed up nothing: choose another one."
	}
	var roots []restoreRoot
	if len(sources) == 0 {
		for _, p := range paths {
			roots = append(roots, restoreRoot{path: p})
		}
		return roots, ""
	}
	whole := map[string]bool{}
	for _, source := range sources {
		root := ""
		for _, p := range paths {
			if (source == p || p == "/" || strings.HasPrefix(source, p+"/")) && len(p) > len(root) {
				root = p
			}
		}
		if root == "" {
			return nil, fmt.Sprintf("%s is not in what the snapshot backed up.", source)
		}
		i := slices.IndexFunc(roots, func(r restoreRoot) bool { return r.path == root })
		if i < 0 {
			roots = append(roots, restoreRoot{path: root})
			i = len(roots) - 1
		}
		if source == root {
			whole[root] = true
			continue
		}
		item := strings.TrimPrefix(source, strings.TrimSuffix(root, "/"))
		if !slices.Contains(roots[i].include, item) {
			roots[i].include = append(roots[i].include, item)
		}
	}
	// a path chosen whole is restored whole, whatever else was chosen in it
	for i := range roots {
		if whole[roots[i].path] {
			roots[i].include = nil
		}
	}
	return roots, ""
}

// checkRestoreDir checks a directory to restore into, as the agent does: it
// says what is wrong, as a sentence.
func checkRestoreDir(dir string) string {
	switch {
	case dir == "":
		return "Choose the directory to restore into, such as /srv/restore."
	case !path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsAny(dir, "\n\r\x00"):
		return fmt.Sprintf("A directory to restore into is absolute and clean, such as /srv/restore, not %q.", dir)
	case dir == "/":
		return "Nothing is restored into the whole of /: choose a directory, such as /srv/restore."
	}
	for _, kernel := range []string{"/proc", "/sys", "/dev", "/var/lib/docker", "/var/lib/containerd", "/run"} {
		if dir == kernel || strings.HasPrefix(dir, kernel+"/") {
			return fmt.Sprintf("Nothing is restored under %s: it is the kernel's or the Docker Engine's own.", kernel)
		}
	}
	return ""
}

// downloadName is the name of a download: what it sends, or the target and
// the snapshot when that is all of it.
func downloadName(target *core.Record, snapshot, source string) string {
	name := path.Base(source)
	if source == "/" {
		name = target.GetString("name") + "-" + snapshot[:8]
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '/' || r == '\\' || r < ' ' || r == 0x7f:
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	return cutText(b.String(), 200)
}

// restoreLabel names a restore in its command and the events.
func restoreLabel(target *core.Record, body restoreBody, plan restorePlan) string {
	from := fmt.Sprintf("snapshot %s of %s", body.Snapshot[:8], target.GetString("name"))
	var label string
	switch body.Kind {
	case schema.RestoreDownload:
		label = "Download " + plan.download + " of " + from
	case schema.RestoreOriginal:
		label = "Restore " + from + " where it was backed up from"
	case schema.RestoreVolume:
		label = "Restore " + from + " → volume " + body.Volume
	default:
		label = "Restore " + from + " → " + body.Path
	}
	if body.DryRun {
		label = "Dry run: " + label
	}
	return cutText(label, 255)
}

// restorePayload is what the finishers read of a backup.restore.
type restorePayload struct {
	RestoreID string `json:"restore_id"`
}

// restoreOfCommand is the restore a backup.restore makes.
func (p *Panel) restoreOfCommand(command *core.Record) (*core.Record, error) {
	var payload restorePayload
	if err := payloadInto(command, &payload); err != nil {
		return nil, err
	}
	return p.App.FindRecordById(schema.BackupRestores, payload.RestoreID)
}

// checkRestoreDelivery checks a backup.restore as it is delivered: its
// restore is still there and not over, it goes to the restore's server, from
// the restore's target, and a local target is read only on its own server.
func (p *Panel) checkRestoreDelivery(record *core.Record, payload *agentv1.BackupRestore, target *core.Record) error {
	restore, err := p.App.FindRecordById(schema.BackupRestores, payload.GetRestoreId())
	if err != nil {
		return errors.New("the restore is gone")
	}
	switch {
	case restore.GetString("host") != record.GetString("host"):
		return errors.New("the restore is for another server")
	case restore.GetString("target") != target.Id:
		return errors.New("the restore is from another target")
	case restore.GetString("snapshot_id") != payload.GetSnapshotId():
		return errors.New("the restore is of another snapshot")
	case restore.GetString("status") != schema.RestoreQueued && restore.GetString("status") != schema.RestoreRunning:
		return errors.New("the restore is over")
	case target.GetString("status") == schema.TargetPending:
		return errors.New("the target is still being added")
	case target.GetString("kind") == backup.KindLocal && target.GetString("host") != record.GetString("host"):
		return errors.New("a local target is a directory of its own server: only that server restores from it")
	}
	return nil
}

// restoreStarted marks a restore as running once its agent started it.
func (p *Panel) restoreStarted(command *core.Record) {
	restore, err := p.restoreOfCommand(command)
	if err != nil {
		return
	}
	err = p.update(context.Background(), restore, func(fresh *core.Record) error {
		if fresh.GetString("status") != schema.RestoreQueued {
			return errUnchanged
		}
		fresh.Set("status", schema.RestoreRunning)
		fresh.Set("started_at", command.GetDateTime("started_at"))
		return nil
	})
	if err != nil {
		p.Log.Error("failed to mark a restore as running", "restore", restore.Id, "error", err)
	}
}

// restoreFinished keeps how a restore went: what it restored, or would,
// which containers it stopped, and those it could not start again, which the
// events say.
func (p *Panel) restoreFinished(command *core.Record) {
	restore, err := p.restoreOfCommand(command)
	if err != nil {
		return
	}
	if s := restore.GetString("status"); s != schema.RestoreQueued && s != schema.RestoreRunning {
		return
	}
	var hide []string
	target, err := p.App.FindRecordById(schema.BackupTargets, restore.GetString("target"))
	if err == nil {
		hide = p.targetSecretValues(target)
	}
	result := map[string]any{}
	raw, _ := json.Marshal(command.Get("result"))
	_ = json.Unmarshal(raw, &result)
	log, _ := result["log"].(string)
	delete(result, "log")

	status := schema.RestoreFailed
	switch command.GetString("status") {
	case schema.CommandSucceeded:
		status = schema.RestoreSucceeded
	case schema.CommandCancelled:
		status = schema.RestoreCancelled
	}
	message := sentenceText(backup.Redact(command.GetString("error"), hide...))
	if status == schema.RestoreFailed && message == "" {
		message = "The restore failed."
		if command.GetString("status") == schema.CommandTimedOut {
			message = "The restore did not finish in time."
		}
	}
	finished := command.GetDateTime("finished_at")
	if finished.IsZero() {
		finished = types.NowDateTime()
	}
	fields := map[string]any{
		"status": status, "finished_at": finished, "error": cutText(message, 4096), "result": result,
		"log": cutTail(backup.Redact(log, hide...), maxRestoreLog),
	}
	if started := command.GetDateTime("started_at"); !started.IsZero() {
		fields["started_at"] = started
	}
	if status == schema.RestoreSucceeded {
		fields["error"] = ""
	}
	kept := false
	err = p.update(context.Background(), restore, func(fresh *core.Record) error {
		if s := fresh.GetString("status"); s != schema.RestoreQueued && s != schema.RestoreRunning {
			return errUnchanged
		}
		for name, value := range fields {
			fresh.Set(name, value)
		}
		kept = true
		return nil
	})
	if err != nil {
		p.Log.Error("failed to keep a restore", "restore", restore.Id, "error", err)
	}
	if !kept || restore.GetBool("dry_run") || restore.GetString("kind") == schema.RestoreDownload {
		return
	}

	label := command.GetString("label")
	data := map[string]any{"restore": restore.Id, "target": restore.GetString("target")}
	host := restore.GetString("host")
	switch status {
	case schema.RestoreSucceeded:
		events.Log(p.App, host, "backup.restored", schema.SeverityInfo, cutText(label+" restored it.", 2048), data)
	case schema.RestoreFailed:
		events.Log(p.App, host, "backup.restore_failed", schema.SeverityWarning, cutText(label+" failed: "+sentenceText(message), 2048), data)
	}
	if failed, _ := result["not_started"].([]any); len(failed) > 0 {
		names := make([]string, 0, len(failed))
		for _, name := range failed {
			names = append(names, fmt.Sprint(name))
		}
		events.Log(p.App, host, "backup.restore_not_started", schema.SeverityCritical,
			cutText(label+" stopped containers that did not start again: "+strings.Join(names, "; "), 2048), data)
	}
}

// storeRestoreDownload keeps a download an agent uploaded on its restore, for
// downloadLifetime.
func (p *Panel) storeRestoreDownload(command *core.Record, fileName, filePath string, size uint64) (string, error) {
	restore, err := p.restoreOfCommand(command)
	if err != nil {
		return "", errors.New("the restore is gone")
	}
	if restore.GetString("kind") != schema.RestoreDownload {
		return "", errors.New("the restore is no download")
	}
	file, err := filesystem.NewFileFromPath(filePath)
	if err != nil {
		return "", err
	}
	file.OriginalName = fileName
	expires, err := types.ParseDateTime(time.Now().UTC().Add(downloadLifetime))
	if err != nil {
		return "", err
	}
	err = p.update(context.Background(), restore, func(fresh *core.Record) error {
		fresh.Set("file", file)
		fresh.Set("size_bytes", size)
		fresh.Set("expires_at", expires)
		return nil
	})
	if err != nil {
		return "", err
	}
	return restore.Id, nil
}

// pruneRestores removes the downloads whose time is up, and the restores
// older than keepRestores.
func (p *Panel) pruneRestores() {
	now := time.Now().UTC()
	expired, err := p.App.FindRecordsByFilter(schema.BackupRestores, "file!='' && expires_at<{:now}", "", 0, 0,
		dbx.Params{"now": types.NowDateTime().String()})
	if err != nil {
		p.Log.Error("failed to list expired downloads", "error", err)
	}
	for _, restore := range expired {
		p.setFields(restore, map[string]any{"file": nil})
	}
	old, err := p.App.FindRecordsByFilter(schema.BackupRestores, "created<{:before} && status!={:queued} && status!={:running}", "", 0, 0,
		dbx.Params{"before": now.Add(-keepRestores).Format(types.DefaultDateLayout), "queued": schema.RestoreQueued, "running": schema.RestoreRunning})
	if err != nil {
		p.Log.Error("failed to list old restores", "error", err)
		return
	}
	for _, restore := range old {
		if err := p.App.Delete(restore); err != nil {
			p.Log.Error("failed to remove an old restore", "restore", restore.Id, "error", err)
		}
	}
}
