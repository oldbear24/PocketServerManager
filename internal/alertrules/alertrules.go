// Package alertrules holds the kinds of alerts that notifications are set up
// for (#34): which kind an alert's rule belongs to, the thresholds each kind
// takes with their defaults and ranges, and how a kind's rule is read from
// the alert_rules collection. The evaluator, the notification planner, the
// routes and the tests read thresholds from here only.
package alertrules

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/core"

	"github.com/oldbear24/PocketServerManager/internal/schema"
)

// The kinds of alert rules. Each has one alert_rules record. A kind is also
// the rule of the alerts it covers, except backup_failed, which covers
// backup_skipped and backup_retention too, and other, which covers every rule
// of no other kind.
const (
	// AgentOffline is the gateway's alert of a server whose agent fell
	// silent (agent_api.go).
	AgentOffline = "agent_offline"
	// HostCPUHigh is a server whose CPU stays high (the alert pass).
	HostCPUHigh = "host_cpu_high"
	// HostDiskFull is a mount of a server that is nearly full (the alert
	// pass).
	HostDiskFull = "host_disk_full"
	// ContainerRestartLoop is a container that keeps restarting (the alert
	// pass, from the restart ledger in metrics.db).
	ContainerRestartLoop = "container_restart_loop"
	// CertificateExpiring is a certificate in use that expires soon.
	CertificateExpiring = "certificate_expiring"
	// CertificateFailed is an ACME certificate whose issuance or renewal
	// failed.
	CertificateFailed = "certificate_failed"
	// BackupFailed is a backup run that failed, or was skipped, or whose
	// retention failed.
	BackupFailed = "backup_failed"
	// DNSProviderFailed is a DNS provider, or a zone it manages, whose API
	// does not answer.
	DNSProviderFailed = "dns_provider_failed"
	// Other covers every other rule: the audit's integrity, the recovery
	// kit, the panel's backup and restore, backup checks and restore tests,
	// restores, temporary databases and notification_failed.
	Other = "other"
)

// NotificationFailed is the rule of the alert a channel raises when a
// notification through it failed for good; its target is the channel's id.
// It is of the kind other.
const NotificationFailed = "notification_failed"

// Kinds lists the kinds, in the order the Rules tab shows them.
var Kinds = []string{
	AgentOffline, HostCPUHigh, HostDiskFull, ContainerRestartLoop,
	CertificateExpiring, CertificateFailed, BackupFailed, DNSProviderFailed, Other,
}

// MetricKinds are the kinds the panel's alert pass evaluates from metrics.db
// every minute. A disabled one is not evaluated at all, and its open alerts
// are resolved.
var MetricKinds = []string{HostCPUHigh, HostDiskFull, ContainerRestartLoop}

// IsKind reports whether kind is one of Kinds.
func IsKind(kind string) bool { return slices.Contains(Kinds, kind) }

// IsMetric reports whether kind is one of MetricKinds.
func IsMetric(kind string) bool { return slices.Contains(MetricKinds, kind) }

// KindOf is the kind whose rule covers alerts of a rule.
func KindOf(rule string) string {
	switch rule {
	case AgentOffline, HostCPUHigh, HostDiskFull, ContainerRestartLoop,
		CertificateExpiring, CertificateFailed, BackupFailed, DNSProviderFailed:
		return rule
	case "backup_skipped", "backup_retention":
		return BackupFailed
	}
	return Other
}

// Params are the thresholds of one kind, as alert_rules.params holds them:
// a CPUParams, DiskParams, RestartParams, CertificateParams or NoParams.
type Params interface {
	// paramsOf is the kind the thresholds are of; "" for NoParams.
	paramsOf() string
}

// CPUParams are host_cpu_high's: the alert opens when each of the last
// Minutes complete minutes has a mean of the server's CPU, a share of all
// its cores, of at least Percent.
type CPUParams struct {
	// Percent is 50 to 100; 90 by default.
	Percent int `json:"percent"`
	// Minutes is 1 to 120; 10 by default.
	Minutes int `json:"minutes"`
}

