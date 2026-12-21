import type { TFunction } from "i18next";
import { Plus, Send, Trash2 } from "lucide-react";
import { useEffect, useId, useMemo, useState, type FormEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";

import { errorMessage } from "../lib/api";
import { hasRole, useAuth } from "../lib/auth";
import { alertText, hostSubject } from "../lib/events";
import { formatDateTime, formatRelative } from "../lib/format";
import { useHosts } from "../lib/hosts";
import {
  fieldErrors,
  notificationsApi,
  timeZones,
  type ChannelConfig,
  type ChannelFields,
} from "../lib/notifications";
import { pb } from "../lib/pb";
import { useLiveList, useNow } from "../lib/realtime";
import type {
  Alert,
  AlertDelivery,
  AlertSeverity,
  NotificationChannel,
  NotificationChannelKind,
} from "../lib/types";
import { useToast } from "./toast";
import {
  Banner,
  Button,
  Card,
  ChoiceGroup,
  CodeBlock,
  ConfirmDialog,
  Drawer,
  EmptyState,
  Field,
  StatusPill,
  Table,
  type Tone,
} from "./ui";

const channelKinds: NotificationChannelKind[] = ["email", "ntfy", "gotify", "webhook"];

/** The kinds that send over HTTP, through the panel's guarded client. */
const httpKinds: NotificationChannelKind[] = ["ntfy", "gotify", "webhook"];

const severities: AlertSeverity[] = ["info", "warning", "critical"];

/** Each kind's mark on its card, as the DNS providers have theirs. */
const kindMarks: Record<NotificationChannelKind, string> = {
  email: "@",
  ntfy: "nt",
  gotify: "Go",
  webhook: "{}",
};

/** An e-mail channel's recipients at most, as the panel takes them. */
const maxRecipients = 10;

const topicShape = /^[-_A-Za-z0-9]{1,64}$/;

function channelTone(status: NotificationChannel["status"]): Tone {
  return status === "ok" ? "ok" : status === "error" ? "err" : "off";
}

function deliveryTone(status: AlertDelivery["status"]): Tone {
  switch (status) {
    case "sent":
      return "ok";
    case "failed":
      return "err";
    case "uncertain":
      return "warn";
    case "pending":
    case "sending":
      return "info";
    default:
      return "off";
  }
}

/** The notification channels (#34), for admins only: the panel lets no one
 * else read them. */
export function NotificationChannels() {
  const { t } = useTranslation();
  const { user } = useAuth();
  if (!hasRole(user, "admin")) {
    return <EmptyState title={t("auth.forbiddenTitle")}>{t("auth.forbiddenText")}</EmptyState>;
  }
  return <Channels />;
}

type Editing = { channel: NotificationChannel | null };

function Channels() {
  const { t } = useTranslation();
  const toast = useToast();
  const channels = useLiveList<NotificationChannel>("notification_channels", { sort: "name" });
  const [editing, setEditing] = useState<Editing | null>(null);
  const [removing, setRemoving] = useState<NotificationChannel | null>(null);
  const [busy, setBusy] = useState(false);

  const remove = async () => {
    const channel = removing;
    setRemoving(null);
    if (!channel) {
      return;
    }
    setBusy(true);
    try {
      await notificationsApi.removeChannel(channel.id);
      toast.success(t("alerts.channelRemoved", { name: channel.name }));
    } catch (err) {
      toast.error(err);
    } finally {
      setBusy(false);
    }
  };

  let body: ReactNode;
  if (channels.error) {
    body = (
      <Banner tone="err">
        {t("overview.loadFailed", { error: errorMessage(channels.error) })}
      </Banner>
    );
  } else if (channels.loading) {
    body = <p className="muted">{t("common.loading")}</p>;
  } else if (channels.items.length === 0) {
    body = (
      <EmptyState title={t("alerts.noChannelsTitle")}>{t("alerts.noChannelsText")}</EmptyState>
    );
  } else {
    body = (
      <div className="channel-grid">
        {channels.items.map((channel) => (
          <ChannelCard
            key={channel.id}
            channel={channel}
            busy={busy}
            onEdit={() => setEditing({ channel })}
            onRemove={() => setRemoving(channel)}
          />
        ))}
      </div>
    );
  }

  return (
    <>
      <Card
        title={t("alerts.tab.channels")}
        note={t("alerts.channelsNote")}
        side={
          <Button variant="primary" size="small" onClick={() => setEditing({ channel: null })}>
            <Plus size={14} aria-hidden="true" />
            {t("alerts.addChannel")}
          </Button>
        }
      >
        {body}
      </Card>
      {editing && (
        <ChannelDrawer
          key={editing.channel?.id ?? "new"}
          channel={editing.channel}
          onClose={() => setEditing(null)}
        />
      )}
      <ConfirmDialog
        open={removing !== null}
        title={t("alerts.removeTitle", { name: removing?.name ?? "" })}
        confirmLabel={t("common.remove")}
        danger
        onCancel={() => setRemoving(null)}
        onConfirm={() => void remove()}
      >
        <p className="muted">{t("alerts.removeText")}</p>
      </ConfirmDialog>
    </>
  );
}

/** What a channel's card says under its address: from which severity it is
 * told, its quiet hours, and what it leaves out. */
function channelFacts(channel: NotificationChannel, t: TFunction) {
  const facts = [t(`alerts.minSeverity.${channel.min_severity || "warning"}`)];
  if (channel.quiet_from && channel.quiet_to && channel.quiet_from !== channel.quiet_to) {
    facts.push(
      t("alerts.quietFact", {
        from: channel.quiet_from,
        to: channel.quiet_to,
        zone: channel.quiet_tz || "UTC",
      }),
    );
  }
  if (!channel.send_resolved) {
    facts.push(t("alerts.noResolved"));
  }
  if (channel.allow_private) {
    facts.push(t("alerts.privateFact"));
  }
  return facts.join(" · ");
}

function ChannelCard({
  channel,
  busy,
  onEdit,
  onRemove,
}: {
  channel: NotificationChannel;
  busy: boolean;
  onEdit: () => void;
  onRemove: () => void;
}) {
  const { t } = useTranslation();
  const toast = useToast();
  const now = useNow(30_000);
  const titleId = useId();
  const [testing, setTesting] = useState(false);
  const [open, setOpen] = useState(false);
  const status = channel.status || "unknown";

  const test = async () => {
    setTesting(true);
    try {
      const result = await notificationsApi.testChannel(channel.id);
      if (result.ok) {
        toast.success(t("alerts.testOk", { name: channel.name }));
      } else {
        toast.error(
          t("alerts.testFailed", {
            name: channel.name,
            error: result.error || t("common.unknown"),
          }),
        );
      }
    } catch (err) {
      toast.error(err);
    } finally {
      setTesting(false);
    }
  };

  let note: ReactNode;
  if (status === "error" && channel.last_error) {
    note = <span className="err-text">{channel.last_error}</span>;
  } else if (channel.last_sent_at) {
    note = t("alerts.lastSent", {
      when: formatRelative(channel.last_sent_at, now, { past: true }),
    });
  } else {
    note = t("alerts.neverSent");
  }

  return (
    <article
      className={`provider-card channel-card${status === "error" ? " warn" : ""}`}
      aria-labelledby={titleId}
    >
      <div className="provider-card-head">
        <span className="provider-mark" aria-hidden="true">
          {kindMarks[channel.kind]}
        </span>
        <h3 id={titleId} className="provider-card-name">
          {channel.name}
        </h3>
        <StatusPill tone={channel.enabled ? channelTone(status) : "off"}>
          {channel.enabled ? t(`alerts.channelStatus.${status}`) : t("alerts.channelOff")}
        </StatusPill>
      </div>
      <p className="provider-card-zones">
        {t(`alerts.kind.${channel.kind}.name`)}
        {channel.summary && (
          <>
            {" · "}
            <span className="mono">{channel.summary}</span>
          </>
        )}
      </p>
      <p className="provider-card-note muted">{channelFacts(channel, t)}</p>
      <p className="provider-card-note">{note}</p>
      <div className="button-row">
        <Button
          size="small"
          disabled={testing || busy}
          aria-label={t("alerts.testName", { name: channel.name })}
          onClick={() => void test()}
        >
          <Send size={14} aria-hidden="true" />
          {t("alerts.test")}
        </Button>
        <Button
          size="small"
          disabled={busy}
          aria-label={t("alerts.editChannel", { name: channel.name })}
          onClick={onEdit}
        >
          {t("common.edit")}
        </Button>
        <Button
          size="small"
          variant="danger"
          disabled={busy}
          aria-label={t("alerts.removeChannel", { name: channel.name })}
          onClick={onRemove}
        >
          <Trash2 size={14} aria-hidden="true" />
          {t("common.remove")}
        </Button>
      </div>
      <Button
        size="small"
        className="channel-deliveries-toggle"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        {t("alerts.deliveries")}
      </Button>
      {/* read only once opened: the newest 50 */}
      {open && <Deliveries channel={channel} />}
    </article>
  );
}

type DeliveryRecord = AlertDelivery & { expand?: { alert?: Alert } };

function Deliveries({ channel }: { channel: NotificationChannel }) {
  const { t } = useTranslation();
  const hosts = useHosts();
  const deliveries = useLiveList<DeliveryRecord>("alert_deliveries", {
    filter: `channel = '${channel.id}'`,
    sort: "-created",
    perPage: 50,
    expand: "alert",
  });
  const names = useMemo(
    () => new Map(hosts.items.map((host) => [host.id, host.name])),
    [hosts.items],
  );

  if (deliveries.error) {
    return (
      <Banner tone="err">
        {t("overview.loadFailed", { error: errorMessage(deliveries.error) })}
      </Banner>
    );
  }
  if (deliveries.loading) {
    return <p className="muted small">{t("common.loading")}</p>;
  }
  if (deliveries.items.length === 0) {
    return <p className="muted small">{t("alerts.noDeliveries")}</p>;
  }
  return (
    <Table label={t("alerts.deliveriesOf", { name: channel.name })} compact>
      <thead>
        <tr>
          <th>{t("alerts.col.when")}</th>
          <th>{t("alerts.col.alert")}</th>
          <th>{t("alerts.col.state")}</th>
        </tr>
      </thead>
      <tbody>
        {deliveries.items.map((delivery) => {
          const alert = delivery.expand?.alert;
          const why = delivery.error || (delivery.reason && t(`alerts.reason.${delivery.reason}`));
          return (
            <tr key={delivery.id}>
              <td title={formatDateTime(delivery.sent_at || (delivery.created as string))}>
                {formatRelative(delivery.sent_at || (delivery.created as string), undefined, {
                  past: true,
                })}
              </td>
              <td>
                <div>{t(`alerts.event.${delivery.event}`)}</div>
                <div className="cell-sub">
                  {alert ? alertText(t, alert, hostSubject(alert, names.get(alert.host))) : "–"}
                </div>
              </td>
              <td>
                <StatusPill tone={deliveryTone(delivery.status)}>
                  {t(`alerts.delivery.${delivery.status || "pending"}`)}
                </StatusPill>
                {why && <div className="cell-sub">{why}</div>}
              </td>
            </tr>
          );
        })}
      </tbody>
    </Table>
  );
}

type Form = ChannelFields & {
  kind: NotificationChannelKind;
  all_rules: boolean;
  to: string;
  url: string;
  topic: string;
  token: string;
  username: string;
  password: string;
};

function initialForm(channel: NotificationChannel | null): Form {
  const zone = timeZones()[0] ?? "UTC";
  return {
    kind: channel?.kind ?? "email",
    name: channel?.name ?? "",
    enabled: channel?.enabled ?? true,
    min_severity: channel?.min_severity || "warning",
    send_resolved: channel?.send_resolved ?? true,
    allow_private: channel?.allow_private ?? false,
    quiet_from: channel?.quiet_from ?? "",
    quiet_to: channel?.quiet_to ?? "",
    quiet_tz: channel?.quiet_tz || zone,
    all_rules: true,
    to: "",
    url: "",
    topic: "",
    token: "",
    username: "",
    password: "",
  };
}

/** An e-mail channel's recipients as typed: separated by commas, spaces or
 * lines. */
function recipientsOf(text: string): string[] {
  return text
    .split(/[\s,;]+/)
    .map((item) => item.trim())
    .filter(Boolean);
}

/** The problems of a form, by field, before it is sent: what is required,
 * and what the panel would refuse in any case. A change leaves out what is
 * empty, which keeps its value. */
function problemsOf(form: Form, creating: boolean, t: TFunction) {
  const problems: Record<string, string> = {};
  const required = t("alerts.field.required");
  if (!form.name.trim()) {
    problems.name = required;
  } else if (form.name.trim().length > 100) {
    problems.name = t("alerts.field.tooLong", { max: 100 });
  }
  if (form.kind === "email") {
    const to = recipientsOf(form.to);
    if (creating && to.length === 0) {
      problems.to = required;
    } else if (to.length > maxRecipients) {
      problems.to = t("alerts.field.tooMany", { max: maxRecipients });
    } else if (to.some((address) => !/^[^@\s]+@[^@\s]+$/.test(address))) {
      problems.to = t("alerts.field.address");
    }
  } else {
    const url = form.url.trim();
    if (creating && !url) {
      problems.url = required;
    } else if (url) {
      let parsed: URL | null;
      try {
        parsed = new URL(url);
      } catch {
        parsed = null;
      }
      if (!parsed || !["http:", "https:"].includes(parsed.protocol) || !parsed.hostname) {
        problems.url = t("alerts.field.url");
      } else if (parsed.protocol === "http:" && !form.allow_private) {
        problems.url = t("alerts.field.http");
      }
    }
  }
  if (form.kind === "ntfy") {
    if (creating && !form.topic.trim()) {
      problems.topic = required;
    } else if (form.topic.trim() && !topicShape.test(form.topic.trim())) {
      problems.topic = t("alerts.field.topicShape");
    }
    if (form.token && (form.username || form.password)) {
      problems.token = t("alerts.field.tokenOrUser");
    } else if (Boolean(form.username) !== Boolean(form.password) && creating) {
      problems[form.username ? "password" : "username"] = required;
    }
  }
  if (form.kind === "gotify") {
    if (creating && !form.token) {
      problems.token = required;
    } else if (/\s/.test(form.token)) {
      problems.token = t("alerts.field.token");
    }
  }
  if (Boolean(form.quiet_from) !== Boolean(form.quiet_to)) {
    problems[form.quiet_from ? "quiet_to" : "quiet_from"] = t("alerts.field.quietBoth");
  }
  return problems;
}

/** The configuration a form sends: all of it for a new channel, only what
 * was typed for a change, as an empty secret keeps the saved one. */
function configOf(form: Form): ChannelConfig {
  const config: ChannelConfig = {};
  const put = (key: Exclude<keyof ChannelConfig, "to">, value: string) => {
    if (value) {
      config[key] = value;
    }
  };
  switch (form.kind) {
    case "email": {
      const to = recipientsOf(form.to);
      if (to.length > 0) {
        config.to = to;
      }
      break;
    }
    case "ntfy":
      put("url", form.url.trim());
      put("topic", form.topic.trim());
      put("token", form.token);
      put("username", form.username.trim());
      put("password", form.password);
      break;
    case "gotify":
      put("url", form.url.trim());
      put("token", form.token);
      break;
    case "webhook":
      put("url", form.url.trim());
      break;
  }
  return config;
}

/** The relay of outgoing mail an e-mail channel sends through (#51). */
function RelayState() {
  const { t } = useTranslation();
  const [relay, setRelay] = useState<{ host: string; from: string } | null | "failed">(null);
  useEffect(() => {
    let cancelled = false;
    pb.collection("settings")
      .getFirstListItem<{ smtp_host?: string; smtp_from?: string } & { id: string }>("", {
        fields: "id,smtp_host,smtp_from",
      })
      .then((record) => {
        if (!cancelled) {
          setRelay({ host: record.smtp_host ?? "", from: record.smtp_from ?? "" });
        }
      })
      .catch(() => {
        if (!cancelled) {
          setRelay("failed");
        }
      });
    return () => {
      cancelled = true;
    };
  }, []);
  if (relay === null || relay === "failed") {
    return null;
  }
  if (!relay.host || !relay.from) {
    return (
      <Banner tone="warn">
        <span>
          {t("alerts.relayMissing")}{" "}
          <Link to="/settings">{`${t("nav.settings")} → ${t("settings.smtp")}`}</Link>
        </span>
      </Banner>
    );
  }
  return (
    <p className="muted small">{t("alerts.relayOk", { host: relay.host, from: relay.from })}</p>
  );
}

/** A channel as an admin adds or changes it: its kind and where it sends,
 * the secrets empty, as the panel never gives them back; from which
 * severity it is told, quiet hours, private addresses on request, and, new,
 * for which rules. A webhook's secret is shown here once: as it is made,
 * and when a new one replaces it. */
function ChannelDrawer({
  channel,
  onClose,
}: {
  channel: NotificationChannel | null;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const toast = useToast();
  const creating = channel === null;
  const [form, setForm] = useState<Form>(() => initialForm(channel));
  const [checked, setChecked] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [failure, setFailure] = useState("");
  const [busy, setBusy] = useState(false);
  const [secret, setSecret] = useState<{ name: string; value: string } | null>(null);
  const [rotating, setRotating] = useState(false);
  const zones = useMemo(() => timeZones(), []);
  const formId = useId();
  const set = (change: Partial<Form>) => setForm((current) => ({ ...current, ...change }));

  const problems = problemsOf(form, creating, t);
  const shown = { ...(checked ? problems : {}), ...errors };
  const kept = creating ? undefined : t("alerts.field.kept");

  const save = async (event: FormEvent) => {
    event.preventDefault();
    setChecked(true);
    setErrors({});
    setFailure("");
    if (Object.keys(problems).length > 0) {
      return;
    }
    const fields: ChannelFields = {
      name: form.name.trim(),
      enabled: form.enabled,
      min_severity: form.min_severity,
      send_resolved: form.send_resolved,
      allow_private: httpKinds.includes(form.kind) && form.allow_private,
      quiet_from: form.quiet_from,
      quiet_to: form.quiet_to,
      quiet_tz: form.quiet_tz,
    };
    const config = configOf(form);
    setBusy(true);
    try {
      if (creating) {
        const created = await notificationsApi.createChannel({
          ...fields,
          kind: form.kind,
          all_rules: form.all_rules,
          config,
        });
        toast.success(t("alerts.channelAdded", { name: fields.name }));
        if (created.secret) {
          setSecret({ name: fields.name, value: created.secret });
          return;
        }
      } else {
        await notificationsApi.updateChannel(channel.id, {
          ...fields,
          ...(Object.keys(config).length > 0 ? { config } : {}),
        });
        toast.success(t("alerts.channelSaved", { name: fields.name }));
      }
      onClose();
    } catch (err) {
      const found = fieldErrors(err);
      setErrors(found);
      if (Object.keys(found).length === 0) {
        setFailure(errorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  };

  const rotate = async () => {
    setRotating(false);
    if (!channel) {
      return;
    }
    setBusy(true);
    try {
      const rotated = await notificationsApi.rotateSecret(channel.id);
      setSecret({ name: channel.name, value: rotated.secret });
    } catch (err) {
      setFailure(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  if (secret) {
    return (
      <Drawer
        title={t("alerts.secretTitle", { name: secret.name })}
        onClose={onClose}
        actions={
          <Button variant="primary" onClick={onClose}>
            {t("alerts.done")}
          </Button>
        }
      >
        <p>{t("alerts.secretNote")}</p>
        <CodeBlock code={secret.value} label={t("alerts.secretTitle", { name: secret.name })} />
      </Drawer>
    );
  }

  const id = (name: string) => `${formId}-${name}`;
  const kindLabel = (kind: NotificationChannelKind) => t(`alerts.kind.${kind}.name`);
  const secretInput = (name: "token" | "password", label: string) => (
    <Field label={label} htmlFor={id(name)} error={shown[name]}>
      <input
        id={id(name)}
        className="input mono"
        type="password"
        autoComplete="new-password"
        placeholder={kept}
        aria-invalid={Boolean(shown[name])}
        value={form[name]}
        onChange={(event) => set({ [name]: event.target.value })}
      />
    </Field>
  );

  return (
    <Drawer
      title={creating ? t("alerts.addChannel") : channel.name}
      onClose={onClose}
      actions={
        <>
          {!creating && channel.kind === "webhook" && (
            <Button disabled={busy} onClick={() => setRotating(true)}>
              {t("alerts.rotate")}
            </Button>
          )}
          <Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button type="submit" form={formId} variant="primary" disabled={busy}>
            {t("common.save")}
          </Button>
        </>
      }
    >
      <form id={formId} noValidate className="channel-form" onSubmit={(event) => void save(event)}>
        {failure && <Banner tone="err">{failure}</Banner>}
        {creating ? (
          <ChoiceGroup
            label={t("alerts.field.kind")}
            value={form.kind}
            onChange={(kind) => set({ kind: kind as NotificationChannelKind })}
            options={channelKinds.map((kind) => ({
              value: kind,
              title: kindLabel(kind),
              note: t(`alerts.kind.${kind}.note`),
            }))}
          />
        ) : (
          <p className="muted small">
            {kindLabel(channel.kind)}
            {channel.summary && (
              <>
                {" · "}
                <span className="mono">{channel.summary}</span>
              </>
            )}
          </p>
        )}

        <Field label={t("common.name")} htmlFor={id("name")} error={shown.name}>
          <input
            id={id("name")}
            className="input"
            maxLength={100}
            aria-invalid={Boolean(shown.name)}
            value={form.name}
            onChange={(event) => set({ name: event.target.value })}
          />
        </Field>

        {form.kind === "email" && (
          <>
            <RelayState />
            <Field label={t("alerts.field.to")} htmlFor={id("to")} error={shown.to}>
              <textarea
                id={id("to")}
                className="input mono"
                rows={2}
                placeholder={kept ?? "ops@example.org, me@example.org"}
                aria-describedby={id("to-note")}
                aria-invalid={Boolean(shown.to)}
                value={form.to}
                onChange={(event) => set({ to: event.target.value })}
              />
              <p id={id("to-note")} className="muted small">
                {t("alerts.field.toNote", { max: maxRecipients })}
              </p>
            </Field>
          </>
        )}

        {form.kind !== "email" && (
          <Field label={t(`alerts.field.url_${form.kind}`)} htmlFor={id("url")} error={shown.url}>
            <input
              id={id("url")}
              className="input mono"
              inputMode="url"
              placeholder={kept ?? t(`alerts.field.urlExample_${form.kind}`)}
              aria-invalid={Boolean(shown.url)}
              value={form.url}
              onChange={(event) => set({ url: event.target.value })}
            />
          </Field>
        )}

        {form.kind === "ntfy" && (
          <>
            <Field label={t("alerts.field.topic")} htmlFor={id("topic")} error={shown.topic}>
              <input
                id={id("topic")}
                className="input mono"
                placeholder={kept}
                aria-invalid={Boolean(shown.topic)}
                value={form.topic}
                onChange={(event) => set({ topic: event.target.value })}
              />
            </Field>
            {secretInput("token", t("alerts.field.ntfyToken"))}
            <div className="form-grid">
              <Field
                label={t("alerts.field.username")}
                htmlFor={id("username")}
                error={shown.username}
              >
                <input
                  id={id("username")}
                  className="input mono"
                  autoComplete="off"
                  placeholder={kept}
                  value={form.username}
                  onChange={(event) => set({ username: event.target.value })}
                />
              </Field>
              {secretInput("password", t("alerts.field.password"))}
            </div>
            <p className="muted small">{t("alerts.field.ntfyAuthNote")}</p>
          </>
        )}

        {form.kind === "gotify" && secretInput("token", t("alerts.field.gotifyToken"))}

        {form.kind === "webhook" && creating && (
          <p className="muted small">{t("alerts.field.webhookNote")}</p>
        )}

        <Field label={t("alerts.field.minSeverity")} htmlFor={id("severity")}>
          <select
            id={id("severity")}
            className="select"
            value={form.min_severity}
            onChange={(event) => set({ min_severity: event.target.value as AlertSeverity })}
          >
            {severities.map((severity) => (
              <option key={severity} value={severity}>
                {t(`alerts.minSeverity.${severity}`)}
              </option>
            ))}
          </select>
        </Field>

        <fieldset className="quiet-hours">
          <legend>{t("alerts.field.quiet")}</legend>
          <div className="form-grid">
            <Field
              label={t("alerts.field.quietFrom")}
              htmlFor={id("from")}
              error={shown.quiet_from}
            >
              <input
                id={id("from")}
                className="input"
                type="time"
                value={form.quiet_from}
                onChange={(event) => set({ quiet_from: event.target.value })}
              />
            </Field>
            <Field label={t("alerts.field.quietTo")} htmlFor={id("to-time")} error={shown.quiet_to}>
              <input
                id={id("to-time")}
                className="input"
                type="time"
                value={form.quiet_to}
                onChange={(event) => set({ quiet_to: event.target.value })}
              />
            </Field>
            <Field label={t("alerts.field.quietZone")} htmlFor={id("zone")} error={shown.quiet_tz}>
              <select
                id={id("zone")}
                className="select"
                value={form.quiet_tz}
                onChange={(event) => set({ quiet_tz: event.target.value })}
              >
                {(zones.includes(form.quiet_tz) ? zones : [form.quiet_tz, ...zones]).map((zone) => (
                  <option key={zone} value={zone}>
                    {zone}
                  </option>
                ))}
              </select>
            </Field>
          </div>
          <p className="muted small">{t("alerts.field.quietNote")}</p>
        </fieldset>

        <label className="check-line">
          <input
            type="checkbox"
            checked={form.send_resolved}
            onChange={(event) => set({ send_resolved: event.target.checked })}
          />
          <span>{t("alerts.field.sendResolved")}</span>
        </label>
        <label className="check-line">
          <input
            type="checkbox"
            checked={form.enabled}
            onChange={(event) => set({ enabled: event.target.checked })}
          />
          <span>{t("alerts.field.enabled")}</span>
        </label>
        {httpKinds.includes(form.kind) && (
          <div className="private-choice">
            <label className="check-line">
              <input
                type="checkbox"
                checked={form.allow_private}
                aria-describedby={id("private-note")}
                onChange={(event) => set({ allow_private: event.target.checked })}
              />
              <span>{t("alerts.field.allowPrivate")}</span>
            </label>
            <p id={id("private-note")} className="warn-text small">
              {t("alerts.field.allowPrivateNote")}
            </p>
          </div>
        )}
        {creating && (
          <label className="check-line">
            <input
              type="checkbox"
              checked={form.all_rules}
              onChange={(event) => set({ all_rules: event.target.checked })}
            />
            <span>{t("alerts.field.allRules")}</span>
          </label>
        )}
        {Object.entries(errors)
          .filter(([key]) => !fieldsShown.has(key))
          .map(([key, message]) => (
            <div key={key} className="field-error">
              {message}
            </div>
          ))}
      </form>
      <ConfirmDialog
        open={rotating}
        title={t("alerts.rotateTitle", { name: channel?.name ?? "" })}
        confirmLabel={t("alerts.rotate")}
        onCancel={() => setRotating(false)}
        onConfirm={() => void rotate()}
      >
        <p className="muted">{t("alerts.rotateText")}</p>
      </ConfirmDialog>
    </Drawer>
  );
}

/** The fields a form shows its own errors under; the panel's errors of any
 * other field are listed at its end. */
const fieldsShown = new Set([
  "name",
  "to",
  "url",
  "topic",
  "token",
  "username",
  "password",
  "quiet_from",
  "quiet_to",
  "quiet_tz",
]);
