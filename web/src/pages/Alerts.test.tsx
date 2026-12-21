import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import axe from "axe-core";
import { MemoryRouter, Outlet, Route, Routes, useLocation } from "react-router-dom";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

import { ToastProvider } from "../components/toast";
import i18n from "../i18n";
import { AlertsProvider, openAlertsQuery } from "../lib/alerts";
import { AuthProvider } from "../lib/auth";
import { HostsProvider, type HostSummary } from "../lib/hosts";
import { pb } from "../lib/pb";
import type { ListState } from "../lib/realtime";
import type { Alert, AlertDelivery, AlertKind, AlertRule, NotificationChannel } from "../lib/types";
import { listPage, matchesFilter } from "../test-filter";
import { signInAs } from "./BackupRestore.fixtures";
import { AlertsPage } from "./Alerts";

const live = vi.hoisted(() => ({
  lists: {} as Record<string, unknown[]>,
  /** each list a page asked for, with its options */
  asked: [] as { collection: string; options: Record<string, unknown> }[],
}));
vi.mock("../lib/realtime", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/realtime")>();
  return {
    ...actual,
    useLiveList: (
      collection: string,
      options: { filter?: string; sort?: string; perPage?: number; enabled?: boolean } = {},
    ) => {
      live.asked.push({ collection, options });
      const enabled = options.enabled ?? true;
      const matched = (enabled ? (live.lists[collection] ?? []) : []).filter(
        (item) => !options.filter || matchesFilter(item as Record<string, unknown>, options.filter),
      ) as Record<string, unknown>[];
      const items = listPage(matched, { sort: options.sort, perPage: options.perPage ?? 200 });
      return { items, total: matched.length, loading: false, error: null, reload: () => {} };
    },
    useNow: () => Date.parse("2026-12-21T12:00:00Z"),
  };
});

const now = Date.parse("2026-12-21T12:00:00Z");
const minute = 60_000;

/** A time as PocketBase writes it, so many minutes ago. */
function ago(minutes: number) {
  return new Date(now - minutes * minute).toISOString().replace("T", " ");
}

beforeAll(() => {
  HTMLDialogElement.prototype.showModal = function showModal(this: HTMLDialogElement) {
    this.open = true;
  };
  HTMLDialogElement.prototype.close = function close(this: HTMLDialogElement) {
    this.open = false;
  };
});

beforeEach(async () => {
  await i18n.changeLanguage("cs");
  live.lists = {
    alerts: [...openAlerts(), ...resolvedAlerts(60)],
    alert_rules: rules(),
    notification_channels: channels(),
    alert_deliveries: deliveries(),
  };
  // the relay of outgoing mail, as Settings holds it
  vi.spyOn(pb, "collection").mockImplementation(((name: string) => ({
    getFirstListItem: async () =>
      name === "settings" ? { id: "s1", smtp_host: "", smtp_from: "" } : {},
  })) as unknown as typeof pb.collection);
});

afterEach(async () => {
  vi.restoreAllMocks();
  pb.authStore.clear();
  live.lists = {};
  live.asked = [];
  await i18n.changeLanguage("en");
});

function alert(id: string, fields: Partial<Alert>): Alert {
  return {
    id,
    collectionId: "alerts",
    collectionName: "alerts",
    rule: "agent_offline",
    target: "h1",
    host: "h1",
    severity: "warning",
    status: "open",
    first_seen: ago(30),
    last_seen: ago(1),
    message: "",
    ...fields,
  } as Alert;
}

function openAlerts() {
  return [
    alert("a1", {
      rule: "host_cpu_high",
      target: "h2",
      host: "h2",
      first_seen: ago(25),
      data: { percent: 94, threshold: 90, minutes: 10, top_container: "n8n-worker" },
    }),
    alert("a2", { rule: "agent_offline", severity: "critical", last_seen: ago(5) }),
    alert("a3", {
      rule: "host_disk_full",
      target: "h1:/srv",
      status: "acknowledged",
      acknowledged_label: "jana@example.org",
      last_seen: ago(0),
      data: { mount: "/srv", percent: 91 },
    }),
  ];
}

/** Resolved alerts, the newest resolved first. */
function resolvedAlerts(count: number) {
  return Array.from({ length: count }, (_, index) =>
    alert(`r${String(index).padStart(2, "0")}`, {
      rule: "agent_offline",
      status: "resolved",
      first_seen: ago(200 + index * 10),
      resolved_at: ago(100 + index * 10),
      acknowledged_label: index === 0 ? "petr@example.org" : "",
    }),
  );
}

function rule(kind: AlertKind, fields: Partial<AlertRule> = {}): AlertRule {
  return {
    id: `rule_${kind}`,
    collectionId: "alert_rules",
    collectionName: "alert_rules",
    kind,
    enabled: true,
    notify_after_s: 0,
    params: null,
    channels: [],
    ...fields,
  } as AlertRule;
}

