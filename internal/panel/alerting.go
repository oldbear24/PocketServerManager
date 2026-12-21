package panel

import (
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/oldbear24/PocketServerManager/internal/schema"
)

// notifyWakeDelay is how long after a save of an alert the notifications'
// pass runs: once for the saves that come together.
const notifyWakeDelay = 2 * time.Second

// registerAlerting binds the alerts' evaluation and notifications (#34):
// the passes of both every minute, the notifications' pass after a save of
// an alert, and the restart ledger, from each update of a container that
// raised its restart_count.
func (p *Panel) registerAlerting() {
	p.App.Cron().MustAdd("pocketcloud_alerts", "* * * * *", func() { p.EvaluateAlerts(time.Now()) })
	p.App.Cron().MustAdd("pocketcloud_notifications", "* * * * *", func() { p.DispatchNotifications(time.Now()) })

	// after the commit, so that the pass sees the save
	wake := func(e *core.RecordEvent) error {
		p.wakeNotifications()
		return e.Next()
	}
	p.App.OnRecordAfterCreateSuccess(schema.Alerts).BindFunc(wake)
	p.App.OnRecordAfterUpdateSuccess(schema.Alerts).BindFunc(wake)

	// the inventory saves a container only when something changed, its
	// restart_count too (internal/inventory)
	p.App.OnRecordUpdateExecute(schema.Containers).BindFunc(func(e *core.RecordEvent) error {
		delta := 0
		if original := e.Record.Original(); original != nil {
			delta = e.Record.GetInt("restart_count") - original.GetInt("restart_count")
		}
		if err := e.Next(); err != nil {
			return err
		}
		if delta > 0 {
			if err := p.noteRestarts(e.Record.GetString("host"), e.Record.GetString("name"), delta, time.Now()); err != nil {
				p.Log.Warn("failed to note a container's restarts", "host", e.Record.GetString("host"),
					"container", e.Record.GetString("name"), "error", err)
			}
		}
		return nil
	})
}

// wakeNotifications runs the notifications' pass a moment after a save of
// an alert, once for the saves that come together.
func (p *Panel) wakeNotifications() {
	// before the start there is nothing to send with
	if p.authority.Load() == nil {
		return
	}
	if p.notifyWake.CompareAndSwap(false, true) {
		p.later.after(notifyWakeDelay, func() {
			p.notifyWake.Store(false)
			p.DispatchNotifications(time.Now())
		})
	}
}

// bindAlertRoutes binds the routes of alerts, their rules and the
// notification channels (#34). Operators acknowledge; admins resolve by
// hand, change rules and manage channels. Viewers read alerts and rules
// through the records API only.
func (p *Panel) bindAlertRoutes(group *router.RouterGroup[*core.RequestEvent]) {
	operators := requireRole(schema.RoleOperator, schema.RoleAdmin)
	admins := requireRole(schema.RoleAdmin)
	group.POST("/alerts/{id}/acknowledge", p.handleAcknowledgeAlert).BindFunc(operators)
	group.POST("/alerts/{id}/resolve", p.handleResolveAlert).BindFunc(admins)
	group.PUT("/alert-rules/{kind}", p.handleUpdateAlertRule).BindFunc(admins)
	group.POST("/notification-channels", p.handleCreateChannel).BindFunc(admins)
	group.PATCH("/notification-channels/{id}", p.handleUpdateChannel).BindFunc(admins)
	group.DELETE("/notification-channels/{id}", p.handleDeleteChannel).BindFunc(admins)
	group.POST("/notification-channels/{id}/test", p.handleTestChannel).BindFunc(admins)
	group.POST("/notification-channels/{id}/secret", p.handleRotateChannelSecret).BindFunc(admins)
}
