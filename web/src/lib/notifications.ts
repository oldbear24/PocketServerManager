import { pb } from "./pb";
import type {
  Alert,
  AlertKind,
  AlertRule,
  AlertRuleParams,
  AlertSeverity,
  NotificationChannel,
  NotificationChannelKind,
} from "./types";

/** The kinds of alert rules, in the order the Rules tab lists them
 * (alertrules.Kinds). */
export const alertKinds: AlertKind[] = [
  "agent_offline",
  "host_cpu_high",
  "host_disk_full",
  "container_restart_loop",
  "certificate_expiring",
  "certificate_failed",
  "backup_failed",
  "dns_provider_failed",
  "other",
];

/** A threshold an admin may change, its range and its unit, as
 * alertrules.ValidateOver checks it. A range that depends on another
 * threshold, as critical_percent above percent, gives it from the values
 * being edited. */
export type ParamSpec = {
  name: keyof AlertRuleParams;
  unit: "percent" | "minutes" | "restarts" | "days";
  min: (values: AlertRuleParams) => number;
  max: (values: AlertRuleParams) => number;
};

const fixed = (value: number) => () => value;

/** Each kind's thresholds; the kinds of no threshold have none. */
export const paramSpecs: Partial<Record<AlertKind, ParamSpec[]>> = {
  host_cpu_high: [
    { name: "percent", unit: "percent", min: fixed(50), max: fixed(100) },
    { name: "minutes", unit: "minutes", min: fixed(1), max: fixed(120) },
  ],
  host_disk_full: [
    { name: "percent", unit: "percent", min: fixed(50), max: fixed(99) },
    {
      name: "critical_percent",
      unit: "percent",
      min: (values) => (values.percent ?? 85) + 1,
      max: fixed(100),
    },
  ],
  container_restart_loop: [
    { name: "restarts", unit: "restarts", min: fixed(2), max: fixed(100) },
    { name: "minutes", unit: "minutes", min: fixed(1), max: fixed(120) },
  ],
  certificate_expiring: [
    { name: "days", unit: "days", min: fixed(1), max: fixed(60) },
    {
      name: "critical_days",
      unit: "days",
      min: fixed(0),
      max: (values) => Math.max(0, (values.days ?? 14) - 1),
    },
  ],
};

/** Each kind's thresholds when its rule holds none, or not all of them
 * (alertrules.Defaults): the panel judges by these then. */
export const defaultParams: Partial<Record<AlertKind, AlertRuleParams>> = {
  host_cpu_high: { percent: 90, minutes: 10 },
  host_disk_full: { percent: 85, critical_percent: 95 },
  container_restart_loop: { restarts: 3, minutes: 10 },
  certificate_expiring: { days: 14, critical_days: 7 },
};

/** A rule's thresholds, each the kind's default where the rule has none. */
export function paramsOf(rule: Pick<AlertRule, "kind" | "params">): AlertRuleParams {
  return { ...defaultParams[rule.kind], ...(rule.params ?? {}) };
}

/** The longest delay a rule may have before it notifies: a day. */
export const maxNotifyAfter = 86_400;

/** Whether a value is a whole number within a threshold's range. */
export function inRange(value: number, min: number, max: number): boolean {
  return Number.isInteger(value) && value >= min && value <= max;
}

const rank: Record<AlertSeverity, number> = { critical: 0, warning: 1, info: 2 };

/** The order of the bell's popover: open before acknowledged, then the most
 * severe, then the newest. */
export function bellOrder(a: Alert, b: Alert): number {
  const open = Number(b.status === "open") - Number(a.status === "open");
  if (open !== 0) {
    return open;
  }
  const severity = (rank[a.severity] ?? 3) - (rank[b.severity] ?? 3);
  if (severity !== 0) {
    return severity;
  }
  return a.last_seen < b.last_seen ? 1 : a.last_seen > b.last_seen ? -1 : 0;
}

