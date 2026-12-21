# Implementation spec for #34: Alerts and notifications

Verified against the repository at HEAD `4f7da2f`. When this spec chooses between Design A (reliability first) and Design B (minimal surface), it says **Decision** and gives the reason in one line. Claims from the designs that turned out to be wrong are fixed and marked **Correction**.

---

## 1. Summary

1. Today's alert producers stay exactly as they are. `events.RaiseAlert` and `events.ResolveAlert` (internal/events/events.go:39-90) become transactional. A partial unique index `(rule, target) WHERE status != 'resolved'` backs them, so the database enforces one unresolved alert per rule and target.
2. The three missing rules (`host_cpu_high`, `host_disk_full`, `container_restart_loop`) go into one stateless pass, `EvaluateAlerts(now)`, run by cron every minute. It reads metrics.db, which survives restarts, and a new restart ledger stored in metrics.db.
3. Every kind has an `alert_rules` record (seeded) with `enabled`, `notify_after_s`, `params` and `channels`. Thresholds are edited through an admin route, and `certificate_expiring` reads its days from its rule.
4. Notifications go through an outbox, `alert_deliveries`, with UNIQUE `(alert, channel, event)`. A reconciling planner inserts rows idempotently. A dispatcher claims each row before sending. A row that was in flight during a crash becomes `uncertain` and is never re-sent. Together these guarantee AC2 across restarts.
5. Channels: e-mail through the panel's existing SMTP relay (`settings.smtp_*`, internal/panel/mail.go:47-104), ntfy, Gotify and a signed webhook. `config` is one sealed JSON value. Quiet hours are set per channel and critical alerts always get through.
6. Outbound HTTP uses one SSRF-guarded client: a dial-time IP check, no proxy, no redirects, tight timeouts and an explicit per-channel `allow_private` opt-in.
7. Acknowledge is for operators and admins; manual resolve is for admins. An acknowledged alert re-opens if its severity rises above the severity that was acknowledged.
8. A header bell appears on every page and reads the Layout's existing alerts list, so no read is added. A new `/alerts` page has Open, History, Rules and Channels tabs. The Overview gets the "Zátěž" (load) pill and the CPU item from the same list.
9. AC1: eight top-level e2e tests, one per rule. Each triggers the rule through its real producer and asserts exactly one `opened` and one `resolved` delivery. AC2: an e2e test and a panel test both restart the panel in the middle and assert that nothing is repeated.
10. A real-Docker check on an amd64 VM uses mailpit, ntfy, Gotify, a webhook receiver, pebble, a restic rest-server and AdGuard Home, all local and reached at 192.0.2.2.

---

## 2. Data model

### 2.1 Migration `migrations/1775000000_alerts.go`
The latest migration is `1774000000_overview.go`, so this is the next milestone number. The file has `init(){ m.Register(upAlerts, downAlerts) }`. Collections follow the `1768000000_backup_targets.go:18-60` template: `newCollection(name, access{…})` (migrations/1760000000_init.go:418-430), and secrets as `&core.TextField{Max: maxSealed, Hidden: true}` (init.go:15).

#### `alerts` (changed; defined at init.go:160-176)
| Field | Type | Notes |
|---|---|---|
| `data` (new) | `JSONField{MaxSize: 4096}` | Non-secret facts the UI translates, e.g. `percent`, `threshold`, `minutes`, `top_container`, `mount`, `restarts`, `days_left` |
| `acknowledged_at` (new) | `DateField` | |
| `acknowledged_label` (new) | `TextField{Max: 255}` | Who acknowledged, from `requester(e)` (internal/panel/routes.go:304-309). A superuser has no `users` id |
| `acknowledged_severity` (new) | `SelectField` info/warning/critical | The severity at the moment of acknowledgement; used for re-opening |
| `acknowledged_by` | existing relation (init.go:171) | Now actually set |

- **New index** `idx_alerts_unresolved`: `AddIndex("idx_alerts_unresolved", true, "rule, target", "status != 'resolved'")`. The signature takes a WHERE expression (pocketbase core/collection_model.go:649), and the codebase already has partial unique indexes (migrations/1771000000_backup_checks.go:137-138).
- **Before the index**, the up migration runs raw SQL. For each `(rule, target)` with more than one non-resolved row, it keeps the newest `last_seen` and sets the others to `status='resolved', resolved_at=now`. Duplicates are possible today because the check and the insert are not atomic (events.go:42-73).
- The existing non-unique `idx_alerts_rule_target_status` stays.
- **API rules unchanged**: list and view `RuleViewer`; create, update and delete nil (init.go:160). Writes go through routes.
- **Down**: remove the index, then the four fields.

#### `notification_channels` (new)
`newCollection(schema.NotificationChannels, access{list: RuleAdmin, view: RuleAdmin})`. Create, update and delete are nil, so writes go through routes only, the same way as `dns_providers` (1760000600_dns.go:40).

| Field | Type |
|---|---|
| `name` | Text, required, max 100; unique index `idx_notification_channels_name` |
| `kind` | Select `email`/`ntfy`/`gotify`/`webhook`, required |
| `enabled` | Bool |
| `min_severity` | Select info/warning/critical (the route defaults it to `warning`) |
| `send_resolved` | Bool (the route defaults it to true) |
| `allow_private` | Bool (LAN opt-in, §6.3; default false) |
| `summary` | Text, max 512. Display only: the recipients for e-mail, `scheme://host[:port]` for the HTTP kinds. Never a path, query, topic or token |
| `quiet_from`, `quiet_to` | Text, pattern `^([01]\d|2[0-3]):[0-5]\d$` or empty. Both empty, or equal, means no quiet hours |
| `quiet_tz` | Text, max 64 (IANA name; the route checks it with `time.LoadLocation`) |
| `config` 🔒 | `TextField{Max: maxSealed, Hidden: true}`. Sealed JSON per kind (§6.1) |
| `status` | Select `unknown`/`ok`/`error` |
| `last_error` | Text, max 512, always redacted |
| `last_sent_at`, `last_test_at` | Date |

#### `alert_rules` (new)
`newCollection(schema.AlertRules, access{list: RuleViewer, view: RuleViewer})`. No writes through the API. The migration seeds 9 records, one per kind; no route creates or deletes them.

| Field | Type |
|---|---|
| `kind` | Select of the 9 kinds (§3), required; unique index `idx_alert_rules_kind` |
| `enabled` | Bool, seeded true |
| `notify_after_s` | `NumberField{OnlyInt: true, Min: 0, Max: 86400}`. Seeded 120 for `agent_offline`, 0 for the others |
| `params` | `JSONField{MaxSize: 2048}`, seeded with the defaults of §3 |
| `channels` | `RelationField{CollectionId: notification_channels, MaxSelect: 20}`, no cascade. The channel-delete route also removes the id explicitly, in the same transaction |

#### `alert_deliveries` (new; the outbox and the delivery ledger)
`newCollection(schema.AlertDeliveries, access{list: RuleAdmin, view: RuleAdmin})`, no writes.

| Field | Type |
|---|---|
| `alert` | Relation → alerts, required, `CascadeDelete: true` |
| `channel` | Relation → notification_channels, required, `CascadeDelete: true` |
| `event` | Select `opened`/`escalated`/`resolved`, required |
| `status` | Select `pending`/`sending`/`sent`/`failed`/`skipped`/`uncertain` |
| `severity` | Select: what was, or will be, announced |
| `attempts` | Number, int |
| `next_attempt`, `claimed_at`, `sent_at` | Date |
| `reason` | Text, max 64: `acknowledged`, `resolved_before_sent`, `rule_disabled`, `channel_disabled`, `panel_stopped` |
| `error` | Text, max 512, redacted |

- Indexes: `idx_alert_deliveries_unique` UNIQUE `(alert, channel, event)`; `idx_alert_deliveries_due` `(status, next_attempt)`; `idx_alert_deliveries_channel` `(channel, created)`.
- **Decision**: the name is `alert_deliveries` with admin read access (A), not `notifications` hidden from everyone (B). The Channels tab shows each channel's recent deliveries, and the name cannot be confused with the channels collection.

**Down migration**: delete `alert_deliveries`, `alert_rules` and `notification_channels`, then revert `alerts`.

**Decision on quiet hours storage**: per channel (A), not in `settings.quiet_*` (B). An admin can keep a webhook or e-mail channel unrestricted at night while a phone push channel stays quiet. The cost is 3 fields.

### 2.2 `internal/schema/schema.go`
- Add constants `AlertRules = "alert_rules"`, `NotificationChannels = "notification_channels"` and `AlertDeliveries = "alert_deliveries"`. Add the channel kinds (`ChannelEmail` …) and the delivery statuses and events.
- `Reserved` (schema.go:325-327) becomes `{"api_tokens"}`.
- `Encrypted` (schema.go:525): replace the string key with `NotificationChannels: {"config"}`.
- `Audited` (schema.go:578-579):
  - `{Name: AlertRules, Label: "kind"}` stays.
  - `notification_channels` becomes `{Name: NotificationChannels, Label: "name", Ignore: []string{"status", "last_error", "last_sent_at", "last_test_at"}}`. Today the label is `"kind"`.
  - `alerts` and `alert_deliveries` are not audited. Add `alert_deliveries` to the comment at schema.go:558-560 ("derived, high volume").
