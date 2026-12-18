package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oldbear24/PocketServerManager/internal/backup"
)

// The backup tool runs restic for a backup command (#28): it runs as
// `pocketcloud-agent backup-tool <op>` in a job container of the agent's own
// image, which holds restic, and finds the repository in its environment:
// RESTIC_REPOSITORY, RESTIC_PASSWORD and the storage's credentials, which the
// panel added to the command when it delivered it. It writes what restic says
// to stderr, with those secrets taken out, and last its result as one line of
// JSON to stdout.
//
//	init   open the repository, or create it where there is none, and say
//	       its id. --usage: say how much it holds too, which reads every
//	       snapshot and takes a while on a large repository. --local DIR:
//	       the repository is the directory DIR, whose room left it says; a
//	       directory that holds other files and no repository is refused.
//	       --expect ID: the repository is the one with this id, which is only
//	       opened; a missing or another one is an error.
//	backup back up the directories of --path, or a database dump (#29): with
//	       --stdin-name FILE, the dump comes in on the tool's standard input
//	       as the relay's frames, and the tool serves them to restic's
//	       relay on the unix socket --relay SOCKET. The snapshot takes
//	       --host NAME and every --tag; with any --keep-last, --keep-hourly,
//	       --keep-daily, --keep-weekly, --keep-monthly or --keep-yearly N,
//	       the snapshots that have every one of those tags are then
//	       thinned out to that policy, and the repository pruned. Its
//	       result says what the snapshot holds, and how many snapshots
//	       went; a snapshot saved without files restic could not read is
//	       said too, with the error. A backup or a retention that finds
//	       the repository locked runs restic unlock, which removes the
//	       locks no restic holds any more, and tries once more; a
//	       retention still locked out waits for the next run.
//	relay  what restic runs for a dump: it reads the frames from the backup
//	       tool's --socket SOCKET and writes the dump to its standard
//	       output, and ends with the dump's exit code.
//	snapshots
//	       list the snapshots, the newest first; with --tag, those that have
//	       every tag of one --tag (#30).
//	ls     say what --source PATH of --snapshot ID is and, for a directory,
//	       what it holds.
//	restore
//	       restore what --spec JSON says (see restoreSpec): directories or
//	       files of a snapshot, each into a directory the job mounts. A
//	       destination that holds files is refused unless the spec allows
//	       overwriting; a dry run only says what would change.
//	dump   write --source PATH of --snapshot ID to the file --out, a
//	       directory as a tar archive, up to --limit bytes.
//
// Every op takes restic's options as -o key=value, and --cache DIR for
// restic's cache; without it restic keeps none.

// The environment of the backup tool's job: restic's own variables.
const (
	envResticRepository = "RESTIC_REPOSITORY"
	envResticPassword   = "RESTIC_PASSWORD"
)

// restic's exit codes, since 0.17
const (
	// resticPartial is a backup that saved its snapshot without some files
	// it could not read.
	resticPartial      = 3
	resticNoRepository = 10
	// resticLocked is restic that could not lock the repository, as
	// another restic held a lock that kept it out
	resticLocked        = 11
	resticWrongPassword = 12
)

// retryLock is how long a backup waits for a lock another restic holds, such
// as a prune of the same repository from another server.
const retryLock = "30m"

// forgetRetryLock is how long the retention waits for the repository's
// exclusive lock, which any backup to it from another server keeps out: the
// retention then waits for the next run, rather than hold the run's slot.
const forgetRetryLock = "5m"

// resticStopWait is how long a restic that was told to stop has to end
// before it is killed.
var resticStopWait = 30 * time.Second

// keepOptions are restic's --keep-* options that a job's retention sets.
var keepOptions = []string{"keep-last", "keep-hourly", "keep-daily", "keep-weekly", "keep-monthly", "keep-yearly"}

// backupInitResult is what the init op found.
type backupInitResult struct {
	// Created says the repository is new.
	Created bool   `json:"created"`
	ID      string `json:"id"`
	// Used is what the repository's data takes, compressed: measured when
	// asked, and nothing in a new one.
	Used *int64 `json:"used_bytes,omitempty"`
	// Free is the room left on a local target's file system.
	Free *int64 `json:"free_bytes,omitempty"`
}

// BackupToolEnv is what the backup tool takes of its job's environment: restic's
// variables and the storage's credentials.
func BackupToolEnv(environ []string) map[string]string {
	env := map[string]string{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if ok && (strings.HasPrefix(name, "RESTIC_") || strings.HasPrefix(name, "AWS_")) {
			env[name] = value
		}
	}
	return env
}

// list is a repeated flag.
type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(value string) error {
	*l = append(*l, value)
	return nil
}

// ToolExit ends a tool with an exit code of its own, once it has said why.
type ToolExit struct{ Code int }

