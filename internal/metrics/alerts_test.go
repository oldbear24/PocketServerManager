package metrics

import (
	"maps"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/oldbear24/PocketServerManager/gen/go/pocketcloud/agent/v1"
)

// writeAt writes one batch as the gateway does, with the store's clock at
// the samples' time, so that none is stamped anew.
func writeAt(t *testing.T, store *Store, host string, at time.Time, samples ...*agentv1.MetricSample) {
	t.Helper()
	store.Now = func() time.Time { return at }
	if err := store.Write(host, samples); err != nil {
		t.Fatal(err)
	}
}

func cpuSample(at time.Time, cpu float64) *agentv1.MetricSample {
	return &agentv1.MetricSample{Ts: timestamppb.New(at), CpuPercent: cpu}
}

func mountSample(at time.Time, mounts ...*agentv1.DiskUsage) *agentv1.MetricSample {
	return &agentv1.MetricSample{Ts: timestamppb.New(at), CpuPercent: 1, Mounts: mounts}
}

func usage(mount string, used, total uint64) *agentv1.DiskUsage {
	return &agentv1.DiskUsage{Mount: mount, Device: "/dev/" + mount[1:] + "1", FsType: "ext4", UsedBytes: used, TotalBytes: total}
}

func TestHostCPUMinutesMeansEachMinuteOfTheWindow(t *testing.T) {
	store, _ := open(t)

	// 12:00 has six samples, 12:01 three, 12:02 none, 12:03 one at its start
	for i := range 6 {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		writeAt(t, store, "h1", at, cpuSample(at, float64(90+i)), containerSample(at, "c1", 300, 1))
	}
	for i := range 3 {
		at := start.Add(time.Minute + time.Duration(i)*10*time.Second)
		writeAt(t, store, "h1", at, cpuSample(at, 50))
	}
	writeAt(t, store, "h1", start.Add(3*time.Minute), cpuSample(start.Add(3*time.Minute), 70.5))
	// another host's samples are not this one's
	writeAt(t, store, "h2", start, cpuSample(start, 1))

	minutes, err := store.HostCPUMinutes("h1", start, start.Add(4*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	want := []MinuteMean{
		{Minute: start, Mean: 92.5, N: 6},
		{Minute: start.Add(time.Minute), Mean: 50, N: 3},
		{Minute: start.Add(3 * time.Minute), Mean: 70.5, N: 1},
	}
	if len(minutes) != len(want) {
		t.Fatalf("minutes: %+v", minutes)
	}
	for i := range want {
		if !minutes[i].Minute.Equal(want[i].Minute) || minutes[i].Mean != want[i].Mean || minutes[i].N != want[i].N {
			t.Errorf("minute %d: %+v, want %+v", i, minutes[i], want[i])
		}
	}

	// to is not part of the window, from is
	minutes, err = store.HostCPUMinutes("h1", start.Add(time.Minute), start.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(minutes) != 1 || !minutes[0].Minute.Equal(start.Add(time.Minute)) {
		t.Errorf("12:01 to 12:03: %+v", minutes)
	}

	// a host without samples has no minutes
	minutes, err = store.HostCPUMinutes("nobody", start, start.Add(time.Hour))
	if err != nil || len(minutes) != 0 {
		t.Errorf("an unknown host: %+v, %v", minutes, err)
	}
}

func TestHostCPUMinutesDoNotReadTheStoresClock(t *testing.T) {
	store, _ := open(t)
	for i := range 6 {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		writeAt(t, store, "h1", at, cpuSample(at, 95))
	}

	// the gateway's clock has moved on a day: the window is the caller's
	store.Now = func() time.Time { return start.Add(24 * time.Hour) }
	minutes, err := store.HostCPUMinutes("h1", start, start.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(minutes) != 1 || minutes[0].N != 6 {
		t.Errorf("minutes: %+v", minutes)
	}
}

func TestMountStatsSayTheLowestHighestAndNewestUsage(t *testing.T) {
	store, _ := open(t)

	for i, used := range []uint64{90, 96, 93} {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		writeAt(t, store, "h1", at, mountSample(at, usage("/srv", used, 100), usage("/", 10, 40)))
	}
	// a mount of unknown size says nothing
	writeAt(t, store, "h1", start, mountSample(start, usage("/empty", 0, 0)))
	// and another host's are not this one's
	writeAt(t, store, "h2", start, mountSample(start, usage("/srv", 99, 100)))

	stats, err := store.MountStats("h1", start, start.Add(20*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 2 {
		t.Fatalf("stats: %+v", stats)
	}
	root, srv := stats[0], stats[1]
	if root.Mount != "/" || root.N != 3 || root.MinPct != 25 || root.MaxPct != 25 || root.LastPct != 25 {
		t.Errorf("/: %+v", root)
	}
	if srv.Mount != "/srv" || srv.Device != "/dev/srv1" || srv.N != 3 || srv.MinPct != 90 || srv.MaxPct != 96 || srv.LastPct != 93 ||
		!srv.LastAt.Equal(start.Add(20*time.Second)) {
		t.Errorf("/srv: %+v", srv)
	}

	// both ends are in the window
	stats, err = store.MountStats("h1", start.Add(10*time.Second), start.Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 2 || stats[1].N != 1 || stats[1].MinPct != 96 {
		t.Errorf("one sample: %+v", stats)
	}

	// a window after the samples has none
	stats, err = store.MountStats("h1", start.Add(time.Minute), start.Add(time.Hour))
	if err != nil || len(stats) != 0 {
		t.Errorf("later: %+v, %v", stats, err)
	}
}

func TestTopContainerIsTheOneWithTheHighestMeanCPU(t *testing.T) {
	store, _ := open(t)

	for i := range 3 {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		writeAt(t, store, "h1", at,
			cpuSample(at, 95),
			// a burst is not the most over the window
			containerSample(at, "burst", []float64{390, 0, 0}[i], 1),
			containerSample(at, "steady", 150, 1),
			containerSample(at, "idle", 0, 1))
	}
	writeAt(t, store, "h2", start, containerSample(start, "elsewhere", 800, 1))

	top, err := store.TopContainer("h1", start, start.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if top != "steady" {
		t.Errorf("top: %q", top)
	}

	// within the burst alone, the burst
	top, err = store.TopContainer("h1", start, start)
	if err != nil || top != "burst" {
		t.Errorf("at the burst: %q, %v", top, err)
	}

	// after it, the steady one again: the idle one never counts
	top, err = store.TopContainer("h1", start.Add(20*time.Second), start.Add(20*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if top != "steady" {
		t.Errorf("at the end: %q", top)
	}

	// containers that use nothing have no top
	writeAt(t, store, "h3", start, containerSample(start, "idle", 0, 1))
	if top, err := store.TopContainer("h3", start, start.Add(time.Minute)); err != nil || top != "" {
		t.Errorf("only idle containers: %q, %v", top, err)
	}
	if top, err := store.TopContainer("nobody", start, start.Add(time.Minute)); err != nil || top != "" {
		t.Errorf("an unknown host: %q, %v", top, err)
	}
}

func TestTheRestartLedgerAddsUpByContainerName(t *testing.T) {
	store, _ := open(t)

	notes := []struct {
		host, name string
		delta      int
		at         time.Time
	}{
		{"h1", "web", 1, start},
		// two notes in the same second add up
		{"h1", "web", 1, start.Add(30 * time.Second)},
		{"h1", "web", 2, start.Add(30 * time.Second)},
		{"h1", "db", 1, start.Add(5 * time.Minute)},
		{"h2", "web", 7, start},
		// nothing for no rise
		{"h1", "worker", 0, start},
		{"h1", "worker", -2, start},
	}
	for _, note := range notes {
		if err := store.NoteRestarts(note.host, note.name, note.delta, note.at); err != nil {
			t.Fatal(err)
		}
	}

	restarts, err := store.RestartsSince("h1", start, start.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"web": 4, "db": 1}; !maps.Equal(restarts, want) {
		t.Errorf("restarts: %v, want %v", restarts, want)
	}

	// both ends are in the window
	restarts, err = store.RestartsSince("h1", start.Add(30*time.Second), start.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"web": 3, "db": 1}; !maps.Equal(restarts, want) {
		t.Errorf("from 12:00:30 to 12:05: %v, want %v", restarts, want)
	}
	restarts, err = store.RestartsSince("h1", start.Add(31*time.Second), start.Add(5*time.Minute-time.Second))
	if err != nil || len(restarts) != 0 {
		t.Errorf("between the notes: %v, %v", restarts, err)
	}

	var rows int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM restarts`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 4 {
		t.Errorf("%d rows in the ledger, want 4", rows)
	}
}