- Once the collection exists, two tests stop skipping it: `TestEncryptedFieldsAreHiddenText` (internal/panel/panel_test.go:63-86) and the audit sealing test (internal/audit/audit_test.go:370-374).

### 2.3 New package `internal/alertrules` (contract)
- `Kinds`: the 9 kinds of §3.
- `KindOf(rule string) string`: identity for the 8 named kinds. `backup_skipped` and `backup_retention` map to `backup_failed`. Everything else, including `notification_failed`, maps to `other`.
- One `Params` struct per kind, `Defaults(kind)`, `Validate(kind, raw json) (Params, validation.Errors)`, and `Load(app, kind) (Rule, error)`. A missing or invalid stored value falls back to the defaults and is logged.
- **Decision**: a separate package (A), not `events.KindOf` plus a loader in panel (B). The notify, panel and test code all read thresholds from one place, and it can be unit-tested without a panel.

### 2.4 docs/data-model.md rows
- `alerts` (:32): add `data` (json), `acknowledged_at`, `acknowledged_label` and `acknowledged_severity`. Add the sentence: "At most one alert per `rule` and `target` is not resolved (partial unique index)". Resolved alerts are removed after 90 days.
- `alert_rules` (:33): "One per kind (8 built-in rules + `other`), seeded; written through `/api/pc/alert-rules`" | `kind`, `enabled`, `notify_after_s`, `params` (json), `channels[]`.
- `notification_channels` (:34): "E-mail (the panel's SMTP relay), ntfy, Gotify, webhook; written through routes only" | `name`, `kind`, `enabled`, `min_severity`, `send_resolved`, `allow_private`, `summary`, `quiet_from`, `quiet_to`, `quiet_tz`, `config` 🔒, `status`, `last_error`, `last_sent_at`, `last_test_at`.
- New row `alert_deliveries`: "Outbox and ledger of notifications; one per alert, channel and event, never re-sent" | `alert`, `channel`, `event`, `status`, `severity`, `attempts`, `next_attempt`, `claimed_at`, `sent_at`, `reason`, `error`.
- :3: drop `alert_rules` and `notification_channels` from the reserved names.

### 2.5 metrics.db (not PocketBase)
- `internal/metrics/store.go` schema (store.go:45-87) gains:
  `CREATE TABLE IF NOT EXISTS restarts (host TEXT NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL, count INTEGER NOT NULL, PRIMARY KEY (host, name, ts)) WITHOUT ROWID`.
  An insert into an existing `(host, name, ts)` adds to `count`.
- `Rollup` (store.go:269) deletes `restarts` rows older than 24 h.
- `DeleteHost` (store.go:363) deletes the host's rows.

---

## 3. Rules

### 3.1 Shared evaluator facts
- `func (p *Panel) EvaluateAlerts(now time.Time)` lives in internal/panel/alert_eval.go. It runs from cron `pocketcloud_alerts` `* * * * *` as `func(){ p.EvaluateAlerts(time.Now()) }`.
- It is single-flight through `alertPass.TryLock()`, because PocketBase starts a pass every minute whether or not the previous one has ended. This follows the backupPass pattern (panel.go:136-140).
- It loads all rules once per pass.
- **It evaluates hosts whose status is not `offline`. Offline hosts are skipped: nothing opens or resolves for them.**
  - **Decision (B over A)**: the `agent_offline` alert already covers the host, and missing data is not health.
