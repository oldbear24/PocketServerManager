package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/oldbear24/PocketServerManager/gen/go/pocketcloud/agent/v1"
	"github.com/oldbear24/PocketServerManager/internal/dockerapi"
)

// Restores (#30). A restore runs restic restore in a job container like a
// backup, which mounts only where each part goes, writable, at
// /restore/<n>: a Docker volume, which the Engine makes when it is missing,
// or a directory of the server, resolved through the agent's /host as a
// backup's is, which the Engine makes too. A dry run mounts them read-only,
// and nothing that is missing.
//
// The containers that use a destination are stopped before the restore, with
// every container of their Compose projects, and started again afterwards,
// also when the restore failed or was cancelled: an application is not left
// down, nor running on files restic is replacing.
//
// A download writes a file or a directory of the snapshot, as a tar archive,
// into the job's own /tmp; the agent reads it out of the job once it ended,
// through the Engine's archive endpoint, and uploads it to the panel.

const (
	// restoreDir is where a restore's job mounts its destinations.
	restoreDir = "/restore"
	// maxRestoreParts is how many directories one restore restores.
	maxRestoreParts = 20
	// downloadFile is where a download's job writes the file.
	downloadFile = "/tmp/pocketcloud-download"
	// maxDownload is the largest download: the largest file the panel takes
	// from an agent.
	maxDownload = 1 << 30
	// restoreStopTimeout is how long a container that is stopped for a
	// restore has to stop by itself.
	restoreStopTimeout = 30
	// restoreStartWait is how long starting the stopped containers again
	// may take, after the restore ended whichever way.
	restoreStartWait = 5 * time.Minute
	// ArtifactKindRestore is the kind of a download's upload.
	ArtifactKindRestore = "restore"
)

// notRestored are directories of the server that no restore writes into: the
// kernel's, and the Docker Engine's own, which holds the volumes.
var notRestored = []string{"/proc", "/sys", "/dev", "/var/lib/docker", "/var/lib/containerd", "/run"}

func (a *Agent) registerRestoreHandlers() {
	a.Executor.Handle("backup.snapshots", a.handleBackupSnapshots)
	a.Executor.Handle("backup.browse", a.handleBackupBrowse)
	a.Executor.Handle("backup.restore", a.handleBackupRestore)
}

// handleBackupSnapshots lists a repository's snapshots, the newest first.
func (a *Agent) handleBackupSnapshots(ctx context.Context, command *agentv1.Command, reporter *Reporter) (map[string]any, error) {
	payload := command.GetBackupSnapshots()
	args := []string{"snapshots"}
	for _, tag := range payload.GetTags() {
		args = append(args, "--tag", tag)
	}
	out, err := a.backupJob(ctx, payload.GetRepository(), backupJobSpec{args: args}, reporter)
	if err != nil {
		return nil, err
	}
	return toolAnswer(out)
}

// handleBackupBrowse lists a directory of a snapshot.
func (a *Agent) handleBackupBrowse(ctx context.Context, command *agentv1.Command, reporter *Reporter) (map[string]any, error) {
	payload := command.GetBackupBrowse()
	dir := payload.GetPath()
	if dir == "" {
		dir = "/"
	}
	if err := checkSnapshotID(payload.GetSnapshotId()); err != nil {
		return nil, err
	}
	if err := checkSnapshotPath(dir); err != nil {
		return nil, err
	}
	args := []string{"ls", "--snapshot", payload.GetSnapshotId(), "--source", dir}
	out, err := a.backupJob(ctx, payload.GetRepository(), backupJobSpec{args: args}, reporter)
	if err != nil {
		return nil, err
	}
	return toolAnswer(out)
}

// toolAnswer is the backup tool's JSON result as the command's.
func toolAnswer(out []byte) (map[string]any, error) {
	answer := map[string]any{}
	if err := json.Unmarshal(out, &answer); err != nil {
		return nil, fmt.Errorf("the backup tool said: %s", cutLine(out))
	}
	return answer, nil
}

// restoreDestination is where a part of a restore goes.
type restoreDestination struct {
	// volume or dir, the directory of the server with no link left in it
	volume, dir string
	// missing says it is not there yet: a restore makes it
	missing bool
}

// describe names a destination in the run's log.
func (d restoreDestination) describe() string {
	if d.volume != "" {
		return "the volume " + d.volume
	}
	return d.dir
}

