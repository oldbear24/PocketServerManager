package panel

import (
	"fmt"
	"math"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/oldbear24/PocketServerManager/internal/alertrules"
	"github.com/oldbear24/PocketServerManager/internal/events"
	"github.com/oldbear24/PocketServerManager/internal/metrics"
	"github.com/oldbear24/PocketServerManager/internal/schema"
)

const (
	// alertMinSamples is how many samples a minute of a host's CPU, or a
	// mount's window, needs to say anything: the agent sends one every 10
	// seconds, and a minute with fewer is unknown rather than healthy.
	alertMinSamples = 3
	// cpuClearMargin is how far under its threshold a host's CPU must be,
	// in its two newest known minutes, for host_cpu_high to clear: a CPU
	// that hovers around the threshold does not open and clear the alert
	// over and over.
	cpuClearMargin = 10
	// diskWindow is the window host_disk_full judges a mount over.
	diskWindow = 2 * time.Minute
	// diskClearMargin is how far under its threshold a mount must be for
	// host_disk_full to clear, and diskCriticalMargin how far under the
	// critical one for a critical alert to be a warning again.
	diskClearMargin    = 5
	diskCriticalMargin = 3
	// alertStale is how long a server that is not offline may send no
	// sample, or leave a mount out, before its alerts of the metric kinds
	// resolve: whatever they were about is no longer seen.
	alertStale = 15 * time.Minute
	// rootMount is the mount the root fallback of host_disk_full stands
	// for.
	rootMount = "/"
	// containerRestarting is Docker's state of a container between two of
	// its restarts.
	containerRestarting = "restarting"
)

// openAlerts are a server's alerts of one rule that are not resolved, by
// target.
type openAlerts map[string]*core.Record

// EvaluateAlerts is the alert pass (#34): it raises and resolves the alerts
// of the metric kinds, host_cpu_high, host_disk_full and
// container_restart_loop, from metrics.db as it is at now, with the rules'
// thresholds (alertrules.LoadAll, once per pass). It skips servers that are
// offline, whose agent_offline alert says enough: their alerts neither open
// nor resolve. A kind whose rule is disabled is not evaluated, and its
// alerts that are not resolved are, on every server. Every alert is raised
// with its data and At: now. The cron pocketcloud_alerts runs it every
// minute; tests call it with the time they need. One pass runs at a time:
// one that finds another running returns at once.
func (p *Panel) EvaluateAlerts(now time.Time) {
	if !p.alertPass.TryLock() {
		return
	}
	defer p.alertPass.Unlock()

	rules, err := alertrules.LoadAll(p.App)
	if err != nil {
		// with the defaults a disabled kind would be evaluated again
		p.Log.Error("the alert pass could not read the alert rules", "error", err)
		return
	}
	open, err := p.openMetricAlerts()
	if err != nil {
		p.Log.Error("the alert pass could not read the open alerts", "error", err)
		return
	}

	// a disabled kind is not evaluated, and what it opened ends, on any
	// server: the route that disables it runs a pass at once
	for _, kind := range alertrules.MetricKinds {
		if rules[kind].Enabled {
			continue
		}
		for _, byRule := range open {
			for target := range byRule[kind] {
				p.resolveMetricAlert(kind, target)
			}
		}
	}

	// before the gateway's start there is no metrics.db to judge
	if p.Metrics == nil {
		return
	}

	hosts, err := p.App.FindAllRecords(schema.Hosts, dbx.Not(dbx.HashExp{"status": schema.HostOffline}))
	if err != nil {
		p.Log.Error("the alert pass could not read the servers", "error", err)
		return
	}
	for _, host := range hosts {
		alerts := open[host.Id]
		if rule := rules[alertrules.HostCPUHigh]; rule.Enabled {
			if err := p.evaluateCPU(host, rule.CPU(), now, alerts[alertrules.HostCPUHigh]); err != nil {
				p.Log.Warn("the alert pass could not judge a server's CPU", "host", host.Id, "error", err)
			}
		}
		if rule := rules[alertrules.HostDiskFull]; rule.Enabled {
			if err := p.evaluateDisk(host, rule.Disk(), now, alerts[alertrules.HostDiskFull]); err != nil {
				p.Log.Warn("the alert pass could not judge a server's disks", "host", host.Id, "error", err)
			}
		}
		if rule := rules[alertrules.ContainerRestartLoop]; rule.Enabled {
			if err := p.evaluateRestarts(host, rule.Restarts(), now, alerts[alertrules.ContainerRestartLoop]); err != nil {
				p.Log.Warn("the alert pass could not judge a server's restarts", "host", host.Id, "error", err)
			}
		}
	}
}

