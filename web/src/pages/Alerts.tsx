import { useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link, useNavigate, useParams } from "react-router-dom";

import { AlertRules } from "../components/AlertRules";
import { PageHead } from "../components/Layout";
import { NotificationChannels } from "../components/NotificationChannels";
import { useToast } from "../components/toast";
import {
  Banner,
  Button,
  Card,
  ConfirmDialog,
  EmptyState,
  StatusPill,
  Table,
  Tabs,
  type Tone,
} from "../components/ui";
import { errorMessage } from "../lib/api";
import { useOpenAlerts } from "../lib/alerts";
import { hasRole, useAuth } from "../lib/auth";
import { alertHref, alertText, hostSubject } from "../lib/events";
import { formatDateTime, formatDuration, formatRelative, parseDate } from "../lib/format";
import { useHosts } from "../lib/hosts";
import { bellOrder, notificationsApi } from "../lib/notifications";
import { useLiveList, useNow } from "../lib/realtime";
import type { Alert } from "../lib/types";

type TabId = "open" | "history" | "rules" | "channels";

/** The resolved alerts History reads at a time. */
const historyPage = 50;

/** A severity's pill: its word says it, the colour repeats it. */
export function severityTone(severity: Alert["severity"]): Tone {
  return severity === "critical" ? "err" : severity === "warning" ? "warn" : "info";
}

/** The alerts (#34): those that are not resolved, as the Layout holds them
 * for every page; the resolved ones, read only once History is opened; the
 * rules; and, for admins, the notification channels. */
export function AlertsPage() {
  const { t } = useTranslation();
  const { user } = useAuth();
  const navigate = useNavigate();
  const params = useParams();
  const alerts = useOpenAlerts();
  const isAdmin = hasRole(user, "admin");

  const tabs: TabId[] = ["open", "history", "rules", ...(isAdmin ? (["channels"] as const) : [])];
  const tab = (tabs as string[]).includes(params.tab ?? "") ? (params.tab as TabId) : "open";

  return (
    <>
      <PageHead
        crumbs={t("nav.system")}
        title={t("alerts.title")}
        description={t("alerts.description")}
      />

      <Tabs
        label={t("alerts.title")}
        active={tab}
        onChange={(next) => navigate(next === "open" ? "/alerts" : `/alerts/${next}`)}
        items={tabs.map((id) => ({
          id,
          label: t(`alerts.tab.${id}`),
          count: id === "open" && !alerts.loading && !alerts.error ? alerts.total : undefined,
        }))}
      />

      {tab === "open" && <OpenTab />}
      {tab === "history" && <HistoryTab />}
      {tab === "rules" && <AlertRules />}
      {tab === "channels" && <NotificationChannels />}
    </>
  );
}

/** The server an alert is about, by name, and the title it is said with. */
function useTitles() {
  const { t } = useTranslation();
  const hosts = useHosts();
  const names = useMemo(
    () => new Map(hosts.items.map((host) => [host.id, host.name])),
    [hosts.items],
  );
  return {
    server: (alert: Alert) => names.get(alert.host) ?? "",
    title: (alert: Alert) => alertText(t, alert, hostSubject(alert, names.get(alert.host))),
  };
}

function Title({ alert, title, link }: { alert: Alert; title: string; link: string | null }) {
  const { t } = useTranslation();
  return (
    <>
      <span className="visually-hidden">{t(`alerts.severity.${alert.severity}`)}: </span>
      {link ? (
        <Link to={link} className="cell-name">
          {title}
        </Link>
      ) : (
        <span className="cell-name">{title}</span>
      )}
    </>
  );
}

function ListState({ error, retry }: { error: unknown; retry: () => void }) {
  const { t } = useTranslation();
  return (
    <div className="card-pad">
      <Banner tone="err">
        <span>{t("overview.loadFailed", { error: errorMessage(error) })}</span>
        <Button size="small" className="banner-action" onClick={retry}>
          {t("overview.retry")}
        </Button>
      </Banner>
    </div>
  );
}

