package panel

import (
	"fmt"
	"strings"
	"testing"
)

// TestWhatIsChosenIsRestoredUnderWhatHoldsIt (#30): what is chosen of a
// snapshot is restored under the path of the snapshot that holds it, the
// deepest, as an include of it; a path chosen whole is restored whole;
// nothing chosen is every path.
func TestWhatIsChosenIsRestoredUnderWhatHoldsIt(t *testing.T) {
	paths := []string{"/volumes/db", "/volumes/uploads", "/srv/app"}
	for _, test := range []struct {
		sources []string
		want    string
	}{
		{nil, "/volumes/db[] /volumes/uploads[] /srv/app[]"},
		{[]string{"/volumes/db"}, "/volumes/db[]"},
		{[]string{"/volumes/uploads/2026/a.jpg", "/volumes/uploads/2025"}, "/volumes/uploads[/2026/a.jpg /2025]"},
		{[]string{"/volumes/uploads/2026", "/volumes/uploads"}, "/volumes/uploads[]"},
		{[]string{"/srv/app/config.json", "/volumes/db/pg_wal"}, "/srv/app[/config.json] /volumes/db[/pg_wal]"},
		{[]string{"/srv/app/x", "/srv/app/x"}, "/srv/app[/x]"},
	} {
		roots, problem := restoreRoots(paths, test.sources)
		got := []string{}
		for _, root := range roots {
			got = append(got, fmt.Sprintf("%s%v", root.path, root.include))
		}
		if problem != "" || strings.Join(got, " ") != test.want {
			t.Errorf("%v: %v %q, want %s", test.sources, got, problem, test.want)
		}
	}
	// a snapshot of / holds everything, and nests the rest
	if roots, _ := restoreRoots([]string{"/", "/srv"}, []string{"/srv/a", "/etc/b"}); len(roots) != 2 ||
		roots[0].path != "/srv" || roots[0].include[0] != "/a" || roots[1].path != "/" || roots[1].include[0] != "/etc/b" {
		t.Errorf("a snapshot of /: %+v", roots)
	}
	if _, problem := restoreRoots(paths, []string{"/srv/application"}); problem != "/srv/application is not in what the snapshot backed up." {
		t.Errorf("a path outside: %q", problem)
	}
	if _, problem := restoreRoots(nil, nil); problem == "" {
		t.Error("a snapshot of nothing")
	}
}

// TestADirectoryToRestoreIntoIsCheckedAsTheAgentDoes (#30).
func TestADirectoryToRestoreIntoIsCheckedAsTheAgentDoes(t *testing.T) {
	for dir, want := range map[string]string{
		"/srv/restore":           "",
		"":                       "Choose the directory to restore into",
		"srv":                    "A directory to restore into is absolute and clean",
		"/srv/":                  "A directory to restore into is absolute and clean",
		"/":                      "Nothing is restored into the whole of /",
		"/proc/self":             "Nothing is restored under /proc",
		"/var/lib/docker":        "Nothing is restored under /var/lib/docker",
		"/var/lib/dockerish/x":   "",
		"/run/pocketcloud/stuff": "Nothing is restored under /run",
	} {
		if got := checkRestoreDir(dir); (want == "") != (got == "") || !strings.HasPrefix(got, want) {
			t.Errorf("%q: %q, want %q", dir, got, want)
		}
	}
}