// openMetricAlerts reads the alerts of the metric kinds that are not
// resolved, by server, rule and target.
func (p *Panel) openMetricAlerts() (map[string]map[string]openAlerts, error) {
	records, err := p.App.FindAllRecords(schema.Alerts,
		dbx.In("rule", alertrules.HostCPUHigh, alertrules.HostDiskFull, alertrules.ContainerRestartLoop),
		dbx.Not(dbx.HashExp{"status": schema.AlertResolved}))
	if err != nil {
		return nil, err
	}
	open := map[string]map[string]openAlerts{}
	for _, record := range records {
		host, rule := record.GetString("host"), record.GetString("rule")
		if open[host] == nil {
			open[host] = map[string]openAlerts{}
		}
		if open[host][rule] == nil {
			open[host][rule] = openAlerts{}
		}
		open[host][rule][record.GetString("target")] = record
	}
	return open, nil
}

// evaluateCPU judges host_cpu_high for a server from the means of its
// complete minutes: a minute is complete once it ended, at or before now
// truncated to the minute. The alert opens when each of the last Minutes
// complete minutes has alertMinSamples samples or more and a mean of
// Percent or more; it clears when the two newest complete minutes with
// enough samples are both cpuClearMargin under Percent, or when the server
// sent nothing for alertStale. Between the two it stays as it is.
func (p *Panel) evaluateCPU(host *core.Record, params alertrules.CPUParams, now time.Time, open openAlerts) error {
	end := now.Truncate(time.Minute)
	window := time.Duration(params.Minutes) * time.Minute
	// the minute under way too, which says whether the server still reports
	minutes, err := p.Metrics.HostCPUMinutes(host.Id, end.Add(-max(window, alertStale)), end.Add(time.Minute))
	if err != nil {
		return err
	}

	high, samples, sum := 0, 0, 0.0
	for _, minute := range minutes {
		if minute.Minute.Before(end.Add(-window)) || !minute.Minute.Before(end) {
			continue
		}
		if minute.N >= alertMinSamples && minute.Mean >= float64(params.Percent) {
			high++
			samples += minute.N
			sum += minute.Mean * float64(minute.N)
		}
	}
	if high == params.Minutes {
		percent := int(math.Round(sum / float64(samples)))
		data := map[string]any{"percent": percent, "threshold": params.Percent, "minutes": params.Minutes}
		message := fmt.Sprintf("%s: CPU over %d %% for %d min, %d %% on average", host.GetString("name"), params.Percent, params.Minutes, percent)
		// the samples of the window's minutes, not the first of the next
		top, err := p.Metrics.TopContainer(host.Id, end.Add(-window), end.Add(-time.Second))
		if err != nil {
			return err
		}
		if name := p.containerName(host.Id, top); name != "" {
			data["top_container"] = name
			message += fmt.Sprintf("; %s takes the most", name)
		}
		p.raiseMetricAlert(events.Alert{
			Rule: alertrules.HostCPUHigh, Target: host.Id, Host: host.Id, Severity: schema.SeverityWarning,
			Message: truncateText(message, maxAlertMessage), Data: data, At: now,
		})
		return nil
	}
	if open[host.Id] == nil {
		return nil
	}

	known, low := 0, 0
	for i := len(minutes) - 1; i >= 0 && known < 2; i-- {
		minute := minutes[i]
		if !minute.Minute.Before(end) || minute.N < alertMinSamples {
			continue
		}
		known++
		if minute.Mean < float64(params.Percent-cpuClearMargin) {
			low++
		}
	}
	// a minute's samples are at most its end, so the newest is older than
	// alertStale when its minute ended before it
	stale := len(minutes) == 0 || !minutes[len(minutes)-1].Minute.Add(time.Minute).After(now.Add(-alertStale))
	if low == 2 || stale {
		p.resolveMetricAlert(alertrules.HostCPUHigh, host.Id)
	}
	return nil
}

