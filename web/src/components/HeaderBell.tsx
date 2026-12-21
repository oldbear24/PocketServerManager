import { AlertTriangle, Bell, Info } from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";

import { useOptionalOpenAlerts } from "../lib/alerts";
import { hasRole, useAuth } from "../lib/auth";
import { alertHref, alertText, hostSubject } from "../lib/events";
import { formatRelative } from "../lib/format";
import { useHosts } from "../lib/hosts";
import { bellOrder, notificationsApi } from "../lib/notifications";
import type { ListState } from "../lib/realtime";
import { useNow } from "../lib/realtime";
import type { Alert } from "../lib/types";
import { useToast } from "./toast";
import { Button } from "./ui";

/** The popover lists this many alerts, then links to all of them. */
const shown = 6;

type Translate = ReturnType<typeof useTranslation>["t"];

/** The alerts the bell counts: the open ones, once they have loaded. While
 * they load, or when they could not be read, it counts none and says so,
 * never that none is new. */
function bellState(alerts: ListState<Alert>, t: Translate) {
  const open =
    alerts.loading || alerts.error
      ? 0
      : alerts.items.filter((alert) => alert.status === "open").length;
  const label = alerts.error
    ? t("alerts.bellFailed")
    : alerts.loading
      ? t("alerts.bellLoading")
      : open > 0
        ? t("alerts.bell", { count: open })
        : t("alerts.bellNone");
  return { open, label };
}

function Badge({ open }: { open: number }) {
  return open > 0 ? (
    <span className="bell-badge" aria-hidden="true">
      {open > 99 ? "99+" : open}
    </span>
  ) : null;
}

/** The bell in every page's header (#34): its badge counts the open
 * alerts of the Layout's list, so it reads nothing of its own. With onBell,
 * as the Overview has it, a click does that (#33: the focus moves to Needs
 * attention); elsewhere it opens a popover of the alerts. Outside the
 * Layout's alerts it shows nothing. */
export function HeaderBell({ onBell }: { onBell?: () => void }) {
  const alerts = useOptionalOpenAlerts();
  if (!alerts) {
    return null;
  }
  return onBell ? <FocusBell alerts={alerts} onBell={onBell} /> : <BellMenu alerts={alerts} />;
}

function FocusBell({ alerts, onBell }: { alerts: ListState<Alert>; onBell: () => void }) {
  const { t } = useTranslation();
  const { open, label } = bellState(alerts, t);
  return (
    <button
      type="button"
      className="button icon-button bell"
      title={label}
      aria-label={label}
      onClick={onBell}
    >
      <Bell size={18} aria-hidden="true" />
      <Badge open={open} />
    </button>
  );
}

/** A disclosure: the button says whether its popover is open; Escape and a
 * click outside close it and bring the focus back to the bell, unless the
 * click put it somewhere else. It is no dialog: the page stays usable. */
function BellMenu({ alerts }: { alerts: ListState<Alert> }) {
  const { t } = useTranslation();
  const { open, label } = bellState(alerts, t);
  const [expanded, setExpanded] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const id = useId();

  useEffect(() => {
    if (!expanded) {
      return;
    }
    const close = (focus: boolean) => {
      setExpanded(false);
      if (focus) {
        button.current?.focus();
      }
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        close(true);
      }
    };
    const onClick = (event: MouseEvent) => {
      const target = event.target as Node | null;
      if (target && (panel.current?.contains(target) || button.current?.contains(target))) {
        return;
      }
      // a click on another control keeps the focus it took there
      const active = document.activeElement;
      close(!active || active === document.body || Boolean(panel.current?.contains(active)));
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("click", onClick);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("click", onClick);
    };
  }, [expanded]);

  return (
    <div className="bell-menu">
      <button
        ref={button}
        type="button"
        className="button icon-button bell"
        title={label}
        aria-label={label}
        aria-expanded={expanded}
        aria-controls={expanded ? id : undefined}
        onClick={() => setExpanded(!expanded)}
      >
        <Bell size={18} aria-hidden="true" />
        <Badge open={open} />
      </button>
      {expanded && (
        <div
          ref={panel}
          id={id}
          className="bell-popover"
          role="region"
          aria-label={t("alerts.popover")}
        >
          <BellList alerts={alerts} onLeave={() => setExpanded(false)} />
        </div>
      )}
    </div>
  );
}

