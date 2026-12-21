// Package events writes the timeline of hosts and resources, and opens,
// acknowledges and resolves alerts.
package events

import (
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/oldbear24/PocketServerManager/internal/schema"
)

// Log adds an entry to the events collection. A failure here is logged and never
// breaks the operation being recorded.
func Log(app core.App, host, kind, severity, message string, data map[string]any) {
	collection, err := app.FindCachedCollectionByNameOrId(schema.Events)
	if err != nil {
		slog.Error("failed to log an event", "kind", kind, "error", err)
		return
	}

	record := core.NewRecord(collection)
	record.Set("host", host)
	record.Set("kind", kind)
	record.Set("severity", severity)
	record.Set("message", message)
	if data != nil {
		record.Set("data", data)
	}

	if err := app.Save(record); err != nil {
		slog.Error("failed to log an event", "kind", kind, "error", err)
	}
}

// Alert is a problem as its producer raises it.
type Alert struct {
	// Rule and Target name the problem: at most one alert of a rule and
	// target is not resolved.
	Rule   string
	Target string
	// Host is the server the alert is about, if any: removing the server
	// removes its alerts.
	Host     string
	Severity string
	Message  string
	// Data are facts the UI translates the alert with, such as percent,
	// threshold and minutes; never a secret. Nil keeps what the open alert
	// holds.
	Data map[string]any
	// At is when the problem was seen, which stamps last_seen, and
	// first_seen of a new alert; zero is now.
	At time.Time
}

// ErrResolved is Acknowledge's answer for an alert that is resolved.
var ErrResolved = errors.New("the alert is already resolved")

// ErrNotFound is the answer for an alert that does not exist.
var ErrNotFound = errors.New("the alert does not exist")

// Raise opens an alert for its rule and target, or refreshes the one that is
// not resolved, so that a problem that lasts never produces more than one
// alert. The refreshed alert takes the new message, severity and last_seen,
// and the new data when there are any. An acknowledged alert whose severity
// rises above the one it was acknowledged at is open again.
//
// The find and the save are one transaction, which nests into the caller's
// when app is its transaction; the partial unique index on rule and target
// backs it, and an insert it refuses is retried once as a refresh.
func Raise(app core.App, alert Alert) error {
	err := app.RunInTransaction(func(tx core.App) error { return raise(tx, alert) })
	if isUniqueConflict(err) {
		// another writer opened it between the find and the insert
		err = app.RunInTransaction(func(tx core.App) error { return raise(tx, alert) })
	}
	return err
}

// RaiseAlert raises an alert without data, seen now: see Raise.
func RaiseAlert(app core.App, rule, target, host, severity, message string) error {
	return Raise(app, Alert{Rule: rule, Target: target, Host: host, Severity: severity, Message: message})
}

func raise(app core.App, alert Alert) error {
	at := alert.At
	if at.IsZero() {
		at = time.Now()
	}
	seen, err := types.ParseDateTime(at.UTC())
	if err != nil {
		return err
	}

	open, err := unresolvedAlerts(app, alert.Rule, alert.Target)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		record := open[0]
		before := record.GetString("severity")
		record.Set("last_seen", seen)
		record.Set("message", alert.Message)
		// a problem that grows, as a certificate closer to its expiry
		record.Set("severity", alert.Severity)
		if alert.Data != nil {
			record.Set("data", alert.Data)
		}

		reopened := false
		if record.GetString("status") == schema.AlertAcknowledged {
			acknowledged := record.GetString("acknowledged_severity")
			if acknowledged == "" {
				// acknowledged without it, as through the dashboard: at the
				// severity it had
				acknowledged = before
			}
			if SeverityRank(alert.Severity) > SeverityRank(acknowledged) {
				record.Set("status", schema.AlertOpen)
				clearAcknowledgement(record)
				reopened = true
			}
		}
		if err := app.Save(record); err != nil {
			return err
		}
		if reopened {
			Log(app, record.GetString("host"), "alert.reopened", schema.SeverityWarning,
				truncate("Open again, now "+alert.Severity+": "+alert.Message, maxEventMessage), alertData(record))
		}
		return nil
	}

	collection, err := app.FindCachedCollectionByNameOrId(schema.Alerts)
	if err != nil {
		return err
	}

	record := core.NewRecord(collection)
	record.Set("rule", alert.Rule)
	record.Set("target", alert.Target)
	record.Set("host", alert.Host)
	record.Set("severity", alert.Severity)
	record.Set("status", schema.AlertOpen)
	record.Set("first_seen", seen)
	record.Set("last_seen", seen)
	record.Set("message", alert.Message)
	if alert.Data != nil {
		record.Set("data", alert.Data)
	}

	return app.Save(record)
}

