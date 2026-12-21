package panel

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/oldbear24/PocketServerManager/internal/schema"
)

// alertsMigration is the file of the migration of notifications (#34).
const alertsMigration = "1775000000_alerts.go"

// alertsUnresolvedIndex is the alerts' unique index of what is not
// resolved, as SQLite has it.
const alertsUnresolvedIndex = "UNIQUE INDEX idx_alerts_unresolved ON alerts (rule, target) WHERE status != 'resolved'"

// checkAlertsSchema checks what the migration adds and changes, as #34's
// evaluation, delivery, routes and web parts code against it.
func checkAlertsSchema(t *testing.T, app core.App) {
	t.Helper()
	if schema.AlertRules != "alert_rules" || schema.NotificationChannels != "notification_channels" ||
		schema.AlertDeliveries != "alert_deliveries" || !slices.Equal(schema.Reserved, []string{"api_tokens"}) ||
		!slices.Equal(schema.ChannelKinds, []string{"email", "ntfy", "gotify", "webhook"}) ||
		!slices.Equal(schema.ChannelStates, []string{"unknown", "ok", "error"}) ||
		!slices.Equal(schema.DeliveryEvents, []string{"opened", "escalated", "resolved"}) ||
		!slices.Equal(schema.DeliveryStates, []string{"pending", "sending", "sent", "failed", "skipped", "uncertain"}) ||
		schema.ReasonAcknowledged != "acknowledged" || schema.ReasonResolvedBeforeSent != "resolved_before_sent" ||
		schema.ReasonRuleDisabled != "rule_disabled" || schema.ReasonChannelDisabled != "channel_disabled" ||
		schema.ReasonPanelStopped != "panel_stopped" || !slices.Equal(schema.Encrypted[schema.NotificationChannels], []string{"config"}) {
		t.Error("a name of the contract changed")
	}

	readRules := func(c *core.Collection, rule string) {
		t.Helper()
		if c.ListRule == nil || *c.ListRule != rule || c.ViewRule == nil || *c.ViewRule != rule {
			t.Errorf("%s's read rules: %v, %v", c.Name, c.ListRule, c.ViewRule)
		}
		if c.CreateRule != nil || c.UpdateRule != nil || c.DeleteRule != nil {
			t.Errorf("the API may write %s", c.Name)
		}
	}
	selectOf := func(c *core.Collection, name string, required bool, values []string) {
		t.Helper()
		field, ok := c.Fields.GetByName(name).(*core.SelectField)
		if !ok || field.Required != required || field.MaxSelect != 1 || !slices.Equal(field.Values, values) {
			t.Errorf("%s.%s takes %#v", c.Name, name, c.Fields.GetByName(name))
		}
	}
	text := func(c *core.Collection, name string, max int, hidden bool) *core.TextField {
		t.Helper()
		field := textField(t, c, name)
		if field.Max != max || field.Hidden != hidden {
			t.Errorf("%s.%s: max %d, hidden %v", c.Name, name, field.Max, field.Hidden)
		}
		return field
	}
	relation := func(c *core.Collection, name, to string, required bool, maxSelect int, cascade bool) {
		t.Helper()
		target, err := app.FindCollectionByNameOrId(to)
		if err != nil {
			t.Fatal(err)
		}
		field, ok := c.Fields.GetByName(name).(*core.RelationField)
		if !ok || field.CollectionId != target.Id || field.Required != required || field.MaxSelect != maxSelect || field.CascadeDelete != cascade {
			t.Errorf("%s.%s is %#v", c.Name, name, c.Fields.GetByName(name))
		}
	}

	alerts, err := app.FindCollectionByNameOrId(schema.Alerts)
	if err != nil {
		t.Fatal(err)
	}
	readRules(alerts, schema.RuleViewer)
	checkFieldTypes(t, alerts, map[string]string{
		"rule": core.FieldTypeText, "target": core.FieldTypeText, "host": core.FieldTypeRelation,
		"severity": core.FieldTypeSelect, "status": core.FieldTypeSelect, "first_seen": core.FieldTypeDate,
		"last_seen": core.FieldTypeDate, "resolved_at": core.FieldTypeDate, "message": core.FieldTypeText,
		"acknowledged_by": core.FieldTypeRelation,
		// #34
		"data": core.FieldTypeJSON, "acknowledged_at": core.FieldTypeDate, "acknowledged_label": core.FieldTypeText,
		"acknowledged_severity": core.FieldTypeSelect,
	}, true)
	if field := alerts.Fields.GetByName("data").(*core.JSONField); field.MaxSize != 4096 {
		t.Errorf("data holds %d bytes", field.MaxSize)
	}
	text(alerts, "acknowledged_label", 255, false)
	selectOf(alerts, "acknowledged_severity", false, []string{"info", "warning", "critical"})
	relation(alerts, "acknowledged_by", schema.Users, false, 1, false)
	checkIndexes(t, app, schema.Alerts, alertsUnresolvedIndex,
		// the index of before stays
		"INDEX idx_alerts_rule_target_status ON alerts (rule, target, status)")

	channels, err := app.FindCollectionByNameOrId(schema.NotificationChannels)
	if err != nil {
		t.Fatalf("no notification_channels: %v", err)
	}
	readRules(channels, schema.RuleAdmin)
	checkFieldTypes(t, channels, map[string]string{
		"name": core.FieldTypeText, "kind": core.FieldTypeSelect, "enabled": core.FieldTypeBool,
		"min_severity": core.FieldTypeSelect, "send_resolved": core.FieldTypeBool, "allow_private": core.FieldTypeBool,
		"summary": core.FieldTypeText, "quiet_from": core.FieldTypeText, "quiet_to": core.FieldTypeText,
		"quiet_tz": core.FieldTypeText, "config": core.FieldTypeText, "status": core.FieldTypeSelect,
		"last_error": core.FieldTypeText, "last_sent_at": core.FieldTypeDate, "last_test_at": core.FieldTypeDate,
	}, true)
	if name := text(channels, "name", 100, false); !name.Required {
		t.Error("a channel needs a name")
	}
	selectOf(channels, "kind", true, []string{"email", "ntfy", "gotify", "webhook"})
	selectOf(channels, "min_severity", false, []string{"info", "warning", "critical"})
	selectOf(channels, "status", false, []string{"unknown", "ok", "error"})
	text(channels, "summary", 512, false)
	text(channels, "quiet_tz", 64, false)
	text(channels, "config", 1<<21, true)
	text(channels, "last_error", 512, false)
	for _, name := range []string{"quiet_from", "quiet_to"} {
		field := text(channels, name, 5, false)
		for value, valid := range map[string]bool{"": true, "00:00": true, "22:30": true, "23:59": true, "07:05": true,
			"24:00": false, "7:05": false, "12:60": false, "12:5": false, " 12:00": false} {
			if err := field.ValidatePlainValue(value); (err == nil) != valid {
				t.Errorf("%s %q: %v", name, value, err)
			}
		}
	}
	checkIndexes(t, app, schema.NotificationChannels, "UNIQUE INDEX idx_notification_channels_name ON notification_channels (name)")

	rules, err := app.FindCollectionByNameOrId(schema.AlertRules)
	if err != nil {
		t.Fatalf("no alert_rules: %v", err)
	}
	readRules(rules, schema.RuleViewer)
	checkFieldTypes(t, rules, map[string]string{
		"kind": core.FieldTypeSelect, "enabled": core.FieldTypeBool, "notify_after_s": core.FieldTypeNumber,
		"params": core.FieldTypeJSON, "channels": core.FieldTypeRelation,
	}, true)
	selectOf(rules, "kind", true, []string{
		"agent_offline", "host_cpu_high", "host_disk_full", "container_restart_loop",
		"certificate_expiring", "certificate_failed", "backup_failed", "dns_provider_failed", "other",
	})
	if field := rules.Fields.GetByName("notify_after_s").(*core.NumberField); !field.OnlyInt || field.Min == nil || *field.Min != 0 ||
		field.Max == nil || *field.Max != 86400 {
		t.Errorf("notify_after_s takes %#v", field)
	}
	if field := rules.Fields.GetByName("params").(*core.JSONField); field.MaxSize != 2048 {
		t.Errorf("params holds %d bytes", field.MaxSize)
	}
	relation(rules, "channels", schema.NotificationChannels, false, 20, false)
	checkIndexes(t, app, schema.AlertRules, "UNIQUE INDEX idx_alert_rules_kind ON alert_rules (kind)")

	// one per kind, as seeded: enabled, the kind's delay and thresholds,
	// no channel; alertrules' tests check that they are its defaults
	seeded, err := app.FindRecordsByFilter(schema.AlertRules, "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(seeded) != 9 {
		t.Errorf("%d rules are seeded", len(seeded))
	}
	for kind, want := range map[string]string{
		"agent_offline":          `{}`,
		"host_cpu_high":          `{"minutes":10,"percent":90}`,
		"host_disk_full":         `{"critical_percent":95,"percent":85}`,
		"container_restart_loop": `{"minutes":10,"restarts":3}`,
		"certificate_expiring":   `{"critical_days":7,"days":14}`,
		"certificate_failed":     `{}`,
		"backup_failed":          `{}`,
		"dns_provider_failed":    `{}`,
		"other":                  `{}`,
	} {
		record, err := app.FindFirstRecordByData(schema.AlertRules, "kind", kind)
		if err != nil {
			t.Errorf("no rule of %s: %v", kind, err)
			continue
		}
		after := 0
		if kind == "agent_offline" {
			after = 120
		}
		if !record.GetBool("enabled") || record.GetInt("notify_after_s") != after || len(record.GetStringSlice("channels")) != 0 {
			t.Errorf("the rule of %s: %v", kind, record.FieldsData())
		}
		params := map[string]any{}
		if err := json.Unmarshal([]byte(record.GetString("params")), &params); err != nil {
			t.Errorf("%s's params: %v", kind, err)
		}
		// as JSON writes a map, its keys sorted
		if got, err := json.Marshal(params); err != nil || string(got) != want {
			t.Errorf("%s's params are %s, not %s", kind, got, want)
		}
	}

	deliveries, err := app.FindCollectionByNameOrId(schema.AlertDeliveries)
	if err != nil {
		t.Fatalf("no alert_deliveries: %v", err)
	}
	readRules(deliveries, schema.RuleAdmin)
	checkFieldTypes(t, deliveries, map[string]string{
		"alert": core.FieldTypeRelation, "channel": core.FieldTypeRelation, "event": core.FieldTypeSelect,
		"status": core.FieldTypeSelect, "severity": core.FieldTypeSelect, "attempts": core.FieldTypeNumber,
		"next_attempt": core.FieldTypeDate, "claimed_at": core.FieldTypeDate, "sent_at": core.FieldTypeDate,
		"reason": core.FieldTypeText, "error": core.FieldTypeText,
	}, true)
	relation(deliveries, "alert", schema.Alerts, true, 1, true)
	relation(deliveries, "channel", schema.NotificationChannels, true, 1, true)
	selectOf(deliveries, "event", true, []string{"opened", "escalated", "resolved"})
	selectOf(deliveries, "status", false, []string{"pending", "sending", "sent", "failed", "skipped", "uncertain"})
	selectOf(deliveries, "severity", false, []string{"info", "warning", "critical"})
	if field := deliveries.Fields.GetByName("attempts").(*core.NumberField); !field.OnlyInt {
		t.Error("attempts are no whole number")
	}
	text(deliveries, "reason", 64, false)
	text(deliveries, "error", 512, false)
	checkIndexes(t, app, schema.AlertDeliveries,
		"UNIQUE INDEX idx_alert_deliveries_unique ON alert_deliveries (alert, channel, event)",
		"INDEX idx_alert_deliveries_due ON alert_deliveries (status, next_attempt)",
		"INDEX idx_alert_deliveries_channel ON alert_deliveries (channel, created)",
	)

	// the audit covers channels by name, without what their sends did, and
	// rules by kind; neither alerts nor deliveries
	audited := map[string]schema.AuditedCollection{}
	for _, collection := range schema.Audited {
		audited[collection.Name] = collection
	}
	if c := audited[schema.NotificationChannels]; c.Label != "name" ||
		!slices.Equal(c.Ignore, []string{"status", "last_error", "last_sent_at", "last_test_at"}) {
		t.Errorf("the audit of channels: %#v", c)
	}
	if c := audited[schema.AlertRules]; c.Label != "kind" || len(c.Ignore) != 0 {
		t.Errorf("the audit of rules: %#v", c)
	}
	for _, name := range []string{schema.Alerts, schema.AlertDeliveries} {
		if _, ok := audited[name]; ok {
			t.Errorf("%s is audited", name)
		}
	}
}

