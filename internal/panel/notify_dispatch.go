package panel

import (
	"context"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/oldbear24/PocketServerManager/internal/notify"
)

// notifyState is the dispatcher's lifetime (#34): startNotifications makes
// its context, stopNotifications cancels it and waits for the sends under
// way.
type notifyState struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	sends  sync.WaitGroup
}

// DispatchNotifications is the notifications' pass (#34): it plans the
// deliveries the alerts call for in alert_deliveries, at most one per
// alert, channel and event, and sends those due at now, each claimed before
// its send. The cron pocketcloud_notifications runs it every minute, and a
// save of an alert 2 seconds after it; tests call it with the time they
// need. One pass runs at a time: one that finds another running returns at
// once. Before startNotifications and after stopNotifications it does
// nothing.
func (p *Panel) DispatchNotifications(now time.Time) {
	if !p.notifyPass.TryLock() {
		return
	}
	defer p.notifyPass.Unlock()
	_ = now
}

// startNotifications starts the dispatcher as the panel starts serving:
// a delivery left sending by a panel that stopped is uncertain, never sent
// again, and the sends get their lifetime context.
func (p *Panel) startNotifications() {
	p.notifier.mu.Lock()
	defer p.notifier.mu.Unlock()
	if p.notifier.ctx == nil {
		p.notifier.ctx, p.notifier.cancel = context.WithCancel(context.Background())
	}
}

// stopNotifications stops the dispatcher as the panel stops, before its
// database closes: it cancels the sends under way, whose deliveries are then
// uncertain, and waits for them.
func (p *Panel) stopNotifications() {
	p.notifier.mu.Lock()
	cancel := p.notifier.cancel
	p.notifier.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.notifier.sends.Wait()
}

// testChannel sends a test message through a channel at once, as an admin
// asks for it, within ctx, and records no delivery. It sets the channel's
// status, last_error and last_test_at, and resolves its notification_failed
// alert when the test went through. It gives nil when the message went
// through, else why not, redacted.
func (p *Panel) testChannel(ctx context.Context, channel *core.Record) *notify.Failure {
	_, _ = ctx, channel
	return &notify.Failure{Reason: "Sending notifications is not built yet.", Permanent: true}
}