// evaluateDisk judges host_disk_full for each mount of a server over the
// last diskWindow, with alertMinSamples samples or more: a mount whose
// lowest usage is Percent or more is a warning, CriticalPercent or more
// critical. A critical alert is a warning again only once the highest
// usage is diskCriticalMargin under CriticalPercent, and the alert clears
// once it is diskClearMargin under Percent, or once the mount was not
// reported for alertStale. A server that reported no mount for alertStale
// is judged by its root, from the disk usage of its heartbeat.
func (p *Panel) evaluateDisk(host *core.Record, params alertrules.DiskParams, now time.Time, open openAlerts) error {
	recent, err := p.Metrics.MountStats(host.Id, now.Add(-alertStale), now)
	if err != nil {
		return err
	}
	window, err := p.Metrics.MountStats(host.Id, now.Add(-diskWindow), now)
	if err != nil {
		return err
	}

	// the targets of the mounts still reported
	reported := map[string]bool{}
	readings := []metrics.MountStat{}
	if len(recent) == 0 {
		used, total := host.GetFloat("disk_used_bytes"), host.GetFloat("disk_total_bytes")
		if total > 0 {
			usage := used / total * 100
			readings = append(readings, metrics.MountStat{Mount: rootMount, N: 1, MinPct: usage, MaxPct: usage, LastPct: usage})
			reported[alertKeyOf(host.Id, rootMount)] = true
		}
	} else {
		for _, mount := range recent {
			reported[alertKeyOf(host.Id, mount.Mount)] = true
		}
		for _, mount := range window {
			if mount.N >= alertMinSamples {
				readings = append(readings, mount)
			}
		}
	}

	for _, reading := range readings {
		target := alertKeyOf(host.Id, reading.Mount)
		alert := open[target]
		critical := alert != nil && alert.GetString("severity") == schema.SeverityCritical
		criticalLeft := reading.MaxPct >= float64(params.CriticalPercent-diskCriticalMargin)

		var severity string
		switch {
		case reading.MinPct >= float64(params.Percent):
			severity = schema.SeverityWarning
			if reading.MinPct >= float64(params.CriticalPercent) || critical && criticalLeft {
				severity = schema.SeverityCritical
			}
		case alert == nil:
			continue
		case reading.MaxPct < float64(params.Percent-diskClearMargin):
			p.resolveMetricAlert(alertrules.HostDiskFull, target)
			continue
		case critical && !criticalLeft:
			// still too full, no longer critical
			severity = schema.SeverityWarning
		default:
			continue
		}

		mount := truncateText(reading.Mount, maxAlertMount)
		percent := int(math.Round(reading.LastPct))
		p.raiseMetricAlert(events.Alert{
			Rule: alertrules.HostDiskFull, Target: target, Host: host.Id, Severity: severity,
			Message: truncateText(fmt.Sprintf("%s: %s is %d %% full", host.GetString("name"), mount, percent), maxAlertMessage),
			Data:    map[string]any{"mount": mount, "percent": percent, "threshold": params.Percent},
			At:      now,
		})
	}

	for target := range open {
		if !reported[target] {
			p.resolveMetricAlert(alertrules.HostDiskFull, target)
		}
	}
	return nil
}