function rules() {
  // in the order of their ids, not of the kinds
  return [
    rule("other", { enabled: false }),
    rule("host_cpu_high", {
      notify_after_s: 120,
      params: { percent: 90, minutes: 10 },
      channels: ["ch1", "ch2"],
    }),
    rule("agent_offline", { notify_after_s: 60, channels: ["ch1"] }),
    rule("host_disk_full", { notify_after_s: 600 }),
    rule("container_restart_loop", { params: { restarts: 1 } }),
    rule("certificate_expiring", { params: { days: 21, critical_days: 0 } }),
    rule("certificate_failed"),
    rule("backup_failed", { notify_after_s: 3600 }),
    rule("dns_provider_failed"),
  ];
}

function channel(id: string, fields: Partial<NotificationChannel>): NotificationChannel {
  return {
    id,
    collectionId: "notification_channels",
    collectionName: "notification_channels",
    name: id,
    kind: "ntfy",
    enabled: true,
    min_severity: "warning",
    send_resolved: true,
    allow_private: false,
    summary: "",
    quiet_from: "",
    quiet_to: "",
    quiet_tz: "",
    status: "unknown",
    last_error: "",
    last_sent_at: "",
    last_test_at: "",
    ...fields,
  } as NotificationChannel;
}

function channels() {
  return [
    channel("ch1", {
      name: "Telefon",
      kind: "ntfy",
      summary: "https://ntfy.sh",
      status: "ok",
      last_sent_at: ago(15),
    }),
    channel("ch2", {
      name: "Ops mail",
      kind: "email",
      summary: "ops@example.org",
      status: "error",
      last_error: "smtp: 535 authentication failed",
      min_severity: "critical",
      quiet_from: "22:00",
      quiet_to: "07:00",
      quiet_tz: "Europe/Prague",
      send_resolved: false,
    }),
    channel("ch3", {
      name: "Hook",
      kind: "webhook",
      summary: "https://hooks.example.org",
      enabled: false,
      allow_private: true,
    }),
  ];
}

function deliveries() {
  const a1 = openAlerts()[0];
  return [
    {
      id: "d1",
      collectionId: "alert_deliveries",
      collectionName: "alert_deliveries",
      alert: "a1",
      channel: "ch1",
      event: "opened",
      status: "sent",
      severity: "warning",
      sent_at: ago(15),
      created: ago(16),
      reason: "",
      error: "",
      expand: { alert: a1 },
    },
    {
      id: "d2",
      collectionId: "alert_deliveries",
      collectionName: "alert_deliveries",
      alert: "a9",
      channel: "ch1",
      event: "resolved",
      status: "skipped",
      severity: "warning",
      sent_at: "",
      created: ago(40),
      reason: "rule_disabled",
      error: "",
    },
    {
      id: "d3",
      collectionId: "alert_deliveries",
      collectionName: "alert_deliveries",
      alert: "a2",
      channel: "ch2",
      event: "opened",
      status: "failed",
      severity: "critical",
      sent_at: "",
      created: ago(5),
      reason: "",
      error: "smtp: 535 authentication failed",
    },
  ] as unknown as AlertDelivery[];
}

const hosts = {
  items: [
    { id: "h1", collectionId: "hosts", collectionName: "hosts", name: "nas" },
    { id: "h2", collectionId: "hosts", collectionName: "hosts", name: "vps-wedos" },
  ] as HostSummary[],
  total: 2,
  loading: false,
  error: null,
  reload: () => {},
} satisfies ListState<HostSummary>;

/** The Layout's open alerts, read with its options, and not counted among
 * the page's reads. */
function SharedLayout() {
  const all = (live.lists.alerts ?? []) as Alert[];
  const matched = all.filter((item) =>
    matchesFilter(item as unknown as Record<string, unknown>, openAlertsQuery.filter!),
  );
  const items = listPage(matched, openAlertsQuery);
  const alerts: ListState<Alert> = {
    items,
    total: matched.length,
    loading: false,
    error: null,
    reload: () => {},
  };
  return (
    <HostsProvider value={hosts}>
      <AlertsProvider value={alerts}>
        <Outlet />
      </AlertsProvider>
    </HostsProvider>
  );
}

function Location() {
  const location = useLocation();
  return <output data-testid="location">{location.pathname}</output>;
}

function page(path = "/alerts") {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <AuthProvider>
        <ToastProvider>
          <main>
            <Routes>
              <Route element={<SharedLayout />}>
                <Route path="/alerts/:tab?" element={<AlertsPage />} />
                <Route path="*" element={<p>elsewhere</p>} />
              </Route>
            </Routes>
          </main>
          <Location />
        </ToastProvider>
      </AuthProvider>
    </MemoryRouter>,
  );
}

const location = () => screen.getByTestId("location").textContent;

function tabs() {
  return within(screen.getByRole("tablist"))
    .getAllByRole("tab")
    .map((tab) => tab.textContent);
}

/** A table's rows under its head: the table scrolls in a region of its name. */
function rows(label: string) {
  return within(screen.getByRole("region", { name: label }))
    .getAllByRole("row")
    .slice(1);
}

/** The page's own reads of alerts: the Layout's are not among them. */
const alertReads = () => live.asked.filter((list) => list.collection === "alerts");