/** The plain fields of a channel, as the routes take them. */
export type ChannelFields = {
  name: string;
  enabled: boolean;
  min_severity: AlertSeverity;
  send_resolved: boolean;
  allow_private: boolean;
  quiet_from: string;
  quiet_to: string;
  quiet_tz: string;
};

/** A channel's configuration as it is sent: sealed by the panel, never read
 * back. An e-mail channel's recipients; an ntfy server's base URL, topic and
 * a token or a user and password; a Gotify server's URL and app token; a
 * webhook's URL, whose secret is the panel's. A change sends only what
 * changed: a secret left out keeps its value. */
export type ChannelConfig = {
  to?: string[];
  url?: string;
  topic?: string;
  token?: string;
  username?: string;
  password?: string;
};

export type NewChannel = ChannelFields & {
  kind: NotificationChannelKind;
  config: ChannelConfig;
  /** add the new channel to every rule; on unless sent */
  all_rules: boolean;
};

export type ChannelChange = Partial<ChannelFields> & { config?: ChannelConfig };

const encode = encodeURIComponent;

/** The routes of #34 (internal/panel/alerting.go): operators acknowledge;
 * admins resolve by hand, change rules and manage channels. */
export const notificationsApi = {
  acknowledge: (id: string) =>
    pb.send<Alert>(`/api/pc/alerts/${encode(id)}/acknowledge`, { method: "POST" }),

  resolve: (id: string) =>
    pb.send<Alert>(`/api/pc/alerts/${encode(id)}/resolve`, { method: "POST" }),

  updateRule: (
    kind: AlertKind,
    body: {
      enabled?: boolean;
      notify_after_s?: number;
      params?: AlertRuleParams;
      channels?: string[];
    },
  ) => pb.send<AlertRule>(`/api/pc/alert-rules/${encode(kind)}`, { method: "PUT", body }),

  /** a webhook's answer holds its secret, the one time the panel shows it */
  createChannel: (body: NewChannel) =>
    pb.send<{ channel: NotificationChannel; secret?: string }>("/api/pc/notification-channels", {
      method: "POST",
      body,
    }),

  updateChannel: (id: string, body: ChannelChange) =>
    pb.send<NotificationChannel>(`/api/pc/notification-channels/${encode(id)}`, {
      method: "PATCH",
      body,
    }),

  removeChannel: (id: string) =>
    pb.send(`/api/pc/notification-channels/${encode(id)}`, { method: "DELETE" }),

  /** sends a test message at once: the error, redacted, when it failed */
  testChannel: (id: string) =>
    pb.send<{ ok: boolean; error?: string }>(`/api/pc/notification-channels/${encode(id)}/test`, {
      method: "POST",
    }),

  /** a webhook's new secret, shown this once */
  rotateSecret: (id: string) =>
    pb.send<{ secret: string }>(`/api/pc/notification-channels/${encode(id)}/secret`, {
      method: "POST",
    }),
};

/** The errors of a field as the panel sends them: each field's message,
 * those of a rule's thresholds too, which the panel may send under params. */
export function fieldErrors(error: unknown): Record<string, string> {
  const data = (error as { response?: { data?: unknown } } | null)?.response?.data;
  const found: Record<string, string> = {};
  const walk = (value: unknown, depth: number) => {
    if (!value || typeof value !== "object" || depth > 2) {
      return;
    }
    for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
      const message = (item as { message?: unknown } | null)?.message;
      if (typeof message === "string") {
        found[key] = message;
      } else {
        walk(item, depth + 1);
      }
    }
  };
  walk(data, 0);
  return found;
}

/** The time zones a channel's quiet hours may be in, the browser's first. */
export function timeZones(): string[] {
  const own = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const all =
    typeof Intl.supportedValuesOf === "function" ? Intl.supportedValuesOf("timeZone") : [];
  return [own, ...all.filter((zone) => zone !== own), ...(all.includes("UTC") ? [] : ["UTC"])]
    .filter(Boolean)
    .filter((zone, index, zones) => zones.indexOf(zone) === index);
}