/** The alerts that are not resolved, from the Layout's list: no read of
 * their own. Operators acknowledge one; admins resolve one by hand. */
function OpenTab() {
  const { t } = useTranslation();
  const { user } = useAuth();
  const toast = useToast();
  const alerts = useOpenAlerts();
  const now = useNow(30_000);
  const { server, title } = useTitles();
  const [busy, setBusy] = useState<string | null>(null);
  const [resolving, setResolving] = useState<{ alert: Alert; title: string } | null>(null);
  const canOperate = hasRole(user, "operator");
  const canAdmin = hasRole(user, "admin");
  const can = { audit: canOperate, admin: canAdmin };
  const sorted = useMemo(() => [...alerts.items].sort(bellOrder), [alerts.items]);

  const act = async (alert: Alert, action: () => Promise<unknown>, done: string) => {
    setBusy(alert.id);
    try {
      await action();
      toast.success(done);
    } catch (err) {
      toast.error(err);
    } finally {
      setBusy(null);
    }
  };

  let body: ReactNode;
  if (alerts.error) {
    body = <ListState error={alerts.error} retry={alerts.reload} />;
  } else if (alerts.loading) {
    body = <p className="card-pad muted">{t("common.loading")}</p>;
  } else if (sorted.length === 0) {
    body = <EmptyState title={t("alerts.noOpen")} />;
  } else {
    body = (
      <>
        <Table label={t("alerts.tab.open")}>
          <thead>
            <tr>
              <th>{t("alerts.col.severity")}</th>
              <th>{t("alerts.col.alert")}</th>
              <th>{t("alerts.col.server")}</th>
              <th>{t("alerts.col.since")}</th>
              <th>{t("alerts.col.state")}</th>
              {canOperate && (
                <th>
                  <span className="visually-hidden">{t("common.actions")}</span>
                </th>
              )}
            </tr>
          </thead>
          <tbody>
            {sorted.map((alert) => {
              const text = title(alert);
              return (
                <tr key={alert.id}>
                  <td>
                    <StatusPill tone={severityTone(alert.severity)}>
                      {t(`alerts.severity.${alert.severity}`)}
                    </StatusPill>
                  </td>
                  <td className="cell-main">
                    <Title alert={alert} title={text} link={alertHref(alert, can)} />
                  </td>
                  <td className="muted">{server(alert) || "–"}</td>
                  <td title={formatDateTime(alert.first_seen)}>
                    {formatRelative(alert.first_seen, now, { past: true })}
                  </td>
                  <td>
                    <div>{t(`alerts.status.${alert.status}`)}</div>
                    {alert.status === "acknowledged" && alert.acknowledged_label && (
                      <div className="cell-sub">
                        {t("alerts.acknowledgedBy", { name: alert.acknowledged_label })}
                      </div>
                    )}
                  </td>
                  {canOperate && (
                    <td>
                      <div className="button-row alert-actions">
                        {alert.status === "open" && (
                          <Button
                            size="small"
                            aria-label={t("alerts.acknowledgeName", { title: text })}
                            disabled={busy === alert.id}
                            onClick={() =>
                              void act(
                                alert,
                                () => notificationsApi.acknowledge(alert.id),
                                t("alerts.acknowledgedToast", { title: text }),
                              )
                            }
                          >
                            {t("alerts.acknowledge")}
                          </Button>
                        )}
                        {canAdmin && (
                          <Button
                            size="small"
                            aria-label={t("alerts.resolveName", { title: text })}
                            disabled={busy === alert.id}
                            onClick={() => setResolving({ alert, title: text })}
                          >
                            {t("alerts.resolve")}
                          </Button>
                        )}
                      </div>
                    </td>
                  )}
                </tr>
              );
            })}
          </tbody>
        </Table>
        {alerts.total > alerts.items.length && (
          <div className="card-foot muted">
            {t("overview.attentionTruncated", {
              count: alerts.items.length,
              total: alerts.total,
            })}
          </div>
        )}
      </>
    );
  }

  return (
    <>
      <Card
        title={t("alerts.tab.open")}
        flush
        side={!alerts.loading && !alerts.error && t("overview.openCount", { count: alerts.total })}
      >
        {body}
      </Card>
      <ConfirmDialog
        open={resolving !== null}
        title={t("alerts.resolveTitle")}
        confirmLabel={t("alerts.resolve")}
        confirmDisabled={busy !== null}
        onCancel={() => setResolving(null)}
        onConfirm={() => {
          if (!resolving) {
            return;
          }
          const { alert, title: text } = resolving;
          setResolving(null);
          void act(
            alert,
            () => notificationsApi.resolve(alert.id),
            t("alerts.resolvedToast", { title: text }),
          );
        }}
      >
        {resolving && <p className="list-title">{resolving.title}</p>}
        <p className="muted">{t("alerts.resolveText")}</p>
      </ConfirmDialog>
    </>
  );
}

