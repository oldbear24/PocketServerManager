package migrations

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/oldbear24/PocketServerManager/internal/schema"
)

func init() {
	m.Register(upAlerts, downAlerts)
}

// alertsUnresolvedIndex allows one alert per rule and target that is not
// resolved.
const alertsUnresolvedIndex = "idx_alerts_unresolved"

// alertsFields are the fields the migration adds to alerts.
var alertsFields = []string{"data", "acknowledged_at", "acknowledged_label", "acknowledged_severity"}

// alertKinds are the kinds of alert rules as the migration made them, in
// the order alertrules.Kinds has them, which its tests compare.
var alertKinds = []string{
	"agent_offline", "host_cpu_high", "host_disk_full", "container_restart_loop",
	"certificate_expiring", "certificate_failed", "backup_failed", "dns_provider_failed", "other",
}

// alertSeeds are the rules the migration seeds, one per kind: enabled, with
// the delay and the thresholds alertrules.DefaultRule gives, as of the
// migration.
var alertSeeds = map[string]struct {
	notifyAfter int
	params      map[string]any
}{
	// a restart of a server or its agent says nothing
	"agent_offline":          {120, map[string]any{}},
	"host_cpu_high":          {0, map[string]any{"percent": 90, "minutes": 10}},
	"host_disk_full":         {0, map[string]any{"percent": 85, "critical_percent": 95}},
	"container_restart_loop": {0, map[string]any{"restarts": 3, "minutes": 10}},
	"certificate_expiring":   {0, map[string]any{"days": 14, "critical_days": 7}},
	"certificate_failed":     {0, map[string]any{}},
	"backup_failed":          {0, map[string]any{}},
	"dns_provider_failed":    {0, map[string]any{}},
	"other":                  {0, map[string]any{}},
}