func (e *ToolExit) Error() string { return "exit code " + strconv.Itoa(e.Code) }

// options is a repeated -o key=value flag.
type options []string

func (o *options) String() string { return strings.Join(*o, ",") }

func (o *options) Set(value string) error {
	if key, _, ok := strings.Cut(value, "="); !ok || key == "" {
		return fmt.Errorf("an option is key=value, not %q", value)
	}
	*o = append(*o, value)
	return nil
}

// BackupTool runs one op of the backup tool. env holds restic's variables, on
// top of the process's own environment; stdin is the job's standard input,
// which brings a dump.
func BackupTool(ctx context.Context, args []string, env map[string]string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("name an op: init, backup, relay, snapshots, ls, restore or dump")
	}
	op := args[0]
	flags := flag.NewFlagSet("backup-tool "+op, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts options
	flags.Var(&opts, "o", "a restic option, key=value")
	local := flags.String("local", "", "the directory of a local repository")
	expect := flags.String("expect", "", "the id of the repository, which must exist")
	usage := flags.Bool("usage", false, "say how much the repository holds")
	cache := flags.String("cache", "", "restic's cache directory")
	host := flags.String("host", "", "the snapshot's host")
	var tags, paths list
	flags.Var(&tags, "tag", "a tag of the snapshot")
	flags.Var(&paths, "path", "a directory to back up")
	stdinName := flags.String("stdin-name", "", "the file name of the dump that comes in on standard input")
	relay := flags.String("relay", "", "the socket the dump's relay reads from")
	socket := flags.String("socket", "", "the backup tool's socket, for the relay")
	snapshot := flags.String("snapshot", "", "the snapshot to list, restore or dump")
	source := flags.String("source", "", "the path of the snapshot to list or dump")
	spec := flags.String("spec", "", "what a restore restores, as JSON")
	out := flags.String("out", "", "the file a dump writes")
	limit := flags.Int64("limit", 0, "how many bytes a dump may write")
	keep := make([]*int, len(keepOptions))
	for i, name := range keepOptions {
		keep[i] = flags.Int(name, 0, "restic's --"+name)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if op == "relay" {
		// restic runs it, with the job's environment, which it needs none of
		if *socket == "" {
			return errors.New("the relay needs the backup tool's --socket")
		}
		if code := backup.RelaySocket(*socket, stdout, stderr); code != 0 {
			return &ToolExit{Code: code}
		}
		return nil
	}
	if env[envResticRepository] == "" || env[envResticPassword] == "" {
		return errors.New("the job has no repository or no password: the panel adds them when it delivers the command")
	}
	secrets := backup.Secrets(env[envResticPassword], withoutRestic(env), "")
	log := &redactingWriter{w: stderr, secrets: secrets}
	defer log.Flush()
	r := restic{env: env, options: opts, log: log, secrets: secrets, cache: *cache, mark: log.WriteLine}

	switch op {
	case "init":
		result, err := r.init(ctx, *local, *expect, *usage)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	case "snapshots":
		result, err := r.snapshots(ctx, tags)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	case "ls":
		result, err := r.list(ctx, *snapshot, *source)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	case "restore":
		var restore restoreSpec
		if err := json.Unmarshal([]byte(*spec), &restore); err != nil {
			return fmt.Errorf("what to restore cannot be read: %w", err)
		}
		result, err := r.restore(ctx, restore)
		// what was restored before a part failed is said too
		if result != nil {
			if encodeErr := json.NewEncoder(stdout).Encode(result); encodeErr != nil && err == nil {
				err = encodeErr
			}
		}
		return err
	case "dump":
		if *out == "" || *limit <= 0 {
			return errors.New("a dump needs the file it writes, --out, and its limit, --limit")
		}
		result, err := r.dump(ctx, *snapshot, *source, *out, *limit)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(result)
	case "backup":
		run, err := backupRunOf(*host, tags, paths, *stdinName, *relay, keep)
		if err != nil {
			return err
		}
		if stdin == nil {
			stdin = strings.NewReader("")
		}
		result, err := r.backup(ctx, run, stdin)
		// a snapshot that was saved is said, even one that lacks files
		if result != nil {
			if encodeErr := json.NewEncoder(stdout).Encode(result); encodeErr != nil && err == nil {
				err = encodeErr
			}
		}
		return err
	}
	return fmt.Errorf("unknown op %q: use init, backup, relay, snapshots, ls, restore or dump", op)
}

// withoutRestic is the storage's credentials: env without restic's own
// repository and password.
func withoutRestic(env map[string]string) map[string]string {
	rest := map[string]string{}
	for name, value := range env {
		if name != envResticRepository && name != envResticPassword {
			rest[name] = value
		}
	}
	return rest
}

// relayReady is the line the backup tool writes to its error output once
// restic has run the dump's relay, and only then: the agent starts the dump
// when it reads it, so that a database is not dumped, holding its locks,
// while restic waits for the repository, nor for a restic that failed.
const relayReady = "--- pocketcloud: restic reads the dump ---"

// restic runs restic for one repository.
type restic struct {
	env     map[string]string
	options []string
	log     io.Writer
	secrets []string
	// cache is restic's cache directory, if it keeps one
	cache string
	// mark writes a line of the tool's own, such as relayReady, as it is
	mark func(line string)
}

// run runs restic and returns what it printed to stdout and its exit code. An
// error is one restic did not get to: a code of its own is not one.
func (r restic) run(ctx context.Context, args ...string) ([]byte, int, string, error) {
	var stdout bytes.Buffer
	code, said, err := r.stream(ctx, &stdout, nil, args...)
	if err != nil {
		return nil, code, said, err
	}
	return stdout.Bytes(), code, said, nil
}

// stream runs restic like run, with what it prints to stdout going to
// stdout as it comes, and env on top of the job's.
func (r restic) stream(ctx context.Context, stdout io.Writer, env []string, args ...string) (int, string, error) {
	full := []string{"--no-cache"}
	if r.cache != "" {
		// what restic has not used for 30 days goes, as a removed target's
		full = []string{"--cache-dir", r.cache, "--cleanup-cache"}
	}
	for _, option := range r.options {
		full = append(full, "-o", option)
	}
	full = append(full, args...)
	command := exec.CommandContext(ctx, "restic", full...) //nolint:gosec // restic with the job's repository
	// a restic that is stopped removes its locks, which one killed leaves
	// for every other to wait on; one that does not end is killed
	command.Cancel = func() error { return command.Process.Signal(gracefulStop) }
	command.WaitDelay = resticStopWait
	command.Env = os.Environ()
	names := make([]string, 0, len(r.env))
	for name := range r.env {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		command.Env = append(command.Env, name+"="+r.env[name])
	}
	command.Env = append(command.Env, env...)
	var stderr bytes.Buffer
	log := &readableWriter{w: r.log}
	command.Stdout = stdout
	command.Stderr = io.MultiWriter(&stderr, log)
	err := command.Run()
	log.Flush()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		said := r.said(stderr.Bytes())
		if line := lockLine(stderr.Bytes()); exit.ExitCode() == resticLocked && line != "" {
			// which restic holds the lock, and where
			said = backup.Redact(line, r.secrets...)
		}
		return exit.ExitCode(), said, nil
	}
	if err != nil {
		return -1, "", err
	}
	return 0, "", nil
}