// TestTheAlertsMigrationAppliesToAFreshDatabase: a new panel has the
// collections of notifications, the alerts' new fields and index, and a
// rule of each kind.
func TestTheAlertsMigrationAppliesToAFreshDatabase(t *testing.T) {
	// it migrates an app of its own from the start, the slowest work of
	// the package under the race detector: beside the other such tests
	t.Parallel()
	app := bootMigrationPanel(t)
	if err := app.RunAllMigrations(); err != nil {
		t.Fatalf("the migrations of a fresh install fail: %v", err)
	}
	checkAlertsSchema(t, app)

	// the rules are audited: their seeding too
	entries, err := app.FindRecordsByFilter(schema.AuditLog, "collection = {:c}", "", 0, 0, map[string]any{"c": schema.AlertRules})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 9 {
		t.Errorf("%d audit entries of the seeded rules", len(entries))
	}
	for _, entry := range entries {
		if entry.GetString("action") != "create" {
			t.Errorf("the seeding is audited as %s", entry.GetString("action"))
		}
	}
}

// TestTheAlertsMigrationAppliesOverOverview: a panel migrated through #33's
// migration, with two alerts of one rule and target that are not resolved,
// keeps the newest of them, resolves the others and takes the index; its
// revert removes what it added and keeps the alerts; it applies again.
func TestTheAlertsMigrationAppliesOverOverview(t *testing.T) {
	// it migrates an app of its own from the start, the slowest work of
	// the package under the race detector: beside the other such tests
	t.Parallel()
	app := bootMigrationPanel(t)
	if _, err := core.NewMigrationsRunner(app, migrationsBefore(t, alertsMigration)).Up(); err != nil {
		t.Fatalf("the migrations through 1774000000 fail: %v", err)
	}
	if _, err := app.FindCollectionByNameOrId(schema.NotificationChannels); err == nil {
		t.Fatal("notification_channels exists before the migration")
	}

	collection, err := app.FindCollectionByNameOrId(schema.Alerts)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	alert := func(rule, target, status string, seen time.Duration) *core.Record {
		t.Helper()
		record := core.NewRecord(collection)
		at, err := types.ParseDateTime(now.Add(-seen))
		if err != nil {
			t.Fatal(err)
		}
		record.Load(map[string]any{"rule": rule, "target": target, "status": status, "severity": schema.SeverityWarning,
			"first_seen": at, "last_seen": at, "message": rule + " " + target})
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}
		return record
	}
	// as a race of two producers left them, with an acknowledged one and
	// one without a status, as the records API could have saved
	older := alert("backup_failed", "job:target", schema.AlertOpen, 3*time.Hour)
	acknowledged := alert("backup_failed", "job:target", schema.AlertAcknowledged, 2*time.Hour)
	newest := alert("backup_failed", "job:target", schema.AlertOpen, time.Hour)
	statusless := alert("backup_failed", "job:target", "", 4*time.Hour)
	resolved := alert("backup_failed", "job:target", schema.AlertResolved, 30*time.Minute)
	single := alert("agent_offline", "h1", schema.AlertOpen, 5*time.Hour)
	otherTarget := alert("backup_failed", "job:other", schema.AlertOpen, 6*time.Hour)

	if err := app.RunAllMigrations(); err != nil {
		t.Fatalf("the migration fails over #33's: %v", err)
	}
	checkAlertsSchema(t, app)

	for _, tc := range []struct {
		record *core.Record
		status string
	}{
		{newest, schema.AlertOpen},
		{older, schema.AlertResolved},
		{acknowledged, schema.AlertResolved},
		{statusless, schema.AlertResolved},
		{resolved, schema.AlertResolved},
		{single, schema.AlertOpen},
		{otherTarget, schema.AlertOpen},
	} {
		got, err := app.FindRecordById(schema.Alerts, tc.record.Id)
		if err != nil {
			t.Fatal(err)
		}
		if got.GetString("status") != tc.status || got.GetString("message") != tc.record.GetString("message") ||
			got.GetString("first_seen") != tc.record.GetString("first_seen") {
			t.Errorf("%s (%s): %v", tc.record.GetString("message"), tc.record.GetString("status"), got.FieldsData())
		}
		collapsed := tc.record.GetString("status") != schema.AlertResolved && tc.status == schema.AlertResolved
		if collapsed && got.GetDateTime("resolved_at").IsZero() {
			t.Errorf("%s was resolved without a time", tc.record.Id)
		}
		if !collapsed && got.GetString("resolved_at") != tc.record.GetString("resolved_at") {
			t.Errorf("%s's resolved_at changed", tc.record.Id)
		}
	}

	// the index refuses a second one now
	second := core.NewRecord(collection)
	second.Load(map[string]any{"rule": "backup_failed", "target": "job:target", "status": schema.AlertOpen})
	if err := app.Save(second); err == nil {
		t.Fatal("a second open alert of a rule and target is saved")
	}

	later := migrationsFrom(t, alertsMigration)
	reverted, err := core.NewMigrationsRunner(app, core.AppMigrations).Down(len(later))
	if err != nil || !slices.Equal(reverted, later) {
		t.Fatalf("reverting: %v, %v", reverted, err)
	}
	for _, name := range []string{schema.AlertRules, schema.NotificationChannels, schema.AlertDeliveries} {
		if _, err := app.FindCollectionByNameOrId(name); err == nil {
			t.Errorf("%s stays after the revert", name)
		}
	}
	collection, err = app.FindCollectionByNameOrId(schema.Alerts)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"data", "acknowledged_at", "acknowledged_label", "acknowledged_severity"} {
		if collection.Fields.GetByName(name) != nil {
			t.Errorf("alerts.%s stays after the revert", name)
		}
	}
	if collection.Fields.GetByName("acknowledged_by") == nil {
		t.Error("the revert removed acknowledged_by, which the first migration made")
	}
	for _, index := range collection.Indexes {
		if strings.Contains(index, "idx_alerts_unresolved") {
			t.Errorf("the index %s stays after the revert", index)
		}
	}
	var indexes int
	if err := app.DB().NewQuery("SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_alerts_unresolved'").Row(&indexes); err != nil || indexes != 0 {
		t.Errorf("SQLite keeps the index: %d, %v", indexes, err)
	}
	if count, err := app.CountRecords(schema.Alerts); err != nil || count != 7 {
		t.Errorf("the revert left %d alerts: %v", count, err)
	}

	if err := app.RunAllMigrations(); err != nil {
		t.Fatalf("the migration does not apply again: %v", err)
	}
	checkAlertsSchema(t, app)
}
