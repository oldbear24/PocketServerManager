package panel

import (
	"net/http"

	"github.com/pocketbase/pocketbase/core"

	"github.com/oldbear24/PocketServerManager/internal/schema"
)

// The routes of alerts, their rules and the notification channels (#34),
// as bindAlertRoutes binds them with their roles.

// notBuilt answers a route of #34 that is not built yet.
func notBuilt(e *core.RequestEvent) error {
	return e.Error(http.StatusNotImplemented, "This is not built yet.", nil)
}

// handleAcknowledgeAlert is POST /api/pc/alerts/{id}/acknowledge.
func (p *Panel) handleAcknowledgeAlert(e *core.RequestEvent) error { return notBuilt(e) }

// handleResolveAlert is POST /api/pc/alerts/{id}/resolve.
func (p *Panel) handleResolveAlert(e *core.RequestEvent) error { return notBuilt(e) }

// handleUpdateAlertRule is PUT /api/pc/alert-rules/{kind}.
func (p *Panel) handleUpdateAlertRule(e *core.RequestEvent) error { return notBuilt(e) }

// handleCreateChannel is POST /api/pc/notification-channels.
func (p *Panel) handleCreateChannel(e *core.RequestEvent) error { return notBuilt(e) }

// handleUpdateChannel is PATCH /api/pc/notification-channels/{id}.
func (p *Panel) handleUpdateChannel(e *core.RequestEvent) error { return notBuilt(e) }

// handleDeleteChannel is DELETE /api/pc/notification-channels/{id}.
func (p *Panel) handleDeleteChannel(e *core.RequestEvent) error { return notBuilt(e) }

// handleTestChannel is POST /api/pc/notification-channels/{id}/test.
func (p *Panel) handleTestChannel(e *core.RequestEvent) error {
	channel, err := e.App.FindRecordById(schema.NotificationChannels, e.Request.PathValue("id"))
	if err != nil {
		return e.NotFoundError("The channel does not exist.", err)
	}
	if failure := p.testChannel(e.Request.Context(), channel); failure != nil {
		return e.Error(http.StatusNotImplemented, failure.Reason, nil)
	}
	return notBuilt(e)
}

// handleRotateChannelSecret is POST /api/pc/notification-channels/{id}/secret.
func (p *Panel) handleRotateChannelSecret(e *core.RequestEvent) error { return notBuilt(e) }