// handleBackupRestore restores parts of a snapshot, or says what a restore
// would do, or sends a file or directory of it to the panel.
func (a *Agent) handleBackupRestore(ctx context.Context, command *agentv1.Command, reporter *Reporter) (map[string]any, error) {
	payload := command.GetBackupRestore()
	if err := checkRepository(payload.GetRepository()); err != nil {
		return nil, err
	}
	if err := checkSnapshotID(payload.GetSnapshotId()); err != nil {
		return nil, err
	}
	if payload.GetDownload() != nil {
		return a.backupDownload(ctx, command.GetId(), payload, reporter)
	}
	parts := payload.GetParts()
	switch {
	case len(parts) == 0:
		return nil, errors.New("a restore restores at least one directory of the snapshot")
	case len(parts) > maxRestoreParts:
		return nil, fmt.Errorf("a restore restores at most %d directories", maxRestoreParts)
	}

	dryRun := payload.GetDryRun()
	spec := restoreSpec{Snapshot: payload.GetSnapshotId(), DryRun: dryRun, Overwrite: payload.GetOverwrite(), Delete: payload.GetDelete()}
	job := backupJobSpec{stopGrace: backupStopGrace}
	// restic sets the owners and modes the snapshot holds, whoever owns the
	// destination; a dry run only reads it
	job.capabilities = []string{"DAC_OVERRIDE"}
	if !dryRun {
		job.capabilities = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID"}
	}
	destinations := make([]restoreDestination, len(parts))
	for i, part := range parts {
		if err := checkSnapshotPath(part.GetSource()); err != nil {
			return nil, err
		}
		destination, err := a.restoreDestination(ctx, part)
		if err != nil {
			return nil, err
		}
		for _, other := range destinations[:i] {
			if other == destination {
				return nil, fmt.Errorf("%s is the destination of two parts of the restore", destination.describe())
			}
		}
		destinations[i] = destination
		target := restoreDir + "/" + strconv.Itoa(i)
		spec.Parts = append(spec.Parts, restorePartSpec{Source: part.GetSource(), Include: part.GetInclude(), Target: target})
		if destination.missing && dryRun {
			// a dry run makes nothing: the job sees no destination,
			// which restic takes as an empty one
			continue
		}
		mount := map[string]any{"Type": "volume", "Source": destination.volume, "Target": target, "ReadOnly": dryRun,
			"VolumeOptions": map[string]any{"NoCopy": true}}
		if destination.dir != "" {
			mount = map[string]any{"Type": "bind", "Source": destination.dir, "Target": target, "ReadOnly": dryRun}
			if destination.missing {
				mount["BindOptions"] = map[string]any{"CreateMountpoint": true}
			}
		}
		job.mounts = append(job.mounts, mount)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	job.args = []string{"restore", "--spec", string(raw)}

	users, err := a.restoreUsers(ctx, destinations)
	if err != nil {
		return nil, err
	}
	// a result holds lists of any, as its protobuf struct takes them
	names := make([]any, 0, len(users))
	for _, user := range users {
		names = append(names, containerName(user))
	}
	answer := map[string]any{"containers": names}
	log := &tailBuffer{limit: backupLogTail}
	output := io.MultiWriter(reporter, log)
	if dryRun {
		err := a.runRestore(ctx, payload, job, reporter, output, answer)
		answer["log"] = log.String()
		return answer, err
	}

	// what uses a destination stops first, and starts again whatever
	// happened after
	stopped, err := a.stopForRestore(ctx, users, destinations, output)
	if err == nil {
		for i, part := range parts {
			fmt.Fprintf(output, "Restoring %s of snapshot %.8s into %s\n", part.GetSource(), payload.GetSnapshotId(), destinations[i].describe())
		}
		err = a.runRestore(ctx, payload, job, reporter, output, answer)
	}
	if failed := a.startAfterRestore(context.WithoutCancel(ctx), stopped, output); len(failed) > 0 {
		answer["not_started"] = failed
	}
	answer["log"] = log.String()
	return answer, err
}

// runRestore runs a restore's job, and adds what it restored, or would, to
// answer.
func (a *Agent) runRestore(ctx context.Context, payload *agentv1.BackupRestore, job backupJobSpec, reporter *Reporter, output io.Writer, answer map[string]any) error {
	job.progress = func(percent int) { reporter.Progress("restore", "Restoring", int32(min(max(percent, 0), 100))) } //nolint:gosec // 0 to 100
	out, err := a.backupJob(ctx, payload.GetRepository(), job, output)
	var result restoreResult
	if len(out) > 0 && json.Unmarshal(out, &result) == nil && len(result.Parts) > 0 {
		parts := make([]any, 0, len(result.Parts))
		for _, part := range result.Parts {
			raw, _ := json.Marshal(part)
			decoded := map[string]any{}
			_ = json.Unmarshal(raw, &decoded)
			parts = append(parts, decoded)
		}
		answer["parts"] = parts
	}
	var refused *backupRefused
	if errors.As(err, &refused) {
		answer["refused"] = true
	}
	if err != nil {
		return missingDirectory(err)
	}
	if answer["parts"] == nil {
		return fmt.Errorf("the backup tool said: %s", cutLine(out))
	}
	return nil
}

// restoreDestination checks where a part goes: a volume by its name, or a
// directory of the server, followed through its symbolic links as the server
// would, to where it leads; a directory that is missing, at its end, is made.
func (a *Agent) restoreDestination(ctx context.Context, part *agentv1.BackupRestorePart) (restoreDestination, error) {
	volume, dir := part.GetVolume(), part.GetPath()
	switch {
	case (volume == "") == (dir == ""):
		return restoreDestination{}, fmt.Errorf("%s goes to a volume or to a directory of the server: exactly one of them", part.GetSource())
	case volume != "":
		if !volumeName.MatchString(volume) {
			return restoreDestination{}, fmt.Errorf("%q is not a volume's name", volume)
		}
		_, err := a.Docker.InspectVolume(ctx, volume)
		if err != nil && !dockerapi.IsNotFound(err) {
			return restoreDestination{}, fmt.Errorf("the volume %s cannot be inspected: %w", volume, err)
		}
		return restoreDestination{volume: volume, missing: err != nil}, nil
	}
	if err := checkRestorePath(dir); err != nil {
		return restoreDestination{}, err
	}
	real, missing, err := resolveRestoreDir(a.hostRoot(), dir)
	if err != nil {
		return restoreDestination{}, err
	}
	if err := checkRestorePath(real); err != nil {
		return restoreDestination{}, err
	}
	return restoreDestination{dir: real, missing: missing}, nil
}

// checkRestorePath checks a directory of the server to restore into: an
// absolute, clean path, not / nor under the kernel's or the Docker Engine's
// own.
func checkRestorePath(dir string) error {
	if !path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsAny(dir, "\n\r\x00") {
		return fmt.Errorf("a directory to restore into is absolute and clean, such as /srv/restore, not %q", dir)
	}
	if dir == "/" {
		return errors.New("nothing is restored into the whole of /: choose a directory, such as /srv/restore")
	}
	for _, kernel := range notRestored {
		if dir == kernel || strings.HasPrefix(dir, kernel+"/") {
			return fmt.Errorf("nothing is restored under %s: it is the kernel's or the Docker Engine's own", kernel)
		}
	}
	return nil
}

// resolveRestoreDir follows a directory of the server through its symbolic
// links, as resolveServerDir does, to where it leads; what is missing at its
// end is said to be, and joined to where the rest leads.
func resolveRestoreDir(root, dir string) (string, bool, error) {
	existing, rest := dir, ""
	for {
		_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(existing)))
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false, fmt.Errorf("the directory %s cannot be read on this server: %w", dir, err)
		}
		if existing == "/" {
			break
		}
		rest = path.Join(path.Base(existing), rest)
		existing = path.Dir(existing)
	}
	real, err := resolveServerDir(root, existing)
	if err != nil {
		return "", false, err
	}
	if rest == "" {
		return real, false, nil
	}
	return path.Join(real, rest), true, nil
}