/** pb.send, answering each route of #34 as the panel does. */
function routes(answers: Record<string, unknown> = {}) {
  return vi.spyOn(pb, "send").mockImplementation(async (path: string) => {
    if (path in answers) {
      const answer = answers[path];
      if (answer instanceof Error) {
        throw answer;
      }
      return answer;
    }
    return {};
  });
}

describe("the Alerts page (#34)", () => {
  it("has Open, History and Rules for everyone, and Channels for admins only", () => {
    signInAs("viewer");
    const viewer = page();
    expect(tabs()).toEqual(["Otevřená3", "Historie", "Pravidla"]);
    expect(screen.getByRole("tab", { name: /^Otevřená/ })).toHaveAttribute("aria-selected", "true");
    viewer.unmount();

    // a viewer sent to the channels sees the open alerts
    page("/alerts/channels");
    expect(screen.getByRole("tab", { name: /^Otevřená/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("heading", { name: "Kanály" })).toBeNull();
    expect(live.asked.filter((list) => list.collection === "notification_channels")).toEqual([]);
  });

  it("goes to a tab by its address", () => {
    signInAs("admin");
    page();
    expect(tabs()).toEqual(["Otevřená3", "Historie", "Pravidla", "Kanály"]);
    fireEvent.click(screen.getByRole("tab", { name: "Pravidla" }));
    expect(location()).toBe("/alerts/rules");
    fireEvent.click(screen.getByRole("tab", { name: "Kanály" }));
    expect(location()).toBe("/alerts/channels");
    fireEvent.click(screen.getByRole("tab", { name: /^Otevřená/ }));
    expect(location()).toBe("/alerts");
  });
});

describe("the open alerts (#34)", () => {
  it("lists the Layout's alerts, open first, with their server, since when and state", () => {
    signInAs("viewer");
    page();
    const open = rows("Otevřená");
    expect(open.map((row) => within(row).getAllByRole("cell")[1].textContent)).toEqual([
      "Kritické: nas: agent bez spojení",
      "Varování: vps-wedos: CPU nad 90 % už 10 min",
      "Varování: nas: disk /srv je plný na 91 %",
    ]);
    expect(within(open[1]).getByRole("link")).toHaveAttribute("href", "/servers/h2");
    expect(within(open[1]).getAllByRole("cell")[2]).toHaveTextContent("vps-wedos");
    expect(within(open[1]).getAllByRole("cell")[3]).toHaveTextContent("před 25 min");
    expect(within(open[2]).getAllByRole("cell")[4]).toHaveTextContent(
      "PotvrzenéPotvrzeno: jana@example.org",
    );
    // a viewer reads, and has no action
    expect(within(open[0]).queryByRole("button")).toBeNull();
    // the page reads no alerts of its own for it
    expect(alertReads()).toEqual([]);
  });

  it("lets an operator acknowledge an open alert, and only an admin resolve one", async () => {
    const send = routes();
    signInAs("operator");
    const operator = page();
    let open = rows("Otevřená");
    expect(within(open[2]).queryByRole("button")).toBeNull();
    expect(screen.queryByRole("button", { name: /^Vyřeš/ })).toBeNull();
    fireEvent.click(
      within(open[1]).getByRole("button", { name: "Potvrď: vps-wedos: CPU nad 90 % už 10 min" }),
    );
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/alerts/a1/acknowledge", { method: "POST" }),
    );
    expect(await screen.findByText("Potvrzeno: vps-wedos: CPU nad 90 % už 10 min")).toBeVisible();
    operator.unmount();

    signInAs("admin");
    page();
    open = rows("Otevřená");
    // an acknowledged one is resolved too, by hand
    fireEvent.click(
      within(open[2]).getByRole("button", { name: "Vyřeš: nas: disk /srv je plný na 91 %" }),
    );
    const question = screen.getByRole("dialog", { name: "Vyřešit upozornění ručně?" });
    expect(question).toHaveTextContent("nas: disk /srv je plný na 91 %");
    expect(send).not.toHaveBeenCalledWith("/api/pc/alerts/a3/resolve", expect.anything());
    fireEvent.click(within(question).getByRole("button", { name: "Vyřeš" }));
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/alerts/a3/resolve", { method: "POST" }),
    );
    expect(await screen.findByText("Vyřešeno: nas: disk /srv je plný na 91 %")).toBeVisible();
  });

  it("says what the panel refused", async () => {
    routes({ "/api/pc/alerts/a2/acknowledge": new Error("This alert is already resolved.") });
    signInAs("operator");
    page();
    fireEvent.click(screen.getByRole("button", { name: "Potvrď: nas: agent bez spojení" }));
    expect(await screen.findByText("This alert is already resolved.")).toBeVisible();
  });

  it("says when nothing is open", () => {
    live.lists.alerts = resolvedAlerts(2);
    signInAs("viewer");
    page();
    expect(screen.getByText("Nic nevyžaduje pozornost")).toBeVisible();
  });
});