// DiskParams are host_disk_full's: a mount whose usage stays at Percent or
// more is a warning, at CriticalPercent or more critical.
type DiskParams struct {
	// Percent is 50 to 99; 85 by default.
	Percent int `json:"percent"`
	// CriticalPercent is Percent+1 to 100; 95 by default.
	CriticalPercent int `json:"critical_percent"`
}

// RestartParams are container_restart_loop's: a container that restarted
// Restarts times or more within the last Minutes.
type RestartParams struct {
	// Restarts is 2 to 100; 3 by default.
	Restarts int `json:"restarts"`
	// Minutes is 1 to 120; 10 by default.
	Minutes int `json:"minutes"`
}

// CertificateParams are certificate_expiring's: a certificate in use with
// less than Days left is a warning, with less than CriticalDays critical.
type CertificateParams struct {
	// Days is 1 to 60; 14 by default.
	Days int `json:"days"`
	// CriticalDays is 0 to Days-1; 7 by default. 0 never makes the alert
	// critical.
	CriticalDays int `json:"critical_days"`
}

// NoParams are those of the kinds whose producers decide alone: they take
// no thresholds, only the rule's delay and channels.
type NoParams struct{}

func (CPUParams) paramsOf() string         { return HostCPUHigh }
func (DiskParams) paramsOf() string        { return HostDiskFull }
func (RestartParams) paramsOf() string     { return ContainerRestartLoop }
func (CertificateParams) paramsOf() string { return CertificateExpiring }
func (NoParams) paramsOf() string          { return "" }

// Defaults are the thresholds a kind has until an admin changes them, and
// those the panel falls back to when the stored ones cannot be used. An
// unknown kind has none: nil.
func Defaults(kind string) Params {
	switch kind {
	case HostCPUHigh:
		return CPUParams{Percent: 90, Minutes: 10}
	case HostDiskFull:
		return DiskParams{Percent: 85, CriticalPercent: 95}
	case ContainerRestartLoop:
		return RestartParams{Restarts: 3, Minutes: 10}
	case CertificateExpiring:
		return CertificateParams{Days: 14, CriticalDays: 7}
	}
	if IsKind(kind) {
		return NoParams{}
	}
	return nil
}

// DefaultNotifyAfter is how long an alert of a kind must stay open before it
// is notified, until an admin changes it: two minutes for agent_offline, so
// that a restart of a server or its agent says nothing, else at once.
func DefaultNotifyAfter(kind string) time.Duration {
	if kind == AgentOffline {
		return 2 * time.Minute
	}
	return 0
}

// MaxNotifyAfter is the longest delay a rule may have: alert_rules
// notify_after_s is 0 to 86400.
const MaxNotifyAfter = 24 * time.Hour

// Validate checks thresholds an admin sends for a kind, as a JSON object of
// whole numbers; null or nothing is an empty object. What it leaves out takes
// the kind's defaults. Problems are keyed by the thresholds' names (an
// unknown name is one); a value that is no JSON object, by "params".
func Validate(kind string, raw []byte) (Params, validation.Errors) {
	return ValidateOver(kind, Defaults(kind), raw)
}

