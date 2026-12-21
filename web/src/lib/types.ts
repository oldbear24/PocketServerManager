import type { RecordModel } from "pocketbase";

export type HostStatus = "online" | "degraded" | "offline";

export type SelfCheck = {
  name: string;
  ok: boolean;
  skipped: boolean;
  detail: string;
  checked_at: string;
};

export type AgentRuntime = {
  goroutines: number;
  heap_bytes: number;
  workers_busy: number;
  workers_max: number;
  docker_api_latency_ms: number;
  volume_free_bytes: number;
  log_level: string;
};

export type Host = RecordModel & {
  name: string;
  roles: string[];
  status: HostStatus | "";
  hostname: string;
  os: string;
  kernel: string;
  arch: string;
  cpu_cores: number;
  mem_bytes: number;
  ip4: string;
  ip6: string;
  public_ip4: string;
  public_ip6: string;
  agent_version: string;
  agent_image_digest: string;
  agent_container_id: string;
  docker_version: string;
  last_seen: string;
  rtt_ms: number;
  clock_skew_ms: number;
  connected_since: string;
  stream_open: boolean;
  uptime_s: number;
  load1: number;
  load5: number;
  load15: number;
  compose_version: string;
  cpu_percent: number;
  mem_used_bytes: number;
  edge_digest?: string;
  edge_applied_digest?: string;
  edge_requests_per_s?: number;
  edge_running?: boolean;
  edge_error?: string;
  disk_used_bytes: number;
  disk_total_bytes: number;
  runtime: AgentRuntime | null;
  self_checks: SelfCheck[] | null;
  inventory_at: string;
  cert_serial: string;
  cert_expires_at: string;
  host_shell_enabled: boolean;
  /** the command types its agent handles; empty from an agent too old to say */
  capabilities?: string[] | null;
  /** the address its agent dials the panel at, as its stream said it (#32);
   * empty until it connected to a panel that records it */
  panel_address?: string;
  /** the defaults of its databases' and sites' backup jobs (#53): cron in
   * UTC ("" for the panel's own), the targets, and the retention (null for
   * 7 daily, 4 weekly, 6 monthly) */
  auto_backup_schedule?: string;
  auto_backup_targets?: string[] | null;
  auto_backup_retention?: Record<string, number> | null;
};

export type CommandStatus =
  "queued" | "dispatched" | "running" | "succeeded" | "failed" | "timed_out" | "cancelled";

export type Command = RecordModel & {
  host: string;
  host_name: string;
  type: string;
  label: string;
  payload: unknown;
  status: CommandStatus;
  requested_by: string;
  requested_label: string;
  correlation_id: string;
  attempts: number;
  dispatched_at: string;
  started_at: string;
  finished_at: string;
  /** done and total count what the step measures, in bytes or files; 0 and
   * empty when it measures nothing */
  progress: {
    step?: string;
    message?: string;
    percent?: number;
    done?: number;
    total?: number;
    unit?: "bytes" | "files" | "";
  } | null;
  result: Record<string, unknown> | null;
  error: string;
  output: string;
  /** a command its agent settles was asked to stop, and waits for the agent */
  cancel_requested_at?: string;
  cancel_reason?: string;
  /** what it holds while it runs, as stack:<name>, site:<id> or
   * backup:<target>; the commands of one resource run one after another */
  resource?: string;
  /** the command whose step it is, as a site's provisioning's */
  parent?: string;
};

export type AlertSeverity = "info" | "warning" | "critical";

export type Alert = RecordModel & {
  rule: string;
  target: string;
  host: string;
  severity: AlertSeverity;
  status: "open" | "acknowledged" | "resolved";
  first_seen: string;
  last_seen: string;
  message: string;
  /** facts the title is translated with, such as percent, threshold,
   * minutes, top_container, mount, restarts or days_left (#34); never a
   * secret */
  data?: Record<string, unknown> | null;
  /** who acknowledged it and when: the label names a superuser too, who
   * has no users id (#34) */
  acknowledged_at?: string;
  acknowledged_label?: string;
  acknowledged_by?: string;
  /** the severity it was acknowledged at: a higher one opens it again */
  acknowledged_severity?: "" | AlertSeverity;
  resolved_at?: string;
};