/** The popover's alerts: open first, then the most severe, then the newest;
 * each by its title, since when, whether it was acknowledged, and
 * Acknowledge for operators. */
function BellList({ alerts, onLeave }: { alerts: ListState<Alert>; onLeave: () => void }) {
  const { t } = useTranslation();
  const { user } = useAuth();
  const toast = useToast();
  const hosts = useHosts();
  const now = useNow(30_000);
  const [busy, setBusy] = useState<string | null>(null);
  const canOperate = hasRole(user, "operator");
  const can = { audit: canOperate, admin: hasRole(user, "admin") };

  const names = useMemo(
    () => new Map(hosts.items.map((host) => [host.id, host.name])),
    [hosts.items],
  );
  const items = useMemo(() => [...alerts.items].sort(bellOrder).slice(0, shown), [alerts.items]);

  const acknowledge = async (alert: Alert, title: string) => {
    setBusy(alert.id);
    try {
      await notificationsApi.acknowledge(alert.id);
      toast.success(t("alerts.acknowledgedToast", { title }));
    } catch (err) {
      toast.error(err);
    } finally {
      setBusy(null);
    }
  };

  let body;
  if (alerts.error) {
    body = <p className="bell-note err-text">{t("alerts.bellFailed")}</p>;
  } else if (alerts.loading) {
    body = <p className="bell-note muted">{t("common.loading")}</p>;
  } else if (items.length === 0) {
    body = <p className="bell-note muted">{t("alerts.noOpen")}</p>;
  } else {
    body = (
      <ul className="bell-list">
        {items.map((alert) => {
          const title = alertText(t, alert, hostSubject(alert, names.get(alert.host)));
          const link = alertHref(alert, can);
          const tone =
            alert.severity === "critical" ? "err" : alert.severity === "warning" ? "warn" : "info";
          return (
            <li key={alert.id} className="bell-item">
              <span className={`notice-mark ${tone}`} aria-hidden="true">
                {tone === "info" ? <Info size={14} /> : <AlertTriangle size={14} />}
              </span>
              <span className="list-text">
                <span className="visually-hidden">{t(`alerts.severity.${alert.severity}`)}: </span>
                {link ? (
                  <Link className="list-title" to={link} onClick={onLeave}>
                    {title}
                  </Link>
                ) : (
                  <span className="list-title">{title}</span>
                )}
                <span className="cell-sub">
                  {formatRelative(alert.first_seen, now, { past: true })}
                  {alert.status === "acknowledged" && (
                    <>
                      {" · "}
                      <span
                        className="pill off"
                        title={
                          alert.acknowledged_label
                            ? t("alerts.acknowledgedBy", { name: alert.acknowledged_label })
                            : undefined
                        }
                      >
                        {t("alerts.acknowledged")}
                      </span>
                    </>
                  )}
                </span>
              </span>
              {canOperate && alert.status === "open" && (
                <Button
                  size="small"
                  aria-label={t("alerts.acknowledgeName", { title })}
                  disabled={busy === alert.id}
                  onClick={() => void acknowledge(alert, title)}
                >
                  {t("alerts.acknowledge")}
                </Button>
              )}
            </li>
          );
        })}
      </ul>
    );
  }

  return (
    <>
      {body}
      <div className="bell-foot">
        <Link to="/alerts" onClick={onLeave}>
          {t("alerts.all")}
        </Link>
      </div>
    </>
  );
}
