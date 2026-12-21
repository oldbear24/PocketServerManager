import { describe, expect, it } from "vitest";

import i18n from "../i18n";
import { alertHref, alertLink, alertText, backupAlertRules, hostSubject } from "./events";
import type { Alert } from "./types";

const alert = {
  id: "a1",
  collectionId: "alerts",
  collectionName: "alerts",
  rule: "backup_failed",
  target: "j1:t2",
  host: "h1",
  severity: "warning",
  status: "open",
  first_seen: "",
  last_seen: "",
  message: "The backup of photos to b2 failed.",
} as Alert;

describe("the backup alerts", () => {
  it("link a job's alert to its runs to the target", () => {
    for (const rule of ["backup_failed", "backup_skipped", "backup_retention"]) {
      expect(alertLink({ ...alert, rule })).toBe("/backups?job=j1&target=t2");
    }
    expect(alertLink({ ...alert, target: "j1" })).toBe("/backups?job=j1");
    expect(alertLink({ ...alert, target: "" })).toBe("/backups");
  });

  it("link a target's integrity alert to its checks", () => {
    for (const rule of ["backup_check_failed", "backup_check_unverified"]) {
      expect(alertLink({ ...alert, rule, target: "t2" })).toBe("/backups?check=t2");
    }
  });

  it("are every rule the navigation marks Backups for", () => {
    expect(backupAlertRules).toEqual([
      "backup_failed",
      "backup_skipped",
      "backup_retention",
      "backup_check_failed",
      "backup_check_unverified",
      "panel_backup",
      "backup_restore_test_failed",
      "backup_restore_test_unverified",
      "db_temporary_left",
    ]);
  });

  it("link a job's restore test alerts to the job, and a temporary database to Databáze (#53)", () => {
    for (const rule of ["backup_restore_test_failed", "backup_restore_test_unverified"]) {
      expect(alertLink({ ...alert, rule, target: "j7" })).toBe("/backups?job=j7");
      expect(alertLink({ ...alert, rule, target: "" })).toBe("/backups");
    }
    expect(alertLink({ ...alert, rule: "db_temporary_left", target: "d9" })).toBe("/databases");
  });

  it("say the restore tests' alerts in the UI's language (#53)", () => {
    const en = i18n.getFixedT("en");
    const cs = i18n.getFixedT("cs");
    const failed = { ...alert, rule: "backup_restore_test_failed", target: "j7" };
    expect(alertText(en, failed, { name: "db-main" })).toBe("db-main: a restore test failed");
    expect(alertText(cs, failed, { name: "db-main" })).toBe("db-main: test obnovy selhal");
    expect(alertText(cs, { ...failed, rule: "db_temporary_left" }, { name: "nas" })).toBe(
      "nas: dočasná databáze se nesmazala",
    );
  });

  it("link the panel's own backup to its setup, and its kit and restore to Settings (#32)", () => {
    const panel = { ...alert, target: "panel", host: "" };
    expect(alertLink({ ...panel, rule: "panel_backup" })).toBe("/backups?setup=panel");
    expect(alertLink({ ...panel, rule: "recovery_kit" })).toBe("/settings#recovery-kit");
    expect(alertLink({ ...panel, rule: "panel_restored" })).toBe("/settings#recovery-kit");
  });

  it("say the panel's own alerts in the UI's language", () => {
    const en = i18n.getFixedT("en");
    const cs = i18n.getFixedT("cs");
    const panel = { ...alert, target: "panel", host: "", message: "stored" };
    expect(alertText(en, { ...panel, rule: "recovery_kit" })).toBe(
      "The panel's recovery kit is not saved",
    );
    expect(alertText(cs, { ...panel, rule: "panel_backup" })).toBe("Samotný panel se nezálohuje");
    expect(alertText(cs, { ...panel, rule: "panel_restored" })).toBe(
      "Panel byl obnoven ze zálohy: servery se znovu připojují",
    );
  });

  it("are said in the UI's language, by their subject's name (#33)", () => {
    const en = i18n.getFixedT("en");
    const cs = i18n.getFixedT("cs");
    const failed = { ...alert, rule: "backup_check_failed", target: "t2" };
    expect(alertText(en, failed, { name: "Backblaze B2" })).toBe(
      "The repository Backblaze B2 has errors",
    );
    expect(alertText(cs, failed, { name: "Backblaze B2" })).toBe(
      "Repozitář Backblaze B2 obsahuje chyby",
    );
    expect(alertText(en, alert, { name: "nas/photos" })).toBe("Backup nas/photos failed");
    expect(alertText(cs, alert, { name: "nas/photos" })).toBe("Záloha nas/photos selhala");
    expect(alertText(cs, { ...alert, rule: "backup_check_unverified" }, { name: "B2" })).toBe(
      "Repozitář B2 není ověřený",
    );
    expect(alertText(cs, { ...alert, rule: "agent_offline" }, { name: "rpi-garaz" })).toBe(
      "rpi-garaz: agent bez spojení",
    );
  });

  it("name their stored target without a subject, and say the stored message for a rule the UI does not know", () => {
    const cs = i18n.getFixedT("cs");
    expect(alertText(cs, alert)).toBe("Záloha j1:t2 selhala");
    expect(alertText(cs, alert, {})).toBe("Záloha j1:t2 selhala");
    expect(alertText(cs, { ...alert, rule: "something_new" })).toBe(
      "The backup of photos to b2 failed.",
    );
  });
});

