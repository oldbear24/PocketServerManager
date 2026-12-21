import type { TFunction } from "i18next";
import { useMemo, useState, type FormEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";

import { errorMessage } from "../lib/api";
import { hasRole, useAuth } from "../lib/auth";
import {
  alertKinds,
  fieldErrors,
  inRange,
  maxNotifyAfter,
  notificationsApi,
  paramsOf,
  paramSpecs,
} from "../lib/notifications";
import { useLiveList } from "../lib/realtime";
import type { AlertKind, AlertRule, AlertRuleParams, NotificationChannel } from "../lib/types";
import { useToast } from "./toast";
import { Banner, Button, Card, Drawer, EmptyState, Field, Table } from "./ui";

/** A rule's thresholds in a sentence, as "CPU over 90 % for 10 minutes". */
export function thresholdText(t: TFunction, rule: Pick<AlertRule, "kind" | "params">): string {
  const params = paramsOf(rule);
  const minutes = (count = 0) => t("alerts.unit.minutes", { count });
  const days = (count = 0) => t("alerts.unit.days", { count });
  switch (rule.kind) {
    case "host_cpu_high":
      return t("alerts.rule.host_cpu_high.threshold", {
        percent: params.percent,
        minutes: minutes(params.minutes),
      });
    case "host_disk_full":
      return t("alerts.rule.host_disk_full.threshold", {
        percent: params.percent,
        critical: params.critical_percent,
      });
    case "container_restart_loop":
      return t("alerts.rule.container_restart_loop.threshold", {
        restarts: t("alerts.unit.restarts", { count: params.restarts ?? 0 }),
        minutes: minutes(params.minutes),
      });
    case "certificate_expiring":
      // with no critical days the alert never turns critical
      return params.critical_days
        ? t("alerts.rule.certificate_expiring.threshold", {
            days: days(params.days),
            critical: days(params.critical_days),
          })
        : t("alerts.rule.certificate_expiring.thresholdNoCritical", { days: days(params.days) });
  }
  return t(`alerts.rule.${rule.kind}.threshold`);
}

/** How long an alert stays open before it is notified: at once, or in the
 * largest unit it is a whole number of. */
export function delayText(t: TFunction, seconds: number): string {
  if (!seconds) {
    return t("alerts.delayNone");
  }
  if (seconds % 3600 === 0) {
    return `${seconds / 3600} h`;
  }
  if (seconds % 60 === 0) {
    return `${seconds / 60} min`;
  }
  return seconds > 60 ? `${Math.floor(seconds / 60)} min ${seconds % 60} s` : `${seconds} s`;
}

/** The rules of every kind (#34): each with its thresholds, its delay, its
 * channels and whether it notifies. Admins switch a rule and change it in a
 * drawer; operators and viewers read them, the number of channels without
 * their names, which only admins may read. */
export function AlertRules() {
  const { t } = useTranslation();
  const { user } = useAuth();
  const toast = useToast();
  const isAdmin = hasRole(user, "admin");
  const rules = useLiveList<AlertRule>("alert_rules", { sort: "kind" });
  const channels = useLiveList<NotificationChannel>("notification_channels", {
    sort: "name",
    fields: "id,collectionId,collectionName,name,kind,enabled",
    enabled: isAdmin,
  });
  const [editing, setEditing] = useState<AlertKind | null>(null);
  const [switching, setSwitching] = useState<AlertKind | null>(null);

  const ordered = useMemo(() => {
    const byKind = new Map(rules.items.map((rule) => [rule.kind, rule]));
    return alertKinds.flatMap((kind) => {
      const rule = byKind.get(kind);
      return rule ? [rule] : [];
    });
  }, [rules.items]);
  const names = useMemo(
    () => new Map(channels.items.map((channel) => [channel.id, channel.name])),
    [channels.items],
  );

  const toggle = async (rule: AlertRule, enabled: boolean) => {
    setSwitching(rule.kind);
    try {
      await notificationsApi.updateRule(rule.kind, { enabled });
      toast.success(
        t(enabled ? "alerts.ruleOn" : "alerts.ruleOff", {
          name: t(`alerts.rule.${rule.kind}.name`),
        }),
      );
    } catch (err) {
      toast.error(err);
    } finally {
      setSwitching(null);
    }
  };

  const channelsOf = (rule: AlertRule) => {
    const ids = rule.channels ?? [];
    if (ids.length === 0) {
      return <span className="faint">{t("alerts.noChannel")}</span>;
    }
    // only admins may read the channels: the others see how many
    if (!isAdmin) {
      return t("alerts.channelCount", { count: ids.length });
    }
    return ids.map((id) => names.get(id) ?? "–").join(", ");
  };

  let body: ReactNode;
  if (rules.error) {
    body = (
      <div className="card-pad">
        <Banner tone="err">{t("overview.loadFailed", { error: errorMessage(rules.error) })}</Banner>
      </div>
    );
  } else if (rules.loading) {
    body = <p className="card-pad muted">{t("common.loading")}</p>;
  } else if (ordered.length === 0) {
    body = <EmptyState title={t("alerts.noRules")} />;
  } else {
    body = (
      <Table label={t("alerts.tab.rules")}>
        <thead>
          <tr>
            <th>{t("alerts.col.rule")}</th>
            <th>{t("alerts.col.delay")}</th>
            <th>{t("alerts.col.channels")}</th>
            <th>{t("alerts.col.enabled")}</th>
            {isAdmin && (
              <th>
                <span className="visually-hidden">{t("common.actions")}</span>
              </th>
            )}
          </tr>
        </thead>
        <tbody>
          {ordered.map((rule) => {
            const name = t(`alerts.rule.${rule.kind}.name`);
            return (
              <tr key={rule.id}>
                <td className="cell-main">
                  <div className="cell-name">{name}</div>
                  <div className="cell-sub">{thresholdText(t, rule)}</div>
                </td>
                <td>{delayText(t, rule.notify_after_s ?? 0)}</td>
                <td>{channelsOf(rule)}</td>
                <td>
                  {isAdmin ? (
                    <label className="check-line">
                      <input
                        type="checkbox"
                        role="switch"
                        checked={rule.enabled}
                        disabled={switching === rule.kind}
                        aria-label={t("alerts.ruleEnabled", { name })}
                        onChange={(event) => void toggle(rule, event.target.checked)}
                      />
                      <span aria-hidden="true">{t(rule.enabled ? "alerts.on" : "alerts.off")}</span>
                    </label>
                  ) : (
                    <span className={rule.enabled ? "" : "faint"}>
                      {t(rule.enabled ? "alerts.on" : "alerts.off")}
                    </span>
                  )}
                </td>
                {isAdmin && (
                  <td>
                    <Button
                      size="small"
                      aria-label={t("alerts.editRule", { name })}
                      onClick={() => setEditing(rule.kind)}
                    >
                      {t("common.edit")}
                    </Button>
                  </td>
                )}
              </tr>
            );
          })}
        </tbody>
      </Table>
    );
  }

  const edited = ordered.find((rule) => rule.kind === editing);

  return (
    <>
      <Card title={t("alerts.tab.rules")} note={t("alerts.rulesNote")} flush>
        {body}
      </Card>
      {isAdmin && edited && (
        <RuleDrawer
          key={edited.kind}
          rule={edited}
          channels={channels.items}
          onClose={() => setEditing(null)}
        />
      )}
    </>
  );
}

/** A rule's thresholds, its delay in minutes and its channels, as an admin
 * changes them: each threshold within its range, which the panel checks
 * again. */
function RuleDrawer({
  rule,
  channels,
  onClose,
}: {
  rule: AlertRule;
  channels: NotificationChannel[];
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const toast = useToast();
  const specs = paramSpecs[rule.kind] ?? [];
  const name = t(`alerts.rule.${rule.kind}.name`);
  const [values, setValues] = useState<Record<string, string>>(() => {
    const params = paramsOf(rule);
    return Object.fromEntries(specs.map((spec) => [spec.name, String(params[spec.name] ?? "")]));
  });
  const [delay, setDelay] = useState(() => String((rule.notify_after_s ?? 0) / 60));
  const [chosen, setChosen] = useState<string[]>(rule.channels ?? []);
  const [checked, setChecked] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [failure, setFailure] = useState("");
  const [busy, setBusy] = useState(false);

  const numbers: AlertRuleParams = Object.fromEntries(
    Object.entries(values).map(([key, value]) => [key, Number(value)]),
  );
  // the problems of what is typed, shown once a save was tried
  const problems: Record<string, string> = {};
  for (const spec of specs) {
    const min = spec.min(numbers);
    const max = spec.max(numbers);
    const value = values[spec.name];
    if (value.trim() === "" || !inRange(Number(value), min, max)) {
      problems[spec.name] = t("alerts.range", { min, max });
    }
  }
  const seconds = Math.round(Number(delay) * 60);
  if (delay.trim() === "" || !Number.isFinite(seconds) || seconds < 0 || seconds > maxNotifyAfter) {
    problems.notify_after_s = t("alerts.range", { min: 0, max: maxNotifyAfter / 60 });
  }
  const shown = { ...(checked ? problems : {}), ...errors };

  const save = async (event: FormEvent) => {
    event.preventDefault();
    setChecked(true);
    setErrors({});
    setFailure("");
    if (Object.keys(problems).length > 0) {
      return;
    }
    setBusy(true);
    try {
      await notificationsApi.updateRule(rule.kind, {
        notify_after_s: seconds,
        channels: chosen,
        ...(specs.length > 0 ? { params: numbers } : {}),
      });
      toast.success(t("alerts.ruleSaved", { name }));
      onClose();
    } catch (err) {
      const fields = fieldErrors(err);
      setErrors(fields);
      if (Object.keys(fields).length === 0) {
        setFailure(errorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  };

  const formId = `rule-${rule.kind}`;
  return (
    <Drawer
      title={name}
      onClose={onClose}
      actions={
        <>
          <Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button type="submit" form={formId} variant="primary" disabled={busy}>
            {t("common.save")}
          </Button>
        </>
      }
    >
      <form id={formId} noValidate onSubmit={(event) => void save(event)} className="rule-form">
        <p className="muted small">{thresholdText(t, { kind: rule.kind, params: numbers })}</p>
        {failure && <Banner tone="err">{failure}</Banner>}
        {specs.length > 0 && (
          <div className="form-grid">
            {specs.map((spec) => {
              const id = `${formId}-${spec.name}`;
              return (
                <Field
                  key={spec.name}
                  label={t(`alerts.param.${rule.kind}.${spec.name}`)}
                  htmlFor={id}
                  error={shown[spec.name]}
                >
                  <input
                    id={id}
                    className="input"
                    type="number"
                    inputMode="numeric"
                    step={1}
                    min={spec.min(numbers)}
                    max={spec.max(numbers)}
                    aria-invalid={Boolean(shown[spec.name])}
                    value={values[spec.name]}
                    onChange={(event) =>
                      setValues((current) => ({ ...current, [spec.name]: event.target.value }))
                    }
                  />
                </Field>
              );
            })}
          </div>
        )}
        <Field
          label={t("alerts.notifyAfter")}
          htmlFor={`${formId}-delay`}
          error={shown.notify_after_s}
        >
          <input
            id={`${formId}-delay`}
            className="input"
            type="number"
            inputMode="decimal"
            min={0}
            max={maxNotifyAfter / 60}
            step="any"
            aria-describedby={`${formId}-delay-note`}
            aria-invalid={Boolean(shown.notify_after_s)}
            value={delay}
            onChange={(event) => setDelay(event.target.value)}
          />
          <p id={`${formId}-delay-note`} className="muted small">
            {t("alerts.notifyAfterNote")}
          </p>
        </Field>
        <fieldset className="rule-channels">
          <legend>{t("alerts.chooseChannels")}</legend>
          {channels.length === 0 ? (
            <p className="muted small">
              {t("alerts.noChannels")} <Link to="/alerts/channels">{t("alerts.addChannel")}</Link>
            </p>
          ) : (
            channels.map((channel) => (
              <label key={channel.id} className="check-line">
                <input
                  type="checkbox"
                  checked={chosen.includes(channel.id)}
                  onChange={(event) =>
                    setChosen((current) =>
                      event.target.checked
                        ? [...current, channel.id]
                        : current.filter((id) => id !== channel.id),
                    )
                  }
                />
                <span>
                  {channel.name}{" "}
                  <span className="faint">· {t(`alerts.kind.${channel.kind}.name`)}</span>
                  {!channel.enabled && <span className="faint"> · {t("alerts.channelOff")}</span>}
                </span>
              </label>
            ))
          )}
          {shown.channels && <div className="field-error">{shown.channels}</div>}
        </fieldset>
      </form>
    </Drawer>
  );
}