// lockLine is the line of restic's error output that says who holds the lock
// that kept it out, such as "unable to create lock in backend: repository
// is already locked by PID 1 on nas by root (UID 0, GID 0)".
func lockLine(stderr []byte) string {
	for line := range strings.SplitSeq(string(stderr), "\n") {
		if line = strings.TrimSpace(readable(line)); strings.Contains(line, "is already locked") {
			return line
		}
	}
	return ""
}

// unlock removes the locks that no restic holds any more: those of a
// process that is gone, and those nobody refreshed for 30 minutes, as a
// restic that was killed left; a live restic refreshes its own every 5
// minutes, which stays.
func (r restic) unlock(ctx context.Context) {
	fmt.Fprintln(r.log, "The repository is locked: removing the locks no restic holds any more, and trying once more")
	out, code, said, err := r.run(ctx, "unlock")
	switch {
	case err != nil:
		fmt.Fprintln(r.log, "restic unlock failed:", err)
	case code != 0:
		fmt.Fprintln(r.log, "restic unlock failed:", said)
	default:
		if text := strings.TrimSpace(backup.Redact(string(out), r.secrets...)); text != "" {
			fmt.Fprintln(r.log, text)
		}
	}
}

// sshSaid prefixes what restic passes on of the ssh it runs for SFTP.
const sshSaid = "subprocess ssh: "

// said is what restic's error output comes down to, on one line: from its
// first "Fatal:" on, or its last lines, without the secrets. ssh's last words
// come first, as restic's own error after them only says the connection
// closed: they say why, such as a host key that changed or a key refused.
func (r restic) said(stderr []byte) string {
	var lines []string
	scanner := bufio.NewScanner(bytes.NewReader(stderr))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		if line := strings.TrimSpace(readable(scanner.Text())); line != "" {
			lines = append(lines, line)
		}
	}
	var ssh []string
	for i, line := range lines {
		if strings.HasPrefix(line, "Fatal:") {
			for _, before := range lines[:i] {
				if text, ok := strings.CutPrefix(before, sshSaid); ok && !strings.Contains(text, "@@@") {
					ssh = append(ssh, strings.TrimSpace(text))
				}
			}
			lines = lines[i:]
			break
		}
	}
	if len(lines) > 4 {
		lines = lines[len(lines)-4:]
	}
	if len(ssh) > 2 {
		ssh = ssh[len(ssh)-2:]
	}
	if len(ssh) > 0 {
		lines = append([]string{"SSH: " + strings.Join(ssh, " ")}, lines...)
	}
	text := backup.Redact(strings.Join(lines, " "), r.secrets...)
	if len(text) > 1000 {
		text = text[:1000] + "…"
	}
	if text == "" {
		text = "restic failed without saying why"
	}
	return text
}