describe("the history of the alerts (#34)", () => {
  it("reads the resolved alerts only once opened, 50 at a time, the newest first", () => {
    signInAs("operator");
    const view = page();
    fireEvent.click(screen.getByRole("tab", { name: "Pravidla" }));
    // Open and Rules read no alerts: the Layout's list is all they need
    expect(alertReads()).toEqual([]);

    fireEvent.click(screen.getByRole("tab", { name: "Historie" }));
    expect(new Set(alertReads().map((list) => JSON.stringify(list.options)))).toEqual(
      new Set([
        JSON.stringify({ filter: "status = 'resolved'", sort: "-resolved_at", perPage: 50 }),
      ]),
    );
    let history = rows("Historie");
    expect(history).toHaveLength(50);
    expect(within(history[0]).getAllByRole("cell")[1]).toHaveTextContent(
      "Varování: nas: agent bez spojeníPotvrzeno: petr@example.org",
    );
    // it lasted from its first sight to its resolving
    expect(within(history[0]).getAllByRole("cell")[5].textContent).not.toBe("–");
    expect(screen.getByText("60 vyřešených")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Zobrazit další" }));
    history = rows("Historie");
    expect(history).toHaveLength(60);
    expect(alertReads().at(-1)!.options).toMatchObject({ perPage: 100 });
    expect(screen.queryByRole("button", { name: "Zobrazit další" })).toBeNull();
    view.unmount();
  });

  it("says when nothing was resolved yet", () => {
    live.lists.alerts = openAlerts();
    signInAs("viewer");
    page("/alerts/history");
    expect(screen.getByText("Zatím se nic nevyřešilo")).toBeVisible();
  });
});

describe("the rules (#34)", () => {
  it("lists every kind in order, with its threshold, delay, channels and switch, for a viewer to read", () => {
    signInAs("viewer");
    page("/alerts/rules");
    const listed = rows("Pravidla");
    expect(
      listed.map((row) =>
        within(row)
          .getAllByRole("cell")
          .map((cell) => cell.textContent),
      ),
    ).toEqual([
      ["Agent bez spojeníBez heartbeatu 30 sekund", "1 min", "1 kanál", "Zapnuto"],
      ["Vysoká zátěž CPUCPU nad 90 % aspoň 10 minut", "2 min", "2 kanály", "Zapnuto"],
      ["Plný diskDisk nad 85 %, kriticky od 95 %", "10 min", "Žádný kanál", "Zapnuto"],
      ["Kontejner se restartuje dokola1 restart za 10 minut", "hned", "Žádný kanál", "Zapnuto"],
      ["Certifikát brzy vypršíVyprší do 21 dní", "hned", "Žádný kanál", "Zapnuto"],
      [
        "Obnova certifikátu selhalaKaždý nepovedený pokus certifikát vydat nebo obnovit",
        "hned",
        "Žádný kanál",
        "Zapnuto",
      ],
      [
        "Záloha selhala nebo se přeskočilaBěh selhal nebo se přeskočil, nebo se neodstraňují staré snapshoty",
        "1 h",
        "Žádný kanál",
        "Zapnuto",
      ],
      [
        "Chyba DNS poskytovatelePoskytovatel nebo spravovaná zóna hlásí chybu",
        "hned",
        "Žádný kanál",
        "Zapnuto",
      ],
      [
        "Všechno ostatníIntegrita auditu, záloha panelu, testy obnovy, odesílání upozornění a zbytek",
        "hned",
        "Žádný kanál",
        "Vypnuto",
      ],
    ]);
    // no switch, no drawer, and no read of the channels, which only admins may
    expect(screen.queryByRole("switch")).toBeNull();
    expect(screen.queryByRole("button", { name: /^Uprav/ })).toBeNull();
    expect(
      live.asked.filter((list) => list.collection === "notification_channels"),
    ).not.toContainEqual(
      expect.objectContaining({ options: expect.objectContaining({ enabled: true }) }),
    );
  });

  it("lets an admin switch a rule, and names its channels", async () => {
    const send = routes();
    signInAs("admin");
    page("/alerts/rules");
    const cpu = rows("Pravidla")[1];
    expect(within(cpu).getAllByRole("cell")[2]).toHaveTextContent("Telefon, Ops mail");
    const toggle = within(cpu).getByRole("switch", { name: "Vysoká zátěž CPU posílá upozornění" });
    expect(toggle).toBeChecked();
    fireEvent.click(toggle);
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/alert-rules/host_cpu_high", {
        method: "PUT",
        body: { enabled: false },
      }),
    );
    expect(await screen.findByText("Vysoká zátěž CPU už upozornění neposílá")).toBeVisible();
  });

  it("edits a rule's thresholds within their ranges, its delay and its channels", async () => {
    const send = routes();
    signInAs("admin");
    page("/alerts/rules");
    fireEvent.click(screen.getByRole("button", { name: "Uprav pravidlo Plný disk" }));
    const drawer = within(screen.getByRole("dialog", { name: "Plný disk" }));
    const warn = drawer.getByLabelText("Varování od (%)");
    const critical = drawer.getByLabelText("Kritické od (%)");
    expect(warn).toHaveValue(85);
    expect(critical).toHaveValue(95);
    expect(drawer.getByLabelText("Pošli po (minuty)")).toHaveValue(10);

    // the critical threshold must be above the warning one
    fireEvent.change(warn, { target: { value: "96" } });
    fireEvent.change(critical, { target: { value: "95" } });
    fireEvent.change(drawer.getByLabelText("Pošli po (minuty)"), { target: { value: "-1" } });
    expect(drawer.queryByText(/^Celé číslo/)).toBeNull();
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    expect(critical).toHaveAttribute("aria-invalid", "true");
    expect(drawer.getByText("Celé číslo od 97 do 100")).toBeVisible();
    expect(drawer.getByText("Celé číslo od 0 do 1440")).toBeVisible();
    expect(send).not.toHaveBeenCalled();

    fireEvent.change(warn, { target: { value: "90" } });
    fireEvent.change(critical, { target: { value: "98" } });
    fireEvent.change(drawer.getByLabelText("Pošli po (minuty)"), { target: { value: "2.5" } });
    fireEvent.click(drawer.getByRole("checkbox", { name: /^Telefon/ }));
    expect(drawer.getByText("Disk nad 90 %, kriticky od 98 %")).toBeVisible();
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/alert-rules/host_disk_full", {
        method: "PUT",
        body: {
          notify_after_s: 150,
          channels: ["ch1"],
          params: { percent: 90, critical_percent: 98 },
        },
      }),
    );
    expect(await screen.findByText("Plný disk: uloženo")).toBeVisible();
    expect(screen.queryByRole("dialog", { name: "Plný disk" })).toBeNull();
  });

  it("says the panel's objection under its field", async () => {
    routes({
      "/api/pc/alert-rules/host_cpu_high": Object.assign(new Error("Failed."), {
        response: { data: { params: { minutes: { code: "range", message: "Max 120." } } } },
      }),
    });
    signInAs("admin");
    page("/alerts/rules");
    fireEvent.click(screen.getByRole("button", { name: "Uprav pravidlo Vysoká zátěž CPU" }));
    const drawer = within(screen.getByRole("dialog", { name: "Vysoká zátěž CPU" }));
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    expect(await drawer.findByText("Max 120.")).toBeVisible();
    expect(drawer.getByLabelText("Po dobu (minuty)")).toHaveAttribute("aria-invalid", "true");
  });
});

