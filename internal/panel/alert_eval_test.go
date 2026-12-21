package panel

import (
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/oldbear24/PocketServerManager/gen/go/pocketcloud/agent/v1"
	"github.com/oldbear24/PocketServerManager/internal/alertrules"
	"github.com/oldbear24/PocketServerManager/internal/schema"
)

// evalStart is a whole minute the alert pass's tests count from.
var evalStart = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// newEvalPanel is a test panel whose alert passes the test makes: the
// panel's own cron would make them at the real time, over the test's
// history. Its start opened its metrics.db, in the test's own data
// directory, which no agent writes to.
func newEvalPanel(t *testing.T) (*Panel, *tests.TestApp) {
	t.Helper()
	p, app, _ := newTestPanel(t)
	app.Cron().Stop()
	if p.Metrics == nil {
		t.Fatal("the test panel has no metrics.db")
	}
	return p, app
}

// evalSetStatus changes a server's status.
func evalSetStatus(t *testing.T, app core.App, host *core.Record, status string) {
	t.Helper()
	host.Set("status", status)
	if err := app.Save(host); err != nil {
		t.Fatal(err)
	}
}

// evalWrite writes a batch of a server as the gateway does, with the
// store's clock at its time, so that no sample is stamped anew.
func evalWrite(t *testing.T, p *Panel, host string, at time.Time, samples ...*agentv1.MetricSample) {
	t.Helper()
	p.Metrics.Now = func() time.Time { return at }
	if err := p.Metrics.Write(host, samples); err != nil {
		t.Fatal(err)
	}
}

// evalCPU writes perMinute host samples of cpu, 10 seconds apart, in
// each of count minutes from first on, and a sample of each container with
// its CPU.
func evalCPU(t *testing.T, p *Panel, host string, first time.Time, count, perMinute int, cpu float64, containers map[string]float64) {
	t.Helper()
	for minute := range count {
		for i := range perMinute {
			at := first.Add(time.Duration(minute)*time.Minute + time.Duration(i)*10*time.Second)
			samples := []*agentv1.MetricSample{{Ts: timestamppb.New(at), CpuPercent: cpu}}
			for id, containerCPU := range containers {
				samples = append(samples, &agentv1.MetricSample{Ts: timestamppb.New(at), ContainerId: id, CpuPercent: containerCPU})
			}
			evalWrite(t, p, host, at, samples...)
		}
	}
}

// evalDisk writes count host samples with mounts, 10 seconds apart, up
// to at, with a CPU of cpu.
func evalDisk(t *testing.T, p *Panel, host string, at time.Time, count int, cpu float64, mounts ...*agentv1.DiskUsage) {
	t.Helper()
	for i := count - 1; i >= 0; i-- {
		when := at.Add(-time.Duration(i) * 10 * time.Second)
		evalWrite(t, p, host, when, &agentv1.MetricSample{Ts: timestamppb.New(when), CpuPercent: cpu, Mounts: mounts})
	}
}

func evalMount(mount string, percent uint64) *agentv1.DiskUsage {
	return &agentv1.DiskUsage{Mount: mount, Device: "/dev/sdb1", FsType: "ext4", UsedBytes: percent << 30, TotalBytes: 100 << 30}
}

// evalAlert is the alert of a rule and target that is not resolved, or nil.
func evalAlert(t *testing.T, app core.App, rule, target string) *core.Record {
	t.Helper()
	records, err := app.FindRecordsByFilter(schema.Alerts, "rule={:rule} && target={:target} && status!='resolved'", "", 0, 0,
		dbx.Params{"rule": rule, "target": target})
	if err != nil {
		t.Fatal(err)
	}
	switch len(records) {
	case 0:
		return nil
	case 1:
		return records[0]
	}
	t.Fatalf("%d alerts of %s for %s are not resolved", len(records), rule, target)
	return nil
}

// evalAlertCount counts every alert of a rule, resolved or not.
func evalAlertCount(t *testing.T, app core.App, rule string) int {
	t.Helper()
	count, err := app.CountRecords(schema.Alerts, dbx.HashExp{"rule": rule})
	if err != nil {
		t.Fatal(err)
	}
	return int(count)
}