// isUniqueConflict reports whether a save was refused by a unique index, as
// PocketBase reports it.
func isUniqueConflict(err error) bool {
	if err == nil {
		return false
	}
	var fields validation.Errors
	if errors.As(err, &fields) {
		for _, name := range []string{"rule", "target"} {
			var field validation.Error
			if errors.As(fields[name], &field) && field.Code() == "validation_not_unique" {
				return true
			}
		}
	}
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint failed")
}

// ResolveAlert closes the alert of a rule and target that is not resolved,
// open or acknowledged, if there is one; in one transaction, which nests into
// the caller's. When there is none it only reads, as before #34: most calls
// find nothing, and need no hold of the database's one writer.
func ResolveAlert(app core.App, rule, target string) error {
	open, err := unresolvedAlerts(app, rule, target)
	if err != nil || len(open) == 0 {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		open, err := unresolvedAlerts(tx, rule, target)
		if err != nil {
			return err
		}

		for _, alert := range open {
			alert.Set("status", schema.AlertResolved)
			alert.Set("resolved_at", types.NowDateTime())
			if err := tx.Save(alert); err != nil {
				return err
			}
		}

		return nil
	})
}

// Acknowledge marks an open alert as acknowledged by someone: actorID is
// their users id, empty for a superuser, and label names them, as the
// panel's requester() does. It keeps the severity it was acknowledged at,
// which a rise of the alert's severity goes past to open it again. An
// alert already acknowledged stays as it is; a resolved one gives
// ErrResolved, with the record; one that does not exist ErrNotFound.
func Acknowledge(app core.App, id, actorID, label string) (*core.Record, error) {
	var acknowledged *core.Record
	err := app.RunInTransaction(func(tx core.App) error {
		record, err := findAlert(tx, id)
		if err != nil {
			return err
		}
		acknowledged = record
		switch record.GetString("status") {
		case schema.AlertResolved:
			return ErrResolved
		case schema.AlertAcknowledged:
			return nil
		}

		record.Set("status", schema.AlertAcknowledged)
		record.Set("acknowledged_by", actorID)
		record.Set("acknowledged_at", types.NowDateTime())
		record.Set("acknowledged_label", truncate(label, maxLabel))
		record.Set("acknowledged_severity", record.GetString("severity"))
		if err := tx.Save(record); err != nil {
			return err
		}
		Log(tx, record.GetString("host"), "alert.acknowledged", schema.SeverityInfo,
			truncate(label+" acknowledged: "+record.GetString("message"), maxEventMessage), alertData(record))
		return nil
	})
	if err != nil && !errors.Is(err, ErrResolved) {
		return nil, err
	}
	return acknowledged, err
}