describe("the notification channels (#34)", () => {
  it("shows each channel with its state, what it is told and its last send", () => {
    signInAs("admin");
    page("/alerts/channels");
    const phone = screen.getByRole("article", { name: "Telefon" });
    expect(phone).toHaveTextContent("Funguje");
    expect(phone).toHaveTextContent("ntfy · https://ntfy.sh");
    expect(phone).toHaveTextContent("Varování a kritická");
    expect(phone).toHaveTextContent("Naposledy odesláno před 15 min");
    const mail = screen.getByRole("article", { name: "Ops mail" });
    expect(mail).toHaveTextContent("Selhává");
    expect(mail).toHaveTextContent(
      "Jen kritická · Ticho 22:00–07:00 (Europe/Prague) · Bez zpráv o vyřešení",
    );
    expect(within(mail).getByText("smtp: 535 authentication failed")).toHaveClass("err-text");
    const hook = screen.getByRole("article", { name: "Hook" });
    expect(hook).toHaveTextContent("Vypnutý");
    expect(hook).toHaveTextContent("Smí na soukromé adresy");
    expect(hook).toHaveTextContent("Zatím nic neodešlo");
  });

  it("reads a channel's deliveries only once they are opened", () => {
    signInAs("admin");
    page("/alerts/channels");
    expect(live.asked.filter((list) => list.collection === "alert_deliveries")).toEqual([]);
    const phone = within(screen.getByRole("article", { name: "Telefon" }));
    const toggle = phone.getByRole("button", { name: "Poslední doručení" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(live.asked.filter((list) => list.collection === "alert_deliveries")).toContainEqual({
      collection: "alert_deliveries",
      options: { filter: "channel = 'ch1'", sort: "-created", perPage: 50, expand: "alert" },
    });
    const sent = rows("Doručení přes Telefon");
    expect(sent).toHaveLength(2);
    expect(within(sent[0]).getAllByRole("cell")[1]).toHaveTextContent(
      "Otevřenovps-wedos: CPU nad 90 % už 10 min",
    );
    expect(within(sent[0]).getAllByRole("cell")[2]).toHaveTextContent("Odesláno");
    expect(within(sent[1]).getAllByRole("cell")[2]).toHaveTextContent(
      "Přeskočenopravidlo neposílá upozornění",
    );
  });

  it("sends a test, and says how it went", async () => {
    const send = routes({
      "/api/pc/notification-channels/ch1/test": { ok: true },
      "/api/pc/notification-channels/ch2/test": {
        ok: false,
        error: "smtp: 535 authentication failed",
      },
    });
    signInAs("admin");
    page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Pošli zkušební zprávu přes Telefon" }));
    expect(await screen.findByText("Telefon: zkušební zpráva odešla")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Pošli zkušební zprávu přes Ops mail" }));
    expect(
      await screen.findByText("Ops mail: zkouška selhala – smtp: 535 authentication failed"),
    ).toBeVisible();
    expect(send).toHaveBeenCalledWith("/api/pc/notification-channels/ch1/test", {
      method: "POST",
    });
  });

  it("adds an e-mail channel, and says when the relay of outgoing mail is not set", async () => {
    const send = routes({
      "/api/pc/notification-channels": { channel: channel("ch9", { name: "Já" }) },
    });
    signInAs("admin");
    page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Přidej kanál" }));
    const drawer = within(screen.getByRole("dialog", { name: "Přidej kanál" }));
    expect(drawer.getByRole("radio", { name: /^E-mail/ })).toHaveAttribute("aria-checked", "true");
    expect(await drawer.findByText(/Odchozí pošta ještě není nastavená/)).toBeVisible();
    expect(drawer.getByRole("link", { name: "Nastavení → Odchozí pošta" })).toHaveAttribute(
      "href",
      "/settings",
    );
    expect(drawer.getByText("Kritická upozornění pošleme i během tichých hodin.")).toBeVisible();
    // no private addresses for e-mail: the relay is the admin's own
    expect(drawer.queryByRole("checkbox", { name: "Povol soukromé adresy" })).toBeNull();

    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    expect(drawer.getByLabelText("Název")).toHaveAttribute("aria-invalid", "true");
    expect(drawer.getAllByText("Tohle vyplň.")).toHaveLength(2);
    fireEvent.change(drawer.getByLabelText("Název"), { target: { value: " Já " } });
    fireEvent.change(drawer.getByLabelText("Příjemci"), {
      target: { value: "me@example.org, nope" },
    });
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    expect(drawer.getByText("Každý příjemce musí být e-mailová adresa.")).toBeVisible();
    fireEvent.change(drawer.getByLabelText("Příjemci"), {
      target: { value: "me@example.org,\nops@example.org" },
    });
    fireEvent.change(drawer.getByLabelText("Od"), { target: { value: "22:00" } });
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    expect(drawer.getByText("Tiché hodiny potřebují začátek i konec.")).toBeVisible();
    fireEvent.change(drawer.getByLabelText("Do"), { target: { value: "07:00" } });
    fireEvent.change(drawer.getByLabelText("Posílej"), { target: { value: "critical" } });
    fireEvent.click(drawer.getByRole("checkbox", { name: "Dej vědět i o vyřešení" }));
    expect(send).not.toHaveBeenCalled();
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/notification-channels", {
        method: "POST",
        body: {
          name: "Já",
          kind: "email",
          enabled: true,
          min_severity: "critical",
          send_resolved: false,
          allow_private: false,
          quiet_from: "22:00",
          quiet_to: "07:00",
          quiet_tz: Intl.DateTimeFormat().resolvedOptions().timeZone,
          all_rules: true,
          config: { to: ["me@example.org", "ops@example.org"] },
        },
      }),
    );
    expect(await screen.findByText("Kanál Já je přidaný")).toBeVisible();
    expect(screen.queryByRole("dialog", { name: "Přidej kanál" })).toBeNull();
  });

  it("says the relay it sends through, once it is set", async () => {
    vi.spyOn(pb, "collection").mockImplementation((() => ({
      getFirstListItem: async () => ({
        id: "s1",
        smtp_host: "smtp.example.org",
        smtp_from: "panel@example.org",
      }),
    })) as unknown as typeof pb.collection);
    signInAs("admin");
    page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Přidej kanál" }));
    expect(
      await screen.findByText("Posílá se přes smtp.example.org jako panel@example.org"),
    ).toBeVisible();
  });

  it("adds an ntfy channel: https, or http with private addresses, a topic, a token or a user", async () => {
    const send = routes({
      "/api/pc/notification-channels": { channel: channel("ch9", { name: "Mobil" }) },
    });
    signInAs("admin");
    page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Přidej kanál" }));
    const drawer = within(screen.getByRole("dialog", { name: "Přidej kanál" }));
    fireEvent.click(drawer.getByRole("radio", { name: /^ntfy/ }));
    expect(drawer.queryByLabelText("Příjemci")).toBeNull();
    fireEvent.change(drawer.getByLabelText("Název"), { target: { value: "Mobil" } });
    fireEvent.change(drawer.getByLabelText("Server ntfy"), {
      target: { value: "http://192.168.1.5:8080" },
    });
    fireEvent.change(drawer.getByLabelText("Téma"), { target: { value: "my topic" } });
    fireEvent.change(drawer.getByLabelText("Přístupový token (nepovinný)"), {
      target: { value: "tk_secret" },
    });
    fireEvent.change(drawer.getByLabelText("Uživatel (nepovinný)"), {
      target: { value: "jana" },
    });
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    expect(
      drawer.getByText("Čisté http jen ve tvé síti: použij https, nebo níž povol soukromé adresy."),
    ).toBeVisible();
    expect(drawer.getByText("Jen písmena, číslice, - a _, nejvýš 64.")).toBeVisible();
    expect(drawer.getByText("Buď token, nebo uživatel a heslo, ne obojí.")).toBeVisible();

    const allow = drawer.getByRole("checkbox", { name: "Povol soukromé adresy" });
    expect(allow).toHaveAccessibleDescription(
      "Jen pro služby ve tvé vlastní síti, třeba Gotify na 192.168.1.10.",
    );
    fireEvent.click(allow);
    fireEvent.change(drawer.getByLabelText("Téma"), { target: { value: "pocket-alerts" } });
    fireEvent.change(drawer.getByLabelText("Uživatel (nepovinný)"), { target: { value: "" } });
    fireEvent.click(drawer.getByRole("checkbox", { name: "Použij pro všechna pravidla" }));
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith(
        "/api/pc/notification-channels",
        expect.objectContaining({
          method: "POST",
          body: expect.objectContaining({
            kind: "ntfy",
            allow_private: true,
            all_rules: false,
            config: {
              url: "http://192.168.1.5:8080",
              topic: "pocket-alerts",
              token: "tk_secret",
            },
          }),
        }),
      ),
    );
  });

  it("adds a Gotify channel only with its token", async () => {
    const send = routes({
      "/api/pc/notification-channels": { channel: channel("ch9", { name: "Gotify" }) },
    });
    signInAs("admin");
    page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Přidej kanál" }));
    const drawer = within(screen.getByRole("dialog", { name: "Přidej kanál" }));
    fireEvent.click(drawer.getByRole("radio", { name: /^Gotify/ }));
    fireEvent.change(drawer.getByLabelText("Název"), { target: { value: "Gotify" } });
    fireEvent.change(drawer.getByLabelText("Server Gotify"), {
      target: { value: "https://gotify.example.org" },
    });
    const token = drawer.getByLabelText("Token aplikace");
    expect(token).toHaveAttribute("type", "password");
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    expect(token).toHaveAttribute("aria-invalid", "true");
    fireEvent.change(token, { target: { value: "A1b2C3" } });
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith(
        "/api/pc/notification-channels",
        expect.objectContaining({
          body: expect.objectContaining({
            kind: "gotify",
            allow_private: false,
            config: { url: "https://gotify.example.org", token: "A1b2C3" },
          }),
        }),
      ),
    );
  });

  it("shows a new webhook's secret once, and a new one when it is replaced", async () => {
    const send = routes({
      "/api/pc/notification-channels": {
        channel: channel("ch9", { name: "Hook 2", kind: "webhook" }),
        secret: "whsec_first",
      },
      "/api/pc/notification-channels/ch3/secret": { secret: "whsec_second" },
    });
    signInAs("admin");
    const view = page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Přidej kanál" }));
    let drawer = within(screen.getByRole("dialog", { name: "Přidej kanál" }));
    fireEvent.click(drawer.getByRole("radio", { name: /^Webhook/ }));
    expect(
      drawer.getByText(
        "Tajný klíč, kterým se zprávy podepisují, vytvoří panel a po uložení ti ho ukáže.",
      ),
    ).toBeVisible();
    fireEvent.change(drawer.getByLabelText("Název"), { target: { value: "Hook 2" } });
    fireEvent.change(drawer.getByLabelText("URL"), {
      target: { value: "https://example.org/hooks/pocketcloud?key=abc" },
    });
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    const shown = await screen.findByRole("dialog", { name: "Tajný klíč kanálu Hook 2" });
    expect(
      within(shown).getByRole("region", { name: "Tajný klíč kanálu Hook 2" }),
    ).toHaveTextContent("whsec_first");
    expect(send).toHaveBeenCalledWith("/api/pc/notification-channels", {
      method: "POST",
      body: expect.objectContaining({
        kind: "webhook",
        config: { url: "https://example.org/hooks/pocketcloud?key=abc" },
      }),
    });
    fireEvent.click(within(shown).getByRole("button", { name: "Hotovo" }));
    // once closed, it is gone for good
    expect(screen.queryByText("whsec_first")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Uprav Hook" }));
    drawer = within(screen.getByRole("dialog", { name: "Hook" }));
    fireEvent.click(drawer.getByRole("button", { name: "Nový klíč" }));
    const question = screen.getByRole("dialog", { name: "Vytvořit nový klíč pro Hook?" });
    expect(send).not.toHaveBeenCalledWith(
      "/api/pc/notification-channels/ch3/secret",
      expect.anything(),
    );
    fireEvent.click(within(question).getByRole("button", { name: "Nový klíč" }));
    const rotated = await screen.findByRole("dialog", { name: "Tajný klíč kanálu Hook" });
    expect(rotated).toHaveTextContent("whsec_second");
    expect(send).toHaveBeenCalledWith("/api/pc/notification-channels/ch3/secret", {
      method: "POST",
    });
    view.unmount();
  });

  it("changes a channel with its secrets empty, and sends only what was typed", async () => {
    const send = routes();
    signInAs("admin");
    page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Uprav Telefon" }));
    const drawer = within(screen.getByRole("dialog", { name: "Telefon" }));
    expect(drawer.getByText("https://ntfy.sh")).toBeVisible();
    // the kind stays, and nothing of the configuration comes back
    expect(drawer.queryByRole("radio")).toBeNull();
    for (const label of [
      "Server ntfy",
      "Téma",
      "Přístupový token (nepovinný)",
      "Uživatel (nepovinný)",
      "Heslo",
    ]) {
      expect(drawer.getByLabelText(label)).toHaveValue("");
      expect(drawer.getByLabelText(label)).toHaveAttribute(
        "placeholder",
        "Uloženo; nech prázdné a zůstane",
      );
    }
    expect(drawer.queryByRole("checkbox", { name: "Použij pro všechna pravidla" })).toBeNull();
    fireEvent.change(drawer.getByLabelText("Název"), { target: { value: "Telefon Jana" } });
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    expect(send).toHaveBeenCalledWith("/api/pc/notification-channels/ch1", {
      method: "PATCH",
      body: {
        name: "Telefon Jana",
        enabled: true,
        min_severity: "warning",
        send_resolved: true,
        allow_private: false,
        quiet_from: "",
        quiet_to: "",
        quiet_tz: Intl.DateTimeFormat().resolvedOptions().timeZone,
      },
    });
    expect(await screen.findByText("Kanál Telefon Jana je uložený")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Uprav Telefon" }));
    const again = within(screen.getByRole("dialog", { name: "Telefon" }));
    fireEvent.change(again.getByLabelText("Přístupový token (nepovinný)"), {
      target: { value: "tk_new" },
    });
    fireEvent.click(again.getByRole("button", { name: "Uložit" }));
    await waitFor(() =>
      expect(send).toHaveBeenLastCalledWith("/api/pc/notification-channels/ch1", {
        method: "PATCH",
        body: expect.objectContaining({ config: { token: "tk_new" } }),
      }),
    );
  });

  it("says a field the panel refused under it", async () => {
    routes({
      "/api/pc/notification-channels/ch1": Object.assign(new Error("Failed."), {
        response: {
          data: { config: { url: { code: "host", message: "Give the token with a new host." } } },
        },
      }),
    });
    signInAs("admin");
    page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Uprav Telefon" }));
    const drawer = within(screen.getByRole("dialog", { name: "Telefon" }));
    fireEvent.change(drawer.getByLabelText("Server ntfy"), {
      target: { value: "https://ntfy.example.org" },
    });
    fireEvent.click(drawer.getByRole("button", { name: "Uložit" }));
    expect(await drawer.findByText("Give the token with a new host.")).toBeVisible();
    expect(drawer.getByLabelText("Server ntfy")).toHaveAttribute("aria-invalid", "true");
  });

  it("removes a channel once asked", async () => {
    const send = routes();
    signInAs("admin");
    page("/alerts/channels");
    fireEvent.click(screen.getByRole("button", { name: "Odeber Ops mail" }));
    const question = screen.getByRole("dialog", { name: "Odebrat kanál Ops mail?" });
    expect(send).not.toHaveBeenCalled();
    fireEvent.click(within(question).getByRole("button", { name: "Odebrat" }));
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/notification-channels/ch2", {
        method: "DELETE",
      }),
    );
    expect(await screen.findByText("Kanál Ops mail je odebraný")).toBeVisible();
  });

  it("says how to start without a channel", () => {
    live.lists.notification_channels = [];
    signInAs("admin");
    page("/alerts/channels");
    expect(screen.getByText("Zatím žádný kanál")).toBeVisible();
    expect(
      screen.getByText(
        "Přidej e-mail, ntfy, Gotify nebo webhook a upozornění tě zastihnou kdekoli.",
      ),
    ).toBeVisible();
  });
});

describe("the Alerts page in English (#34)", () => {
  it("says its tabs, rules and channels in English", async () => {
    await i18n.changeLanguage("en");
    signInAs("admin");
    page("/alerts/rules");
    expect(tabs()).toEqual(["Open3", "History", "Rules", "Channels"]);
    expect(rows("Rules")[1]).toHaveTextContent("High CPU");
    fireEvent.click(screen.getByRole("tab", { name: "Channels" }));
    fireEvent.click(screen.getByRole("button", { name: "Add a channel" }));
    expect(screen.getByText("Critical alerts are sent even during quiet hours.")).toBeVisible();
  });
});

describe("the Alerts page's accessibility (#34)", () => {
  it("has no violations on any tab", async () => {
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(null);
    signInAs("admin");
    const { container } = page();
    const options = { rules: { "color-contrast": { enabled: false } } };
    for (const tab of [/^Otevřená/, /^Historie/, /^Pravidla/, /^Kanály/]) {
      fireEvent.click(screen.getByRole("tab", { name: tab }));
      const results = await axe.run(container, options);
      expect(results.violations.map((violation) => `${violation.id}: ${violation.help}`)).toEqual(
        [],
      );
    }
  });
});
