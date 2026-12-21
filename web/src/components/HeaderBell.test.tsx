import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import axe from "axe-core";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import i18n from "../i18n";
import { AlertsProvider } from "../lib/alerts";
import { AuthProvider } from "../lib/auth";
import { HostsProvider, type HostSummary } from "../lib/hosts";
import { pb, type User } from "../lib/pb";
import type { ListState } from "../lib/realtime";
import type { Alert } from "../lib/types";
import { PageHead } from "./Layout";
import { ToastProvider } from "./toast";

const now = Date.parse("2026-12-21T12:00:00Z");
const minute = 60_000;

vi.mock("../lib/realtime", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/realtime")>();
  return { ...actual, useNow: () => Date.parse("2026-12-21T12:00:00Z") };
});

beforeEach(async () => {
  await i18n.changeLanguage("cs");
});

afterEach(async () => {
  vi.restoreAllMocks();
  pb.authStore.clear();
  await i18n.changeLanguage("en");
});

function signInAs(role: User["role"]) {
  const payload = btoa(JSON.stringify({ exp: Math.floor(Date.now() / 1000) + 3600, type: "auth" }));
  pb.authStore.save(`header.${payload}.signature`, {
    id: "u1",
    collectionId: "users",
    collectionName: "users",
    email: `${role}@example.com`,
    name: "",
    role,
  } as unknown as User);
}

/** A time as PocketBase writes it, so many minutes ago. */
function ago(minutes: number) {
  return new Date(now - minutes * minute).toISOString().replace("T", " ");
}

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
    first_seen: ago(10),
    last_seen: ago(1),
    message: "",
    ...fields,
  } as Alert;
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

function alertsState(items: Alert[], fields: Partial<ListState<Alert>> = {}): ListState<Alert> {
  return { items, total: items.length, loading: false, error: null, reload: () => {}, ...fields };
}

function Location() {
  const location = useLocation();
  return <output data-testid="location">{location.pathname}</output>;
}

/** A page's header under the Layout's servers and alerts, or without them. */
function header(
  alerts: ListState<Alert> | null,
  props: { onBell?: () => void; actions?: React.ReactNode } = {},
) {
  const head = <PageHead title="Servery" {...props} />;
  return render(
    <MemoryRouter initialEntries={["/servers"]}>
      <AuthProvider>
        <ToastProvider>
          <main>
            <Routes>
              <Route
                path="/servers"
                element={
                  alerts ? (
                    <HostsProvider value={hosts}>
                      <AlertsProvider value={alerts}>{head}</AlertsProvider>
                    </HostsProvider>
                  ) : (
                    head
                  )
                }
              />
              <Route path="*" element={<p>elsewhere</p>} />
            </Routes>
            <button type="button">Jinde</button>
          </main>
          <Location />
        </ToastProvider>
      </AuthProvider>
    </MemoryRouter>,
  );
}

const bell = () => screen.getByRole("button", { name: /^Upozornění/ });

/** Eight alerts that are not resolved, in no order. */
function eight() {
  return [
    alert("i1", { rule: "agent_offline", host: "h1", severity: "info", last_seen: ago(1) }),
    alert("w1", {
      rule: "host_cpu_high",
      target: "h2",
      host: "h2",
      severity: "warning",
      last_seen: ago(3),
      data: { percent: 94, threshold: 90, minutes: 10, top_container: "n8n-worker" },
    }),
    alert("c1", { rule: "agent_offline", target: "h1", severity: "critical", last_seen: ago(20) }),
    alert("k1", {
      rule: "host_disk_full",
      target: "h1:/srv",
      severity: "critical",
      status: "acknowledged",
      acknowledged_label: "jana@example.org",
      last_seen: ago(0),
      data: { mount: "/srv", percent: 97 },
    }),
    alert("w2", {
      rule: "container_restart_loop",
      target: "h9:web",
      host: "h9",
      severity: "warning",
      last_seen: ago(2),
      data: { container: "web", restarts: 4, minutes: 10 },
    }),
    alert("c2", {
      rule: "backup_failed",
      target: "j1:t1",
      severity: "critical",
      last_seen: ago(5),
    }),
    alert("k2", { rule: "agent_offline", target: "h2", host: "h2", status: "acknowledged" }),
    alert("w3", {
      rule: "notification_failed",
      target: "ch1",
      host: "",
      severity: "warning",
      last_seen: ago(40),
    }),
  ];
}

