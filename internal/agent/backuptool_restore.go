package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The backup tool's ops for restores (#30): the snapshots of a repository,
// the files of one of its directories, a restore of directories into where
// the job mounts them, and a file or directory of a snapshot as one file the
// agent sends to the panel. They only read the repository, without a lock
// but for the restore's: a restore runs beside the target's backups.

const (
	// maxSnapshots is how many snapshots, the newest, the snapshots op says.
	maxSnapshots = 1000
	// maxEntries is how many files of a directory the ls op says.
	maxEntries = 1000
	// maxPreview is how many of the files a dry run would change it names.
	maxPreview = 200
	// restoreProgress is how often restic says how far a restore got, a
	// second at a time: every five seconds.
	restoreProgress = "0.2"
	// progressMark starts the line the backup tool writes to its error
	// output when a restore got further, with the percent after it: the
	// agent reports it as the command's progress.
	progressMark = "--- pocketcloud: restored "
)

// snapshotID is a snapshot's id, or the start of it, as restic takes one; a
// name such as latest is not one, as the panel names the snapshot it means.
var snapshotID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// snapshotInfo is a snapshot, as the snapshots op says it.
type snapshotInfo struct {
	ID       string   `json:"id"`
	ShortID  string   `json:"short_id"`
	Time     string   `json:"time"`
	Hostname string   `json:"hostname"`
	Paths    []string `json:"paths"`
	Tags     []string `json:"tags"`
	// Size is what the backup read, and Added what it added to the
	// repository, as restic says from 0.17 on.
	Size  *int64 `json:"size_bytes,omitempty"`
	Added *int64 `json:"added_bytes,omitempty"`
}

// snapshotsResult is what the snapshots op says: the newest first.
type snapshotsResult struct {
	Snapshots []snapshotInfo `json:"snapshots"`
	// Truncated says there were more, older ones.
	Truncated bool `json:"truncated"`
}