- **New metrics queries take explicit `from` and `to`.** `rangeOf` reads `s.Now()` (store.go:437-439), and swapping `Store.Now` in e2e would race with the gateway's writes.
- **Correction** (B's e2e plan): `Store.Write` stamps any sample more than 5 min from `s.Now()` as "now" (`sampleTime`, store.go:148-159). Tests that write history must therefore stamp samples within the last ~4m50s, and rule windows in tests must be ≤ 4 min.
- All raises go through `events.Raise(app, events.Alert{…, Data, At: now})` (§4).

### 3.2 Rule table

| # | Kind = alert `rule` | Signal (path:line) | Condition and window | Defaults (editable params) | Key `target` / `host` | Severity | Resolves when | Test trigger (unit / e2e) |
|---|---|---|---|---|---|---|---|---|
| 1 | `agent_offline` (existing const, internal/gateway/agent_api.go:36) | Gateway monitor `CheckOffline` (agent_api.go:416-458; Raise at :454): `last_seen` older than `OfflineAfter`, 30 s by default (gateway/server.go:163-165), ticking every 5 s (:166-168), nothing within `StartGrace` = `offlineGrace` 90 s (panel.go:40, :404). **Unchanged.** | Host silent for 30 s | `notify_after_s` 120. `OfflineAfter` is not editable here (owner Q). | host id / host id | critical | `hostCameBack` (agent_api.go:394-399) | Unit: the existing recovery_test.go:167-215 pattern. e2e `TestAgentOfflineNotifies`: `OfflineAfter=300ms`, `StartGrace=0`, stop the enrolled agent (connectivity_test.go:562-604 pattern); clear by restarting the agent |
| 2 | `host_cpu_high` (new) | metrics.db 10 s host samples (agent heartbeat and metrics every 10 s, internal/agent/config.go:83-86). New `Store.HostCPUMinutes(host, from, to) []MinuteMean{Minute, Mean, N}` | Opens when each of the last `minutes` complete minutes (complete = ending ≤ `now` truncated to the minute) has N ≥ 3 and mean ≥ `percent`. A minute with N < 3 is unknown: it never opens and never counts toward clearing | `percent` 90 (50-100), `minutes` 10 (1-120) | host id / host id | warning. `data`: `{percent: round(window mean), threshold, minutes, top_container}`. `top_container` comes from new `Store.TopContainer(host, from, to)`: the container series with the highest mean CPU, docker id mapped to `containers.name` (`docker_id` set at internal/agent/inventory.go:21, metrics `ContainerId` at internal/agent/metrics.go:160). No container % is shown, because container CPU is on the per-core docker-stats scale (metrics.go:175-185) | The 2 newest complete minutes with N ≥ 3 both have mean < `percent − 10`; or the host has no host sample for 15 min while not offline | Unit: write samples into a temp Store and call `EvaluateAlerts(t0)`. e2e `TestHighCPUNotifies`: `testutil.NewHost` set to `online`, `last_seen=now`, no agent (so no competing writes). PUT the rule `{minutes:3}`. Write host samples at 97 % from now−4m40s to now every 10 s, plus one container sample. `EvaluateAlerts(time.Now())`. Clear: samples at 20 % for the next 2 complete minutes, using `EvaluateAlerts(now+2m)` with samples stamped inside the skew window |
| 3 | `host_disk_full` (new) | New `Store.MountStats(host, from, to) []MountStat{Mount, Device, N, MinPct, MaxPct, LastAt}` over the mount series (store.go:220-229). Fallback when the host reports no mount for 15 min: root from `hosts.disk_used_bytes/disk_total_bytes` (agent_api.go:230-231), mount `/` | Window [now−2m, now], N ≥ 3. Opens when `MinPct ≥ percent`. Critical when `MinPct ≥ critical_percent`. An open critical alert drops back to warning only when `MaxPct < critical_percent − 3` | `percent` 85 (50-99), `critical_percent` 95 (percent+1 to 100) | `<host>:<mount>`, `sha256` hex when longer than 255 (as `alertKeyOf`, backup_restores_life.go:530-539) / host id | warning or critical. `data`: `{mount, percent, threshold}` | `MaxPct < percent − 5`; or the mount is not reported for 15 min while the host is not offline | Unit: mount samples at 90 (warning), 96 (critical, same record), 93 (stays critical), 91 (warning), 79 (resolved), stale (no change). e2e `TestFullDiskNotifies`: the same host setup as #2, host samples with `mounts:[{/srv,90/100}]` for 40 s, evaluate; clear with 70/100 |
| 4 | `container_restart_loop` (new) | Ledger: `OnRecordUpdateExecute(schema.Containers)`. Before `e.Next()`: `delta = restart_count − Original().restart_count`. After `e.Next()` succeeds and `delta > 0`: `p.Metrics.NoteRestarts(host, name, delta, time.Now())`. Errors are only logged. Inventory saves records only on change (internal/inventory/inventory.go:213-241) and fires record hooks; no containers hook exists today. Then `Store.RestartsSince(host, from, to) map[name]int` | Sum of deltas for the name within [now−`minutes`, now] ≥ `restarts` | `restarts` 3 (2-100), `minutes` 10 (1-120) | `<host>:<container name>` (survives a compose recreate) / host id | warning; **critical when the container's `system_role` ≠ ""** (edge or agent; adopted from B). `data`: `{container, restarts, minutes}` | Sum in the window is 0 and the record's `state` ≠ `restarting`; or no container record of that name exists on the host | Unit: ledger insert/aggregate; hook with a fake record update; evaluator open/critical/resolve. e2e `TestRestartLoopNotifies`: fake Docker `POST /containers/{id}/restart` ×3 against `engine.Host()`. fakedocker increments `Restart` and broadcasts `restart` (fakedocker.go:726-730); the agent forwards a `container_updated` and the hook records the deltas. `EvaluateAlerts(now)`; clear with `EvaluateAlerts(now+11m)` |
| 5 | `certificate_expiring` (existing const, internal/panel/acme.go:55) | `checkCertificateExpiry` (acme.go:980-1015) from `MarkExpiredCertificates` (edge.go:821), cron `7 * * * *` (edge.go:100). **Change**: read `days` and `critical_days` from the rule instead of `expiringWithin` (edge.go:37) and `acmeAlertCritical` (acme.go:52). The UI "expiring" state (edge.go:932) keeps its constant | Certificate in use and time left < `days` | `days` 14 (1-60), `critical_days` 7 (0 to days−1) | certificate id / "" | warning; critical when < `critical_days`. `data.days_left` | As today (acme.go:998-1003, :930, :111-115) | e2e `TestExpiringCertificateNotifies`: uploaded certificate with `not_after=now+5d` served by an edge, then `MarkExpiredCertificates()` (panel_https_test.go:328-338 pattern). Clear: PUT the rule `{days:3, critical_days:1}`; the route runs `MarkExpiredCertificates`, which resolves the alert. This also proves the thresholds are editable |
| 6 | `certificate_failed` (acme.go:54) | `acmeFailed` (acme.go:938-975; Raise :971). **Unchanged** | Every failed attempt | none; `notify_after_s` 0 | certificate id / "" | warning; critical when the current certificate expires within 7 d (acme.go:967-970) | On issue (acme.go:930), not needed (:636), delete (:113) | e2e `TestFailedRenewalNotifies`: the failing ACME fixture of acme_test.go:561; clear with a successful issue in the same fixture |
| 7 | `backup_failed` (kind; rules `backup_failed`, `backup_skipped`, `backup_retention`, backup_jobs.go:80-84) | `raiseJobAlert` (backup_jobs.go:1030-1043); failed via `alertFailure` (:1010-1022), skipped via `noteSkip` (:964-972, alerting only for offline-at-slot :805 and never-started :1501). **Unchanged** | As today | none; `notify_after_s` 0 | `<job>:<target>` / job host | failed: warning while a retry is planned, critical afterwards; skipped and retention: warning | Successful run (backup_jobs.go:1502-1507), job or target changes (:120-164) | e2e `TestFailedOrSkippedBackupNotifies`: the jobsHarness failing run (internal/e2e/backup_jobs_test.go:538) and offline-at-slot skip (:576); a successful run resolves both. Assert one `opened` for each alert |
| 8 | `dns_provider_failed` (dns.go:35) | `refreshProviderAlert` (dns.go:39-62), from hooks on provider and zone update and delete (dns.go:135-154); status set by `testProvider` (dns.go:410-470). **Unchanged** | Provider or a managed zone has status error | none; `notify_after_s` 0 | provider id / "" | warning | All answer again; provider delete | e2e `TestDNSProviderErrorNotifies`: a `dns.RegisterFake` provider that fails (internal/dns/dns.go:123; domains_page_test.go:101 pattern), run the test route; clear by making the fake succeed and testing again |
| 9 | `other` | Every other rule: `audit_integrity`, `recovery_kit`, `panel_backup`, `panel_restored`, `backup_check_*`, `backup_restore*`, `db_temporary_left` and the new `notification_failed` | — | `notify_after_s` 0 | — | — | — | Unit: `KindOf` covers every rule constant (guard test greps `RaiseAlert(` call sites) |

### 3.3 Enabled semantics
**Decision (A over B)**: `enabled=false` mutes notifications for that kind. B's choice, making `RaiseAlert` a no-op, would hide backup and certificate failures from the Overview, the sidebar dots and the Backups and Domains pages, all of which depend on those alerts.
- For the three metric kinds, disabled also means they are not evaluated. The PUT route resolves their open alerts at once.
- Pending deliveries of a disabled kind become `skipped` (`rule_disabled`).

### 3.4 Known biases (documented, not fixed)
- Host CPU samples cover 1-10 s windows (internal/agent/hostinfo.go:93-117); per-minute means smooth this.
- Disk `used` includes the root-reserved blocks and `available` is dropped (internal/agent/disk_unix.go:11-19). used/total therefore reads up to ~5 points below `df`'s Use% on ext4. It matches the UI bars (web/src/lib/hosts.tsx:40-73).
- tmpfs, overlay and second mounts of one device are not reported (hostinfo.go:269-299).
- Restarts that happened while the panel or agent was disconnected arrive as one delta at the next snapshot (internal/agent/inventory.go:96-130), stamped with that time.

---

## 4. Lifecycle and de-duplication

States: `open → acknowledged → resolved`, and `open → resolved`. Resolved is final: a recurrence is a new record, as today.

Changes in `internal/events/events.go`:
- **New type** `Alert{Rule, Target, Host, Severity, Message string; Data map[string]any; At time.Time}` and `Raise(app, Alert) error`. `RaiseAlert` (events.go:42) becomes a wrapper with `Data=nil` and `At=zero` (meaning now), so the 26 existing call sites do not change.
- **Transactional**: `Raise` and `ResolveAlert` run their find and save inside `app.RunInTransaction`.
  - It nests into a caller's transaction when the caller passes its `txApp` (pocketbase core/db_tx.go:25-31). All current transactional callers do; for example `raiseJobAlert` passes `tx` (backup_jobs.go:1031-1038).
  - Writes are serialized on the single-connection nonconcurrent DB (pocketbase core/base.go:1273-1275).
  - The partial unique index is the backstop: if the insert fails on it, `Raise` retries once as a refresh.
- **Refresh** (existing alert found):
  - Set `last_seen`, `message` and `severity` (as today, events.go:50-54), and `data` only when it is non-nil.
  - **Re-open on escalation** (A): if `status=acknowledged` and rank(new severity) > rank(`acknowledged_severity`), then set `status=open`, clear `acknowledged_by/_at/_label/_severity`, and log `alert.reopened` (warning). Otherwise an acknowledged alert stays acknowledged.
  - **Decision**: A over B (where acknowledgement suppresses escalation). An acknowledged disk warning must not hide the disk reaching 97 %.
- **`Acknowledge(app, id, actorID, label)`**:
  - `open` → `acknowledged`, setting `acknowledged_by` (empty for a superuser), `_at`, `_label` and `_severity=severity`; logs `alert.acknowledged` (info, `"<label> acknowledged: <message>"`).
  - Already `acknowledged` → no-op.
  - `resolved` → `ErrResolved`.
- **`ResolveByID(app, id, label)`**: manual resolve. Sets `resolved` and `resolved_at` and logs `alert.resolved_manually` (info). Needed above all for `audit_integrity`, which never resolves itself (routes_audit.go:84 is its only call). If the condition persists, the producer raises a new record.
- **`ResolveAlert`** is unchanged in meaning: it resolves open and acknowledged alerts alike (events.go:75-90).
- **`PruneAlerts(app, retention)`**: deletes `status='resolved' AND resolved_at < now−90d`, with their deliveries through the cascade. Use `app.Delete` per record in batches of 500 so the cascade runs. It is called from the existing `pocketcloud_events_retention` job at `50 3 * * *` (panel.go:360-364).
- **Flap damping** (B), in the planner (§5.2): when an alert with the same `(rule, target)` was resolved less than 10 min before the new alert's `first_seen`, the hold becomes `max(notify_after_s, 600 s)`. If the alert resolves within the hold, nothing is sent. A flapping target therefore costs at most one opened and one resolved notification per 10 min.

---

## 5. Notifications

### 5.1 Guarantees
- **AC2**: UNIQUE `(alert, channel, event)` means that per alert, a channel can be told at most once `opened`, once `escalated` and once `resolved`. Rows are never deleted while the alert exists, and the planner inserts with "ignore unique conflict". A restart, a re-plan or a refresh therefore cannot create a second row.
- **Crash during a send**: the claim (`status=sending`) commits before any network I/O. The first dispatcher action after OnServe turns every `sending` row into `uncertain` (reason `panel_stopped`) and logs `notification.uncertain` (warning) with the channel and alert ids. Such a row is never re-sent, so delivery is at most once.
  - The serve lock means only one panel runs per pb_data (`serveLock`, panel.go:61-63), so any `sending` row belonged to a dead process.
  - **Decision**: A's name `uncertain` over B's `failed`. "Failed" would wrongly mark a healthy channel as `error`, and `uncertain` still routes the later `resolved` message.
  - Webhook receivers can de-duplicate on `X-PocketCloud-Delivery`.

### 5.2 Planner (stateless reconciliation)
**Decision (B over A)**: a reconciling planner instead of A's enqueue in the alert's save hook. It is idempotent and restart-safe by construction, it adds no failure mode to the 26 producer write paths (several run inside `RunInTransaction`), and a superuser PATCH is handled the same way.

`func (p *Panel) DispatchNotifications(now time.Time)` lives in internal/panel/notify_dispatch.go and is single-flight (`notifyPass.TryLock()`). It runs:
- from cron `pocketcloud_notifications` `* * * * *`;
- 2 s after any alert create or update. `OnRecordAfterCreateSuccess` / `OnRecordAfterUpdateSuccess(schema.Alerts)` run after commit; they call `p.later.after(2*time.Second, …)`, debounced with an atomic flag.

**Plan step.**
- Candidates: alerts with `status != 'resolved'`, plus alerts with `resolved_at ≥ now−24h`.
- For each, `kind = alertrules.KindOf(rule)` and its rule. If the rule is disabled, mark the alert's `pending` rows `skipped` (`rule_disabled`) and continue.
- **opened**: inserted when all of these hold:
  - `status=open`;
  - the channel is in `rule.channels`, `enabled`, and `channel.created ≤ alert.first_seen` (no backfill);
  - `severity ≥ channel.min_severity`;
  - `now ≥ first_seen + hold`;
  - for `notification_failed`: the channel is not the alert's target.

  The row is inserted with `pending`, `next_attempt=now` and `severity=alert.severity`.
- **escalated**: inserted when all of these hold:
  - `status=open` and `severity=critical`;
  - an `opened` row for that channel exists with status ∉ {pending, sending} and `severity` < critical;
  - no `escalated` row exists.

  At most one per alert and channel.
- **resolved**: inserted when `status=resolved`, `channel.send_resolved` is on, the channel is enabled, and an `opened` or `escalated` row for that channel has status `sent` or `uncertain`. The routing comes from the rows, not from the current `rule.channels`, so a channel that announced a problem also announces that it ended.
- **Skip**: `pending` `opened` and `escalated` rows whose alert is now `acknowledged` (reason `acknowledged`) or `resolved` (reason `resolved_before_sent`) become `skipped`. A problem that is over before anyone was told is never mentioned.

**Deliver step.**
1. Select up to 50 rows with `status='pending' AND next_attempt ≤ now`, ordered by `next_attempt`. Group them by channel. At most 4 channels run concurrently; rows within one channel run sequentially. What is left over waits for the next pass, which acts as a storm valve.
2. Re-read the alert and the channel.
   - Channel disabled → `skipped` (`channel_disabled`).
   - A `resolved` row whose `opened` row is still `sending` waits.
3. **Quiet hours** (§5.3): if the row is held, set `next_attempt` = the end of the window and continue. This does not count as an attempt.
4. **Claim**: `status=sending`, `claimed_at=now`, `attempts+1`, `severity=alert.severity` (current). Save, and the claim commits.
5. **Send** with a 15 s context derived from the dispatcher's lifetime context.
6. **Settle**:
   - **Success** → `sent` and `sent_at`. The channel gets `status=ok` and `last_sent_at`. A `notification_failed` alert for the channel is resolved.
   - **Transient error** (network, 5xx, 408, 425, 429, SMTP 4xx) → back to `pending`, `next_attempt = now + [1m, 5m, 15m, 60m][attempts−1]`. A `Retry-After` header is honoured up to 1 h. On the 5th attempt → `failed`.
   - **Permanent error** (3xx, other 4xx, SSRF refusal, invalid config, a seal that cannot be opened, SMTP 5xx) → `failed` at once.
   - **On `failed`**: the channel gets `status=error` and a redacted `last_error`; log `notification.failed` (warning, `"Could not notify via <name>: <reason>"`); `Raise(notification_failed, target=channel id, host "", warning)`.
   - **Context cancelled** (shutdown) → `uncertain`.

**Lifecycle.**
- `startNotifications()` runs at the end of OnServe, next to `p.evaluateRecoveryAlerts()` (panel.go:330). It runs the `sending→uncertain` sweep and creates the lifetime context.
- `stopNotifications()` runs in OnTerminate right after `p.later.stop()` (panel.go:341) and before the database closes. It cancels the context and waits.
- Tests call `DispatchNotifications(now)` directly.

**Decision on retries**: B's schedule (5 attempts over ~81 min) instead of A's 8 attempts over ~4 h. It is simpler to test, and a persistently failing channel raises `notification_failed` sooner.

### 5.3 Quiet hours
- **Per channel**: `quiet_from`, `quiet_to` and `quiet_tz`. A window may cross midnight. It is computed in wall-clock time with `time.Date(..., loc)` for the current and previous day, so DST is handled. `from == to`, or both empty, means off.
- `internal/notify` imports `time/tzdata`. The panel image already has tzdata (images/panel/Dockerfile:30), but a bare binary would not.
- **Critical always gets through**: `opened` and `escalated` rows whose alert is critical at send time, and `resolved` rows whose last sent severity was critical, are never held.
  - **Decision (B)**: no per-channel `quiet_critical` toggle. Fewer fields; owner Q5.
- **Held**: warning and info `opened` rows, and `resolved` rows of non-critical alerts. They stay `pending` with `next_attempt` = the window's end. When the window ends, the plan step has already skipped rows whose alert was acknowledged or resolved meanwhile, so only what still matters is sent. A warning that came and went at night produces nothing. There is no digest.

### 5.4 Message contents (English, owner Q9)
- **Title**: `[PocketCloud] Critical: <message>`, or `Warning:`, `Info:`, `Escalated to critical:`, `Resolved:`. CR and LF are stripped; capped at 200 characters.
- **Body**:
  - `alert.message`
  - `Server: <host name>` when there is a host
  - `Since: 2026-12-21 08:14 UTC`, plus the channel's `quiet_tz` local time when it is set
  - for resolved: `Lasted 2 h 14 min`, and `Acknowledged by <label>` when it was acknowledged
  - `<settings.public_url>/alerts` (left out when `public_url` is empty; `settingsRecord`, routes_audit.go:62-71)
- **E-mail**: text/plain UTF-8, Subject Q-encoded, `From: smtp_from`, `To:` the channel's recipients, `Message-ID: <delivery-id@pocketcloud>`, `Auto-Submitted: auto-generated`. Resolved mails carry `In-Reply-To` and `References` set to the `opened` row's Message-ID.
- **ntfy**: `POST {url}/{topic}` with the body as text.
  - Headers: `Title`, `Priority` (5 critical, 4 warning, 3 info, 2 resolved), `Tags` (`rotating_light`/`warning`/`information_source`/`white_check_mark`), `Click: <link>`.
  - `Authorization: Bearer <token>` or Basic, when set.
- **Gotify**: `POST {url}/message` with the header `X-Gotify-Key` (never `?token=`). JSON `{title, message, priority: 8/5/2, extras: {"client::notification": {"click": {"url": link}}}}`.
- **Webhook**: `POST` with `Content-Type: application/json`:
  ```json
  {"version":1,"event":"opened|escalated|resolved|test","delivery":"<row id>","sent_at":"…",
   "alert":{"id","rule","kind","target","host","host_name","severity","status","message","data",
            "first_seen","last_seen","resolved_at","acknowledged_at","url"}}
  ```
  - Headers: `X-PocketCloud-Event`, `X-PocketCloud-Delivery` (the same on retries), `X-PocketCloud-Timestamp` (unix seconds), and `X-PocketCloud-Signature: sha256=<hex HMAC-SHA256(secret, ts + "." + body)>`.
- **On acknowledge**: nothing is sent. Pending `opened` and `escalated` rows are skipped.
- **On resolve**: one `resolved` per channel that was told, if `send_resolved` is on.
- **Test send**: `POST /notification-channels/{id}/test` sends synchronously with `event:"test"` and the title `[PocketCloud] Test`. It writes no ledger row. It updates `status`, `last_error` and `last_test_at`, and resolves the channel's `notification_failed` alert on success.
- **Routing**:
  - `alert_rules.channels` per kind.
  - A new channel is added to every rule unless `all_rules:false` is sent (B).
  - `min_severity` filters `opened`.
  - `other` covers every rule outside the 8 kinds.

---

## 6. Channels and security

### 6.1 Per-kind configuration
| Kind | Plain fields | Sealed `config` JSON | Validation |
|---|---|---|---|
| email | `summary` = the recipients | `{to: [≤10]}` | Each `net/mail.ParseAddress`, no CR/LF. 400 "Set up outgoing mail in Settings first." when `settings.smtp_host` or `smtp_from` is empty |
| ntfy | `summary` = `scheme://host[:port]` | `{url, topic, token?, username?, password?}` | `url` is the server base; topic `^[-_A-Za-z0-9]{1,64}$`; a token or user/password pair, never both |
| gotify | as above | `{url, token}` | token required, ≤ 256, no whitespace |
| webhook | as above | `{url, secret}` | URL may have a path and query (sealed); `secret` generated with `randomSecret()` (internal/panel/sites.go:207) |

All URLs: ≤ 2048 characters; `https`, or `http` only with `allow_private`; a host is required; no userinfo and no fragment; port 80, 443 or 1024-65535.

### 6.2 Writing, keeping and never returning secrets
- Routes `Set("config", plaintextJSON)`. `bindEncryption` seals it on create and update (internal/panel/encryption.go:16-46). The audit records it only as `"config":"changed"` (internal/audit/writer.go:431-439, `isSecretField` :491-496).
- Saves use `e.App.SaveWithContext(audit.WithActor(e.Request.Context(), audit.ActorFromRequest(e)), record)` as mail.go:170 does. Not `p.App.Save` as dns.go:322 and :379 do, which falls back to the System actor.
- Responses return the record. The hidden `config` drops out (pocketbase apis/record_crud.go:671-684); the route also never adds it.
- **PATCH semantics**: pointer fields. A secret field that is omitted or empty keeps its stored value (the EAB HMAC pattern, acme.go:207-218).
  - If an ntfy or Gotify URL's `host:port` changes and the token or password is not given again → 400 "Enter the token again for the new address." A stored credential is never sent to a new host.
  - **Decision**: B's explicit 400 over A's silent clear. No silent loss.
  - The webhook secret is panel-generated and kept.
- **Webhook secret**: returned only once, in the create response (`secret`) and from `POST …/{id}/secret` (rotate). There is no reveal route.
  - **Decision**: B. Smaller surface, and rotation covers a lost secret.
- **Read only at use**: `p.Box.OpenString(config)` inside the sender (the `smtpSecret` pattern, mail.go:71-88). The SMTP password is opened at send time from `settings.smtp_password`.
- **Never stored or logged in plain text**: no commands are involved, because the panel sends by itself. `alerts`, `events`, `alert_deliveries.error`, `last_error`, `p.Log` and audit notes get only redacted reasons. There is no generic log scrubber, so senders must never log raw errors.

### 6.3 SSRF policy (`internal/notify/guard.go`)
```go
// allowed is the only address decision for ntfy, Gotify and webhooks.
func allowed(ip netip.Addr, allowPrivate, allowLoopback bool) bool {
    ip = ip.Unmap()
    switch {
    case !ip.IsValid():
        return false
    case ip.IsLoopback():
        return allowLoopback // test seam only
    case ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast(),
        ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast(),
        zeroNet.Contains(ip) /* 0.0.0.0/8 */, reservedNet.Contains(ip) /* 240.0.0.0/4 incl. broadcast */:
        return false // 169.254.169.254, fe80::/10 included
    case dns.IsPublic(ip): // internal/dns/dns.go:288-300
        return true
    default:
        return allowPrivate // RFC 1918, ULA, CGNAT, 192.0.2.0/24 (TEST-NET-1, needed for 192.0.2.2), …
    }
}
```
- **Correction** (B's guard): `0.0.0.0/8` and `240.0.0.0/4` fall to `allowPrivate` there, because `IsPublic` rejects them only through `nonPublic` (dns.go:305, :312). They are refused explicitly here.
- **Client**:
  - `net.Dialer{Timeout: 5s, Control: guard}`. `Control` sees the actual IP being dialled, after resolution, which defeats DNS rebinding and odd IP spellings. It also checks the port policy.
  - `Transport{Proxy: nil, TLSHandshakeTimeout: 5s, ResponseHeaderTimeout: 10s, TLSClientConfig{MinVersion: TLS12}}` with system roots. No self-signed trust option.
  - `Client{Timeout: 15s, CheckRedirect: return http.ErrUseLastResponse}`. A 3xx is a permanent failure: "PocketCloud does not follow redirects."
  - Response bodies go through `io.Copy(io.Discard, io.LimitReader(body, 64<<10))` and are never stored. Request bodies are ≤ 16 KiB.
- **At save**: the URL checks of §6.1. An IP literal that `allowed` refuses gives 400. A DNS name is resolved once (3 s) for an early, clear error; the dial-time check stays authoritative.
- **LAN opt-in**: per channel, `allow_private`, default **false**. It is a visible, audited checkbox with the help text "Only for services on your own network, such as Gotify at 192.168.1.10." Loopback and link-local are never allowed, even with it.
- **Test seam**: `Panel.NotifyLoopback atomic.Bool`, set only from Go, like `ManualEdges` (panel.go:127). The e2e harness sets it so `httptest` receivers on 127.0.0.1 are allowed. The guard's own tests run without it.
- **SMTP is not guarded**: it is the admin's existing panel-wide relay (#51), which PHP sites already use, and it may be 127.0.0.1.

### 6.4 SMTP
- **Decision (both designs)**: use the panel relay in `settings.smtp_*`, not PocketBase's own mail settings. Its password is sealed in `settings.smtp_password` (schema.go:528); PocketBase's SMTP password is not under `Box`. Owner Q1.
- The relay is read through `settingsRecord()` and `smtpPort` / `smtpTLS` (mail.go:90-104: port 587 by default, `tls` on 465, otherwise `starttls`).
- A new `internal/notify/smtp.go` on `net/smtp`:
  - dial timeout 10 s; a 30 s deadline on the whole conversation;
  - `tls` = implicit TLS;
  - `starttls` = STARTTLS **required**, an error if the server does not offer it;
  - `off` = plain, and AUTH is refused over plain unless the host is loopback, which keeps the mailpit check working.
- PocketBase's `mailer.SMTPClient` is not used, because it has no timeout (no timeout or dial setting in pocketbase tools/mailer/smtp.go).

### 6.5 Redaction (`internal/notify/redact.go`)
- Senders return `*notify.Failure{Reason string, Permanent bool}`.
- The reason is built from fixed sentences:
  - "The connection was refused."
  - "The connection timed out."
  - "<host> answered 401 Unauthorized."
  - "The TLS handshake failed: <x509 reason>."
  - "<host> resolves to a private address (10.0.0.5); allow private addresses for this channel to reach it."
  - "The SMTP server refused the message: 550 …"
- `*url.Error` is always unwrapped first, because its text holds the full URL.
- Finally, `redact(reason, url, urlPath, query, topic, token, password, secret)` replaces any secret substring that is left with `…`.

---

## 7. Routes and roles

All routes go under the `/api/pc` group with `apis.RequireAuth()` (panel.go:296), through a new `p.bindAlertRoutes(group)` added after `bindMailRoutes` (panel.go:309). Roles use `requireRole` (routes_audit.go:164-174), which lets superusers through. Errors are user-facing sentences; field errors are `validation.Errors{…}.Filter()` (the acme.go:220-235 style).

| Method and path | Role | Body | Response | Errors |
|---|---|---|---|---|
| `POST /alerts/{id}/acknowledge` | operator, admin | — | 200 alert record | 404; 409 "This alert is already resolved."; 200 unchanged if already acknowledged |
| `POST /alerts/{id}/resolve` | admin | — | 200 alert record | 404; 200 unchanged if already resolved |
| `PUT /alert-rules/{kind}` | admin | `{enabled?, notify_after_s?, params?, channels?[]}` | 200 rule record | 404 unknown kind; 400 field errors (ranges in §3.2; channels must exist). Afterwards: a metric kind re-evaluates through `p.later.after(0, …)` and, when disabled, resolves its open alerts; `certificate_expiring` runs `p.later.after(0, p.MarkExpiredCertificates)` |
| `POST /notification-channels` | admin | `{name, kind, enabled, min_severity, send_resolved, allow_private, quiet_from, quiet_to, quiet_tz, config, all_rules=true}` | 201 `{channel, secret?}` (secret for webhook only) | 400 field errors, SSRF refusals, e-mail without a relay; 409 duplicate name |
| `PATCH /notification-channels/{id}` | admin | the same fields, all optional; `config` partial; omitted or empty secrets keep their values | 200 channel | 400 (including a host change without the token); 404 |
| `DELETE /notification-channels/{id}` | admin | — | 204. In one transaction: remove the id from every `alert_rules.channels`, delete the record (deliveries cascade), resolve its `notification_failed` | 404 |
| `POST /notification-channels/{id}/test` | admin | — | 200 `{ok: bool, error?: string}` (redacted) | 404; a 20 s route timeout gives 504 |
| `POST /notification-channels/{id}/secret` | admin | — | 200 `{secret}` (rotated) | 400 if not a webhook; 404 |

**PocketBase API rules (rules_test.go rows)**, added to the matrix at internal/panel/rules_test.go:122-143:
- `alerts`: unchanged, `everyone, nobody, nobody, nobody` (:128)
- `alert_rules`: everyone, nobody, nobody, nobody
- `notification_channels`: adminsOnly, nobody, nobody, nobody
- `alert_deliveries`: adminsOnly, nobody, nobody, nobody

Seed records with `saveRecord` (rules_test.go:265-283), with a fake sealed `config`.

Viewers can read alerts and rules but cannot acknowledge. #36 (roles and API tokens) is not touched.

---

## 8. Web UI

### 8.1 Shared alerts list
- `web/src/lib/alerts.tsx`: `openAlertsQuery.fields` (alerts.tsx:20-21) gains `,data,acknowledged_at,acknowledged_label`. Update together with it:
  - the exact-object assertion in Layout.test.tsx:291-320;
  - `openAlertsFields` in internal/panel/overview_load_test.go:40.
- Add `useOptionalOpenAlerts()`, which returns null outside the provider.
- `web/src/lib/types.ts:119-128`: `Alert` gains `data?: Record<string, unknown>`, `acknowledged_at`, `acknowledged_label` and `resolved_at`. Add new types `AlertRule`, `NotificationChannel` and `AlertDelivery`.
- **Request budget**: the Overview stays at `{alerts:3, …}` (OverviewLoad.test.tsx:103-111). No page except the History tab reads alerts itself. The pill and the CPU item come from `useOpenAlerts().items`.

### 8.2 Header bell (`components/HeaderBell.tsx`)
- Rendered by `PageHead` (Layout.tsx:243-269) on every page, before `actions`. It renders nothing without the provider.
- The badge counts `status==='open'`, shows `99+` above 99, and is `aria-hidden`.
- The label follows the existing semantics (Overview.tsx:862-872): it never says "none" while loading or after an error. Keys move from `overview.bell*` to `alerts.bell*`.
- **Elsewhere**: a non-modal popover. A disclosure button with `aria-expanded`; Escape and an outside click close it and return focus to the bell.
  - It lists up to 6 unresolved alerts: open first, then by severity, then newest. Each has its title (`alertText` with the host name from `useHosts()`), a relative time and an "Acknowledged" tag.
  - Operators get an Acknowledge button per open alert.
  - The footer has "All alerts" → `/alerts`.
- **On the Overview**: `PageHead` gets `onBell={focusAttention}`, which keeps #33's documented and tested behaviour (Overview.tsx:876-881). The Overview's own bell markup (Overview.tsx:893-902) is removed in favour of `HeaderBell`, with the same `.bell` classes (app.css:3900-3921).
- **Decision (B over A)**: popover elsewhere, focus on the Overview. It keeps the existing bell contract and tests (Overview.test.tsx:486-542), where A would have replaced them.

### 8.3 Sidebar
- New System nav item `nav.alerts` → `/alerts`. Its `count` is the open alerts and its `dot` is `alertDot(alerts)` (Layout.tsx:70-78), both from the existing list.
- The bottom "open alerts" link (Layout.tsx:217-222) is removed, and Layout.test.tsx:322-331 is updated (owner Q11).

### 8.4 `/alerts/:tab?` page (`pages/Alerts.tsx`; route added in App.tsx:53-116)
- **Open**: the Layout's list as a table (severity, title, server, since, status) with Acknowledge (operator+) and Resolve (admin, `ConfirmDialog`). Toasts come from `useToast()`.
- **History**: loaded only when the tab is opened. `useLiveList("alerts", {filter: "status = 'resolved'", sort: "-resolved_at", perPage: 50})`, with "Show more". This 4th filtered read happens only here.
- **Rules** (`components/AlertRules.tsx`):
  - The 9 kinds, each with name, a threshold sentence ("CPU over 90 % for 10 min"), the delay, the channel count, and an enabled switch.
  - Admins edit in a `Drawer` with numeric inputs and units per kind, "Notify after", and channel checkboxes. Others see the table read-only; operators and viewers see the number of channels, not their names.
- **Channels** (admin, inside `RequireRole`; `components/NotificationChannels.tsx`):
  - Cards per channel: kind, name, summary, status pill, last sent or last error, and the last 50 deliveries (expandable). Actions: Test (toast with the result), Edit, Delete (`ConfirmDialog`).
  - The add/edit `Drawer`:
    - kind picked with a `ChoiceGroup` (ui.tsx:546-607), then the fields per kind;
    - secret inputs are empty, with the placeholder "Saved; leave empty to keep";
    - quiet hours: two `type=time` inputs and a time-zone select (`Intl.supportedValuesOf('timeZone')`, browser zone first), with the note "Critical alerts are sent even during quiet hours.";
    - the warned `allow_private` checkbox;
    - "Use for all rules" (default on).
  - E-mail shows the relay's status, with a link to Settings → Outgoing mail when it is missing.
  - A new or rotated webhook secret is shown once in a `CodeBlock`.
- API calls live in a new `lib/notifications.ts`, using `pb.send` (as lib/dns.ts does).

### 8.5 Overview
- **Server row**: a host that is not offline and has an unresolved `host_cpu_high` alert in `useOpenAlerts().items` shows a warn `StatusPill` with `host.status.load` ("Load" / "Zátěž") in place of `HostStatusPill` (Overview.tsx:191-193). **Load the dataviz skill before editing this row or anything next to `HostUsage`** (an owner rule).
- **Needs attention**: `detailOf` cases (web/src/lib/overview.ts:935-987):
  - `host_cpu_high` → `overview.cpuTop` with `{container}`;
  - `host_disk_full` → mount and percent;
  - `container_restart_loop` → `overview.restarts` (plurals).

  `subjectOf` falls back to the host name (overview.ts:882-931).
- **Links**: `alertLink` (web/src/lib/events.ts:79-114): `container_restart_loop` → `/servers/<host>/containers` (that tab exists, ServerDetail.tsx:64); the CPU and disk kinds use the host fallback; `notification_failed` → `/alerts/channels`.
- `alertText` (events.ts:41-48) spreads `alert.data` into the interpolation values before `name`.
- Operators get a small Acknowledge `IconButton` on each Needs attention item.
- Fixture `a5` in overview.fixtures.ts is the design's vps-wedos `host_cpu_high`, with `data.top_container: "n8n-worker"`. Update the "four open alerts" comment.

### 8.6 i18n (en.json and cs.json; Czech plurals one/few/many/other; informal "ty"; "serve" is translated as "obsluhovat")
| Key | en | cs |
|---|---|---|
| `alert.host_cpu_high` | `{{name}}: CPU over {{threshold}} % for {{minutes}} min` | `{{name}}: CPU nad {{threshold}} % už {{minutes}} min` |
| `alert.host_disk_full` | `{{name}}: {{mount}} is {{percent}} % full` | `{{name}}: disk {{mount}} je plný na {{percent}} %` |
| `alert.container_restart_loop` | `{{name}}: {{container}} keeps restarting` | `{{name}}: kontejner {{container}} se pořád restartuje` |
| `alert.notification_failed` | `Notifications via {{name}} fail` | `Upozornění přes {{name}} se nedaří poslat` |
| `alert.unnamed.*` | variants of the 4 above | |
| `overview.cpuTop` | `{{container}} takes the most` | `Nejvíc bere kontejner {{container}}` |
| `overview.restarts_one/_other` (en), `_one/_few/_many/_other` (cs) | `{{count}} restart in {{minutes}} min` … | `{{count}} restart / restarty / restartu / restartů za {{minutes}} min` |
| `host.status.load` | Load | Zátěž |
| `nav.alerts` | Alerts | Upozornění |
| `alerts.bell_*`, `bellNone`, `bellLoading`, `bellFailed` | moved from `overview.bell*` (cs.json:152-155) | |
| `audit.collection.notification_channels` (missing today) | notification channel | kanál upozornění |

The `alerts.*` namespace holds:
- tabs;
- actions: "Potvrď", "Vyřeš", "Přidej kanál", "Pošli zkušební zprávu", "Vyber kanály, kam ti to pošleme";
- rule names and threshold sentences, with minute, day and restart plurals (cs "minuta/minuty/minuty/minut");
- channel kinds and fields;
- the private-address help;
- quiet hours;
- test results.

Copy the "ty" style of cs.json:56 and :764-766. Do not copy the formal outliers at cs.json:732, :433, :1405-1410, :3051 and :3060. `alert.*` keys are dynamic, so add the 4 new rules to the "say every rule the panel raises in Czech" test (Overview.test.tsx:688-725) and to events.test.ts.

---

## 9. Docs

**docs/architecture.md**: a new section `## Alerts and notifications (#34)` before `## Diagnostics` (:1355), covering:
- the rule table (§3.2), the evaluator, gaps and hysteresis, enabled semantics and known biases;
- the lifecycle: acknowledge, re-open on escalation, manual resolve, flap damping, 90-day pruning;
- the outbox: unique key, planner, dispatcher, the claim and `uncertain`, backoff, quiet hours, critical bypass, no backfill;
- message formats, webhook payload v1 and its signature;
- the SSRF rules and redaction;
- routes and roles.

Also in architecture.md:
- Overview (#33), :153: the bell is in every page header (focus on the Overview, popover elsewhere), and the sidebar has an "Alerts" item. :162: replace "waits for #34" with the load pill and CPU item.
- :322 (DB connection and disk alerts): "not part of #34".
- :605-610: `alerts.rule` maps to a kind through `alertrules.KindOf`.
- Metrics section (:140): the `restarts` table.
- i18n (:818-824): the new `alert.*` keys.

**docs/data-model.md**: the rows of §2.4.

---

## 10. Tests (none skipped or disabled)

### 10.1 Go unit tests
- **internal/events/events_test.go** (new; the package has none):
  - create, refresh and severity change;
  - `data` kept when a refresh has none;
  - `At` stamps `first_seen` and `last_seen`;
  - 50 concurrent `RaiseAlert` calls → exactly 1 record;
  - a direct second unresolved insert is refused by the index;
  - acknowledge on open, acknowledged and resolved;
  - re-open above `acknowledged_severity` but not at an equal one;
  - `ResolveByID`; `PruneAlerts` cascades deliveries.
- **internal/alertrules/alertrules_test.go**: defaults, `Validate` ranges per kind, `KindOf` for every rule constant (a guard that greps `RaiseAlert(` and `Raise(` call-site constants), `Load` fallback.
- **internal/metrics/store_test.go** (extended): `HostCPUMinutes`, `MountStats`, `TopContainer`, `NoteRestarts` / `RestartsSince` aggregation, Rollup pruning of `restarts`, `DeleteHost`.
- **internal/panel/alert_eval_test.go**, with `newTestPanel` (panel_test.go:23-37) and `p.Metrics` opened on `t.TempDir()`:
  - **CPU**: 9 minutes high → none; a minute at 85 → none; 10 → open with `top_container`; a gap → unchanged; 2 minutes under 80 → resolved; offline host → untouched.
  - **Disk**: 90 → warning; 96 → critical (same record); 93 → stays critical; 91 → warning; 79 → resolved; stale → unchanged; root fallback.
  - **Restart loop**: +3 → open; `system_role` → critical; 11 min quiet → resolved; record gone → resolved.
  - **Disabled rule** resolves its kind's alerts.
  - **Certificate**: `days=30` raises a certificate with 20 days left.
- **internal/notify/**:
  - `guard_test.go`: a table over `allowed` (127.0.0.1, `::ffff:127.0.0.1`, 169.254.169.254, 0.0.0.0, 0.1.2.3, 255.255.255.255, fe80::1, 10.0.0.5 with and without opt-in, 192.0.2.2 with opt-in, 1.1.1.1); dial through a custom resolver that rebinds to 127.0.0.1 → refused; ports.
  - `ntfy_test.go`, `gotify_test.go`, `webhook_test.go` against `httptest`: headers, priorities, the token only in headers and never in the URL, an HMAC check, 302 not followed.
  - `smtp_test.go` with an in-test SMTP server: STARTTLS required but not offered → error; implicit TLS; plain; a hung server times out; Message-ID and In-Reply-To.
  - `quiet_test.go`: crossing midnight; the Europe/Prague DST dates 2026-03-29 and 2026-10-25.
  - `redact_test.go`: a `url.Error` with a secret path and token → neither in the reason.
- **internal/panel/notify_dispatch_test.go** (AC2, panel level), with a loopback webhook and `NotifyLoopback` on:
  - one `opened`; 5 refreshes and 5 dispatches over 2 h of `now` → still 1;
  - acknowledge before send → `skipped`;
  - warning → critical → exactly 1 `escalated`;
  - an acknowledged alert escalating → re-opened plus `escalated`;
  - resolve → exactly 1 `resolved`;
  - flap within 10 min → no second `opened`;
  - quiet hours: a warning is held, a critical passes, the held row is sent at the window's end, and a warning that clears inside the window sends nothing;
  - 500 → backoff, then `failed`, the event and `notification_failed`; 404 → failed at once; 429 with `Retry-After`;
  - a channel created after the alert → nothing; a disabled rule → nothing; `min_severity` critical → only once critical.
  - **Restart**: open an alert, dispatch once, then `restartedPanel(t, app, …)` (internal/panel/panel_change_test.go:25-40) and dispatch over another hour → still 1.
  - **`TestADeliveryInFlightWhenThePanelDiesIsNotSentAgain`**: a sender that blocks after the claim; copy the database; the new panel marks the row `uncertain`, sends nothing, and the later resolve is routed.
- **internal/panel/alerting_routes_test.go**:
  - role matrix: a viewer gets 403 on acknowledge; an operator acknowledges but gets 403 on resolve, rules and channels; an admin can do everything; a superuser leaves `acknowledged_by` empty and sets the label;
  - param ranges; responses never contain `config`; the secret appears once;
  - 400 for `http://127.0.0.1`, for `169.254.169.254` even with `allow_private`, for `http://10.0.0.5` without it, and for `http://` on a public host;
  - a host change without the token → 400;
  - the audit diff has `"config":"changed"` and the actor is the user;
  - delete removes the id from rules.
  - **Secret sweep**: create channels with marker secrets. Send to a receiver that answers 500 and echoes the request URL. Scan `events`, `audit_log`, `alerts`, `alert_deliveries`, `commands`, the channels' visible fields and a captured `slog` handler for the markers: none may appear.
- **internal/panel/migrations_alerts_test.go** (the migrations_overview_test.go:184-261 pattern; `t.Parallel()`):
  - `TestAlertsMigrationAppliesToAFreshDatabase`: `checkFieldTypes`, `checkIndexes`, rules, the 9 seeded rules.
  - `…AppliesOverOverview`: seed duplicate open alerts → collapsed; down; up again.
- **internal/panel/rules_test.go**: the 3 new rows.

### 10.2 e2e (internal/e2e/alerts_test.go; helpers in internal/e2e/alerts_helpers_test.go)
- Eight top-level tests, so CI's shard-by-name split (.github/workflows/ci.yml:97-100) spreads them.
- **Correction**: ci.yml:100 currently runs `-timeout 25m`, not the 40m stated in the owner notes. Each test takes seconds either way.
- The helper `newAlertHarness(t)` wraps `newHarnessBefore` (harness_test.go:66). It sets `NotifyLoopback`, starts a recording webhook receiver (`httptest`, HMAC-verifying), creates a webhook channel through the route (`all_rules`), and sets `notify_after_s=0`.
- Each test: trigger through the real producer → `h.waitFor` the alert `open` with the expected rule, target and severity → `DispatchNotifications(time.Now())` → the receiver has exactly one `opened` for that alert id → clear → alert `resolved` → dispatch → exactly one `resolved`.

| AC1 test | Rule |
|---|---|
| `TestAgentOfflineNotifies` | 1 |
| `TestHighCPUNotifies` | 2 |
| `TestFullDiskNotifies` | 3 |
| `TestRestartLoopNotifies` | 4 |
| `TestExpiringCertificateNotifies` | 5 |
| `TestFailedRenewalNotifies` | 6 |
| `TestFailedOrSkippedBackupNotifies` | 7 (both) |
| `TestDNSProviderErrorNotifies` | 8 |

The triggers are in §3.2.

**AC2: `TestANotificationIsNotRepeatedWhileItsAlertStaysOpen`** (e2e):
1. An enrolled agent is stopped → offline alert → receiver count 1.
2. `CheckOffline`, `EvaluateAlerts` and `DispatchNotifications` ×5 → still 1.
3. **Panel restart**: stop the first panel (terminate), `VACUUM INTO` a temp dir, and start a second panel on `testutil.NewAppFrom` (testutil.go:54). New helper `restartPanel(h)`, using the same pattern as `restartedPanel`. The receiver is shared. Dispatch ×3 → still 1.
4. Raise `warning→critical` on a second, disk alert → 1 `escalated`. Acknowledge and raise again → nothing more.
5. Restart the agent → 1 `resolved`.

**`TestNotificationSecretsStayOut`** (e2e): ntfy and Gotify channels on loopback receivers with marker tokens, a run through the dispatch, then the scan of §10.1 plus the `commands` payloads.

### 10.3 Web (vitest, headless)
- **HeaderBell.test.tsx**: open-only count, `99+`, loading and error labels, popover focus and Escape, Acknowledge only for operators, the Overview `onBell` focus path, axe.
- **Alerts.test.tsx**: tabs per role; History reads only when opened; rule drawer validation; channel drawer per kind; the secret shown once; test-send toasts; read-only for viewers.
- **Overview.test.tsx**: the Zátěž pill; CPU, disk and restart details; Acknowledge on Needs attention; the 4 rules in the Czech list; bell tests moved to the new keys.
- **OverviewLoad.test.tsx**: unchanged at `alerts:3`.
- **Layout.test.tsx**: the new fields, the nav item, the removed link.
- **events.test.ts**: links and titles of the new rules.
- **i18n.test.ts**: passes (parity, literals, four Czech plural forms).

---

## 11. Real-Docker verification (amd64 VM, local containers only, headless UI)

### Setup
- The panel image and one real agent run on the VM. Containers reach the host as **192.0.2.2**.
- The kit (compose file, receiver source, run script) lives on the VM and is not committed. The evidence goes in the PR.

| Container | Purpose and ports |
|---|---|
| `axllent/mailpit` | SMTP 1025, API 8025. Panel relay: `smtp_host=192.0.2.2`, port 1025, `tls=off`, `smtp_from=pc@example.test` |
| `binwiederhier/ntfy serve` | 8081, topic `pc-check` |
| `gotify/server` | 8082; app token created through its API |
| webhook receiver | ~40 lines of Go in `golang:alpine`, :8083. Logs each request, its headers and the HMAC check to a file. `/redirect` answers `302 → http://127.0.0.1:8090/` |
| `letsencrypt/pebble` + `pebble-challtestsrv` | ACME at :14000. The challenge server's `-defaultIPv4 192.0.2.250` (unreachable), so validation fails. Pebble's root is mounted into the panel container via `SSL_CERT_FILE` |
| `restic/rest-server` | backup target at :8000 |
| `adguard/adguardhome` | LAN DNS provider |

Four channels go to `http://192.0.2.2:808x` and mailpit, all with `allow_private`. Test-send each and capture the toasts.

**SSRF negatives:**
- the same ntfy URL without `allow_private` → 400 "private address";
- `http://169.254.169.254/` → refused even with `allow_private`;
- a name mapped to 127.0.0.1 in the panel container's `/etc/hosts` with `allow_private` → the test-send fails at dial;
- the `/redirect` channel → "does not follow redirects", and the receiver log shows no request to :8090.

### Triggers
Each trigger expects exactly 1 `opened` per channel and, after clearing, 1 `resolved`. Count them through mailpit `GET /api/v1/messages`, ntfy `GET /pc-check/json?poll=1`, Gotify `GET /message` and the receiver log.

1. **Agent offline**: `docker stop pocketcloud-agent`. The alert arrives after ~30 s, and the notification after the default 120 s `notify_after_s` (check the timestamps). `docker start` resolves it.
2. **CPU**: rule `{percent: 50, minutes: 2}`, then `docker run -d --name burner alpine sh -c 'for i in $(seq $(nproc)); do yes >/dev/null & done; sleep 900'`. Expect `top_container=burner` and the Zátěž pill (screenshot). `docker rm -f burner` → resolved after ~2 min. One run at the 90/10 defaults if time allows.
3. **Disk**: `truncate -s 128M /var/tmp/fill.img && mkfs.ext4 -q -m 0 /var/tmp/fill.img && mount -o loop /var/tmp/fill.img /mnt/pc-fill`. A loop ext4, not tmpfs, which the agent ignores (hostinfo.go:296-299); rslave makes it visible (architecture.md:42-44).
   - `fallocate -l 112M` → warning; 123M → the same alert critical, 1 `escalated`; `rm` → resolved.
4. **Restart loop**: `docker run -d --name crashy --restart=always alpine sh -c 'sleep 2; exit 1'` → alert within ~1 min. `docker rm -f crashy` → resolved.
5. **Short-lived certificate**: `openssl req -x509 -days 5 …` uploaded for an edge-served domain. Save the rule (or wait for :07) → critical `certificate_expiring`.
6. **Renewal failed**: a pebble ACME account plus a domain with ACME → `certificate_failed`.
7. **Backup failed or skipped**: create a rest-server target, then `docker stop rest-server`, then run the job now → `backup_failed` warning (retry planned), and later critical → exactly 1 `opened` + 1 `escalated`. Skip: stop the agent across a job slot 1 min ahead → `backup_skipped` after the 2-min reconnect grace (backup_jobs.go:59-61).
8. **DNS**: an AdGuard Home LAN provider, then change its admin password in AdGuard → the provider's Test → `dns_provider_failed`. Restore the password and Test again → resolved.

### Also check
- **AC2 across a restart**: with alerts 1-4 open, run `docker restart <panel>`, wait 3 min plus the 90 s grace → no count changes. Then clear everything → exactly one `resolved` each.
- **Quiet hours**: a window around now on ntfy holds the disk warning while the agent-offline critical arrives. A window ending in 2 min delivers the held warning when it ends. A warning cleared inside the window delivers nothing.
- **Secrets**: `sqlite3 pb_data/data.db .dump | grep` for the tokens, topic, webhook secret and SMTP password → only `pcs1:` values. `docker logs <panel>`, `events`, `audit_log`, `alert_deliveries` and `commands` → no matches.
- **UI**: headless Chromium screenshots (cs and en) of the bell popover, every `/alerts` tab and the Overview with the CPU alert.

Evidence to capture: the count outputs per step, the receiver log, mailpit and ntfy/Gotify JSON, screenshots, the grep output and the panel log excerpt.

---

## 12. Build plan

### CONTRACT (one agent, merged first; commit "Part of #34")
- `migrations/1775000000_alerts.go`; `internal/panel/migrations_alerts_test.go`
- `internal/schema/schema.go` (constants, Reserved, Encrypted key, Audited)
- `internal/alertrules/{alertrules.go, alertrules_test.go}` (complete)
- `internal/events/events.go` and `events_test.go` (Alert, Raise, transactional, retry, re-open, Acknowledge, ResolveByID, PruneAlerts)
- `internal/notify/notify.go`: types only (`Kind`, config structs, `Message`, `Failure`, `Network{AllowLoopback}`), plus `Send` and `ValidateConfig` stubs that return `errors.ErrUnsupported`
- `internal/panel/alerting.go`: `registerAlerting()` (crons `pocketcloud_alerts` and `pocketcloud_notifications`, the alerts wake hook, the containers ledger hook, the prune call) and `bindAlertRoutes(group)`, calling stubs in:
  - `internal/panel/alert_eval.go`
  - `internal/panel/notify_dispatch.go`
  - `internal/panel/alerting_routes.go`
- `internal/panel/panel.go`: `registerAlerting()` in Register; `bindAlertRoutes` (after :309); `startNotifications()` near :330; `stopNotifications()` after :341; `NotifyLoopback` and `alertPass` / `notifyPass` fields
- `internal/panel/rules_test.go` rows; `internal/panel/overview_load_test.go:40`
- `web/src/lib/types.ts`; `web/src/lib/alerts.tsx` (fields, `useOptionalOpenAlerts`); the Layout.test.tsx:291-320 assertion
- `docs/data-model.md` and `docs/architecture.md`, written in full from this spec
- No proto change.

### Parallel parts (disjoint files)
- **A. Evaluation**:
  - files: `internal/metrics/store.go` (restarts table, Rollup and DeleteHost pruning, `NoteRestarts`), new `internal/metrics/alerts.go` (`HostCPUMinutes`, `MountStats`, `TopContainer`, `RestartsSince`), `internal/metrics/store_test.go` and `alerts_test.go`, `internal/panel/alert_eval.go`, `alert_eval_test.go`, and `internal/panel/acme.go` (only `checkCertificateExpiry` reading the rule);
  - delivers: rules 2-5;
  - tests: §10.1 metrics and evaluator.
- **B. Delivery**:
  - files: `internal/notify/{guard,smtp,ntfy,gotify,webhook,message,quiet,redact}.go` plus tests, `internal/panel/notify_dispatch.go`, `notify_dispatch_test.go`;
  - delivers: the planner, the dispatcher, start/stop, `notification_failed`, test-send core (`p.testChannel`).
- **C. Routes**:
  - files: `internal/panel/alerting_routes.go`, `alerting_routes_test.go`;
  - delivers: §7, validation and sealing, the secret sweep.
- **D. Web**:
  - components: `Layout.tsx`, `Layout.test.tsx` (nav), new `HeaderBell.tsx` (+test), `AlertRules.tsx`, `NotificationChannels.tsx`;
  - pages: new `Alerts.tsx` (+test), `App.tsx`, `Overview.tsx`, `Overview.test.tsx`;
  - lib: `overview.ts`, `overview.test.ts`, `events.ts`, `events.test.ts`, new `notifications.ts`, `overview.fixtures.ts`;
  - `app.css`; `i18n/en.json`, `cs.json`.
  - **Load the dataviz skill before the server-row pill.**
- **E. Acceptance**:
  - files: `internal/e2e/alerts_test.go`, `internal/e2e/alerts_helpers_test.go` (receiver, `newAlertHarness`, `restartPanel`), `internal/e2e/alerts_restart_test.go`, `internal/e2e/alerts_secrets_test.go`;
  - written in parallel and run after A-C merge.

### Integration
Merge A-D, then E. Run:
- `go test ./...` and `go test -race ./internal/e2e` in the 3 shards;
- web `npm run lint`, `format:check`, `test` and `build`.

Then the real-Docker check (§11), and a final docs reconciliation in the same PR. Every commit says "Part of #34".

---

## 13. Owner questions (the build takes the default in bold)

1. E-mail: the issue says "PocketBase SMTP settings", but the panel has a #51 relay with a sealed password. **Use the panel relay (mail.go)**; PocketBase's password is not sealed by `Box`.
2. `enabled=false`: **mute notifications for the kind; the metric rules also stop evaluating and resolve their alerts; event-rule alerts are still recorded and shown.**
3. Crash mid-send: **at most once (`uncertain`, not re-sent)**, because AC2 forbids repeats.
4. Escalation: **one `escalated` per alert and channel when it rises to critical; an acknowledged alert re-opens if its severity rises above the acknowledged one.**
5. Quiet hours: **per channel, critical always gets through, held messages are sent at the window's end only if still relevant, no digest.**
6. Bell: **in every page header; it focuses Needs attention on the Overview and opens a popover elsewhere.**
7. Manual resolve: **admins only.** Acknowledge: **operators and admins, not viewers.**
8. Disk percentage: **used/total, as the UI bars, with no proto change** (df-style needs `available_bytes` in the proto).
9. Notification language: **English**; the webhook carries rule ids.
10. Retention: **delete resolved alerts and their deliveries after 90 days.**
11. Backfill: **none.** Alerts open at upgrade, and channels created after an alert, are not notified.
12. LAN targets: **per-channel `allow_private`, default off; `http` only with it; loopback and link-local never; no self-signed trust.**
13. Database connection and disk alerts (architecture.md:322): **not part of #34.**
14. Per-host threshold overrides: **no.**
15. `OfflineAfter` (30 s) editable? **No; the delay is `notify_after_s`, default 120 s.**
16. Other alerts (backup checks, restore tests, recovery, audit integrity): **notify through the `other` rule.**
17. Scheduled-task failures (an event today, tasks.go:378-389): **stay events, not alerts, in #34.**
18. Sidebar: **replace the bottom "open alerts" link with an "Alerts" nav item.**
19. Flapping: **a 10-minute hold after a recent resolve of the same rule and target.**