/** The kinds of alert rules (#34): a kind is an alert's rule, except
 * backup_failed, which covers backup_skipped and backup_retention too, and
 * other, which covers every rule of no other kind (alertrules.KindOf). */
export type AlertKind =
  | "agent_offline"
  | "host_cpu_high"
  | "host_disk_full"
  | "container_restart_loop"
  | "certificate_expiring"
  | "certificate_failed"
  | "backup_failed"
  | "dns_provider_failed"
  | "other";

/** A kind's thresholds, as alert_rules.params holds them: percent and
 * minutes (host_cpu_high), percent and critical_percent (host_disk_full),
 * restarts and minutes (container_restart_loop), days and critical_days
 * (certificate_expiring); none for the other kinds. */
export type AlertRuleParams = {
  percent?: number;
  minutes?: number;
  critical_percent?: number;
  restarts?: number;
  days?: number;
  critical_days?: number;
};

/** One rule per kind, seeded by the panel; admins change it through
 * PUT /api/pc/alert-rules/{kind} (#34). */
export type AlertRule = RecordModel & {
  kind: AlertKind;
  /** off mutes the kind's notifications; a metric kind is not evaluated */
  enabled: boolean;
  /** how long an alert stays open before it is notified */
  notify_after_s: number;
  params: AlertRuleParams | null;
  /** the notification channels' ids */
  channels: string[];
};

export type NotificationChannelKind = "email" | "ntfy" | "gotify" | "webhook";

/** Where notifications go (#34); admins read and write them, through the
 * panel's routes only. Its configuration is sealed and never read back. */
export type NotificationChannel = RecordModel & {
  name: string;
  kind: NotificationChannelKind;
  enabled: boolean;
  /** the least severity it is told of an alert's opening */
  min_severity: "" | AlertSeverity;
  send_resolved: boolean;
  /** it may reach private addresses, such as a Gotify on the LAN */
  allow_private: boolean;
  /** the recipients of an e-mail channel, scheme://host[:port] of the
   * others */
  summary: string;
  /** quiet hours, HH:MM in quiet_tz; both empty, or equal, is none */
  quiet_from: string;
  quiet_to: string;
  quiet_tz: string;
  status: "" | "unknown" | "ok" | "error";
  last_error: string;
  last_sent_at: string;
  last_test_at: string;
};

export type AlertDeliveryStatus =
  "pending" | "sending" | "sent" | "failed" | "skipped" | "uncertain";

/** A notification of an alert through a channel: at most one per alert,
 * channel and event, never sent twice (#34). Admins read them. */
export type AlertDelivery = RecordModel & {
  alert: string;
  channel: string;
  event: "opened" | "escalated" | "resolved";
  status: "" | AlertDeliveryStatus;
  /** what was, or will be, announced */
  severity: "" | AlertSeverity;
  attempts: number;
  next_attempt: string;
  claimed_at: string;
  sent_at: string;
  /** why it was skipped or is uncertain */
  reason:
    | ""
    | "acknowledged"
    | "resolved_before_sent"
    | "rule_disabled"
    | "channel_disabled"
    | "panel_stopped";
  /** redacted */
  error: string;
};

export type HostEvent = RecordModel & {
  host: string;
  kind: string;
  severity: "info" | "warning" | "critical";
  message: string;
  data: Record<string, unknown> | null;
};

export type Container = RecordModel & {
  host: string;
  stack: string;
  project: string;
  service: string;
  docker_id: string;
  name: string;
  image: string;
  state: string;
  status_text: string;
  health: string;
  system_role: string;
  restart_count: number;
  ports: { private: number; public: number; protocol: string; ip: string }[] | null;
  labels: Record<string, string> | null;
  started_at: string;
};

export type Stack = RecordModel & {
  host: string;
  name: string;
  compose_yaml: string;
  env: string;
  secret_keys: string[] | null;
  current_revision: number;
  deployed_revision: number;
  deployed_at: string;
  status: string;
  source: string;
  /** what was wrong with the labels at the last deploy (#25) */
  label_problems: { line?: number; message: string }[] | null;
  labels_at: string;
};