// evalSetRule changes fields of a kind's rule.
func evalSetRule(t *testing.T, app core.App, kind string, fields map[string]any) {
	t.Helper()
	record, err := app.FindFirstRecordByData(schema.AlertRules, "kind", kind)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range fields {
		record.Set(name, value)
	}
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
}

// evalData is an alert's data.
func evalData(t *testing.T, alert *core.Record) map[string]any {
	t.Helper()
	data := map[string]any{}
	if err := alert.UnmarshalJSONField("data", &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestHighCPUOpensAfterItsMinutesAndClearsWellUnderItsThreshold(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	saveRecord(t, app, schema.Containers, map[string]any{"host": host.Id, "docker_id": "c-n8n", "name": "n8n-worker", "state": "running"})
	saveRecord(t, app, schema.Containers, map[string]any{"host": host.Id, "docker_id": "c-late", "name": "late", "state": "running"})
	busy := map[string]float64{"c-n8n": 310, "c-db": 40}
	minute := func(n int) time.Time { return evalStart.Add(time.Duration(n) * time.Minute) }
	evaluate := func(at time.Time) *core.Record {
		t.Helper()
		p.EvaluateAlerts(at)
		return evalAlert(t, app, alertrules.HostCPUHigh, host.Id)
	}

	// 9 minutes over 90 %: not yet
	evalCPU(t, p, host.Id, minute(0), 9, 6, 95, busy)
	if alert := evaluate(minute(9).Add(5 * time.Second)); alert != nil {
		t.Fatalf("after 9 minutes: %v", alert)
	}
	// a tenth with two samples is not known to be high
	evalCPU(t, p, host.Id, minute(9), 1, 2, 95, busy)
	if alert := evaluate(minute(10).Add(5 * time.Second)); alert != nil {
		t.Fatalf("with a minute of 2 samples: %v", alert)
	}
	// a minute at 85 % breaks the run
	evalCPU(t, p, host.Id, minute(10), 1, 6, 85, busy)
	if alert := evaluate(minute(11).Add(5 * time.Second)); alert != nil {
		t.Fatalf("with a minute at 85 %%: %v", alert)
	}
	// the minute under way does not count: 10 complete minutes do
	evalCPU(t, p, host.Id, minute(11), 9, 6, 95, busy)
	evalCPU(t, p, host.Id, minute(20), 1, 6, 97, busy)
	evalCPU(t, p, host.Id, minute(21), 1, 1, 97, busy)
	// a container busy only after the window is not its top
	evalWrite(t, p, host.Id, minute(21), &agentv1.MetricSample{Ts: timestamppb.New(minute(21)), ContainerId: "c-late", CpuPercent: 900})
	if alert := evaluate(minute(20).Add(50 * time.Second)); alert != nil {
		t.Fatalf("with 9 complete minutes and one under way: %v", alert)
	}
	now := minute(21).Add(5 * time.Second)
	alert := evaluate(now)
	if alert == nil {
		t.Fatal("10 minutes over 90 % opened no alert")
	}
	if alert.GetString("host") != host.Id || alert.GetString("severity") != schema.SeverityWarning ||
		!alert.GetDateTime("first_seen").Time().Equal(now) {
		t.Errorf("alert: %v", alert)
	}
	data := evalData(t, alert)
	// 9 minutes at 95 and one at 97
	if data["percent"] != float64(95) || data["threshold"] != float64(90) || data["minutes"] != float64(10) || data["top_container"] != "n8n-worker" {
		t.Errorf("data: %v", data)
	}
	id := alert.Id
	unchanged := func(at time.Time, why string) {
		t.Helper()
		if alert := evaluate(at); alert == nil || alert.Id != id {
			t.Fatalf("%s: %v", why, alert)
		}
	}

	// a minute of too few samples, and a gap, say nothing
	evalCPU(t, p, host.Id, minute(21), 1, 2, 20, nil)
	unchanged(minute(22).Add(5*time.Second), "after a minute of 2 samples")
	unchanged(minute(23).Add(5*time.Second), "after a gap")
	// one minute under 80 %, next to one of too few samples, is not two
	evalCPU(t, p, host.Id, minute(23), 1, 6, 20, nil)
	unchanged(minute(24).Add(5*time.Second), "after one minute under 80 %")
	// at the threshold minus 10 it is not under it
	evalCPU(t, p, host.Id, minute(24), 1, 6, 80, nil)
	unchanged(minute(25).Add(5*time.Second), "after a minute at 80 %")
	evalCPU(t, p, host.Id, minute(25), 1, 6, 20, nil)
	unchanged(minute(26).Add(5*time.Second), "after a minute at 80 % and one under it")
	// the two newest known minutes under 80 %: cleared
	evalCPU(t, p, host.Id, minute(26), 1, 6, 20, nil)
	if alert := evaluate(minute(27).Add(5 * time.Second)); alert != nil {
		t.Fatalf("two minutes under 80 %%: %v", alert)
	}
	resolved, err := app.FindRecordById(schema.Alerts, id)
	if err != nil || resolved.GetString("status") != schema.AlertResolved {
		t.Errorf("the alert: %v, %v", resolved, err)
	}
	if n := evalAlertCount(t, app, alertrules.HostCPUHigh); n != 1 {
		t.Errorf("%d alerts, want 1", n)
	}
}

func TestHighCPUTakesItsRulesThresholds(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	evalSetRule(t, app, alertrules.HostCPUHigh, map[string]any{"params": map[string]any{"percent": 50, "minutes": 3}})

	// 3 minutes at 60 %, the top container gone from the inventory
	evalCPU(t, p, host.Id, evalStart, 3, 6, 60, map[string]float64{"c-gone": 90})
	p.EvaluateAlerts(evalStart.Add(3 * time.Minute))
	alert := evalAlert(t, app, alertrules.HostCPUHigh, host.Id)
	if alert == nil {
		t.Fatal("3 minutes over 50 % opened no alert")
	}
	data := evalData(t, alert)
	if data["percent"] != float64(60) || data["threshold"] != float64(50) || data["minutes"] != float64(3) {
		t.Errorf("data: %v", data)
	}
	if _, ok := data["top_container"]; ok {
		t.Errorf("a container the inventory does not know is named: %v", data)
	}
}

func TestHighCPUOfAServerThatStopsReporting(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	other := onlineHost(t, app, "other")
	for _, h := range []*core.Record{host, other} {
		evalCPU(t, p, h.Id, evalStart, 10, 6, 99, nil)
	}
	p.EvaluateAlerts(evalStart.Add(10 * time.Minute))
	for _, h := range []*core.Record{host, other} {
		if evalAlert(t, app, alertrules.HostCPUHigh, h.Id) == nil {
			t.Fatalf("%s: no alert", h.GetString("name"))
		}
	}

	// other goes offline: its alert neither opens nor resolves, as its
	// agent_offline says enough
	evalSetStatus(t, app, other, schema.HostOffline)
	// the last sample was at 12:09:50: not yet 15 minutes later
	p.EvaluateAlerts(evalStart.Add(24*time.Minute + 50*time.Second))
	if evalAlert(t, app, alertrules.HostCPUHigh, host.Id) == nil {
		t.Fatal("cleared before 15 minutes without a sample")
	}
	// past 15 minutes, while online: whatever it was is no longer seen
	p.EvaluateAlerts(evalStart.Add(25*time.Minute + 5*time.Second))
	if alert := evalAlert(t, app, alertrules.HostCPUHigh, host.Id); alert != nil {
		t.Errorf("a server silent for 15 minutes: %v", alert)
	}
	if evalAlert(t, app, alertrules.HostCPUHigh, other.Id) == nil {
		t.Error("the alert of an offline server was resolved")
	}

	// an offline server's high CPU opens nothing
	third := onlineHost(t, app, "third")
	evalSetStatus(t, app, third, schema.HostOffline)
	evalCPU(t, p, third.Id, evalStart.Add(30*time.Minute), 10, 6, 99, nil)
	p.EvaluateAlerts(evalStart.Add(40 * time.Minute))
	if alert := evalAlert(t, app, alertrules.HostCPUHigh, third.Id); alert != nil {
		t.Errorf("an offline server's alert opened: %v", alert)
	}
}

func TestFullDiskIsCriticalAboveItsCriticalLevelWithHysteresis(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	target := alertKeyOf(host.Id, "/srv")

	now := evalStart
	steps := []struct {
		percent uint64
		want    string
		// shown is the usage the alert says
		shown uint64
	}{
		{90, schema.SeverityWarning, 90},
		{96, schema.SeverityCritical, 96},
		// still within 3 of the critical level
		{93, schema.SeverityCritical, 93},
		{91, schema.SeverityWarning, 91},
		{96, schema.SeverityCritical, 96},
		// under the threshold, a critical alert is a warning again
		{83, schema.SeverityWarning, 83},
		// within 5 of the threshold, it stays as it is
		{80, schema.SeverityWarning, 83},
		{79, "", 0},
	}
	id := ""
	for _, step := range steps {
		// each step's 2 minutes hold its samples only
		now = now.Add(3 * time.Minute)
		evalDisk(t, p, host.Id, now, 12, 5, evalMount("/srv", step.percent), evalMount("/", 10))
		p.EvaluateAlerts(now)
		alert := evalAlert(t, app, alertrules.HostDiskFull, target)
		if step.want == "" {
			if alert != nil {
				t.Errorf("at %d %%: %v", step.percent, alert)
			}
			continue
		}
		if alert == nil || alert.GetString("severity") != step.want {
			t.Fatalf("at %d %%: %v, want %s", step.percent, alert, step.want)
		}
		if id == "" {
			id = alert.Id
		} else if alert.Id != id {
			t.Errorf("at %d %%: a new alert", step.percent)
		}
		data := evalData(t, alert)
		if data["mount"] != "/srv" || data["percent"] != float64(step.shown) || data["threshold"] != float64(85) || alert.GetString("host") != host.Id {
			t.Errorf("at %d %%: data %v", step.percent, data)
		}
	}
	if n := evalAlertCount(t, app, alertrules.HostDiskFull); n != 1 {
		t.Errorf("%d alerts, want 1", n)
	}
	if alert := evalAlert(t, app, alertrules.HostDiskFull, alertKeyOf(host.Id, "/")); alert != nil {
		t.Errorf("the root at 10 %%: %v", alert)
	}

	// a mount being emptied, from 95 to 90 % over the window: the alert
	// says how full it is now
	now = now.Add(3 * time.Minute)
	for i := range 12 {
		at := now.Add(-time.Duration(11-i) * 10 * time.Second)
		evalWrite(t, p, host.Id, at, &agentv1.MetricSample{Ts: timestamppb.New(at), CpuPercent: 5,
			Mounts: []*agentv1.DiskUsage{evalMount("/data", uint64(95-i/2))}})
	}
	p.EvaluateAlerts(now)
	alert := evalAlert(t, app, alertrules.HostDiskFull, alertKeyOf(host.Id, "/data"))
	if alert == nil || alert.GetString("severity") != schema.SeverityWarning {
		t.Fatalf("/data from 95 to 90 %%: %v", alert)
	}
	if data := evalData(t, alert); data["percent"] != float64(90) {
		t.Errorf("/data from 95 to 90 %%: data %v", data)
	}
}

func TestFullDiskWithTooFewSamplesOrAMountThatGoes(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	target := alertKeyOf(host.Id, "/srv")

	// opened at once at the critical level
	now := evalStart.Add(3 * time.Minute)
	evalDisk(t, p, host.Id, now, 12, 5, evalMount("/srv", 97), evalMount("/", 10))
	p.EvaluateAlerts(now)
	alert := evalAlert(t, app, alertrules.HostDiskFull, target)
	if alert == nil || alert.GetString("severity") != schema.SeverityCritical {
		t.Fatalf("at 97 %%: %v", alert)
	}

	// two samples in the window are too few to say it is fine
	now = now.Add(3 * time.Minute)
	evalDisk(t, p, host.Id, now, 2, 5, evalMount("/srv", 10), evalMount("/", 10))
	p.EvaluateAlerts(now)
	if again := evalAlert(t, app, alertrules.HostDiskFull, target); again == nil || again.GetString("severity") != schema.SeverityCritical {
		t.Fatalf("with 2 samples: %v", again)
	}

	// the mount is no longer reported, while the server's others are: not
	// yet after 14 minutes, after 15 it is resolved
	last := now
	for now.Before(last.Add(15 * time.Minute)) {
		now = now.Add(time.Minute)
		evalDisk(t, p, host.Id, now, 6, 5, evalMount("/", 10))
		p.EvaluateAlerts(now)
		if now.Before(last.Add(15*time.Minute)) && evalAlert(t, app, alertrules.HostDiskFull, target) == nil {
			t.Fatalf("resolved %v after the mount's last sample", now.Sub(last))
		}
	}
	now = now.Add(10 * time.Second)
	evalDisk(t, p, host.Id, now, 1, 5, evalMount("/", 10))
	p.EvaluateAlerts(now)
	if again := evalAlert(t, app, alertrules.HostDiskFull, target); again != nil {
		t.Errorf("a mount not reported for 15 minutes: %v", again)
	}
}

func TestFullDiskOfAServerWithoutMountsIsItsRoot(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	target := alertKeyOf(host.Id, "/")
	evalSetRule(t, app, alertrules.HostDiskFull, map[string]any{"params": map[string]any{"percent": 80, "critical_percent": 90}})

	setDisk := func(used int64) {
		t.Helper()
		host.Set("disk_used_bytes", used<<30)
		host.Set("disk_total_bytes", int64(100)<<30)
		if err := app.Save(host); err != nil {
			t.Fatal(err)
		}
	}

	// samples of the server's CPU only, without mounts
	evalCPU(t, p, host.Id, evalStart, 1, 6, 5, nil)
	setDisk(82)
	p.EvaluateAlerts(evalStart.Add(time.Minute))
	alert := evalAlert(t, app, alertrules.HostDiskFull, target)
	if alert == nil || alert.GetString("severity") != schema.SeverityWarning {
		t.Fatalf("the root at 82 %%: %v", alert)
	}
	if data := evalData(t, alert); data["mount"] != "/" || data["percent"] != float64(82) || data["threshold"] != float64(80) {
		t.Errorf("data: %v", data)
	}

	setDisk(91)
	p.EvaluateAlerts(evalStart.Add(2 * time.Minute))
	if again := evalAlert(t, app, alertrules.HostDiskFull, target); again == nil || again.Id != alert.Id || again.GetString("severity") != schema.SeverityCritical {
		t.Fatalf("the root at 91 %%: %v", again)
	}

	setDisk(70)
	p.EvaluateAlerts(evalStart.Add(3 * time.Minute))
	if again := evalAlert(t, app, alertrules.HostDiskFull, target); again != nil {
		t.Errorf("the root at 70 %%: %v", again)
	}

	// a server that reports its mounts is judged by them, not its heartbeat
	setDisk(99)
	now := evalStart.Add(6 * time.Minute)
	evalDisk(t, p, host.Id, now, 12, 5, evalMount("/", 20))
	p.EvaluateAlerts(now)
	if again := evalAlert(t, app, alertrules.HostDiskFull, target); again != nil {
		t.Errorf("the heartbeat's root over the mount's: %v", again)
	}
}

func TestARestartLoopOpensForItsRestartsAndEnds(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	container := func(dockerID, name, role, state string) *core.Record {
		return saveRecord(t, app, schema.Containers, map[string]any{
			"host": host.Id, "docker_id": dockerID, "name": name, "system_role": role, "state": state,
		})
	}
	container("d-web", "web", "", "running")
	edge := container("d-edge", "pocketcloud-edge", "edge", "restarting")
	worker := container("d-worker", "worker", "", "running")
	container("d-db", "db", "", "running")
	note := func(name string, delta int, at time.Time) {
		t.Helper()
		if err := p.Metrics.NoteRestarts(host.Id, name, delta, at); err != nil {
			t.Fatal(err)
		}
	}
	key := func(name string) string { return alertKeyOf(host.Id, name) }

	note("web", 1, evalStart)
	note("web", 2, evalStart.Add(4*time.Minute))
	note("pocketcloud-edge", 3, evalStart.Add(time.Minute))
	note("worker", 5, evalStart.Add(2*time.Minute))
	// two are not a loop
	note("db", 2, evalStart.Add(time.Minute))

	p.EvaluateAlerts(evalStart.Add(5 * time.Minute))
	web := evalAlert(t, app, alertrules.ContainerRestartLoop, key("web"))
	if web == nil || web.GetString("severity") != schema.SeverityWarning || web.GetString("host") != host.Id {
		t.Fatalf("web: %v", web)
	}
	if data := evalData(t, web); data["container"] != "web" || data["restarts"] != float64(3) || data["minutes"] != float64(10) {
		t.Errorf("web's data: %v", data)
	}
	// PocketCloud's own container is critical
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, key("pocketcloud-edge")); alert == nil || alert.GetString("severity") != schema.SeverityCritical {
		t.Errorf("the edge: %v", alert)
	}
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, key("worker")); alert == nil {
		t.Error("worker: no alert")
	}
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, key("db")); alert != nil {
		t.Errorf("db with 2 restarts: %v", alert)
	}

	// a container that is gone ends its loop, its restarts in the window or not
	if err := app.Delete(worker); err != nil {
		t.Fatal(err)
	}
	p.EvaluateAlerts(evalStart.Add(6 * time.Minute))
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, key("worker")); alert != nil {
		t.Errorf("worker after its removal: %v", alert)
	}

	// web's first restart left the window: fewer than 3, but not none
	p.EvaluateAlerts(evalStart.Add(10*time.Minute + 30*time.Second))
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, key("web")); alert == nil || alert.Id != web.Id {
		t.Fatalf("web with 2 restarts in the window: %v", alert)
	}

	// 11 minutes without a restart: over, unless still restarting
	p.EvaluateAlerts(evalStart.Add(15 * time.Minute))
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, key("web")); alert != nil {
		t.Errorf("web after 11 quiet minutes: %v", alert)
	}
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, key("pocketcloud-edge")); alert == nil {
		t.Error("the edge, still restarting, was resolved")
	}
	edge.Set("state", "running")
	if err := app.Save(edge); err != nil {
		t.Fatal(err)
	}
	p.EvaluateAlerts(evalStart.Add(16 * time.Minute))
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, key("pocketcloud-edge")); alert != nil {
		t.Errorf("the edge once running: %v", alert)
	}
}