describe("the header's bell (#34)", () => {
  it("shows nothing outside the Layout's alerts, and a page's actions as before", () => {
    signInAs("admin");
    header(null);
    expect(screen.queryByRole("button", { name: /^Upozornění/ })).toBeNull();
    expect(document.querySelector(".page-actions")).toBeNull();

    document.body.innerHTML = "";
    header(null, { actions: <button type="button">Přidej</button> });
    expect(screen.queryByRole("button", { name: /^Upozornění/ })).toBeNull();
    expect(screen.getByRole("button", { name: "Přidej" }).parentElement).toHaveClass(
      "page-actions",
    );
  });

  it("stands before a page's actions under the Layout", () => {
    signInAs("viewer");
    header(alertsState([]), { actions: <button type="button">Přidej</button> });
    const actions = document.querySelector(".page-actions")!;
    expect([...actions.children].map((child) => child.textContent)).toEqual(["", "Přidej"]);
    expect(within(actions as HTMLElement).getByRole("button", { name: /^Upozornění/ })).toBe(
      bell(),
    );
  });

  it("counts the open alerts only, never the acknowledged, and past 99 says 99+", () => {
    signInAs("viewer");
    const view = header(alertsState(eight()));
    // six open, two acknowledged
    expect(bell()).toHaveAccessibleName("Upozornění, 6 nových");
    expect(bell()).toHaveAttribute("title", "Upozornění, 6 nových");
    const badge = bell().querySelector(".bell-badge")!;
    expect(badge).toHaveTextContent(/^6$/);
    expect(badge).toHaveAttribute("aria-hidden", "true");
    view.unmount();

    const many = Array.from({ length: 150 }, (_, index) => alert(`a${index}`, {}));
    header(alertsState(many, { total: 150 }));
    expect(bell()).toHaveAccessibleName("Upozornění, 150 nových");
    expect(bell().querySelector(".bell-badge")).toHaveTextContent(/^99\+$/);
  });

  it("never says that none is new while the alerts load, or could not be read", () => {
    signInAs("viewer");
    const loading = header(alertsState([], { loading: true }));
    expect(bell()).toHaveAccessibleName("Upozornění, načítám…");
    expect(bell().querySelector(".bell-badge")).toBeNull();
    loading.unmount();

    const failed = header(alertsState([], { error: new Error("offline") }));
    expect(bell()).toHaveAccessibleName("Upozornění se nepodařilo načíst");
    fireEvent.click(bell());
    expect(
      within(screen.getByRole("region", { name: "Nevyřešená upozornění" })).getByText(
        "Upozornění se nepodařilo načíst",
      ),
    ).toBeInTheDocument();
    failed.unmount();

    header(alertsState([alert("k1", { status: "acknowledged" })]));
    expect(bell()).toHaveAccessibleName("Upozornění, žádná nová");
    expect(bell().querySelector(".bell-badge")).toBeNull();
  });

  it("opens a popover of six alerts: the open first, then the most severe, then the newest", () => {
    signInAs("viewer");
    header(alertsState(eight()));
    expect(bell()).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("region", { name: "Nevyřešená upozornění" })).toBeNull();

    fireEvent.click(bell());
    expect(bell()).toHaveAttribute("aria-expanded", "true");
    const popover = screen.getByRole("region", { name: "Nevyřešená upozornění" });
    expect(bell()).toHaveAttribute("aria-controls", popover.id);
    const items = within(popover).getAllByRole("listitem");
    expect(items.map((item) => item.querySelector(".list-title")!.textContent)).toEqual([
      // the open: critical, the newest first, then warning, then info
      "Záloha nas selhala",
      "nas: agent bez spojení",
      "Kontejner web se pořád restartuje",
      "vps-wedos: CPU nad 90 % už 10 min",
      "Upozornění přes jeden z kanálů se nedaří poslat",
      "nas: agent bez spojení",
    ]);
    // the severity for a screen reader, the time it opened
    expect(items[0]).toHaveTextContent(/^Kritické: /);
    expect(within(items[1]).getByText(/před 10 min/)).toBeInTheDocument();
    // each title links where the alert is, as the role may see it
    expect(within(items[3]).getByRole("link")).toHaveAttribute("href", "/servers/h2");
    expect(within(items[4]).getByRole("link")).toHaveAttribute("href", "/alerts");
    expect(within(popover).getByRole("link", { name: "Všechna upozornění" })).toHaveAttribute(
      "href",
      "/alerts",
    );
    // the acknowledged come after all the open, past the sixth
    expect(within(popover).queryByText("Potvrzeno")).toBeNull();
  });

  it("says an acknowledged alert was acknowledged, and by whom", () => {
    signInAs("viewer");
    header(
      alertsState([
        alert("k1", {
          rule: "host_disk_full",
          target: "h1:/srv",
          status: "acknowledged",
          acknowledged_label: "jana@example.org",
          data: { mount: "/srv", percent: 97 },
        }),
      ]),
    );
    expect(bell()).toHaveAccessibleName("Upozornění, žádná nová");
    fireEvent.click(bell());
    const item = within(screen.getByRole("region", { name: "Nevyřešená upozornění" })).getByRole(
      "listitem",
    );
    expect(item).toHaveTextContent("nas: disk /srv je plný na 97 %");
    expect(within(item).getByText("Potvrzeno")).toHaveAttribute(
      "title",
      "Potvrzeno: jana@example.org",
    );
  });

  it("says when nothing needs attention", () => {
    signInAs("viewer");
    header(alertsState([]));
    fireEvent.click(bell());
    const popover = screen.getByRole("region", { name: "Nevyřešená upozornění" });
    expect(within(popover).getByText("Nic nevyžaduje pozornost")).toBeInTheDocument();
    expect(within(popover).getByRole("link", { name: "Všechna upozornění" })).toBeInTheDocument();
  });

  it("closes on Escape and on a click outside, and brings the focus back to the bell", () => {
    signInAs("viewer");
    header(alertsState(eight()));
    fireEvent.click(bell());
    const link = within(screen.getByRole("region", { name: "Nevyřešená upozornění" })).getAllByRole(
      "link",
    )[0];
    link.focus();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(bell()).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("region", { name: "Nevyřešená upozornění" })).toBeNull();
    expect(document.activeElement).toBe(bell());

    // a click inside keeps it open
    fireEvent.click(bell());
    fireEvent.click(screen.getByRole("region", { name: "Nevyřešená upozornění" }));
    expect(bell()).toHaveAttribute("aria-expanded", "true");

    // a click on nothing in particular
    (document.activeElement as HTMLElement).blur();
    fireEvent.click(document.body);
    expect(bell()).toHaveAttribute("aria-expanded", "false");
    expect(document.activeElement).toBe(bell());

    // a click on another control keeps the focus it took there
    fireEvent.click(bell());
    const elsewhere = screen.getByRole("button", { name: "Jinde" });
    elsewhere.focus();
    fireEvent.click(elsewhere);
    expect(bell()).toHaveAttribute("aria-expanded", "false");
    expect(document.activeElement).toBe(elsewhere);
  });

  it("goes where an alert links, and closes", () => {
    signInAs("viewer");
    header(alertsState(eight()));
    fireEvent.click(bell());
    fireEvent.click(screen.getByRole("link", { name: "vps-wedos: CPU nad 90 % už 10 min" }));
    expect(screen.getByTestId("location")).toHaveTextContent("/servers/h2");
  });

  it("lets an operator acknowledge an open alert, and no viewer", async () => {
    signInAs("viewer");
    const viewer = header(alertsState(eight()));
    fireEvent.click(bell());
    expect(screen.queryByRole("button", { name: /^Potvrď/ })).toBeNull();
    viewer.unmount();

    const send = vi.spyOn(pb, "send").mockResolvedValue({});
    signInAs("operator");
    header(alertsState(eight()));
    fireEvent.click(bell());
    const popover = screen.getByRole("region", { name: "Nevyřešená upozornění" });
    // one for each open alert it lists, the acknowledged had none
    expect(within(popover).getAllByRole("button", { name: /^Potvrď: / })).toHaveLength(6);
    fireEvent.click(
      within(popover).getByRole("button", { name: "Potvrď: vps-wedos: CPU nad 90 % už 10 min" }),
    );
    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("/api/pc/alerts/w1/acknowledge", { method: "POST" }),
    );
    expect(
      await screen.findByText("Potvrzeno: vps-wedos: CPU nad 90 % už 10 min"),
    ).toBeInTheDocument();
    // the page stays usable: it is no dialog
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(send).toHaveBeenCalledTimes(1);
  });

  it("says an acknowledgement the panel refused", async () => {
    vi.spyOn(pb, "send").mockRejectedValue(new Error("You may not do that."));
    signInAs("operator");
    header(alertsState(eight()));
    fireEvent.click(bell());
    fireEvent.click(screen.getByRole("button", { name: "Potvrď: Záloha nas selhala" }));
    expect(await screen.findByText("You may not do that.")).toBeInTheDocument();
  });

  it("does what the page asks instead, as the Overview moves the focus (#33)", () => {
    signInAs("operator");
    const onBell = vi.fn();
    header(alertsState(eight()), { onBell });
    expect(bell()).toHaveAccessibleName("Upozornění, 6 nových");
    expect(bell()).not.toHaveAttribute("aria-expanded");
    expect(bell()).toHaveClass("button", "icon-button", "bell");
    fireEvent.click(bell());
    expect(onBell).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("region", { name: "Nevyřešená upozornění" })).toBeNull();
  });

  it("says it in English", async () => {
    await i18n.changeLanguage("en");
    signInAs("operator");
    header(alertsState(eight()));
    const button = screen.getByRole("button", { name: "Alerts, 6 new" });
    fireEvent.click(button);
    const popover = screen.getByRole("region", { name: "Alerts that are not resolved" });
    expect(within(popover).getByRole("link", { name: "All alerts" })).toBeInTheDocument();
    expect(
      within(popover).getByRole("button", {
        name: "Acknowledge: vps-wedos: CPU over 90 % for 10 min",
      }),
    ).toBeInTheDocument();
  });

  it("has no violations, open or closed", async () => {
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(null);
    signInAs("operator");
    const { container } = header(alertsState(eight()));
    const options = { rules: { "color-contrast": { enabled: false } } };
    let results = await axe.run(container, options);
    expect(results.violations.map((violation) => `${violation.id}: ${violation.help}`)).toEqual([]);
    fireEvent.click(bell());
    results = await axe.run(container, options);
    expect(results.violations.map((violation) => `${violation.id}: ${violation.help}`)).toEqual([]);
  });
});
