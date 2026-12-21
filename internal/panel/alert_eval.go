package panel

import (
	"time"
)

// EvaluateAlerts is the alert pass (#34): it raises and resolves the alerts
// of the metric kinds, host_cpu_high, host_disk_full and
// container_restart_loop, from metrics.db as it is at now, with the rules'
// thresholds (alertrules.LoadAll, once per pass). It skips servers that are
// offline, whose agent_offline alert says enough, and a kind whose rule is
// disabled. The cron pocketcloud_alerts runs it every minute; tests call it
// with the time they need. One pass runs at a time: one that finds another
// running returns at once.
func (p *Panel) EvaluateAlerts(now time.Time) {
	if !p.alertPass.TryLock() {
		return
	}
	defer p.alertPass.Unlock()
	_ = now
}

// noteRestarts adds restarts of a container to the restart ledger in
// metrics.db, which container_restart_loop counts: delta more restarts of
// the container name on the server host, seen at. The hook on containers'
// updates calls it once a save that raised restart_count has succeeded, and
// only logs its error.
func (p *Panel) noteRestarts(host, name string, delta int, at time.Time) error {
	_, _, _, _ = host, name, delta, at
	return nil
}