// restoreUsers are the containers that use a restore's destinations, with
// every container of their Compose projects, those that use one first: the
// agent's own and its jobs are none of them.
func (a *Agent) restoreUsers(ctx context.Context, destinations []restoreDestination) ([]dockerapi.Container, error) {
	containers, err := a.Docker.Containers(ctx)
	if err != nil {
		return nil, fmt.Errorf("the containers cannot be listed: %w", err)
	}
	own := a.ownContainerID(ctx)
	// by name, so that they stop and start in the same order each time
	slices.SortFunc(containers, func(x, y dockerapi.Container) int { return strings.Compare(containerName(x), containerName(y)) })
	var users []dockerapi.Container
	projects := map[string]bool{}
	for _, container := range containers {
		if !restoreStops(container, own) || !usesAny(container, destinations) {
			continue
		}
		users = append(users, container)
		if project := container.Labels[composeProjectLabel]; project != "" {
			projects[project] = true
		}
	}
	for _, container := range containers {
		if restoreStops(container, own) && projects[container.Labels[composeProjectLabel]] &&
			!slices.ContainsFunc(users, func(user dockerapi.Container) bool { return user.ID == container.ID }) {
			users = append(users, container)
		}
	}
	return users, nil
}

// restoreStops tells whether a restore may stop a container: not the agent's
// own, nor a job or the updater.
func restoreStops(container dockerapi.Container, own string) bool {
	if own != "" && container.ID == own {
		return false
	}
	switch container.Labels["pocketcloud.role"] {
	case "agent", "job", "updater":
		return false
	}
	return true
}