describe("the certificates' alerts (#33)", () => {
  const expiring = {
    ...alert,
    rule: "certificate_expiring",
    target: "c1",
    host: "",
    message: "The certificate for shop.example.org expires in 12 days.",
  };

  it("say how many days a certificate has left, in each plural form", () => {
    const en = i18n.getFixedT("en");
    const cs = i18n.getFixedT("cs");
    const name = "shop.example.org";
    expect(alertText(en, expiring, { name, count: 1 })).toBe(
      "The certificate shop.example.org expires in 1 day",
    );
    expect(alertText(en, expiring, { name, count: 12 })).toBe(
      "The certificate shop.example.org expires in 12 days",
    );
    expect(alertText(cs, expiring, { name, count: 1 })).toBe(
      "Certifikát shop.example.org vyprší za 1 den",
    );
    expect(alertText(cs, expiring, { name, count: 3 })).toBe(
      "Certifikát shop.example.org vyprší za 3 dny",
    );
    expect(alertText(cs, expiring, { name, count: 12 })).toBe(
      "Certifikát shop.example.org vyprší za 12 dní",
    );
    expect(alertText(cs, expiring, { name, count: 0 })).toBe(
      "Certifikát shop.example.org vyprší za 0 dní",
    );
  });

  it("say it without a number when the count is not known", () => {
    const en = i18n.getFixedT("en");
    const cs = i18n.getFixedT("cs");
    expect(alertText(en, expiring, { name: "shop.example.org" })).toBe(
      "The certificate shop.example.org expires soon",
    );
    expect(alertText(cs, expiring, { name: "shop.example.org" })).toBe(
      "Certifikát shop.example.org brzy vyprší",
    );
  });

  it("take the subject's rule, as an expiring certificate's once it expired", () => {
    const cs = i18n.getFixedT("cs");
    expect(alertText(cs, expiring, { name: "shop.example.org", rule: "certificate_expired" })).toBe(
      "Certifikát shop.example.org vypršel",
    );
    expect(alertText(cs, { ...expiring, rule: "certificate_failed" }, { name: "a.lan" })).toBe(
      "Certifikát a.lan se nepodařilo získat",
    );
    expect(alertText(cs, { ...expiring, rule: "dns_provider_failed" }, { name: "WEDOS" })).toBe(
      "DNS poskytovatel WEDOS hlásí chybu",
    );
    expect(alertText(cs, { ...expiring, rule: "backup_restore" }, { name: "nas" })).toBe(
      "nas: obnova ze zálohy potřebuje pozornost",
    );
  });
});