// ResolveByID resolves an alert by hand, open or acknowledged, as an admin
// does for one whose producer never resolves it, such as audit_integrity;
// label names who did. If the problem persists, its producer raises a new
// alert. A resolved alert stays as it is; one that does not exist gives
// ErrNotFound.
func ResolveByID(app core.App, id, label string) (*core.Record, error) {
	var resolved *core.Record
	err := app.RunInTransaction(func(tx core.App) error {
		record, err := findAlert(tx, id)
		if err != nil {
			return err
		}
		resolved = record
		if record.GetString("status") == schema.AlertResolved {
			return nil
		}

		record.Set("status", schema.AlertResolved)
		record.Set("resolved_at", types.NowDateTime())
		if err := tx.Save(record); err != nil {
			return err
		}
		Log(tx, record.GetString("host"), "alert.resolved_manually", schema.SeverityInfo,
			truncate(label+" resolved: "+record.GetString("message"), maxEventMessage), alertData(record))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resolved, nil
}

// SeverityRank orders the severities: info 0, warning 1, critical 2, and -1
// for anything else.
func SeverityRank(severity string) int {
	switch severity {
	case schema.SeverityInfo:
		return 0
	case schema.SeverityWarning:
		return 1
	case schema.SeverityCritical:
		return 2
	}
	return -1
}

func findAlert(app core.App, id string) (*core.Record, error) {
	record, err := app.FindRecordById(schema.Alerts, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return record, err
}

func clearAcknowledgement(record *core.Record) {
	record.Set("acknowledged_by", "")
	record.Set("acknowledged_at", "")
	record.Set("acknowledged_label", "")
	record.Set("acknowledged_severity", "")
}

// alertData names an alert in the data of an event about it.
func alertData(record *core.Record) map[string]any {
	return map[string]any{"alert": record.Id, "rule": record.GetString("rule"), "target": record.GetString("target")}
}

func unresolvedAlerts(app core.App, rule, target string) ([]*core.Record, error) {
	records := []*core.Record{}
	err := app.RecordQuery(schema.Alerts).
		AndWhere(dbx.HashExp{"rule": rule, "target": target}).
		AndWhere(dbx.NewExp("[[status]] != {:resolved}", dbx.Params{"resolved": schema.AlertResolved})).
		OrderBy("last_seen DESC").
		All(&records)
	return records, err
}

const (
	// maxEventMessage is events.message's length.
	maxEventMessage = 2048
	// maxLabel is alerts.acknowledged_label's.
	maxLabel = 255
)

// truncate cuts text to at most limit characters.
func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

// Prune removes events older than the retention period.
func Prune(app core.App, retention time.Duration) error {
	cutoff, err := types.ParseDateTime(time.Now().UTC().Add(-retention))
	if err != nil {
		return err
	}

	_, err = app.DB().NewQuery("DELETE FROM {{" + schema.Events + "}} WHERE [[created]] < {:cutoff}").
		Bind(dbx.Params{"cutoff": cutoff.String()}).Execute()

	return err
}

// AlertRetention is how long a resolved alert is kept, with its deliveries.
const AlertRetention = 90 * 24 * time.Hour

// pruneBatch is how many alerts PruneAlerts removes in one transaction.
const pruneBatch = 500

// PruneAlerts removes the alerts resolved longer ago than retention, with
// their deliveries: each record is deleted on its own, so that its
// deliveries go with it, in batches of 500.
func PruneAlerts(app core.App, retention time.Duration) error {
	cutoff, err := types.ParseDateTime(time.Now().UTC().Add(-retention))
	if err != nil {
		return err
	}

	for {
		records := []*core.Record{}
		err := app.RecordQuery(schema.Alerts).
			AndWhere(dbx.HashExp{"status": schema.AlertResolved}).
			AndWhere(dbx.NewExp("[[resolved_at]] != '' AND [[resolved_at]] < {:cutoff}", dbx.Params{"cutoff": cutoff.String()})).
			OrderBy("resolved_at").
			Limit(pruneBatch).
			All(&records)
		if err != nil {
			return err
		}
		if len(records) == 0 {
			return nil
		}

		err = app.RunInTransaction(func(tx core.App) error {
			for _, record := range records {
				if err := tx.Delete(record); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if len(records) < pruneBatch {
			return nil
		}
	}
}