// usesAny tells whether a container mounts one of the destinations: the
// volume, or the directory, one in it, or one that holds it.
func usesAny(container dockerapi.Container, destinations []restoreDestination) bool {
	for _, mount := range container.Mounts {
		for _, destination := range destinations {
			switch {
			case destination.volume != "":
				if mount.Type == "volume" && mount.Name == destination.volume {
					return true
				}
			case mount.Type == "bind":
				source := path.Clean(mount.Source)
				if source == destination.dir || strings.HasPrefix(source, destination.dir+"/") || strings.HasPrefix(destination.dir, strings.TrimSuffix(source, "/")+"/") {
					return true
				}
			}
		}
	}
	return false
}

// containerName is a container's name without the Engine's slash.
func containerName(container dockerapi.Container) string {
	if len(container.Names) > 0 {
		return strings.TrimPrefix(container.Names[0], "/")
	}
	return container.ID[:min(12, len(container.ID))]
}

// stopForRestore stops the containers that are running, the last of users
// first, and returns those it stopped, the first first, to start again. The
// log says why each stops: it uses a destination, or it is of the Compose
// project of one that does.
func (a *Agent) stopForRestore(ctx context.Context, users []dockerapi.Container, destinations []restoreDestination, log io.Writer) ([]dockerapi.Container, error) {
	var stopped []dockerapi.Container
	for i := len(users) - 1; i >= 0; i-- {
		container := users[i]
		if container.State != "running" && container.State != "restarting" {
			continue
		}
		if usesAny(container, destinations) {
			fmt.Fprintf(log, "Stopping %s, which uses what is restored\n", containerName(container))
		} else {
			fmt.Fprintf(log, "Stopping %s: its Compose project %s uses what is restored\n", containerName(container), container.Labels[composeProjectLabel])
		}
		if err := a.Docker.Stop(ctx, container.ID, restoreStopTimeout); err != nil && !dockerapi.IsNotFound(err) {
			slices.Reverse(stopped)
			return stopped, fmt.Errorf("%s could not be stopped, and nothing was restored: %w", containerName(container), err)
		}
		stopped = append(stopped, container)
	}
	slices.Reverse(stopped)
	return stopped, nil
}

// startAfterRestore starts the containers a restore stopped, in turn, and
// says those that did not start, with why.
func (a *Agent) startAfterRestore(ctx context.Context, stopped []dockerapi.Container, log io.Writer) []any {
	if len(stopped) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, restoreStartWait)
	defer cancel()
	var failed []any
	for _, container := range stopped {
		fmt.Fprintf(log, "Starting %s again\n", containerName(container))
		if err := a.Docker.Start(ctx, container.ID); err != nil {
			fmt.Fprintf(log, "%s did not start: %v\n", containerName(container), err)
			failed = append(failed, containerName(container)+": "+err.Error())
		}
	}
	return failed
}

// backupDownload writes a file or a directory of a snapshot in a job, and
// uploads it to the panel.
func (a *Agent) backupDownload(ctx context.Context, commandID string, payload *agentv1.BackupRestore, reporter *Reporter) (map[string]any, error) {
	download := payload.GetDownload()
	if err := checkSnapshotPath(download.GetSource()); err != nil {
		return nil, err
	}
	name := path.Base(path.Clean("/" + strings.ReplaceAll(download.GetFileName(), "\\", "/")))
	if name == "/" || name == "." {
		name = "snapshot-" + payload.GetSnapshotId()[:8]
	}
	answer := map[string]any{}
	job := backupJobSpec{
		args:      []string{"dump", "--snapshot", payload.GetSnapshotId(), "--source", download.GetSource(), "--out", downloadFile, "--limit", strconv.Itoa(maxDownload)},
		stopGrace: backupStopGrace,
		collect: func(ctx context.Context, id string, out []byte) error {
			var dumped dumpResult
			if err := json.Unmarshal(out, &dumped); err != nil {
				return fmt.Errorf("the backup tool said: %s", cutLine(out))
			}
			if dumped.Archive && !strings.HasSuffix(name, ".tar") {
				name += ".tar"
			}
			file, size, err := a.Docker.ReadFile(ctx, id, downloadFile)
			if err != nil {
				return fmt.Errorf("the download cannot be read out of its job: %w", err)
			}
			defer file.Close()
			fmt.Fprintf(reporter, "Sending %s (%s) to the panel\n", name, sizeText(size))
			artifact, sent, err := a.uploadArtifactStream(ctx, commandID, ArtifactKindRestore, name, file, size)
			if err != nil {
				return fmt.Errorf("the download could not be sent to the panel: %w", err)
			}
			answer["file"], answer["file_name"], answer["size_bytes"], answer["archive"] = artifact, name, float64(sent), dumped.Archive
			return nil
		},
	}
	if _, err := a.backupJob(ctx, payload.GetRepository(), job, reporter); err != nil {
		return nil, err
	}
	return answer, nil
}