// evaluateRestarts judges container_restart_loop for each container name
// of a server, from the restart ledger: Restarts or more restarts within
// the last Minutes open the alert, critical for a container of PocketCloud
// itself (a system_role, as the edge and the agent have). It clears once
// the window has no restart and the container is not restarting, or once
// the server has no container of the name.
func (p *Panel) evaluateRestarts(host *core.Record, params alertrules.RestartParams, now time.Time, open openAlerts) error {
	window := time.Duration(params.Minutes) * time.Minute
	restarts, err := p.Metrics.RestartsSince(host.Id, now.Add(-window), now)
	if err != nil {
		return err
	}
	containers, err := p.App.FindAllRecords(schema.Containers, dbx.HashExp{"host": host.Id})
	if err != nil {
		return err
	}

	// a recreated container may briefly have its old record next to its new
	type facts struct{ system, restarting bool }
	byName := map[string]facts{}
	for _, container := range containers {
		name := container.GetString("name")
		if name == "" {
			continue
		}
		f := byName[name]
		f.system = f.system || container.GetString("system_role") != ""
		f.restarting = f.restarting || container.GetString("state") == containerRestarting
		byName[name] = f
	}

	existing := map[string]bool{}
	for name, f := range byName {
		target := alertKeyOf(host.Id, name)
		existing[target] = true
		count := restarts[name]
		switch {
		case count >= params.Restarts:
			severity := schema.SeverityWarning
			if f.system {
				severity = schema.SeverityCritical
			}
			p.raiseMetricAlert(events.Alert{
				Rule: alertrules.ContainerRestartLoop, Target: target, Host: host.Id, Severity: severity,
				Message: truncateText(fmt.Sprintf("%s: %s keeps restarting, %d restarts in %d min",
					host.GetString("name"), name, count, params.Minutes), maxAlertMessage),
				Data: map[string]any{"container": name, "restarts": count, "minutes": params.Minutes},
				At:   now,
			})
		case count == 0 && !f.restarting && open[target] != nil:
			p.resolveMetricAlert(alertrules.ContainerRestartLoop, target)
		}
	}

	for target := range open {
		if !existing[target] {
			p.resolveMetricAlert(alertrules.ContainerRestartLoop, target)
		}
	}
	return nil
}

const (
	// maxAlertMessage is alerts.message's length.
	maxAlertMessage = 2048
	// maxAlertMount is how much of a mount point an alert's data and
	// message keep: alerts.data holds 4 KB.
	maxAlertMount = 512
)

// containerName is the name of a server's container by its Docker id; ""
// when the server has no such container.
func (p *Panel) containerName(hostID, dockerID string) string {
	if dockerID == "" {
		return ""
	}
	record, err := p.App.FindFirstRecordByFilter(schema.Containers, "host = {:host} && docker_id = {:id}",
		dbx.Params{"host": hostID, "id": dockerID})
	if err != nil {
		return ""
	}
	return record.GetString("name")
}

// raiseMetricAlert raises an alert of the alert pass, and logs a failure:
// the next pass raises it again.
func (p *Panel) raiseMetricAlert(alert events.Alert) {
	if err := events.Raise(p.App, alert); err != nil {
		p.Log.Warn("failed to raise an alert", "rule", alert.Rule, "target", alert.Target, "error", err)
	}
}

// resolveMetricAlert resolves an alert of the alert pass, and logs a
// failure: the next pass resolves it again.
func (p *Panel) resolveMetricAlert(rule, target string) {
	if err := events.ResolveAlert(p.App, rule, target); err != nil {
		p.Log.Warn("failed to resolve an alert", "rule", rule, "target", target, "error", err)
	}
}

// noteRestarts adds restarts of a container to the restart ledger in
// metrics.db, which container_restart_loop counts: delta more restarts of
// the container name on the server host, seen at. The hook on containers'
// updates calls it once a save that raised restart_count has succeeded, and
// only logs its error. Before the gateway's start there is no ledger, and
// the restarts are not noted.
func (p *Panel) noteRestarts(host, name string, delta int, at time.Time) error {
	if p.Metrics == nil {
		return nil
	}
	return p.Metrics.NoteRestarts(host, name, delta, at)
}