// upAlerts adds notifications of alerts (#34). An alert gains the facts its
// text is made of, and who acknowledged it at which severity; the database
// keeps one alert per rule and target that is not resolved, which
// events.Raise relied on without it. Channels say where notifications go and
// are written through the panel's routes only, which seal their
// configuration; a rule per kind of alert holds its thresholds, its delay and
// its channels; deliveries are the outbox and the ledger of what was sent.
func upAlerts(app core.App) error {
	alerts, err := app.FindCollectionByNameOrId(schema.Alerts)
	if err != nil {
		return err
	}

	// two alerts of a rule and target that are not resolved were possible,
	// as finding the open one and adding one were not atomic: the newest
	// stays, the others are resolved, before the index refuses them
	now := types.NowDateTime().String()
	if _, err := app.DB().NewQuery(`UPDATE {{` + schema.Alerts + `}}
		SET [[status]] = {:resolved}, [[resolved_at]] = {:now}, [[updated]] = {:now}
		WHERE [[status]] != {:resolved} AND [[id]] NOT IN (
			SELECT [[id]] FROM (
				SELECT [[id]], ROW_NUMBER() OVER (
					PARTITION BY [[rule]], [[target]] ORDER BY [[last_seen]] DESC, [[updated]] DESC, [[id]] DESC
				) AS [[n]]
				FROM {{` + schema.Alerts + `}} WHERE [[status]] != {:resolved}
			) WHERE [[n]] = 1
		)`).Bind(dbx.Params{"resolved": schema.AlertResolved, "now": now}).Execute(); err != nil {
		return err
	}

	alerts.Fields.Add(
		// facts the UI translates, such as percent, threshold and minutes:
		// no secret
		&core.JSONField{Name: "data", MaxSize: 4096},
		&core.DateField{Name: "acknowledged_at"},
		// who acknowledged it, as requester() names them: a superuser has no
		// users id
		&core.TextField{Name: "acknowledged_label", Max: 255},
		// the severity it was acknowledged at: a higher one opens it again
		&core.SelectField{Name: "acknowledged_severity", MaxSelect: 1, Values: schema.Severities},
	)
	alerts.AddIndex(alertsUnresolvedIndex, true, "rule, target", "status != 'resolved'")
	if err := app.Save(alerts); err != nil {
		return err
	}

	// written through the panel's routes only, which seal config, as those
	// of the DNS providers
	channels := newCollection(schema.NotificationChannels, access{list: schema.RuleAdmin, view: schema.RuleAdmin})
	channels.Fields.Add(
		&core.TextField{Name: "name", Required: true, Max: 100},
		&core.SelectField{Name: "kind", Required: true, MaxSelect: 1, Values: schema.ChannelKinds},
		&core.BoolField{Name: "enabled"},
		// the least severity it is told of an alert's opening
		&core.SelectField{Name: "min_severity", MaxSelect: 1, Values: schema.Severities},
		&core.BoolField{Name: "send_resolved"},
		// it may reach private addresses, such as a Gotify on the LAN; never
		// loopback nor link-local
		&core.BoolField{Name: "allow_private"},
		// where it sends, to show: the recipients of an e-mail channel,
		// scheme://host[:port] of the others; never a path, a query, a topic
		// or a token
		&core.TextField{Name: "summary", Max: 512},
		// quiet hours, HH:MM in quiet_tz; both empty, or equal, is none
		&core.TextField{Name: "quiet_from", Max: 5, Pattern: `^([01]\d|2[0-3]):[0-5]\d$`},
		&core.TextField{Name: "quiet_to", Max: 5, Pattern: `^([01]\d|2[0-3]):[0-5]\d$`},
		&core.TextField{Name: "quiet_tz", Max: 64},
		// the JSON of its kind: recipients, URL, topic, token, password,
		// the webhook's secret
		&core.TextField{Name: "config", Max: maxSealed, Hidden: true},
		&core.SelectField{Name: "status", MaxSelect: 1, Values: schema.ChannelStates},
		// redacted: no URL, topic, token nor password
		&core.TextField{Name: "last_error", Max: 512},
		&core.DateField{Name: "last_sent_at"},
		&core.DateField{Name: "last_test_at"},
	)
	channels.AddIndex("idx_notification_channels_name", true, "name", "")
	if err := app.Save(channels); err != nil {
		return err
	}

	// one per kind, seeded here; the panel's route changes them, and none
	// is added or removed
	rules := newCollection(schema.AlertRules, access{list: schema.RuleViewer, view: schema.RuleViewer})
	rules.Fields.Add(
		&core.SelectField{Name: "kind", Required: true, MaxSelect: 1, Values: alertKinds},
		&core.BoolField{Name: "enabled"},
		&core.NumberField{Name: "notify_after_s", OnlyInt: true, Min: types.Pointer(0.0), Max: types.Pointer(86400.0)},
		&core.JSONField{Name: "params", MaxSize: 2048},
		// a channel's removal takes it out of the rules itself, in the
		// transaction that removes it
		&core.RelationField{Name: "channels", CollectionId: channels.Id, MaxSelect: 20},
	)
	rules.AddIndex("idx_alert_rules_kind", true, "kind", "")
	if err := app.Save(rules); err != nil {
		return err
	}
	for _, kind := range alertKinds {
		seed := alertSeeds[kind]
		record := core.NewRecord(rules)
		record.Set("kind", kind)
		record.Set("enabled", true)
		record.Set("notify_after_s", seed.notifyAfter)
		record.Set("params", seed.params)
		record.Set("channels", []string{})
		if err := app.Save(record); err != nil {
			return err
		}
	}

	// the panel writes them alone; admins read them, as the Channels tab
	// shows each channel's recent deliveries
	deliveries := newCollection(schema.AlertDeliveries, access{list: schema.RuleAdmin, view: schema.RuleAdmin})
	deliveries.Fields.Add(
		&core.RelationField{Name: "alert", Required: true, CollectionId: alerts.Id, MaxSelect: 1, CascadeDelete: true},
		&core.RelationField{Name: "channel", Required: true, CollectionId: channels.Id, MaxSelect: 1, CascadeDelete: true},
		&core.SelectField{Name: "event", Required: true, MaxSelect: 1, Values: schema.DeliveryEvents},
		&core.SelectField{Name: "status", MaxSelect: 1, Values: schema.DeliveryStates},
		// what was, or will be, announced
		&core.SelectField{Name: "severity", MaxSelect: 1, Values: schema.Severities},
		&core.NumberField{Name: "attempts", OnlyInt: true},
		&core.DateField{Name: "next_attempt"},
		&core.DateField{Name: "claimed_at"},
		&core.DateField{Name: "sent_at"},
		// why it was skipped or is uncertain (schema.Reason*)
		&core.TextField{Name: "reason", Max: 64},
		// redacted, as the channel's last_error
		&core.TextField{Name: "error", Max: 512},
	)
	// a channel is told each event of an alert once, whatever restarts
	deliveries.AddIndex("idx_alert_deliveries_unique", true, "alert, channel, event", "")
	deliveries.AddIndex("idx_alert_deliveries_due", false, "status, next_attempt", "")
	deliveries.AddIndex("idx_alert_deliveries_channel", false, "channel, created", "")
	return app.Save(deliveries)
}

func downAlerts(app core.App) error {
	// the deliveries and the rules first: they refer to the channels
	for _, name := range []string{schema.AlertDeliveries, schema.AlertRules, schema.NotificationChannels} {
		collection, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			return err
		}
		if err := app.Delete(collection); err != nil {
			return err
		}
	}

	alerts, err := app.FindCollectionByNameOrId(schema.Alerts)
	if err != nil {
		return err
	}
	alerts.RemoveIndex(alertsUnresolvedIndex)
	for _, name := range alertsFields {
		alerts.Fields.RemoveByName(name)
	}
	return app.Save(alerts)
}