// snapshots lists the repository's snapshots that have every tag of one of
// filters, or all of them.
func (r restic) snapshots(ctx context.Context, tags []string) (snapshotsResult, error) {
	var result snapshotsResult
	args := []string{"--no-lock", "snapshots", "--json"}
	for _, tag := range tags {
		if tag == "" || strings.ContainsAny(tag, " \n\r\x00") {
			return result, fmt.Errorf("a tag cannot be %q", tag)
		}
		args = append(args, "--tag", tag)
	}
	out, code, said, err := r.run(ctx, args...)
	if err != nil {
		return result, err
	} else if code != 0 {
		return result, repositoryError(code, said)
	}
	var listed []struct {
		snapshotInfo
		Summary *struct {
			TotalBytesProcessed int64 `json:"total_bytes_processed"`
			DataAdded           int64 `json:"data_added"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(lastLine(out), &listed); err != nil {
		return result, fmt.Errorf("restic's snapshots cannot be read: %s", cutLine(out))
	}
	result.Snapshots = []snapshotInfo{}
	for i := len(listed) - 1; i >= 0; i-- {
		if len(result.Snapshots) == maxSnapshots {
			result.Truncated = true
			break
		}
		snapshot := listed[i].snapshotInfo
		if summary := listed[i].Summary; summary != nil {
			size, added := summary.TotalBytesProcessed, summary.DataAdded
			snapshot.Size, snapshot.Added = &size, &added
		}
		if snapshot.Tags == nil {
			snapshot.Tags = []string{}
		}
		result.Snapshots = append(result.Snapshots, snapshot)
	}
	return result, nil
}

// snapshotEntry is a file or a directory of a snapshot.
type snapshotEntry struct {
	Name string `json:"name"`
	// Type is file, dir or symlink, or another of restic's.
	Type        string `json:"type"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	MTime       string `json:"mtime"`
	Permissions string `json:"permissions"`
}

// listResult is what the ls op says of a path of a snapshot.
type listResult struct {
	Path string `json:"path"`
	// Type is the path's own: a directory's entries follow.
	Type      string          `json:"type"`
	Entries   []snapshotEntry `json:"entries"`
	Truncated bool            `json:"truncated"`
}

// checkSnapshotPath checks a path of a snapshot: absolute and clean.
func checkSnapshotPath(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "\n\r\x00") {
		return fmt.Errorf("a path of a snapshot is absolute and clean, such as /volumes/data, not %q", p)
	}
	return nil
}

// checkSnapshotID checks the id of a snapshot.
func checkSnapshotID(id string) error {
	if !snapshotID.MatchString(id) {
		return fmt.Errorf("%q is not a snapshot's id", id)
	}
	return nil
}

// list says what a path of a snapshot is and, for a directory, what it holds,
// the directories first. A path the snapshot does not hold is an error.
func (r restic) list(ctx context.Context, snapshot, dir string) (listResult, error) {
	result := listResult{Path: dir, Entries: []snapshotEntry{}}
	if err := checkSnapshotID(snapshot); err != nil {
		return result, err
	}
	if err := checkSnapshotPath(dir); err != nil {
		return result, err
	}
	out, code, said, err := r.run(ctx, "--no-lock", "ls", "--json", snapshot, dir)
	if err != nil {
		return result, err
	} else if code != 0 {
		return result, snapshotError(code, said)
	}
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		var node struct {
			snapshotEntry
			StructType string `json:"struct_type"`
		}
		if json.Unmarshal(scanner.Bytes(), &node) != nil || node.Path == "" || node.StructType == "snapshot" {
			continue
		}
		if node.Path == dir {
			result.Type = node.Type
			continue
		}
		if path.Dir(node.Path) != dir {
			continue
		}
		if len(result.Entries) == maxEntries {
			result.Truncated = true
			continue
		}
		result.Entries = append(result.Entries, node.snapshotEntry)
	}
	if result.Type == "" {
		if dir != "/" {
			return result, fmt.Errorf("the snapshot holds no %s", dir)
		}
		// its root has no node of its own
		result.Type = "dir"
	}
	slices.SortFunc(result.Entries, func(a, b snapshotEntry) int {
		if (a.Type == "dir") != (b.Type == "dir") {
			if a.Type == "dir" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return result, nil
}

// snapshotError words restic's refusal of a snapshot that is not there.
func snapshotError(code int, said string) error {
	if strings.Contains(said, "no matching ID found") || strings.Contains(said, "no snapshot found") {
		return errors.New("the repository holds no such snapshot: the retention may have removed it")
	}
	return repositoryError(code, said)
}

// restoreSpec is what the restore op restores: parts of a snapshot, each
// into a directory of the job, where the agent mounts its destination.
type restoreSpec struct {
	Snapshot  string            `json:"snapshot"`
	Parts     []restorePartSpec `json:"parts"`
	DryRun    bool              `json:"dry_run"`
	Overwrite bool              `json:"overwrite"`
	Delete    bool              `json:"delete"`
}

// restorePartSpec is one part of a restore.
type restorePartSpec struct {
	// Source is a directory or a file of the snapshot.
	Source string `json:"source"`
	// Include are files and directories of Source, relative to it.
	Include []string `json:"include,omitempty"`
	// Target is the job's directory the part is restored into.
	Target string `json:"target"`
}

// restorePartResult is what a part's restore did, or would do.
type restorePartResult struct {
	Source string `json:"source"`
	// Occupied says the destination held files before.
	Occupied      bool  `json:"occupied"`
	TotalFiles    int64 `json:"total_files"`
	TotalBytes    int64 `json:"total_bytes"`
	FilesRestored int64 `json:"files_restored"`
	BytesRestored int64 `json:"bytes_restored"`
	FilesSkipped  int64 `json:"files_skipped"`
	// Updated are files that were there and differed, and Deleted those the
	// snapshot does not hold, which a restore that deletes removed.
	Updated int64 `json:"updated"`
	Deleted int64 `json:"deleted"`
	// Changes are, for a dry run, the first of the files it would restore,
	// overwrite or remove.
	Changes []restoreChange `json:"changes,omitempty"`
}

// restoreChange is a file a restore would write or remove.
type restoreChange struct {
	// Action is restored, updated or deleted.
	Action string `json:"action"`
	Item   string `json:"item"`
	Size   int64  `json:"size"`
}

// restoreResult is what the restore op did, part by part.
type restoreResult struct {
	Parts []restorePartResult `json:"parts"`
}

// checkRestore checks a restore's spec.
func checkRestore(spec restoreSpec) error {
	if err := checkSnapshotID(spec.Snapshot); err != nil {
		return err
	}
	if len(spec.Parts) == 0 {
		return errors.New("a restore restores at least one directory of the snapshot")
	}
	for _, part := range spec.Parts {
		if err := checkSnapshotPath(part.Source); err != nil {
			return err
		}
		if !path.IsAbs(part.Target) || path.Clean(part.Target) != part.Target || part.Target == "/" {
			return fmt.Errorf("a restore's directory is absolute and clean, not %q", part.Target)
		}
		for _, item := range part.Include {
			if err := checkSnapshotPath(item); err != nil || item == "/" {
				return fmt.Errorf("what a restore restores of %s is named from it, such as /config.json, not %q", part.Source, item)
			}
		}
	}
	return nil
}

// restorePlan is a part as restic restores it: a directory of the snapshot,
// and what of it.
type restorePlan struct {
	root    string
	include []string
}

// plan says what restic restores for a part: a directory restores what it
// names, a file the directory that holds it, only the file.
func (r restic) plan(ctx context.Context, snapshot string, part restorePartSpec) (restorePlan, error) {
	listed, err := r.list(ctx, snapshot, part.Source)
	if err != nil {
		return restorePlan{}, err
	}
	if listed.Type == "dir" {
		return restorePlan{root: part.Source, include: part.Include}, nil
	}
	if len(part.Include) > 0 {
		return restorePlan{}, fmt.Errorf("%s is a file, of which nothing can be chosen", part.Source)
	}
	return restorePlan{root: path.Dir(part.Source), include: []string{"/" + path.Base(part.Source)}}, nil
}

// occupied says whether a directory of the job holds files.
func occupied(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("the destination cannot be read: %w", err)
	}
	return len(entries) > 0, nil
}

// restore restores a snapshot's parts, one after another, or says what it
// would do. A destination that holds files is refused, before anything is
// restored, unless the spec allows overwriting.
func (r restic) restore(ctx context.Context, spec restoreSpec) (*restoreResult, error) {
	if err := checkRestore(spec); err != nil {
		return nil, err
	}
	plans := make([]restorePlan, len(spec.Parts))
	result := &restoreResult{Parts: make([]restorePartResult, len(spec.Parts))}
	for i, part := range spec.Parts {
		plan, err := r.plan(ctx, spec.Snapshot, part)
		if err != nil {
			return nil, err
		}
		plans[i] = plan
		held, err := occupied(part.Target)
		if err != nil {
			return nil, err
		}
		result.Parts[i] = restorePartResult{Source: part.Source, Occupied: held}
		if held && !spec.Overwrite && !spec.DryRun {
			return nil, fmt.Errorf("the destination of %s holds files already: confirm that the restore overwrites them", part.Source)
		}
	}
	for i, part := range spec.Parts {
		args := []string{"restore", spec.Snapshot + ":" + plans[i].root, "--target", part.Target, "--json", "-vv"}
		for _, item := range plans[i].include {
			args = append(args, "--include", item)
		}
		if spec.Delete {
			args = append(args, "--delete")
		}
		if spec.DryRun {
			args = append(args, "--dry-run")
		}
		reader := &restoreReader{part: &result.Parts[i], preview: spec.DryRun, progress: func(done float64) {
			if !spec.DryRun && r.mark != nil {
				percent := int((float64(i) + min(max(done, 0), 1)) * 100 / float64(len(spec.Parts)))
				r.mark(progressMark + strconv.Itoa(percent) + "%")
			}
		}}
		code, said, err := r.stream(ctx, reader, []string{"RESTIC_PROGRESS_FPS=" + restoreProgress}, args...)
		reader.Flush()
		if err != nil {
			return result, err
		} else if code != 0 {
			return result, fmt.Errorf("restic could not restore %s: %s", part.Source, said)
		}
		if !spec.DryRun {
			done := result.Parts[i]
			fmt.Fprintf(r.log, "Restored %s: %d files (%s), %d already as they were, %d removed\n",
				part.Source, done.FilesRestored, sizeText(done.BytesRestored), done.FilesSkipped, done.Deleted)
		}
	}
	return result, nil
}

// restoreReader reads what restic restore --json -vv prints, line by line:
// each file it restores, keeps or removes, how far it got, and its summary.
type restoreReader struct {
	part     *restorePartResult
	preview  bool
	progress func(done float64)
	partial  []byte
}

func (r *restoreReader) Write(data []byte) (int, error) {
	r.partial = append(r.partial, data...)
	for {
		end := strings.IndexByte(string(r.partial), '\n')
		if end < 0 {
			return len(data), nil
		}
		r.line(r.partial[:end])
		r.partial = r.partial[end+1:]
	}
}

// Flush reads an unfinished last line.
func (r *restoreReader) Flush() {
	if len(r.partial) > 0 {
		r.line(r.partial)
		r.partial = nil
	}
}

func (r *restoreReader) line(raw []byte) {
	var message struct {
		MessageType   string  `json:"message_type"`
		Action        string  `json:"action"`
		Item          string  `json:"item"`
		Size          int64   `json:"size"`
		PercentDone   float64 `json:"percent_done"`
		TotalFiles    int64   `json:"total_files"`
		TotalBytes    int64   `json:"total_bytes"`
		FilesRestored int64   `json:"files_restored"`
		BytesRestored int64   `json:"bytes_restored"`
		FilesSkipped  int64   `json:"files_skipped"`
	}
	if json.Unmarshal(raw, &message) != nil {
		return
	}
	switch message.MessageType {
	case "verbose_status":
		switch message.Action {
		case "updated":
			r.part.Updated++
		case "deleted":
			r.part.Deleted++
		case "restored":
		default:
			return
		}
		if r.preview && len(r.part.Changes) < maxPreview {
			r.part.Changes = append(r.part.Changes, restoreChange{Action: message.Action, Item: message.Item, Size: message.Size})
		}
	case "status":
		if r.progress != nil {
			r.progress(message.PercentDone)
		}
	case "summary":
		r.part.TotalFiles, r.part.TotalBytes = message.TotalFiles, message.TotalBytes
		r.part.FilesRestored, r.part.BytesRestored = message.FilesRestored, message.BytesRestored
		r.part.FilesSkipped = message.FilesSkipped
	}
}

// dumpResult is what the dump op wrote.
type dumpResult struct {
	File string `json:"file"`
	Size int64  `json:"size_bytes"`
	// Archive says the file is a tar archive of a directory.
	Archive bool `json:"archive"`
}

// dump writes a file of a snapshot, or a directory as a tar archive, to out,
// up to limit bytes.
func (r restic) dump(ctx context.Context, snapshot, source, out string, limit int64) (dumpResult, error) {
	result := dumpResult{File: out}
	listed, err := r.list(ctx, snapshot, source)
	if err != nil {
		return result, err
	}
	args := []string{"--no-lock", "dump"}
	if listed.Type == "dir" {
		result.Archive = true
		args = append(args, "--archive", "tar", snapshot+":"+source, "/")
	} else {
		args = append(args, snapshot+":"+path.Dir(source), "/"+path.Base(source))
	}
	file, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return result, fmt.Errorf("the download cannot be written: %w", err)
	}
	defer file.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	capped := &cappedWriter{w: file, limit: limit, stop: cancel}
	code, said, err := r.stream(ctx, capped, nil, args...)
	switch {
	case capped.over:
		_ = os.Remove(out)
		return result, fmt.Errorf("%s is larger than %s: restore it to a directory of a server instead", source, sizeText(limit))
	case err != nil:
		return result, err
	case code != 0:
		return result, snapshotError(code, said)
	}
	if err := file.Close(); err != nil {
		return result, fmt.Errorf("the download cannot be written: %w", err)
	}
	result.Size = capped.written
	return result, nil
}

// cappedWriter writes up to limit bytes, and stops what writes to it once
// there would be more.
type cappedWriter struct {
	w       io.Writer
	limit   int64
	written int64
	over    bool
	stop    func()
}

func (c *cappedWriter) Write(data []byte) (int, error) {
	if c.over || c.written+int64(len(data)) > c.limit {
		if !c.over {
			c.over = true
			c.stop()
		}
		return len(data), nil
	}
	n, err := c.w.Write(data)
	c.written += int64(n)
	return n, err
}

// cutLine is the start of what a program printed, on one line, for an error.
func cutLine(out []byte) string {
	text := strings.Join(strings.Fields(readable(string(out))), " ")
	if len(text) > 300 {
		text = text[:300] + "…"
	}
	return text
}
