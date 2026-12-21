package events

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/oldbear24/PocketServerManager/internal/schema"
	"github.com/oldbear24/PocketServerManager/internal/testutil"
)

func newApp(t *testing.T) *tests.TestApp {
	t.Helper()
	app := testutil.NewApp(t)
	t.Cleanup(app.Cleanup)
	return app
}

// alertsOf lists the alerts of a rule and target, the oldest first.
func alertsOf(t *testing.T, app core.App, rule, target string) []*core.Record {
	t.Helper()
	records, err := app.FindRecordsByFilter(schema.Alerts, "rule = {:rule} && target = {:target}", "created", 0, 0,
		dbx.Params{"rule": rule, "target": target})
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func onlyAlert(t *testing.T, app core.App, rule, target string) *core.Record {
	t.Helper()
	records := alertsOf(t, app, rule, target)
	if len(records) != 1 {
		t.Fatalf("%d alerts of %s/%s, not one", len(records), rule, target)
	}
	return records[0]
}

func eventsOf(t *testing.T, app core.App, kind string) []*core.Record {
	t.Helper()
	records, err := app.FindRecordsByFilter(schema.Events, "kind = {:kind}", "created", 0, 0, dbx.Params{"kind": kind})
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func TestRaiseOpensOneAlertAndRefreshesIt(t *testing.T) {
	app := newApp(t)
	host := testutil.NewHost(t, app, "raise-host")

	if err := RaiseAlert(app, "host_disk_full", host.Id+":/srv", host.Id, schema.SeverityWarning, "90 % full"); err != nil {
		t.Fatal(err)
	}
	first := onlyAlert(t, app, "host_disk_full", host.Id+":/srv")
	if first.GetString("status") != schema.AlertOpen || first.GetString("severity") != schema.SeverityWarning ||
		first.GetString("host") != host.Id || first.GetString("message") != "90 % full" ||
		first.GetDateTime("first_seen").IsZero() || first.GetString("first_seen") != first.GetString("last_seen") {
		t.Fatalf("the new alert: %v", first.FieldsData())
	}

	time.Sleep(5 * time.Millisecond)
	if err := RaiseAlert(app, "host_disk_full", host.Id+":/srv", host.Id, schema.SeverityCritical, "96 % full"); err != nil {
		t.Fatal(err)
	}
	refreshed := onlyAlert(t, app, "host_disk_full", host.Id+":/srv")
	if refreshed.Id != first.Id || refreshed.GetString("severity") != schema.SeverityCritical ||
		refreshed.GetString("message") != "96 % full" || refreshed.GetString("first_seen") != first.GetString("first_seen") ||
		!refreshed.GetDateTime("last_seen").After(first.GetDateTime("last_seen")) {
		t.Fatalf("the refresh: %v", refreshed.FieldsData())
	}

	// another target is another alert
	if err := RaiseAlert(app, "host_disk_full", host.Id+":/", host.Id, schema.SeverityWarning, "86 % full"); err != nil {
		t.Fatal(err)
	}
	onlyAlert(t, app, "host_disk_full", host.Id+":/")

	// a resolved alert stays resolved: the next problem is a new alert
	if err := ResolveAlert(app, "host_disk_full", host.Id+":/srv"); err != nil {
		t.Fatal(err)
	}
	if err := RaiseAlert(app, "host_disk_full", host.Id+":/srv", host.Id, schema.SeverityWarning, "again"); err != nil {
		t.Fatal(err)
	}
	records := alertsOf(t, app, "host_disk_full", host.Id+":/srv")
	if len(records) != 2 || records[0].GetString("status") != schema.AlertResolved || records[0].GetDateTime("resolved_at").IsZero() ||
		records[1].GetString("status") != schema.AlertOpen || records[1].Id == first.Id {
		t.Fatalf("after the resolve: %d alerts", len(records))
	}
}

func TestRaiseKeepsDataARefreshDoesNotSend(t *testing.T) {
	app := newApp(t)

	data := map[string]any{"percent": 97, "threshold": 90, "minutes": 10, "top_container": "n8n-worker"}
	if err := Raise(app, Alert{Rule: "host_cpu_high", Target: "h1", Severity: schema.SeverityWarning, Message: "CPU", Data: data}); err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	if err := onlyAlert(t, app, "host_cpu_high", "h1").UnmarshalJSONField("data", &got); err != nil || got["top_container"] != "n8n-worker" ||
		got["percent"] != float64(97) {
		t.Fatalf("data: %v, %v", got, err)
	}

	// RaiseAlert sends none: the facts stay
	if err := RaiseAlert(app, "host_cpu_high", "h1", "", schema.SeverityWarning, "CPU still"); err != nil {
		t.Fatal(err)
	}
	got = map[string]any{}
	if err := onlyAlert(t, app, "host_cpu_high", "h1").UnmarshalJSONField("data", &got); err != nil || got["top_container"] != "n8n-worker" {
		t.Fatalf("data after a refresh without any: %v, %v", got, err)
	}

	// new facts replace them
	if err := Raise(app, Alert{Rule: "host_cpu_high", Target: "h1", Severity: schema.SeverityWarning, Message: "CPU",
		Data: map[string]any{"percent": 99}}); err != nil {
		t.Fatal(err)
	}
	got = map[string]any{}
	if err := onlyAlert(t, app, "host_cpu_high", "h1").UnmarshalJSONField("data", &got); err != nil || got["percent"] != float64(99) ||
		got["top_container"] != nil {
		t.Fatalf("data after a refresh with new facts: %v, %v", got, err)
	}
}

func TestRaiseStampsWhenTheProblemWasSeen(t *testing.T) {
	app := newApp(t)

	at := time.Date(2026, 12, 21, 8, 14, 0, 0, time.UTC)
	if err := Raise(app, Alert{Rule: "r", Target: "t", Severity: schema.SeverityWarning, Message: "m", At: at}); err != nil {
		t.Fatal(err)
	}
	alert := onlyAlert(t, app, "r", "t")
	if !alert.GetDateTime("first_seen").Time().Equal(at) || !alert.GetDateTime("last_seen").Time().Equal(at) {
		t.Fatalf("first_seen %s, last_seen %s", alert.GetString("first_seen"), alert.GetString("last_seen"))
	}

	later := at.Add(time.Minute)
	if err := Raise(app, Alert{Rule: "r", Target: "t", Severity: schema.SeverityWarning, Message: "m", At: later}); err != nil {
		t.Fatal(err)
	}
	alert = onlyAlert(t, app, "r", "t")
	if !alert.GetDateTime("first_seen").Time().Equal(at) || !alert.GetDateTime("last_seen").Time().Equal(later) {
		t.Fatalf("after the refresh: first_seen %s, last_seen %s", alert.GetString("first_seen"), alert.GetString("last_seen"))
	}
}

// TestConcurrentRaisesOpenOneAlert: the find and the insert were two steps,
// and two producers at once opened two alerts of one problem.
func TestConcurrentRaisesOpenOneAlert(t *testing.T) {
	app := newApp(t)

	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Go(func() {
			errs <- RaiseAlert(app, "agent_offline", "h1", "", schema.SeverityCritical, "offline")
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	onlyAlert(t, app, "agent_offline", "h1")
}

// TestTheIndexRefusesASecondUnresolvedAlert: the database itself keeps one
// alert per rule and target that is not resolved, whoever writes it.
func TestTheIndexRefusesASecondUnresolvedAlert(t *testing.T) {
	app := newApp(t)

	if err := RaiseAlert(app, "r", "t", "", schema.SeverityWarning, "m"); err != nil {
		t.Fatal(err)
	}
	collection, err := app.FindCollectionByNameOrId(schema.Alerts)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{schema.AlertOpen, schema.AlertAcknowledged, ""} {
		second := core.NewRecord(collection)
		second.Load(map[string]any{"rule": "r", "target": "t", "severity": schema.SeverityWarning, "status": status})
		if err := app.Save(second); err == nil || !isUniqueConflict(err) {
			t.Errorf("a second alert %q: %v", status, err)
		}
	}

	// resolved ones are history: any number of them
	for range 2 {
		resolved := core.NewRecord(collection)
		resolved.Load(map[string]any{"rule": "r", "target": "t", "status": schema.AlertResolved})
		if err := app.Save(resolved); err != nil {
			t.Fatal(err)
		}
	}
	// and another rule or target is another alert
	for _, key := range [][2]string{{"r", "u"}, {"s", "t"}} {
		other := core.NewRecord(collection)
		other.Load(map[string]any{"rule": key[0], "target": key[1], "status": schema.AlertOpen})
		if err := app.Save(other); err != nil {
			t.Fatal(err)
		}
	}
}

// TestARaiseTheIndexRefusesIsRetriedAsARefresh: when another writer opened
// the alert between the find and the insert, the raise refreshes that one.
func TestARaiseTheIndexRefusesIsRetriedAsARefresh(t *testing.T) {
	app := newApp(t)

	// the other writer, in the raise's own transaction, right before its
	// insert, once
	var once sync.Once
	app.OnRecordCreateExecute(schema.Alerts).BindFunc(func(e *core.RecordEvent) error {
		if e.Record.GetString("rule") == "raced" {
			var err error
			once.Do(func() {
				_, err = e.App.DB().NewQuery("INSERT INTO alerts (id, rule, target, status, severity, message, created, updated) " +
					"VALUES ('racedalert00001', 'raced', 't', 'open', 'warning', 'first', '2026-12-21 08:00:00.000Z', '2026-12-21 08:00:00.000Z')").Execute()
			})
			if err != nil {
				return err
			}
		}
		return e.Next()
	})

	err := app.RunInTransaction(func(tx core.App) error {
		return RaiseAlert(tx, "raced", "t", "", schema.SeverityCritical, "second")
	})
	if err != nil {
		t.Fatal(err)
	}
	alert := onlyAlert(t, app, "raced", "t")
	if alert.Id != "racedalert00001" || alert.GetString("message") != "second" || alert.GetString("severity") != schema.SeverityCritical {
		t.Fatalf("the alert: %v", alert.FieldsData())
	}
}

func TestAcknowledge(t *testing.T) {
	app := newApp(t)
	host := testutil.NewHost(t, app, "ack-host")
	user, _ := testutil.NewUser(t, app, "operator@example.com", schema.RoleOperator)

	if err := RaiseAlert(app, "host_disk_full", "d", host.Id, schema.SeverityWarning, "86 % full"); err != nil {
		t.Fatal(err)
	}
	open := onlyAlert(t, app, "host_disk_full", "d")

	record, err := Acknowledge(app, open.Id, user.Id, "operator@example.com")
	if err != nil {
		t.Fatal(err)
	}
	stored := onlyAlert(t, app, "host_disk_full", "d")
	for _, r := range []*core.Record{record, stored} {
		if r.GetString("status") != schema.AlertAcknowledged || r.GetString("acknowledged_by") != user.Id ||
			r.GetString("acknowledged_label") != "operator@example.com" || r.GetDateTime("acknowledged_at").IsZero() ||
			r.GetString("acknowledged_severity") != schema.SeverityWarning {
			t.Fatalf("acknowledged: %v", r.FieldsData())
		}
	}
	logged := eventsOf(t, app, "alert.acknowledged")
	if len(logged) != 1 || logged[0].GetString("message") != "operator@example.com acknowledged: 86 % full" ||
		logged[0].GetString("severity") != schema.SeverityInfo || logged[0].GetString("host") != host.Id {
		t.Fatalf("the events: %v", logged)
	}

	// again: nothing changes, nothing is logged
	again, err := Acknowledge(app, open.Id, "", "superuser root@example.com")
	if err != nil || again.GetString("acknowledged_label") != "operator@example.com" {
		t.Fatalf("again: %v, %v", again, err)
	}
	if logged := eventsOf(t, app, "alert.acknowledged"); len(logged) != 1 {
		t.Fatalf("%d events", len(logged))
	}

	// a superuser has no users id
	if err := RaiseAlert(app, "audit_integrity", "audit_log", "", schema.SeverityCritical, "broken"); err != nil {
		t.Fatal(err)
	}
	audit := onlyAlert(t, app, "audit_integrity", "audit_log")
	record, err = Acknowledge(app, audit.Id, "", "superuser root@example.com")
	if err != nil || record.GetString("acknowledged_by") != "" || record.GetString("acknowledged_label") != "superuser root@example.com" {
		t.Fatalf("by a superuser: %v, %v", record, err)
	}

	// a resolved alert
	if err := ResolveAlert(app, "host_disk_full", "d"); err != nil {
		t.Fatal(err)
	}
	record, err = Acknowledge(app, open.Id, user.Id, "operator@example.com")
	if !errors.Is(err, ErrResolved) || record == nil || record.GetString("status") != schema.AlertResolved {
		t.Fatalf("a resolved alert: %v, %v", record, err)
	}
	if logged := eventsOf(t, app, "alert.acknowledged"); len(logged) != 2 {
		t.Fatalf("%d events", len(logged))
	}

	if _, err := Acknowledge(app, "nosuchalert0000", user.Id, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing alert: %v", err)
	}
}

// TestAnAcknowledgedAlertOpensAgainWhenItGrows: an acknowledged disk warning
// must not hide the disk at 97 %.
func TestAnAcknowledgedAlertOpensAgainWhenItGrows(t *testing.T) {
	app := newApp(t)
	user, _ := testutil.NewUser(t, app, "operator@example.com", schema.RoleOperator)

	if err := RaiseAlert(app, "host_disk_full", "d", "", schema.SeverityWarning, "86 % full"); err != nil {
		t.Fatal(err)
	}
	alert := onlyAlert(t, app, "host_disk_full", "d")
	if _, err := Acknowledge(app, alert.Id, user.Id, "operator@example.com"); err != nil {
		t.Fatal(err)
	}

	// as severe as it was, or less: it stays acknowledged
	for _, severity := range []string{schema.SeverityWarning, schema.SeverityInfo} {
		if err := RaiseAlert(app, "host_disk_full", "d", "", severity, "still full"); err != nil {
			t.Fatal(err)
		}
		if got := onlyAlert(t, app, "host_disk_full", "d"); got.GetString("status") != schema.AlertAcknowledged ||
			got.GetString("acknowledged_severity") != schema.SeverityWarning {
			t.Fatalf("at %s: %v", severity, got.FieldsData())
		}
	}
	if logged := eventsOf(t, app, "alert.reopened"); len(logged) != 0 {
		t.Fatalf("%d events", len(logged))
	}

	if err := RaiseAlert(app, "host_disk_full", "d", "", schema.SeverityCritical, "97 % full"); err != nil {
		t.Fatal(err)
	}
	got := onlyAlert(t, app, "host_disk_full", "d")
	if got.Id != alert.Id || got.GetString("status") != schema.AlertOpen || got.GetString("severity") != schema.SeverityCritical ||
		got.GetString("acknowledged_by") != "" || got.GetString("acknowledged_label") != "" ||
		!got.GetDateTime("acknowledged_at").IsZero() || got.GetString("acknowledged_severity") != "" {
		t.Fatalf("open again: %v", got.FieldsData())
	}
	logged := eventsOf(t, app, "alert.reopened")
	if len(logged) != 1 || logged[0].GetString("severity") != schema.SeverityWarning ||
		logged[0].GetString("message") != "Open again, now critical: 97 % full" {
		t.Fatalf("the events: %v", logged)
	}

	// acknowledged again at critical: critical keeps it acknowledged
	if _, err := Acknowledge(app, alert.Id, user.Id, "operator@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := RaiseAlert(app, "host_disk_full", "d", "", schema.SeverityCritical, "98 % full"); err != nil {
		t.Fatal(err)
	}
	if got := onlyAlert(t, app, "host_disk_full", "d"); got.GetString("status") != schema.AlertAcknowledged {
		t.Fatalf("acknowledged at critical: %v", got.FieldsData())
	}

	// acknowledged without the severity, as through the dashboard: at the
	// severity it had
	collection, err := app.FindCollectionByNameOrId(schema.Alerts)
	if err != nil {
		t.Fatal(err)
	}
	dashboard := core.NewRecord(collection)
	dashboard.Load(map[string]any{"rule": "r", "target": "t", "severity": schema.SeverityWarning, "status": schema.AlertAcknowledged})
	if err := app.Save(dashboard); err != nil {
		t.Fatal(err)
	}
	if err := RaiseAlert(app, "r", "t", "", schema.SeverityWarning, "same"); err != nil {
		t.Fatal(err)
	}
	if got := onlyAlert(t, app, "r", "t"); got.GetString("status") != schema.AlertAcknowledged {
		t.Fatalf("at the severity it had: %v", got.FieldsData())
	}
	if err := RaiseAlert(app, "r", "t", "", schema.SeverityCritical, "worse"); err != nil {
		t.Fatal(err)
	}
	if got := onlyAlert(t, app, "r", "t"); got.GetString("status") != schema.AlertOpen {
		t.Fatalf("above it: %v", got.FieldsData())
	}
}

func TestResolveAlertResolvesAcknowledgedOnesToo(t *testing.T) {
	app := newApp(t)

	if err := RaiseAlert(app, "r", "t", "", schema.SeverityWarning, "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := Acknowledge(app, onlyAlert(t, app, "r", "t").Id, "", "superuser root@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := ResolveAlert(app, "r", "t"); err != nil {
		t.Fatal(err)
	}
	if got := onlyAlert(t, app, "r", "t"); got.GetString("status") != schema.AlertResolved || got.GetDateTime("resolved_at").IsZero() {
		t.Fatalf("resolved: %v", got.FieldsData())
	}
	// nothing to resolve is no error
	if err := ResolveAlert(app, "r", "t"); err != nil {
		t.Fatal(err)
	}
}

func TestResolveByID(t *testing.T) {
	app := newApp(t)

	if err := RaiseAlert(app, "audit_integrity", "audit_log", "", schema.SeverityCritical, "broken"); err != nil {
		t.Fatal(err)
	}
	alert := onlyAlert(t, app, "audit_integrity", "audit_log")

	record, err := ResolveByID(app, alert.Id, "admin@example.com")
	if err != nil || record.GetString("status") != schema.AlertResolved || record.GetDateTime("resolved_at").IsZero() {
		t.Fatalf("resolved: %v, %v", record, err)
	}
	if got := onlyAlert(t, app, "audit_integrity", "audit_log"); got.GetString("status") != schema.AlertResolved {
		t.Fatalf("stored: %v", got.FieldsData())
	}
	logged := eventsOf(t, app, "alert.resolved_manually")
	if len(logged) != 1 || logged[0].GetString("message") != "admin@example.com resolved: broken" ||
		logged[0].GetString("severity") != schema.SeverityInfo {
		t.Fatalf("the events: %v", logged)
	}

	// again: as it is
	at := record.GetString("resolved_at")
	record, err = ResolveByID(app, alert.Id, "admin@example.com")
	if err != nil || record.GetString("resolved_at") != at {
		t.Fatalf("again: %v, %v", record, err)
	}
	if logged := eventsOf(t, app, "alert.resolved_manually"); len(logged) != 1 {
		t.Fatalf("%d events", len(logged))
	}

	// if the problem persists, its producer raises a new alert
	if err := RaiseAlert(app, "audit_integrity", "audit_log", "", schema.SeverityCritical, "still broken"); err != nil {
		t.Fatal(err)
	}
	if records := alertsOf(t, app, "audit_integrity", "audit_log"); len(records) != 2 {
		t.Fatalf("%d alerts", len(records))
	}

	if _, err := ResolveByID(app, "nosuchalert0000", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing alert: %v", err)
	}
}

func TestSeverityRank(t *testing.T) {
	if SeverityRank(schema.SeverityInfo) >= SeverityRank(schema.SeverityWarning) ||
		SeverityRank(schema.SeverityWarning) >= SeverityRank(schema.SeverityCritical) || SeverityRank("") != -1 {
		t.Fatal("the order of the severities")
	}
}

// TestPruneAlertsRemovesOldResolvedOnesWithTheirDeliveries: resolved alerts
// are kept 90 days, and their deliveries go with them.
func TestPruneAlertsRemovesOldResolvedOnesWithTheirDeliveries(t *testing.T) {
	app := newApp(t)

	channels, err := app.FindCollectionByNameOrId(schema.NotificationChannels)
	if err != nil {
		t.Fatal(err)
	}
	channel := core.NewRecord(channels)
	channel.Load(map[string]any{"name": "hook", "kind": schema.ChannelWebhook, "enabled": true})
	if err := app.Save(channel); err != nil {
		t.Fatal(err)
	}
	alerts, err := app.FindCollectionByNameOrId(schema.Alerts)
	if err != nil {
		t.Fatal(err)
	}
	deliveries, err := app.FindCollectionByNameOrId(schema.AlertDeliveries)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	alert := func(target, status string, resolved time.Time) *core.Record {
		record := core.NewRecord(alerts)
		record.Load(map[string]any{"rule": "r", "target": target, "status": status})
		if !resolved.IsZero() {
			at, err := types.ParseDateTime(resolved)
			if err != nil {
				t.Fatal(err)
			}
			record.Set("resolved_at", at)
		}
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}
		for _, event := range []string{schema.DeliveryOpened, schema.DeliveryResolved} {
			delivery := core.NewRecord(deliveries)
			delivery.Load(map[string]any{"alert": record.Id, "channel": channel.Id, "event": event, "status": schema.DeliverySent})
			if err := app.Save(delivery); err != nil {
				t.Fatal(err)
			}
		}
		return record
	}
	old := alert("old", schema.AlertResolved, now.Add(-91*24*time.Hour))
	recent := alert("recent", schema.AlertResolved, now.Add(-89*24*time.Hour))
	// still open, whenever it was seen
	open := alert("open", schema.AlertOpen, time.Time{})
	// as no producer leaves it: resolved without a time stays
	timeless := alert("timeless", schema.AlertResolved, time.Time{})

	if err := PruneAlerts(app, AlertRetention); err != nil {
		t.Fatal(err)
	}

	if _, err := app.FindRecordById(schema.Alerts, old.Id); err == nil {
		t.Error("the old resolved alert stays")
	}
	for _, kept := range []*core.Record{recent, open, timeless} {
		if _, err := app.FindRecordById(schema.Alerts, kept.Id); err != nil {
			t.Errorf("%s was removed: %v", kept.GetString("target"), err)
		}
	}
	left, err := app.FindRecordsByFilter(schema.AlertDeliveries, "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 6 {
		t.Errorf("%d deliveries are left, not 6", len(left))
	}
	for _, delivery := range left {
		if delivery.GetString("alert") == old.Id {
			t.Error("a delivery of the removed alert stays")
		}
	}
}

// TestPruneAlertsGoesThroughBatches: more alerts than one batch holds are
// all removed.
func TestPruneAlertsGoesThroughBatches(t *testing.T) {
	app := newApp(t)

	resolved, err := types.ParseDateTime(time.Now().UTC().Add(-100 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	err = app.RunInTransaction(func(tx core.App) error {
		alerts, err := tx.FindCollectionByNameOrId(schema.Alerts)
		if err != nil {
			return err
		}
		for i := range pruneBatch + 7 {
			record := core.NewRecord(alerts)
			record.Load(map[string]any{"rule": "r", "target": "t", "status": schema.AlertResolved, "resolved_at": resolved,
				"message": time.Duration(i).String()})
			if err := tx.Save(record); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := PruneAlerts(app, AlertRetention); err != nil {
		t.Fatal(err)
	}
	if count, err := app.CountRecords(schema.Alerts); err != nil || count != 0 {
		t.Fatalf("%d alerts are left: %v", count, err)
	}
}