func TestARiseOfAContainersRestartCountIsNoted(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	container := saveRecord(t, app, schema.Containers, map[string]any{
		"host": host.Id, "docker_id": "d-web", "name": "web", "state": "running", "restart_count": 1,
	})
	// read anew before each save, as the inventory does: a record's
	// original is what was read
	save := func(fields map[string]any) {
		t.Helper()
		record, err := app.FindRecordById(schema.Containers, container.Id)
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range fields {
			record.Set(name, value)
		}
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	restarts := func() int {
		t.Helper()
		counts, err := p.Metrics.RestartsSince(host.Id, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return counts["web"]
	}

	save(map[string]any{"restart_count": 3})
	save(map[string]any{"restart_count": 4})
	// another change, and a count that starts again after a recreate, add
	// nothing
	save(map[string]any{"state": "restarting"})
	save(map[string]any{"restart_count": 0})
	if n := restarts(); n != 3 {
		t.Fatalf("%d restarts noted, want 3", n)
	}

	// and the pass counts them
	p.EvaluateAlerts(time.Now())
	if alert := evalAlert(t, app, alertrules.ContainerRestartLoop, alertKeyOf(host.Id, "web")); alert == nil {
		t.Error("the noted restarts opened no alert")
	}
}

func TestADisabledMetricRuleIsNotEvaluatedAndEndsItsAlerts(t *testing.T) {
	p, app := newEvalPanel(t)
	host := onlineHost(t, app, "vps")
	offline := onlineHost(t, app, "offline")
	saveRecord(t, app, schema.Containers, map[string]any{"host": host.Id, "docker_id": "d-web", "name": "web", "state": "running"})
	if err := p.Metrics.NoteRestarts(host.Id, "web", 5, evalStart.Add(9*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, h := range []*core.Record{host, offline} {
		evalCPU(t, p, h.Id, evalStart, 10, 6, 99, nil)
	}
	now := evalStart.Add(10 * time.Minute)
	// the last minute's samples again, with the mount
	evalDisk(t, p, host.Id, now.Add(-10*time.Second), 6, 99, evalMount("/srv", 90))
	p.EvaluateAlerts(now)
	evalSetStatus(t, app, offline, schema.HostOffline)

	targets := map[string][]string{
		alertrules.HostCPUHigh:          {host.Id, offline.Id},
		alertrules.HostDiskFull:         {alertKeyOf(host.Id, "/srv")},
		alertrules.ContainerRestartLoop: {alertKeyOf(host.Id, "web")},
	}
	for kind, keys := range targets {
		for _, target := range keys {
			if evalAlert(t, app, kind, target) == nil {
				t.Fatalf("%s for %s did not open", kind, target)
			}
		}
	}

	// the CPU's rule disabled: its alerts end, an offline server's too,
	// though the CPU is still high; the other kinds go on
	evalSetRule(t, app, alertrules.HostCPUHigh, map[string]any{"enabled": false})
	p.EvaluateAlerts(now)
	for _, target := range targets[alertrules.HostCPUHigh] {
		if alert := evalAlert(t, app, alertrules.HostCPUHigh, target); alert != nil {
			t.Errorf("a disabled rule's alert stays: %v", alert)
		}
	}
	if evalAlert(t, app, alertrules.HostDiskFull, alertKeyOf(host.Id, "/srv")) == nil ||
		evalAlert(t, app, alertrules.ContainerRestartLoop, alertKeyOf(host.Id, "web")) == nil {
		t.Error("another kind's alerts ended")
	}

	// the other two disabled as well
	evalSetRule(t, app, alertrules.HostDiskFull, map[string]any{"enabled": false})
	evalSetRule(t, app, alertrules.ContainerRestartLoop, map[string]any{"enabled": false})
	p.EvaluateAlerts(now)
	for kind := range targets {
		if count, err := app.CountRecords(schema.Alerts, dbx.HashExp{"rule": kind}, dbx.Not(dbx.HashExp{"status": schema.AlertResolved})); err != nil || count != 0 {
			t.Errorf("%s: %d evalAlert, %v", kind, count, err)
		}
	}

	// enabled again, the CPU that is still high opens a new alert
	evalSetRule(t, app, alertrules.HostCPUHigh, map[string]any{"enabled": true})
	p.EvaluateAlerts(now)
	if evalAlert(t, app, alertrules.HostCPUHigh, host.Id) == nil {
		t.Error("enabled again: no alert")
	}
	if n := evalAlertCount(t, app, alertrules.HostDiskFull); n != 1 {
		t.Errorf("the disabled disk rule raised again: %d alerts", n)
	}
}

func TestAPassWithoutMetricsDoesNothing(t *testing.T) {
	p, app := newEvalPanel(t)
	// as before the gateway's start, which opens metrics.db
	opened := p.Metrics
	p.Metrics = nil
	t.Cleanup(func() { p.Metrics = opened })
	host := onlineHost(t, app, "vps")
	host.Set("disk_used_bytes", 99)
	host.Set("disk_total_bytes", 100)
	if err := app.Save(host); err != nil {
		t.Fatal(err)
	}

	p.EvaluateAlerts(time.Now())
	if err := p.noteRestarts("vps", "web", 3, time.Now()); err != nil {
		t.Errorf("noting restarts without metrics.db: %v", err)
	}
	if count, err := app.CountRecords(schema.Alerts); err != nil || count != 0 {
		t.Errorf("%d alerts, %v", count, err)
	}
}

func TestExpiringCertificatesTakeTheirRulesDays(t *testing.T) {
	p, app, _ := newTestPanel(t)
	app.Cron().Stop()
	p.ManualEdges.Store(true)

	edge := saveRecord(t, app, schema.Hosts, map[string]any{"name": "edge", "status": schema.HostOnline, "roles": []string{schema.HostRoleDocker, schema.HostRoleEdge}})
	notAfter := time.Now().Add(20 * 24 * time.Hour)
	leaf := issue(t, "app.example.com", nil, false, notAfter)
	cert := saveRecord(t, app, schema.Certificates, map[string]any{
		"names": []string{"app.example.com"}, "issuer": schema.IssuerManual, "status": schema.CertActive,
		"chain_pem": leaf.pem, "key_pem": "sealed", "fingerprint": "f-1", "not_after": notAfter,
	})
	saveRecord(t, app, schema.Domains, map[string]any{
		"hostname": "app.example.com", "host": edge.Id, "target_kind": schema.TargetContainer, "container": "app", "port": 80, "tls": schema.TLSAuto,
	})
	expiring := func() *core.Record {
		t.Helper()
		return evalAlert(t, app, alertrules.CertificateExpiring, cert.Id)
	}

	// 20 days left are no worry under the default 14
	p.MarkExpiredCertificates()
	if alert := expiring(); alert != nil {
		t.Fatalf("with the default days: %v", alert)
	}

	evalSetRule(t, app, alertrules.CertificateExpiring, map[string]any{"params": map[string]any{"days": 30, "critical_days": 7}})
	p.MarkExpiredCertificates()
	alert := expiring()
	if alert == nil || alert.GetString("severity") != schema.SeverityWarning {
		t.Fatalf("with 30 days: %v", alert)
	}
	if data := evalData(t, alert); data["days_left"] != float64(19) {
		t.Errorf("data: %v", data)
	}

	evalSetRule(t, app, alertrules.CertificateExpiring, map[string]any{"params": map[string]any{"days": 30, "critical_days": 21}})
	p.MarkExpiredCertificates()
	if again := expiring(); again == nil || again.Id != alert.Id || again.GetString("severity") != schema.SeverityCritical {
		t.Fatalf("with 21 critical days: %v", again)
	}

	// critical days of 0 never make it critical, even once it expired,
	// with no day left
	evalSetRule(t, app, alertrules.CertificateExpiring, map[string]any{"params": map[string]any{"days": 30, "critical_days": 0}})
	p.MarkExpiredCertificates()
	if again := expiring(); again == nil || again.GetString("severity") != schema.SeverityWarning {
		t.Fatalf("with 0 critical days: %v", again)
	}
	cert.Set("not_after", time.Now().Add(-24*time.Hour))
	if err := app.Save(cert); err != nil {
		t.Fatal(err)
	}
	p.MarkExpiredCertificates()
	again := expiring()
	if again == nil || again.GetString("severity") != schema.SeverityWarning {
		t.Fatalf("expired, with 0 critical days: %v", again)
	}
	if data := evalData(t, again); data["days_left"] != float64(0) {
		t.Errorf("expired: data %v", data)
	}
	cert.Set("not_after", notAfter)
	if err := app.Save(cert); err != nil {
		t.Fatal(err)
	}

	// back to 14 days: no longer expiring soon
	evalSetRule(t, app, alertrules.CertificateExpiring, map[string]any{"params": map[string]any{"days": 14, "critical_days": 7}})
	p.MarkExpiredCertificates()
	if again := expiring(); again != nil {
		t.Errorf("with 14 days again: %v", again)
	}
}