describe("the alerts of a server's metrics and of the channels (#34)", () => {
  const cpu = {
    ...alert,
    rule: "host_cpu_high",
    target: "h1",
    data: { percent: 94, threshold: 90, minutes: 10, top_container: "n8n-worker" },
  } as Alert;
  const disk = {
    ...alert,
    rule: "host_disk_full",
    target: "h1:/srv",
    data: { mount: "/srv", percent: 91, threshold: 85, critical_percent: 95 },
  } as Alert;
  const loop = {
    ...alert,
    rule: "container_restart_loop",
    target: "h1:web",
    data: { container: "web", restarts: 4, minutes: 10 },
  } as Alert;
  const channel = {
    ...alert,
    rule: "notification_failed",
    target: "ch1",
    host: "",
    message: "Could not notify via Telefon.",
  } as Alert;

  it("say the facts of their data in the UI's language", () => {
    const en = i18n.getFixedT("en");
    const cs = i18n.getFixedT("cs");
    expect(alertText(cs, cpu, { name: "nas" })).toBe("nas: CPU nad 90 % už 10 min");
    expect(alertText(en, cpu, { name: "nas" })).toBe("nas: CPU over 90 % for 10 min");
    expect(alertText(cs, disk, { name: "nas" })).toBe("nas: disk /srv je plný na 91 %");
    expect(alertText(en, disk, { name: "nas" })).toBe("nas: /srv is 91 % full");
    expect(alertText(cs, loop, { name: "nas" })).toBe("nas: kontejner web se pořád restartuje");
    expect(alertText(en, loop, { name: "nas" })).toBe("nas: web keeps restarting");
  });

  it("take no fact for a name or the subject's own, nor an option of the lookup", () => {
    const cs = i18n.getFixedT("cs");
    const odd = {
      ...cpu,
      data: {
        ...cpu.data,
        // the subject names the server, whatever the data says
        name: "jiný",
        // these would change how the title is looked up, or are no plain value
        lng: "en",
        context: "male",
        ns: "other",
        defaultValue: "x",
        Threshold: 1,
        nested: { a: 1 },
        list: [1],
        missing: null,
      },
    } as unknown as Alert;
    expect(alertText(cs, odd, { name: "nas" })).toBe("nas: CPU nad 90 % už 10 min");
  });

  it("name no server they hold not, nor the key of a mount or a container", () => {
    const cs = i18n.getFixedT("cs");
    expect(alertText(cs, cpu, hostSubject(cpu, undefined))).toBe(
      "CPU jednoho ze serverů je nad 90 % už 10 min",
    );
    expect(alertText(cs, disk, hostSubject(disk, undefined))).toBe(
      "Disk /srv jednoho ze serverů je plný na 91 %",
    );
    expect(alertText(cs, loop, hostSubject(loop, undefined))).toBe(
      "Kontejner web se pořád restartuje",
    );
    expect(alertText(cs, disk, hostSubject(disk, "nas"))).toBe("nas: disk /srv je plný na 91 %");
    // a channel's alert names none, as no page holds the channels' names
    expect(alertText(cs, channel, hostSubject(channel, undefined))).toBe(
      "Upozornění přes jeden z kanálů se nedaří poslat",
    );
    expect(alertText(i18n.getFixedT("en"), channel, hostSubject(channel, undefined))).toBe(
      "Notifications through a channel fail",
    );
    // as before: a server without its name says its id, a repository none
    expect(hostSubject({ ...alert, rule: "agent_offline" }, undefined)).toBeUndefined();
    expect(hostSubject({ ...alert, rule: "backup_check_failed" }, "nas")).toEqual({
      rule: "unnamed.backup_check_failed",
    });
  });

  it("link a restarting container to its server's containers, and a failing channel to the channels", () => {
    expect(alertLink(loop)).toBe("/servers/h1/containers");
    expect(alertLink({ ...loop, host: "" })).toBeNull();
    expect(alertLink(cpu)).toBe("/servers/h1");
    expect(alertLink(disk)).toBe("/servers/h1");
    expect(alertLink(channel)).toBe("/alerts/channels");
  });

  it("link by the role: the channels for admins only, the audit log for those who read it", () => {
    expect(alertHref(channel, { audit: true, admin: true })).toBe("/alerts/channels");
    expect(alertHref(channel, { audit: true, admin: false })).toBe("/alerts");
    const audit = { ...alert, rule: "audit_integrity", target: "panel", host: "" };
    expect(alertHref(audit, { audit: true, admin: false })).toBe("/audit");
    expect(alertHref(audit, { audit: false, admin: false })).toBeNull();
    expect(alertHref(loop, { audit: false, admin: false })).toBe("/servers/h1/containers");
  });
});