// ValidateOver checks thresholds an admin sends for a kind, as Validate
// does, but what they leave out keeps its value in base, such as the rule's
// current thresholds: a change of one threshold keeps the others. A base of
// another kind counts as the kind's defaults.
func ValidateOver(kind string, base Params, raw []byte) (Params, validation.Errors) {
	defaults := Defaults(kind)
	if defaults == nil {
		return nil, validation.Errors{"kind": validation.NewError("validation_unknown_kind", "There is no such kind of alert.")}
	}
	if base == nil || base.paramsOf() != defaults.paramsOf() {
		base = defaults
	}

	sent := map[string]json.RawMessage{}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &sent); err != nil || sent == nil {
			return nil, validation.Errors{"params": validation.NewError("validation_invalid_params", "Must be an object of whole numbers.")}
		}
	}

	// the base as names and values, which those sent replace
	values := map[string]int{}
	known := fieldsOf(base)
	for name, value := range known {
		values[name] = value
	}
	errs := validation.Errors{}
	for name, value := range sent {
		if _, ok := known[name]; !ok {
			errs[name] = validation.NewError("validation_unknown_param", "This kind of alert has no such threshold.")
			continue
		}
		number, ok := wholeNumber(value)
		if !ok {
			errs[name] = validation.NewError("validation_not_whole_number", "Must be a whole number.")
			continue
		}
		values[name] = number
	}

	var params Params
	switch defaults.(type) {
	case CPUParams:
		p := CPUParams{Percent: values["percent"], Minutes: values["minutes"]}
		checkRange(errs, "percent", p.Percent, 50, 100)
		checkRange(errs, "minutes", p.Minutes, 1, 120)
		params = p
	case DiskParams:
		p := DiskParams{Percent: values["percent"], CriticalPercent: values["critical_percent"]}
		low := 51
		if checkRange(errs, "percent", p.Percent, 50, 99) {
			low = p.Percent + 1
		}
		checkRange(errs, "critical_percent", p.CriticalPercent, low, 100)
		params = p
	case RestartParams:
		p := RestartParams{Restarts: values["restarts"], Minutes: values["minutes"]}
		checkRange(errs, "restarts", p.Restarts, 2, 100)
		checkRange(errs, "minutes", p.Minutes, 1, 120)
		params = p
	case CertificateParams:
		p := CertificateParams{Days: values["days"], CriticalDays: values["critical_days"]}
		high := 59
		if checkRange(errs, "days", p.Days, 1, 60) {
			high = p.Days - 1
		}
		checkRange(errs, "critical_days", p.CriticalDays, 0, high)
		params = p
	default:
		params = NoParams{}
	}

	if len(errs) > 0 {
		return nil, errs
	}
	return params, nil
}

// fieldsOf lists a kind's thresholds by their JSON names.
func fieldsOf(params Params) map[string]int {
	switch p := params.(type) {
	case CPUParams:
		return map[string]int{"percent": p.Percent, "minutes": p.Minutes}
	case DiskParams:
		return map[string]int{"percent": p.Percent, "critical_percent": p.CriticalPercent}
	case RestartParams:
		return map[string]int{"restarts": p.Restarts, "minutes": p.Minutes}
	case CertificateParams:
		return map[string]int{"days": p.Days, "critical_days": p.CriticalDays}
	}
	return map[string]int{}
}

// wholeNumber reads a JSON number without a fraction, such as 90 or 90.0.
func wholeNumber(raw json.RawMessage) (int, bool) {
	var number float64
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0, false
	}
	if number != math.Trunc(number) || math.Abs(number) > 1<<31 {
		return 0, false
	}
	return int(number), true
}

// checkRange adds an error for a value outside [low, high] and reports
// whether it is inside.
func checkRange(errs validation.Errors, name string, value, low, high int) bool {
	if _, failed := errs[name]; failed {
		return false
	}
	if value < low || value > high {
		errs[name] = validation.NewError("validation_out_of_range", "Must be a whole number from {{.min}} to {{.max}}.").
			SetParams(map[string]any{"min": low, "max": high})
		return false
	}
	return true
}

// Rule is a kind's rule as the panel uses it.
type Rule struct {
	// ID is the alert_rules record's id; empty when there is none, and the
	// rule is the kind's default.
	ID   string
	Kind string
	// Enabled off mutes the kind's notifications; for a metric kind it also
	// stops its evaluation.
	Enabled bool
	// NotifyAfter is how long an alert must stay open before it is
	// notified: alert_rules.notify_after_s.
	NotifyAfter time.Duration
	// Params are the kind's thresholds, never nil for a known kind.
	Params Params
	// Channels are the ids of the notification channels the kind notifies.
	Channels []string
}

// DefaultRule is a kind's rule as the migration seeds it: enabled, with the
// kind's default delay and thresholds, and no channel.
func DefaultRule(kind string) Rule {
	return Rule{Kind: kind, Enabled: true, NotifyAfter: DefaultNotifyAfter(kind), Params: Defaults(kind), Channels: []string{}}
}