export type StackRevision = RecordModel & {
  stack: string;
  number: number;
  compose_yaml: string;
  env: string;
  env_keys: string[] | null;
  author: string;
  deployed_at: string;
  note: string;
  expand?: { author?: { email?: string } };
};

export type Volume = RecordModel & {
  host: string;
  name: string;
  driver: string;
  size_bytes: number;
};

export type Network = RecordModel & {
  host: string;
  name: string;
  driver: string;
};

export type EnrollmentToken = RecordModel & {
  hint: string;
  name: string;
  roles: string[];
  expires_at: string;
  used_at: string;
  host: string;
};

export type AuditChange = { from?: unknown; to?: unknown } | "changed";

export type AuditEntry = RecordModel & {
  seq: number;
  at: string;
  category: "change" | "security" | "system";
  action: string;
  actor_kind: "user" | "token" | "superuser" | "system" | "anonymous";
  actor: string;
  actor_label: string;
  source: string;
  ip: string;
  user_agent: string;
  collection: string;
  record_id: string;
  record_label: string;
  host: string;
  changes: Record<string, AuditChange> | null;
  snapshot: Record<string, unknown> | null;
  command: string;
  revision: string;
  note: string;
  prev_hash: string;
  hash: string;
};

export type PanelInfo = {
  version: string;
  public_url: string;
  grpc_address: string;
  gateway_running: boolean;
  ca_pin: string;
  agent_image: string;
  updater_image: string;
  images_pinned: boolean;
  /** the panel serves HTTPS itself (#63) */
  https?: boolean;
  /** the certificates record it serves, "" before it is ordered */
  panel_certificate?: string;
  agents: { connected: number; total: number };
};

export type NewEnrollmentToken = {
  id: string;
  token: string;
  name: string;
  roles: string[];
  expires_at: string;
  panel: string;
  ca_pin: string;
  agent_image: string;
};

export type VerifyResult = {
  ok: boolean;
  checked: number;
  last_seq: number;
  bad_seq?: number;
  reason?: string;
  sealed: boolean;
  unsealed?: number;
  keyless?: [number, number][];
};

export type DiagAgent = {
  id: string;
  connected: boolean;
  connected_since?: string;
  last_seen?: string;
  remote?: string;
  tls_version?: string;
  cert_expiry?: string;
  rtt_p50_ms: number;
  rtt_p95_ms: number;
  clock_skew_ms: number;
  messages_in: number;
  messages_out: number;
  bytes_in: number;
  bytes_out: number;
  reconnects: number;
  last_error?: string;
  last_reason?: string;
  capture_until?: string;
};

export type DiagConnectionEvent = {
  at: string;
  kind: "connected" | "disconnected";
  reason?: string;
  remote?: string;
};

export type DiagTraceEntry = {
  at: string;
  agent: string;
  direction: "in" | "out";
  method: string;
  kind: string;
  subject?: string;
  bytes?: number;
  code?: string;
  error?: string;
  payload?: string;
};

export type DiagAgentDetail = DiagAgent & {
  events: DiagConnectionEvent[] | null;
  trace: DiagTraceEntry[] | null;
};

export type DiagOverview = {
  gateway: { agents_connected: number; agents_known: number };
  messages: { per_minute: number; window_s: number };
  queue: {
    depth: Record<string, number>;
    oldest_queued_ms: number;
    retries: number;
    replays: number;
    timeouts: number;
    latency: Record<
      string,
      {
        dispatch_to_ack: { count: number; avg_ms: number; max_ms: number };
        ack_to_done: { count: number; avg_ms: number; max_ms: number };
      }
    >;
  };
  process: {
    uptime_s: number;
    goroutines: number;
    heap_bytes: number;
    total_mem_bytes: number;
    gc_cycles: number;
    realtime_clients: number;
    streams: number;
    sqlite_bytes: number;
    wal_bytes: number;
  };
  errors: { at: string; message: string; detail?: string }[] | null;
  cron: { id: string; expression: string }[] | null;
};