func (r restic) init(ctx context.Context, local, expect string, usage bool) (backupInitResult, error) {
	var result backupInitResult
	out, code, said, err := r.run(ctx, "--no-lock", "cat", "config")
	if err != nil {
		return result, err
	}
	// a bucket that is not there yet holds no repository either: init
	// creates it, or says the key may not
	if code == 1 && strings.Contains(said, "bucket does not exist") {
		code = resticNoRepository
	}
	switch code {
	case 0:
	case resticNoRepository:
		if expect != "" {
			return result, repositoryError(resticNoRepository, said)
		}
		if local != "" {
			entries, err := os.ReadDir(local)
			if err != nil {
				return result, fmt.Errorf("the directory cannot be read: %w", err)
			}
			if len(entries) > 0 {
				return result, errors.New("the directory holds other files and no restic repository: choose an empty directory, or one with a repository")
			}
		}
		fmt.Fprintln(r.log, "There is no repository yet: creating it")
		created, code, said, err := r.run(ctx, "init", "--json")
		if err != nil {
			return result, err
		} else if code != 0 {
			return result, errors.New(said)
		}
		// its id comes with it: nothing that could fail is asked once the
		// repository exists, as the panel would forget a password that one
		// had already taken
		var initialized struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(lastLine(created), &initialized); err != nil || initialized.ID == "" {
			return result, fmt.Errorf("restic created the repository and said: %s", strings.TrimSpace(string(created)))
		}
		out = []byte(`{"id":"` + initialized.ID + `"}`)
		result.Created = true
		nothing := int64(0)
		result.Used = &nothing
		if local != "" {
			// only for the owner, as restic keeps its files
			if err := os.Chmod(local, 0o700); err != nil { //nolint:gosec // a directory
				fmt.Fprintln(r.log, "The directory's permissions stay as they are:", err)
			}
		}
	default:
		return result, repositoryError(code, said)
	}

	var config struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &config); err != nil || config.ID == "" {
		return result, fmt.Errorf("restic's config cannot be read: %s", strings.TrimSpace(backup.Redact(string(out), r.secrets...)))
	}
	result.ID = config.ID
	if expect != "" && config.ID != expect {
		return result, fmt.Errorf("this is another repository (%.8s), not the target's (%.8s)", config.ID, expect)
	}

	if usage && !result.Created {
		// the repository opened: statistics that fail, as while a prune
		// runs, leave what it holds unsaid, not the check failed
		out, code, said, err = r.run(ctx, "--no-lock", "stats", "--mode", "raw-data", "--json")
		var stats struct {
			TotalSize *int64 `json:"total_size"`
		}
		switch {
		case err != nil:
			return result, err
		case code != 0:
			fmt.Fprintln(r.log, "How much the repository holds stays unsaid:", said)
		case json.Unmarshal(lastLine(out), &stats) != nil || stats.TotalSize == nil:
			fmt.Fprintln(r.log, "restic's statistics cannot be read:", strings.TrimSpace(string(out)))
		default:
			result.Used = stats.TotalSize
		}
	}

	if local != "" {
		if _, _, available, err := diskUsage(local); err == nil {
			free := int64(min(available, uint64(1)<<62)) //nolint:gosec // capped
			result.Free = &free
		}
	}
	return result, nil
}

// redactingWriter takes secrets out of what it passes on, line by line, so
// that none is split between two writes.
type redactingWriter struct {
	w       io.Writer
	secrets []string
	mu      sync.Mutex
	partial []byte
}

func (r *redactingWriter) Write(data []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.partial = append(r.partial, data...)
	for {
		end := bytes.IndexByte(r.partial, '\n')
		if end < 0 {
			break
		}
		line := backup.Redact(string(r.partial[:end+1]), r.secrets...)
		r.partial = r.partial[end+1:]
		if _, err := io.WriteString(r.w, line); err != nil {
			return len(data), err
		}
	}
	return len(data), nil
}

// WriteLine passes on a line as it is, between the lines it redacts: one of
// the tool's own, which no secret is in.
func (r *redactingWriter) WriteLine(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = io.WriteString(r.w, line+"\n")
}

// Flush passes on what is left of an unfinished line.
func (r *redactingWriter) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.partial) > 0 {
		_, _ = io.WriteString(r.w, backup.Redact(string(r.partial), r.secrets...))
		r.partial = nil
	}
}