// CPU are the rule's thresholds for host_cpu_high: the defaults for a rule
// of another kind.
func (r Rule) CPU() CPUParams {
	if p, ok := r.Params.(CPUParams); ok {
		return p
	}
	return Defaults(HostCPUHigh).(CPUParams)
}

// Disk are the rule's thresholds for host_disk_full: the defaults for a rule
// of another kind.
func (r Rule) Disk() DiskParams {
	if p, ok := r.Params.(DiskParams); ok {
		return p
	}
	return Defaults(HostDiskFull).(DiskParams)
}

// Restarts are the rule's thresholds for container_restart_loop: the
// defaults for a rule of another kind.
func (r Rule) Restarts() RestartParams {
	if p, ok := r.Params.(RestartParams); ok {
		return p
	}
	return Defaults(ContainerRestartLoop).(RestartParams)
}

// Certificate are the rule's thresholds for certificate_expiring: the
// defaults for a rule of another kind.
func (r Rule) Certificate() CertificateParams {
	if p, ok := r.Params.(CertificateParams); ok {
		return p
	}
	return Defaults(CertificateExpiring).(CertificateParams)
}

// HasChannel reports whether the rule notifies a channel.
func (r Rule) HasChannel(id string) bool { return slices.Contains(r.Channels, id) }

// ErrUnknownKind is Load's answer for a kind not in Kinds.
var ErrUnknownKind = errors.New("there is no such kind of alert rule")

// Load reads a kind's rule. A missing record, or thresholds that are not
// valid, fall back to the kind's defaults, and are logged: Load always gives
// a rule the panel can use, and its error says only that the read failed.
func Load(app core.App, kind string) (Rule, error) {
	if !IsKind(kind) {
		return Rule{}, fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
	record, err := app.FindFirstRecordByData(schema.AlertRules, "kind", kind)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			slog.Warn("an alert rule is missing; using its defaults", "kind", kind)
			return DefaultRule(kind), nil
		}
		return DefaultRule(kind), err
	}
	return FromRecord(record), nil
}

// LoadAll reads every kind's rule in one read, as Load reads one.
func LoadAll(app core.App) (map[string]Rule, error) {
	rules := make(map[string]Rule, len(Kinds))
	for _, kind := range Kinds {
		rules[kind] = DefaultRule(kind)
	}
	records := []*core.Record{}
	if err := app.RecordQuery(schema.AlertRules).AndWhere(dbx.In("kind", toAny(Kinds)...)).All(&records); err != nil {
		return rules, err
	}
	found := map[string]bool{}
	for _, record := range records {
		rule := FromRecord(record)
		rules[rule.Kind] = rule
		found[rule.Kind] = true
	}
	for _, kind := range Kinds {
		if !found[kind] {
			slog.Warn("an alert rule is missing; using its defaults", "kind", kind)
		}
	}
	return rules, nil
}

// FromRecord makes a rule of an alert_rules record. Thresholds that are not
// valid for the record's kind fall back to the kind's defaults, and are
// logged.
func FromRecord(record *core.Record) Rule {
	kind := record.GetString("kind")
	channels := record.GetStringSlice("channels")
	if channels == nil {
		channels = []string{}
	}
	rule := Rule{
		ID:          record.Id,
		Kind:        kind,
		Enabled:     record.GetBool("enabled"),
		NotifyAfter: time.Duration(record.GetInt("notify_after_s")) * time.Second,
		Channels:    channels,
	}
	if rule.NotifyAfter < 0 || rule.NotifyAfter > MaxNotifyAfter {
		slog.Warn("an alert rule's delay is out of range; using its default", "kind", kind)
		rule.NotifyAfter = DefaultNotifyAfter(kind)
	}
	params, errs := Validate(kind, []byte(record.GetString("params")))
	if errs != nil {
		slog.Warn("an alert rule's thresholds are not valid; using its defaults", "kind", kind, "error", errs.Error())
		params = Defaults(kind)
	}
	rule.Params = params
	return rule
}

func toAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}