/** How long an alert was open: from its first sight to its resolving. */
function lasted(alert: Alert): string {
  const from = parseDate(alert.first_seen)?.getTime();
  const to = parseDate(alert.resolved_at)?.getTime();
  return from === undefined || to === undefined ? "–" : formatDuration((to - from) / 1000);
}

/** The resolved alerts, newest first, 50 at a time: read only here, once
 * the tab is opened, the only read of alerts a page makes of its own. */
function HistoryTab() {
  const { t } = useTranslation();
  const { user } = useAuth();
  const [limit, setLimit] = useState(historyPage);
  const history = useLiveList<Alert>("alerts", {
    filter: "status = 'resolved'",
    sort: "-resolved_at",
    perPage: limit,
  });
  const { server, title } = useTitles();
  const can = { audit: hasRole(user, "operator"), admin: hasRole(user, "admin") };

  let body: ReactNode;
  if (history.error) {
    body = <ListState error={history.error} retry={history.reload} />;
  } else if (history.loading && history.items.length === 0) {
    body = <p className="card-pad muted">{t("common.loading")}</p>;
  } else if (history.items.length === 0) {
    body = <EmptyState title={t("alerts.noHistory")} />;
  } else {
    body = (
      <>
        <Table label={t("alerts.tab.history")}>
          <thead>
            <tr>
              <th>{t("alerts.col.severity")}</th>
              <th>{t("alerts.col.alert")}</th>
              <th>{t("alerts.col.server")}</th>
              <th>{t("alerts.col.opened")}</th>
              <th>{t("alerts.col.resolved")}</th>
              <th>{t("alerts.col.lasted")}</th>
            </tr>
          </thead>
          <tbody>
            {history.items.map((alert) => (
              <tr key={alert.id}>
                <td>
                  <StatusPill tone={severityTone(alert.severity)}>
                    {t(`alerts.severity.${alert.severity}`)}
                  </StatusPill>
                </td>
                <td className="cell-main">
                  <Title alert={alert} title={title(alert)} link={alertHref(alert, can)} />
                  {alert.acknowledged_label && (
                    <div className="cell-sub">
                      {t("alerts.acknowledgedBy", { name: alert.acknowledged_label })}
                    </div>
                  )}
                </td>
                <td className="muted">{server(alert) || "–"}</td>
                <td>{formatDateTime(alert.first_seen)}</td>
                <td>{formatDateTime(alert.resolved_at)}</td>
                <td className="num">{lasted(alert)}</td>
              </tr>
            ))}
          </tbody>
        </Table>
        {history.items.length < history.total && (
          <div className="card-foot">
            <Button
              size="small"
              disabled={history.loading}
              onClick={() => setLimit((current) => current + historyPage)}
            >
              {t("alerts.showMore")}
            </Button>
          </div>
        )}
      </>
    );
  }

  return (
    <Card
      title={t("alerts.tab.history")}
      flush
      side={
        !history.loading && !history.error && t("alerts.resolvedCount", { count: history.total })
      }
    >
      {body}
    </Card>
  );
}
