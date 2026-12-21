# #34 contract as built (branch claude/kind-clarke-rzvg1e at a1534a9)

Deviations from spec34.md that the parts follow:
1. OnTerminate runs p.stopNotifications() BEFORE p.later.stop(): DispatchNotifications must do nothing after stop.
2. The migration writes kinds and seeds as literals; alertrules TestLoad checks they match alertrules.Kinds / DefaultRule.
3. events.ResolveAlert reads outside a transaction and opens one only when something is to be resolved.
4. Re-open with empty acknowledged_severity compares with the severity before the refresh.
5. handleTestChannel stub looks the channel up (404 "The channel does not exist."), calls p.testChannel, answers 501. Others answer 501 through notBuilt(e).
6. Alert wake-up gated on p.authority.Load() != nil; debounced with p.notifyWake (CompareAndSwap) and p.later.after(2s, ...). Panel field for the notifier state is `notifier` (type notifyState).

## internal/events
- type Alert struct{ Rule, Target, Host, Severity, Message string; Data map[string]any; At time.Time } (nil Data keeps stored data; zero At = now)
- func Raise(app core.App, alert Alert) error  (transactional, nests in caller tx, retries once as refresh on unique conflict)
- func RaiseAlert(app, rule, target, host, severity, message string) error (wrapper)
- func ResolveAlert(app, rule, target string) error
- func Acknowledge(app, id, actorID, label string) (*core.Record, error) (resolved -> record + ErrResolved; acknowledged -> no-op; logs "alert.acknowledged")
- func ResolveByID(app, id, label string) (*core.Record, error) (logs "alert.resolved_manually")
- func SeverityRank(severity string) int (0,1,2; -1 otherwise)
- func PruneAlerts(app, retention time.Duration) error; AlertRetention = 90*24h; var ErrResolved, ErrNotFound
- Acknowledged alert raised above acknowledged severity re-opens, clears ack fields, logs "alert.reopened".

## internal/alertrules
- Kinds: AgentOffline, HostCPUHigh, HostDiskFull, ContainerRestartLoop, CertificateExpiring, CertificateFailed, BackupFailed, DNSProviderFailed, Other; NotificationFailed rule const.
- func KindOf(rule string) string; IsKind, IsMetric, MetricKinds
- type Params interface{ paramsOf() string }: CPUParams{Percent, Minutes}, DiskParams{Percent, CriticalPercent}, RestartParams{Restarts, Minutes}, CertificateParams{Days, CriticalDays}, NoParams (snake_case JSON)
- func Defaults(kind) Params; func DefaultNotifyAfter(kind) time.Duration; MaxNotifyAfter (24h)
- func Validate(kind string, raw []byte) (Params, validation.Errors); func ValidateOver(kind string, base Params, raw []byte) (Params, validation.Errors) (error keys = param names, or "params"/"kind")
- type Rule struct{ ID, Kind string; Enabled bool; NotifyAfter time.Duration; Params Params; Channels []string } with CPU(), Disk(), Restarts(), Certificate(), HasChannel(id)
- func DefaultRule(kind) Rule; Load(app, kind) (Rule, error) (falls back to defaults); LoadAll(app) (map[string]Rule, error); FromRecord(record) Rule
- A new raised rule must be added to the kindOf table in internal/alertrules/alertrules_test.go (and to KindOf if not "other"), or TestEveryRuleRaisedHasAKind fails.

## internal/notify (types + stubs)
- type Kind string: KindEmail, KindNtfy, KindGotify, KindWebhook
- EmailConfig{To []string}, NtfyConfig{URL, Topic, Token, Username, Password}, GotifyConfig{URL, Token}, WebhookConfig{URL, Secret}
- SMTP{Host string; Port int; TLS, User, Password, From string}
- Channel{ID, Name string; Kind Kind; Config []byte; AllowPrivate bool; QuietTZ string; SMTP SMTP}
- Events: EventOpened, EventEscalated, EventResolved, EventTest
- Message{Event, Delivery, Thread string; SentAt time.Time; Alert *Alert; Link string}
- Alert{ID, Rule, Kind, Target, Host, HostName, Severity, Status, Message string; Data map[string]any; FirstSeen, LastSeen, ResolvedAt, AcknowledgedAt time.Time; AcknowledgedBy string}
- Failure{Reason string; Permanent bool; RetryAfter time.Duration} with Error() on *Failure
- Network{AllowLoopback bool}
- STUBS (return errors.ErrUnsupported): func Send(ctx, channel Channel, message Message, network Network) error; func ValidateConfig(ctx, kind Kind, config []byte, allowPrivate bool, network Network) (normalized []byte, summary string, err error)

## internal/panel stubs
- alert_eval.go: func (p *Panel) EvaluateAlerts(now time.Time) (TryLock p.alertPass; empty); func (p *Panel) noteRestarts(host, name string, delta int, at time.Time) error (returns nil; alerting.go's containers OnRecordUpdateExecute calls it after a successful save when restart_count rose)
- notify_dispatch.go: type notifyState struct{ mu sync.Mutex; ctx context.Context; cancel context.CancelFunc; sends sync.WaitGroup }; DispatchNotifications(now) (TryLock p.notifyPass); startNotifications(); stopNotifications(); testChannel(ctx, channel *core.Record) *notify.Failure
- alerting.go: registerAlerting() (crons pocketcloud_alerts, pocketcloud_notifications "* * * * *", alert wake-up, containers hook); wakeNotifications(); bindAlertRoutes(group): operator|admin POST /alerts/{id}/acknowledge; admin POST /alerts/{id}/resolve, PUT /alert-rules/{kind}, POST /notification-channels, PATCH|DELETE /notification-channels/{id}, POST /notification-channels/{id}/test, POST /notification-channels/{id}/secret
- alerting_routes.go handlers: handleAcknowledgeAlert, handleResolveAlert, handleUpdateAlertRule, handleCreateChannel, handleUpdateChannel, handleDeleteChannel, handleTestChannel, handleRotateChannelSecret
- Panel fields: alertPass, notifyPass sync.Mutex; notifyWake atomic.Bool; notifier notifyState; NotifyLoopback atomic.Bool
- events retention cron also calls events.PruneAlerts(p.App, events.AlertRetention)
- schema: Severities, ChannelEmail/Ntfy/Gotify/Webhook + ChannelKinds, ChannelUnknown/OK/Error + ChannelStates, DeliveryOpened/Escalated/Resolved + DeliveryEvents, DeliveryPending/Sending/Sent/Failed/Skipped/Uncertain + DeliveryStates, ReasonAcknowledged, ReasonResolvedBeforeSent, ReasonRuleDisabled, ReasonChannelDisabled, ReasonPanelStopped. AlertRules, NotificationChannels, AlertDeliveries constants.

## Web
- types.ts: AlertSeverity, AlertKind, AlertRuleParams, AlertRule, NotificationChannelKind, NotificationChannel, AlertDeliveryStatus, AlertDelivery; Alert gains data, acknowledged_at, acknowledged_label, acknowledged_by, acknowledged_severity, resolved_at.
- alerts.tsx: fields add data,acknowledged_at,acknowledged_label; useOptionalOpenAlerts(): ListState<Alert> | null.
