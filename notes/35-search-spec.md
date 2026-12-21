# #35 Global search: merged implementation spec

**Baseline.** I read everything from origin/main 4f7da2f with `git show`. The working tree holds #34's uncommitted edits. #35 branches from #34 after #34 merges, because both edit `Layout.tsx`/`PageHead`, `app.css`, `en.json`, `cs.json` and `architecture.md` (spec34.md:665-669, part D).

**Verification legend.** "Decision" says which design wins on a point, and why. "Correction" fixes a claim that the code contradicts.

## 1 Summary

- **The field.** A button styled as the design's field (Main.html:64-68) sits in `PageHead`. It, `/` and Mod+K open one modal `<dialog>`, which the Layout owns. Inside is an ARIA 1.2 editable combobox with a grouped listbox.
- **The data.** One new route, `GET /api/pc/search/index`, returns a compact, gzipped, rule-filtered index of containers, stacks, sites, domains, certificates and servers. It is fetched on intent (hover or focus of the field, or a shortcut), never at page load. It is revalidated with `?have=<version>` on every open and every 30 s while the dialog is open.
- **Matching.** The browser matches each keystroke in memory: Czech diacritics are folded, the score is tiered by field role, every token must match (AND), and results are grouped by kind. Pages (filtered by role) come from a static table.
- **Recent items.** They come from detail pages visited anywhere and from items opened in search. They are stored per user, as keys, and resolved against the index.
- **Budget.** A keystroke sends no request, so PocketBase's empty-filter delay can never apply. The Overview load does not change.

**Decision: client index (A) over a request per query (B).** With a request per keystroke, AC1 depends on round-trip time: B's own worst case is 2 RTTs plus the server time. Over a WAN or VPN link that easily passes 200 ms. A local index keeps typing in single-digit milliseconds whatever the network, and its one cold fetch is measurable and can be prefetched.

**Grafted from B:**
- the guard as a pure, tested function (`lib/shortcuts.ts`), including non-text inputs and `.cm-editor`;
- the context-field rule in ranking;
- `?domain=` focus on the edge proxy;
- `Server-Timing` and a request context on the route;
- no `t.Skip`;
- a listbox rendered only when it has options;
- `location.key` changes close the dialog;
- recent items from visited pages;
- reuse of the existing `cert.*` keys.

## 2 Placement and interaction

### 2.1 Header field (`SearchTrigger`, in `components/GlobalSearch.tsx`)

**Where it renders.** `PageHead` (Layout.tsx:243-269) renders it between `.page-head-text` and #34's `HeaderBell` (spec34.md:404-413). The order is then: text, search, bell, `.page-actions`. That matches 01-overview.png and Main.html:59-77, where the field comes before the bell, then "Nový web", then "Přidat server".

**Markup.** `<button type="button" class="search-trigger" aria-haspopup="dialog" aria-keyshortcuts="/ Control+K Meta+K" title={t("search.hint")}>` containing:
- the magnifier (`aria-hidden`);
- `<span class="visually-hidden">{search.label}</span>` (app.css:74-81);
- the visible placeholder text;
- `<kbd aria-hidden>/</kbd>`.

The visible text stays part of the accessible name (WCAG 2.5.3). **Decision: A.** B hid the placeholder, which drops the visible text from the name.

**Outside the provider.** `useOptionalSearch()` returns null outside the provider, and the trigger then renders nothing, like #34's `useOptionalOpenAlerts` (spec34.md:400). The 18 page tests that render `PageHead` bare are therefore unaffected.

**Style.**
- Box: `flex:0 1 300px; min-width:0; height:44px; padding:0 12px; border-radius:9px`, in the `.input` colours (app.css:539-557).
- The Overview's `align-items:center` header override (app.css:3883-3885) already fits it. The default `.page-head` is `flex-end` and wrapping (app.css:250-256), so the field wraps under the title on narrow widths.
- A new `kbd` style: Geist Mono 11px, `padding:2px 6px`, border `#2A303B` through an existing variable, radius 5 (Main.html:68). No `kbd` style exists today.

**Behaviour.**
- Click, Enter or Space opens the dialog.
- A printable key (not `/`) pressed while the trigger has focus opens the dialog with that character as the query.
- `pointerenter` and `focus` call `prefetch()`.

**Why a button and not an inline input.** Screens without a `PageHead` still need `/`:
- Sites before a head (Sites.tsx:95-135);
- the ServerDetail and ContainerDetail loading and error states;
- NotFound (App.tsx:118-121);
- RequireRole forbidden (App.tsx:46-48).

So one dialog serves every screen. Both designs agree; this is owner question 1.

### 2.2 Provider and shortcut (`SearchProvider`)

**Where it sits.** It wraps the children of `div.app` (Layout.tsx:201-239), outside `HostsProvider`/`AlertsProvider` (233-237), so the sidebar is covered too.

**Inputs and outputs.**
- Props: the Layout's `hosts` (Layout.tsx:141) and `user`.
- Exposes `open(seed?)`, `isOpen` and `prefetch()`.
- Mounts `SearchDialog` only while the search is open.
- Installs one `keydown` listener on `window`, in the bubble phase.

**Main.** `main.main` (Layout.tsx:232) gets `id="main"`, a ref, `tabIndex={-1}`, and `.main:focus-visible{outline:none}`.

**Guard.** `lib/shortcuts.ts`, a pure `opensSearch(e): "slash" | "mod-k" | null`.
- Reject when:
  - `e.defaultPrevented`, `e.isComposing` or `e.repeat`;
  - a `dialog[open]` exists. That covers ConfirmDialog and Drawer (ui.tsx:444-543), whose keydowns still bubble.
- `/` opens when all of these hold:
  - `e.key === "/"`. Shift is allowed: Czech QWERTZ types `/` as Shift+ú, and the numpad sends `/`.
  - No Ctrl, Meta or Alt, unless it is AltGr: `e.getModifierState?.("AltGraph") || (e.ctrlKey && e.altKey)`. The first form is B's, the fallback is A's.
  - The target is not an editable field. Editable means:
    - `textarea`, `select` or `isContentEditable`;
    - an `input` whose type is not in `NON_TEXT_INPUTS` (checkbox, radio, button, submit, reset, range, color, file);
    - inside `.cm-editor`: CodeMirror's keymap (CodeEditor.tsx:143) inserts `/` without stopping the event;
    - inside `.xterm`: xterm types into `.xterm-helper-textarea` (TerminalView.tsx:52-63).
- Mod+K (K or k, Mod pressed, no Alt or Shift) opens or, while search is open, closes:
  - **outside an editable field:** Ctrl or Meta on any platform;
  - **inside a text input:** only the platform Mod, meaning Meta on macOS and Ctrl elsewhere;
  - **never** in `.xterm`, `.cm-editor`, `textarea` or a contenteditable.
- On a match, call `preventDefault()`. That also stops Firefox's `/` Quick Find and the browser's Ctrl+K web search.

**Correction (to A).** A let Ctrl+K open inside inputs on every platform. On macOS, Ctrl+K in a native text field is Cocoa's kill-to-end-of-line. CodeMirror also binds `Ctrl-k` to `deleteToLineEnd` (web/node_modules/@codemirror/commands/dist/index.js:1704). B's exclusion of `textarea` is kept.

**Decision.** Mod+K is on by default (both designs; owner question 2).

### 2.3 Dialog and combobox (`SearchDialog`)

**The dialog.**
- `<dialog class="dialog search-dialog" aria-labelledby={h2Id} data-search-state="loading|ready|stale|error">`, with a visually hidden `<h2>{search.label}</h2>`.
- `showModal()` runs in a layout effect and the opener is remembered, as `Drawer` does (ui.tsx:516-526).
- Escape goes through the native `cancel`: `onCancel` calls `preventDefault()` and then `close()` through state. Like Drawer (ui.tsx:532-537), it acts only when `event.target === event.currentTarget`.
- A backdrop click closes it.
- A change of `location.key` (for example Alt+←) closes it. **Graft from B.**

**Size.**
- `width:min(640px,100vw - 32px)`, placed near the top, list area `max-height:60vh`, scrolling.
- At 640px and below, the breakpoint the app uses (app.css:110), it becomes a full-width top sheet with `max-height:100dvh`.
- No animation.

**Input.** `<input type="text" role="combobox" inputmode="search" enterkeyhint="go" autocomplete="off" spellcheck="false" aria-autocomplete="list" aria-expanded aria-controls aria-activedescendant>` with `aria-label={search.input}`.
- It is not `type=search`, because in Chromium Escape clears such a field. **Graft from B.**
- While there is no listbox, `aria-expanded="false"`, and `aria-controls` and `aria-activedescendant` are omitted.

**Listbox.**
- `<div role="listbox" id=L aria-label={search.results} aria-busy={loading}>`, rendered only when it has options. An empty listbox fails axe's `aria-required-children`. **Graft from B.**
- One `<div role="group" aria-labelledby=g>` per kind. Its label is `<div role="presentation" id=g>`, the group name plus its count.

**Options.**
- `<div role="option" id="opt-<kind>-<id>" aria-selected={active}>`, holding:
  - the kind icon (`aria-hidden`);
  - the label, with `<mark>` highlights;
  - a muted sub-line;
  - a status word as text, never colour alone.
- No interactive children.
- A group cut short ends with an option "Show all N". Enter expands it to 50; above 50 it reads "50 of N" (`search.groupOf`).

**Status region.**
- A separate `role=status aria-live=polite` region, following the BackupRestore.tsx:1575 pattern.
- It announces `search.count_*`, `search.none`, `search.loading`, `search.failed`/`search.stale` or `search.recentCleared`, 400 ms after the last keystroke.
- Errors also show on screen.

**Footer.** Key hints in `<kbd>` (`search.keys`), then "Clear recent" (only when Recent is showing), "Try again" (only on error) and Close.

### 2.4 Keys (DOM focus stays in the input; only `aria-activedescendant` moves)

| Key | Behaviour |
|---|---|
| typing | Runs the query again; the first option becomes active. An empty query shows Recent, then Pages. |
| ↓ / ↑ | Next or previous option across groups, wrapping. `scrollIntoView?.({block:"nearest"})`. |
| PageDown / PageUp | First option of the next or previous group. |
| Ctrl+Home / Ctrl+End (⌘↑ / ⌘↓ on Mac) | First or last option. |
| Home, End, ←, → | Move the caret (APG editable combobox). |
| Enter | Open the active option. On "Show all", expand the group and keep the active position. With no active option, nothing happens. |
| Ctrl/⌘+Enter, middle click | `window.open(href,"_blank","noopener")`. |
| Escape | Close in one press and give focus back. |
| Tab / Shift+Tab | Input → Clear recent → Try again → Close, inside the modal. Never picks an option. |

**Mouse.** `pointermove` makes an option active. `mousedown` calls `preventDefault()`, so the input keeps focus. A click opens the option.

### 2.5 Focus return

**Escape, Close or the backdrop.** Focus goes back to the element that was focused at open (the trigger, or what had focus when `/` was pressed), if it is still connected. Otherwise it goes to `#main`.

**Opening a result.** The sequence inside the handler:
1. Set the no-restore flag.
2. Call `dialog.close()` synchronously.
3. Call `mainRef.current.focus({preventScroll:true})`.
4. Call `navigate(href)`.
5. Call `setOpen(false)`.

**Correction (to A).** A proposed "a Layout effect keyed on `location.key` focuses `#main`". That is wrong for two reasons:
- While `showModal` is active, `main` is inert, so it cannot take focus.
- A parent's effects run after its children's, so a Layout effect would take focus away from the targets that pages focus themselves: `?provider=` (Domains.tsx:322-331), `?certificate=` (components/Certificates.tsx:158-164) and the new `?domain=`.

Focusing `main` before `navigate` lets those page effects win, as they should.

### 2.6 Mobile

Below 640px the sidebar is a full-width block above `main` (app.css:110-120), so the field sits after the nav. The dialog is a full-width top sheet. There is no extra sidebar button (owner question 14).

## 3 What is searched, and how it matches

All six collections are `list`/`view` = `schema.RuleViewer` (internal/schema/schema.go:338), so viewers, operators and admins see the same rows. The route applies each ListRule anyway (§4.3), so #36's changes carry through. Every link uses an existing route (App.tsx:53-116).

**Field roles:**
- L: the label;
- F: other fields;
- C: context only (another object's name);
- H: hex prefix only, from 4 hex characters, with colons stripped from the token.

| Kind | Collection and columns sent | L | F | C | H | Sub-line | Link |
|---|---|---|---|---|---|---|---|
| server | `hosts`: id,name,hostname,os,ip4,ip6,public_ip4,public_ip6 (init.go:31-41; dns.go:18-19) | name | hostname, IPs, os | — | — | os · ip4. The status (`host.status.*`, status.tsx:21) comes from the Layout's live `hosts` at render time. | `/servers/:id` |
| container | `containers`: id,host,stack,docker_id,name,image,project,service,state,health (init.go:215-224) | name | service, project, image | server name, stack name | docker_id | image · server, with `container.state.*` or `container.unhealthy` (status.tsx:64-72) | `/servers/:host/containers/:docker_id`. ContainerDetail filters on the exact `docker_id` (ContainerDetail.tsx:25-27), so the full id is sent. |
| stack | `stacks`: id,host,name | name | — | server name | — | server | `/stacks/:id` |
| site | `sites`: id,host,name,type | name | its domains' hostnames | server name | — | type (`siteNew.static`/`siteNew.php`) · first domain · server | `/sites/:id` |
| domain | `domains`: id,host,hostname,target_kind,site,stack,container,port,redirect_to,dns_alias | hostname | dns_alias, redirect_to, container | site, stack and server names | — | `search.servesSite`, `search.servesContainer`, `search.redirects`, then the edge's server | `/servers/:host/proxy?domain=:id` (new focus parameter) |
| certificate | `certificates`: id,names (≤20),subject,issuer_name,fingerprint,status,not_after,note | names[0], else the subject's CN | other names, subject, issuer_name, note | — | fingerprint | issuer_name · `cert.daysLeft_*`, or `cert.expiredOn` when expired · `search.moreNames_*` | `/domains?certificate=:id` (Domains.tsx:90) |
| page | static table | translated label | — | — | — | — | the route |

**Domain link.** **Decision: B, opening the edge's proxy row.** Every domain, including site and stack label domains, is a row there (`RouteRow` `li.route-row`, EdgeProxy.tsx:120; routes carry `ID: domain.Id`, edge.go:890; TS `EdgeRoute.id`, edge.ts:10). The proxy tab has no role gate (ServerDetail.tsx:137,146). The site and stack appear in their own groups and in the sub-line (A's text).

The change in `pages/EdgeProxy.tsx`:
- `RouteRow` gets `id="route-<id>"` and `tabIndex={-1}`.
- `ProxyTab` reads `?domain=`, scrolls to and focuses the row once it is loaded, then drops the parameter with `{replace:true}`, as `?provider=` does (Domains.tsx:92-102, 322-331).

**Corrections:**
- `domains.container` is a container name, not an id (edge.go:76-77, "a container on the same host, by name").
- A stack's `status` has no translated label; there is only `stackTone` (Stacks.tsx:32-44). So `stacks.status` is not sent and no status word is shown. A had sent it.

**Pages** (**Decision: A, included**).
- Built from the same items as the sidebar, filtered with `hasRole` (auth.tsx:48-50; Layout.tsx:191-198), with `nav.*` labels.
- Extra pages:
  - New site (operator, `/sites/new`);
  - Recovery kit (`/settings#recovery-kit`, `search.page.recoveryKit`);
  - #34's `/alerts`.
- Never: Terminal, `/components`.
- Viewers never get Agents, Audit, Diagnostics or New site.

**Never sent (the column allowlist is the only source).**
- stacks: `compose_yaml`, `env`, `secrets`, `label_problems`;
- containers: `labels` (the `pocketcloud.auth` value is redacted only to "(hidden)", inventory.go:181-191), `ports`, `status_text`;
- hosts: `capabilities`, `runtime`, `self_checks`, `labels`;
- sites: `git_token`, `basic_auth`, `basic_auth_users`, `webhook_secret`, `repo_url`, `headers`, `cache_rules`, `build_cmd`;
- domains: `basic_auth`;
- certificates: `chain_pem`, `key_pem`, `history`, `installed`, `last_error`.

No column is `Hidden` or in `schema.Encrypted` (schema.go:522-537). Leaving out `status_text` keeps the version stable while containers run; containers are rewritten only when a field changes (inventory.go:212-241, status_text set at :162).

**Correction (to A).** A cited inventory.go:215-241 for "updated whenever status_text changes". That range is the generic `upsert`.

### 3.1 Matching and ranking (`lib/search/match.ts`)

**Folding.**
- `fold(s) = s.normalize("NFD").replace(/\p{M}/gu,"").toLowerCase()`, which is valid for the ES2022 target (tsconfig.json:3).
- Every Czech letter decomposes, so "domeny" finds "domény" and "prili" finds "Příliš".
- Each label keeps a map from folded positions to original positions, for `<mark>`.

**Query.** Trimmed, at most 100 characters, split on whitespace into at most 6 tokens.

**Tier of a token in a field.**
- 0: the field equals the token.
- 1: the field starts with the token.
- 2: the token starts a word, after one of `space - _ . : / @`.
- 3: the token appears anywhere, only for tokens of 2 or more characters. A 1-character query matches only at word starts.
- H fields: tier 1 only, for hex tokens of 4 or more characters.

**Scoring.**
- Token cost = `tier*4 + role`, where L=0, F=1, H=1 and C=3. A token's cost is its minimum over the item's fields.
- An item matches when every token matches some field (AND) and at least one token matches a non-C field. **Graft from B:** "load-03" does not list the server's 50 containers, but "load-03 app" finds the app containers on it.
- Item cost = the sum over its tokens.
- Ties are broken by: recently opened first, then the shorter label, then a precomputed `Intl.Collator(i18n.language)` order, then the id.

**Limits.**
- 5 options per group, then "Show all N", which expands to 50.
- Empty query: Recent (up to 8), then Pages.

**Group order.** By each group's best cost; ties follow the order server, container, stack, site, domain, certificate, page. An exact label match is therefore always the first option, and Enter opens it.

**Never.** Fuzzy matching, labels, env or compose content.

**Speed.** At build time each item gets:
- `all = folded fields joined by "\u0001"`;
- the H fields kept apart;
- `href` and `order`.

A query does one `all.includes(token)` per item and token, and works out tiers only for the items that pass. There is no debounce. `useDeferredValue` is used only above 5,000 items.

**Matched field.** When the label matched no token, the sub-line adds the matched field, for example "IP 10.0.0.12" (`search.matched.*`). **Graft from B.**

## 4 Data source, freshness and request budget

### 4.1 Route contract (`internal/panel/search.go`)

**Binding.** `bindSearchRoutes(group)` is bound in panel.go after `p.bindRecoveryRoutes(group)` (panel.go:316), inside the `/api/pc` group with `apis.RequireAuth()` (295-296). The route is:

```
group.GET("/search/index", p.handleSearchIndex).Bind(apis.Gzip())
```

`apis.Gzip` is at pocketbase@v0.40.6/apis/middlewares_gzip.go:54; today it is bound only to the UI (ui.go:44).

**Request and response.**

```
GET /api/pc/search/index[?have=<16 hex>]
Cache-Control: no-store; Server-Timing: search;dur=<ms>
200 {"version":"<16 hex>","unchanged":true}            when have == version
200 {"version":"…","kinds":{
  "hosts":{"cols":["id","name","hostname","os","ip4","ip6","public_ip4","public_ip6"],"rows":[[…]]},
  "containers":{"cols":["id","host","stack","docker_id","name","image","project","service","state","health"],"rows":[…]},
  "stacks":{"cols":["id","host","name"],"rows":[…]},
  "sites":{"cols":["id","host","name","type"],"rows":[…]},
  "domains":{"cols":["id","host","hostname","target_kind","site","stack","container","port","redirect_to","dns_alias"],"rows":[…]},
  "certificates":{"cols":["id","names","subject","issuer_name","fingerprint","status","not_after","note"],"rows":[…]}}}
```

- Every cell is a string, except `names`: a string array of at most 20, parsed in Go. That avoids PocketBase's JSON-text matching (runner.go:829-835).
- `port` is a string.
- Rows are in `ORDER BY <table>.id`.
- A table past 20,000 rows sets `"truncated":true`.
- `version` is the first 16 hex characters of the SHA-256 of the encoded `kinds`.
- Each query uses `.WithContext(e.Request.Context())`. **Graft from B.**
- A failed read gives a 500 with a generic message.
- **Decision: tuples with a `cols` header (A).** They carry about half the bytes of objects.

**Size estimate.** For the seed's 1,270 items, about 250 KB raw and about 80 KB gzipped; the 64-hex docker ids dominate. These are estimates; §6 measures them.

### 4.2 Rules (both designs; verified)

For each kind:

```go
q := app.RecordQuery(c).Select(qualified(c.Name, cols)...)   // record_query.go:38 selects table.*; Select replaces it
if !info.HasSuperuserAuth() {
    if c.ListRule == nil { emptyTable; continue }             // as record_crud.go:52
    if *c.ListRule != "" {
        r := core.NewRecordFieldResolver(app, c, info, true)   // record_crud.go:64
        expr, err := search.FilterData(*c.ListRule).BuildExpr(r)
        q.AndWhere(expr)
        if err := r.UpdateQuery(q); err != nil { … }          // record_field_resolver.go:135
    }
}
q.OrderBy(c.Name+".id").All(&rows)                            // plain structs pass through the hooks (record_query.go:~124)
```

**Correction (both designs).** `recordsList` does not call `UpdateQuery` itself: the search provider applies it (record_crud.go:69-70 comment). The route must call it explicitly. It may add LEFT JOINs and `DISTINCT` (record_field_resolver.go:135-147, 210), so every selected column must be table-qualified.

**Access check.**
- **Decision: A, no `requireRole`.** The rules decide, so #36's role and row rules carry through unchanged. Note for #36: scoped tokens must cover this route.
- **Correction (to B).** "403 for a user with no role" cannot happen: `users.role` is a required select (init.go:392-397). Also, `everyone` is a per-binder local (sites.go:131), not a shared helper.

**Joined names.** Host, stack and site names are joined in the browser from rows that passed their own rule. An unreadable host leaves the name empty.

### 4.3 Client store (`web/src/lib/search/store.ts`)

The store is a module singleton read with `useSyncExternalStore`. Its state is `{status: idle|loading|ready|error, index, version, checkedAt, stale}`.

**Loading.**
- `prefetch()` runs on hover or focus of the trigger and on the shortcut. It loads only when idle or in error.
- `opened()`: when ready and the last check is more than 2 s old, it revalidates with `have` and shows the cached index at once.
- While the dialog is open, revalidation repeats every 30 s.
- One request at a time. A generation counter drops stale answers, because `pb.autoCancellation(false)` is set (pb.ts:6).

**Failure.**
- A failed first load still shows servers (from the Layout) and pages, plus `search.failed` with Try again.
- A failed revalidation keeps the old index and shows `search.stale`.

**User change.** On `pb.authStore.onChange` with a different record id, the store drops the index and bumps the generation. auth.tsx:30 is unchanged.

**Servers.** The Layout's live `hosts` (Layout.tsx:141; fields in hosts.tsx:14-15, which include os, ip4 and status) give the status. A server the index lacks is still matched by name and ip4.

**Live updates.** **Decision: no realtime subscriptions (A).** Each open would cost about 10 subscribe and unsubscribe POSTs, and containers churn. "Live" means revalidated on every open and every 30 s while open. A removed container is gone on the next open.

### 4.4 Budget and the PocketBase delay

**Nothing at load.** There is no request before intent and no `useLiveList`. So these stay as they are:
- the exact Layout.test assertions (Layout.test.tsx:192-311);
- Overview.test.tsx:607-610;
- OverviewLoad's `{alerts:3, databases:1, commands:1, domains:1, deployments:1, backup_runs:1, events:1}` (OverviewLoad.test.tsx:88-111);
- the Go read list (overview_load_test.go:34-45);
- the 22 requests and 364 KB (architecture.md:160).

**No filter.** The route never goes through `recordsList`. The empty-filter throttle (record_crud.go:115-121, `{MaxRequests:3, Duration:3}` at :130, `randomizedThrottle(500)` at :132-142) cannot apply. Typing sends nothing at all.

## 5 Recent items (`web/src/lib/search/recent.ts`)

**What is recorded.**
- **Decision: B's "visited anywhere" plus A's "opened from search".**
- `recentFromLocation(location)` maps these to a key:
  - `/servers/:id(/:tab)`;
  - `/servers/:id/containers/:docker`;
  - `/stacks/:id`;
  - `/sites/:id`, but not `new`;
  - `/servers/:host/proxy?domain=`;
  - `/domains?certificate=`.
- The provider records a visit in an effect on `location.key`.
- Opening a result also records pages, and records a container's `name`.

**Storage.**
- `localStorage["pocketcloud.search.recent.<userId>"] = {"v":1,"items":[{"k":"container","id":"<docker_id>","host":"…","name?":"…","at":…}]}`.
- Newest first, de-duplicated, at most 8. Malformed JSON reads as empty.
- If storage throws (private mode or quota), the list is kept in memory only.
- The only key today is `pocketcloud.language` (i18n/index.ts:21).

**Resolving.** Entries are resolved against the current index at display time; there is no extra request.
- A container is matched by `host+docker_id`, then by `host+name`, so a container recreated with a new docker id still resolves.
- An entry that does not resolve (deleted, or no longer readable) is hidden and pruned on the next write. Recent items therefore never show what the rules hide.
- Before the index loads, only server and page entries show, with one "Loading recent items…" row.

**Clearing.** "Clear recent" in the footer moves focus to the input and announces `search.recentCleared`.

**Sign-out.** **Decision: B.** The lists are kept per user and survive sign-out. They hold keys and names that any viewer can already read, and they are keyed by user. This is owner question 5.

## 6 Performance plan for AC1 ("under 200 ms with 1,000 items")

**Definition.**
- `pc:search:results` is `performance.measure` from `performance.mark("pc:search:input")` in `onChange` to a `requestAnimationFrame` after the commit for that query. That follows the `pc:overview:*` precedent (Overview.tsx:838-856).
- `pc:search:ready` measures a cold open: from the shortcut or click to the index parsed and the results painted.
- **AC1 passes when the p95 of `pc:search:results` is under 200 ms with at least 1,000 items, and so is the p95 of `pc:search:ready` on the LAN profile (2 ms RTT, 100 Mbit; architecture.md:160).**

**Expected.** Matching under 5 ms and rendering about 40 options under 10 ms for 1,270 items. A cold open costs one request: a few milliseconds of server time, about 80 KB, and about 10 ms to parse and build.

**Where it is measured.**
1. **Vitest (runs in CI):**
   - pure timing of `buildIndex` and `query`;
   - a jsdom render timing (§10).
2. **Go `internal/panel/search_load_test.go`:** route timing on the 1,000-container seed.
   - **Correction (both designs).** CI runs Go tests only with `-race` (ci.yml:55 and e2e :97-100), so `raceEnabled` (race_test.go) turns the timing assertions off in CI.
   - Those assertions are evidence when run locally and on the VM. In CI the test checks correctness and bytes only.
3. **Headless Chromium on the VM against real Docker (§11): the verification.**

**Limits** (generous for CI runners, far below the AC):
- `buildIndex` at 1,270 items: median of 5 under 100 ms.
- Each query: median under 20 ms.
- At 10,270 items: query median under 100 ms.
- jsdom keystroke-to-DOM: median under 200 ms.
- Go route, viewer, without race: median of 5 under 50 ms for the full body and for the `unchanged` path.
- Body under 320 KB raw and 100 KB gzipped.
- 10 calls back to back, each under 100 ms.

**Bundle.** No new dependency, and no chart, KPI or meter, so the dataviz skill is not needed. CodeMirror and xterm stay lazy (StackDetail.tsx:54, Terminal.tsx:12).

## 7 Keyboard-only plan for AC2

**Flows**, each a user-event test and each repeated on the VM:
1. From the page body: `/`, type "nginx", ↓, Enter. The expected URL is open, `document.activeElement` is `#main`, and the visit is recorded.
2. Tab to the trigger, Enter, type, PageDown, Ctrl+End, Enter.
3. Escape: focus returns to the trigger, or to the element that had it when `/` was pressed.
4. Home and End move the caret, not the active option. Arrows wrap.
5. Enter on "Show all" expands the group and keeps the active position.
6. Ctrl/⌘+Enter calls `window.open(…,"noopener")`.
7. Tab cycles input → Clear recent → Close inside the modal.
8. A printable key on the trigger seeds the query.
9. An empty query shows Recent; Clear recent announces and refocuses the input.
10. `?domain=` and `?certificate=` targets receive focus after Enter, and `#main` does not keep it.
11. Mod+K from the Audit filter (Audit.tsx:241) opens the search, and again closes it.
12. `/` in CodeMirror, in xterm, in inputs and in textareas types the character.

## 8 i18n (namespace `search`, en.json and cs.json; Czech uses "ty", buttons use the infinitive)

**Literal keys.** Every key is called literally, so i18n.test.ts:44 checks it. Group, matched-field and page keys come from literal maps, for example `{server: t("search.group.servers"), …}`.

**Correction (to B).** B's runtime-built keys cannot be checked by the regex `\bt\("([\w.]+)"`.

| Key | en | cs |
|---|---|---|
| label | Search | Hledat |
| placeholder | Servers, containers, domains… | Servery, kontejnery, domény… |
| hint | Press / to search from anywhere | Hledej odkudkoli klávesou / |
| input | Search servers, containers, stacks, sites, domains and certificates | Hledej servery, kontejnery, stacky, weby, domény a certifikáty |
| results | Results | Výsledky |
| count_one/_other; cs _one/_few/_many/_other | {{count}} result / {{count}} results | {{count}} výsledek / {{count}} výsledky / {{count}} výsledků / {{count}} výsledků |
| none | Nothing matches “{{query}}”. | Pro „{{query}}“ se nic nenašlo. |
| noneHint | Try a name, an IP address, an image or a domain. | Zkus název, IP adresu, image nebo doménu. |
| loading | Loading containers, stacks, sites, domains and certificates… | Načítám kontejnery, stacky, weby, domény a certifikáty… |
| failed | Containers, stacks, sites, domains and certificates could not be loaded. | Kontejnery, stacky, weby, domény a certifikáty se nepodařilo načíst. |
| stale | Could not refresh: the results may be out of date. | Nepodařilo se obnovit, výsledky můžou být zastaralé. |
| retry | Try again | Zkusit znovu |
| group.recent/servers/containers/stacks/sites/domains/certificates/pages | Recent / Servers / Containers / Stacks / Sites / Domains / Certificates / Pages | Nedávné / Servery / Kontejnery / Stacky / Weby / Domény / Certifikáty / Stránky |
| showAll | Show all {{total}} | Zobrazit všech {{total}} |
| groupOf | {{shown}} of {{total}} | {{shown}} z {{total}} |
| recentLoading / recentEmpty | Loading recent items… / Servers, containers and sites you open show up here. | Načítám nedávné… / Tady se ukážou servery, kontejnery a weby, které otevřeš. |
| clearRecent / recentCleared | Clear recent / Recent items cleared. | Vymazat nedávné / Nedávné položky jsou vymazané. |
| close | Close search | Zavřít hledání |
| keys | ↑ ↓ to move · Enter to open · Esc to close | ↑ ↓ vybereš · Enter otevře · Esc zavře |
| servesSite / servesStack | Serves site {{name}} / Serves stack {{name}} | Obsluhuje web {{name}} / Obsluhuje stack {{name}} |
| servesContainer | Serves {{container}}:{{port}} | Obsluhuje {{container}}:{{port}} |
| redirects | Redirects to {{url}} | Přesměrovává na {{url}} |
| moreNames_one/_other; cs four forms | +{{count}} name / +{{count}} names | +{{count}} další název / +{{count}} další názvy / +{{count}} dalších názvů / +{{count}} dalších názvů |
| matched.ip/hostname/image/docker/fingerprint/subject/issuer/project/service/alias/note/redirect | IP {{value}}, Hostname {{value}}, Image {{value}}, … | IP {{value}}, Hostname {{value}}, Image {{value}} ("image" stays, as cs.json:326 does), … |
| page.recoveryKit / page.newSite | Recovery kit / New site | Záchranná sada / Nový web |

**Czech plurals.** "Serve" is translated as "obsluhovat". Czech `_many` applies to fractions only, so integer counts never use it. The app's convention is mixed: `nav.openAlerts_many` repeats `_other` (cs.json:38), while `overview.bell_many` uses the genitive (:154). Follow `nav.openAlerts`.

**Reused keys, not new ones.**
- `nav.*`;
- `host.status.*`, `container.state.*`, `container.unhealthy`;
- `cert.daysLeft_*`, `cert.expiredOn`, `cert.validUntil`;
- `siteNew.static`/`siteNew.php`.

**Correction (to A).** A's new `cert.expires`/`cert.expired` duplicate the existing `cert.validUntil`/`cert.expiredOn`.

## 9 Docs

**`docs/architecture.md`.** A new `## Global search (#35)` after `## Overview (#33)` (:144-162) and #34's section. It covers:
- the field, the shortcut guard and Mod+K;
- the dialog and its key table;
- the kinds, fields, roles, links and ranking;
- the route contract, rule-following (including `UpdateQuery`) and the never-sent list;
- freshness (intent, `have`, 30 s, no realtime) and the budget;
- recent items;
- the measured figures from §6 and §11.

**Other edits in the same file.**
- :162: "search over the page waits for its own item" → a link to the new section.
- `## Security model` (:1388): the search index applies each collection's ListRule and sends no hidden, sealed or heavy field.
- The i18n bullet (:818): the `search.*` keys.

**`data-model.md`.** Unchanged; there is no new collection.

## 10 Tests (none skipped or disabled; no `t.Skip`)

**Decision: B.** The owner forbids skipping. The template's `-short` skip (overview_load_test.go:705-706) is not copied.

### Web (vitest, jsdom, headless)

Dialogs are stubbed as in components/StackDomains.test.tsx:11-18. axe runs with color-contrast off (ui.test.tsx:36-42). Recent-item tests call `localStorage.clear()` in `afterEach`.

| File | Covers | AC |
|---|---|---|
| `lib/shortcuts.test.ts` | `/` from the body, a button or a checkbox. Not from input, textarea, select, contenteditable, `.cm-editor`, `.xterm-helper-textarea`; not with Ctrl, Alt or Meta, repeat, composing, prevented, or with `dialog[open]`. Yes with Shift, with AltGraph, and with Ctrl+Alt. Mod+K from an input but Ctrl+K not in a Mac text field, never in `.xterm` or `.cm-editor`. | 2 |
| `lib/search/match.test.ts` | Czech folding and highlight maps; tiers; the 1-character rule; AND; the context rule; hex prefixes; group order, limits and Show all; ties (recent, length, cs collation "ch" after "h"); `linkOf` per kind; pages per role. **Timing** on a fixture shaped like the Go seed (20/1,000/100/40/60/50) and a 10,270 variant, with the §6 limits. | 1 |
| `lib/search/store.test.ts` | Fake timers; `api.searchIndex` spied. No request before intent; one request when several start together; `have` sent and `unchanged` kept; a late older answer dropped; an error keeps the index and sets `stale`; a user change resets; the 30 s check only while open. | 1 |
| `lib/search/recent.test.ts` | `recentFromLocation` for each route, `/sites/new` ignored; a key per user; the cap of 8; de-duplication; the container fallback by `host+name`; unresolved entries hidden and pruned; storage that throws; malformed JSON. | — |
| `components/GlobalSearch.test.tsx` | Every flow in §7 with user-event; ARIA (`aria-activedescendant` names an existing option, `aria-selected` only on it, labelled groups, no listbox when empty); the live region in en and cs (`changeLanguage("cs")`, then reset); loading, error with Try again, and stale; axe for results, recent, no match and error; no trigger without the provider; **timing**: keystroke to options in the DOM, median under 200 ms with the 1,270-item fixture. | 1, 2 |
| `components/Layout.test.tsx` | The trigger renders under the Layout; no `/api/pc/search` request at mount; the existing exact read assertions untouched; `/` requests the index once; a visit to `/servers/h1` writes the recent key; every sidebar link is in `searchPages(role)`. | 2 |
| `pages/OverviewLoad.test.tsx` | No `/api/pc/search` in `sent`; counts unchanged. | budget |
| `pages/EdgeProxy.test.tsx` | `?domain=` focuses `#route-<id>` and drops the parameter. | 2 |
| `i18n/i18n.test.ts` | Passes as it is. | — |

### Go

**`internal/panel/search_test.go`**
- **Status:** 401 anonymous; 200 for viewer, operator, admin and superuser.
- **Shape:** exact `cols`; every allowlisted column exists in the collection and is neither `Hidden` nor in `schema.Encrypted`; no JSON column except `names`.
- **Secrets:** a marker seeded in every never-sent field of §3, and the `pocketcloud.auth` label, never appears in the body.
- **Rules:**
  - containers set to `RuleAdmin` with `app.Save`: absent for a viewer, present for an admin;
  - a row rule such as `name != 'hidden-app'` hides that row;
  - `ListRule=nil` gives an empty table except for a superuser;
  - a rule that causes a join still returns qualified columns without duplicates.
- **Version:** stable for the same data; changes on create, update or delete; `have` returns `unchanged`.
- **Headers and limits:** gzip with `Accept-Encoding`; `Cache-Control: no-store`; `Server-Timing`; names capped at 20; `truncated` with a lowered cap.

**`internal/panel/search_load_test.go`** (template: overview_load_test.go:704-808)
- Always runs. Seeds `seedOverviewLoad(t, app, overviewRaceScale, now)` (:285, scale :196), which gives 20 hosts, 1,000 containers, 100 stacks, 40 sites, 60 domains and 50 certificates with their heavy columns (:335, :352, :453-455).
- Waits for the panel to settle (:744-754) and runs as a viewer (`testutil.NewUser`, testutil.go:138; `Handler`/`Do`, :207-265).
- Asserts the §6 bodies and bytes always, and the timings only when `!raceEnabled`. Logs a table.
- A second test adds 9,000 containers and asserts a median under 150 ms when `!raceEnabled`.

### e2e (fakedocker; two top-level tests, so the shards spread them by name, ci.yml:97-100)

These are tests; §11 is the verification.
- **`TestSearchIndexFollowsTheInventory`:**
  - `AddContainer("billing-api","ghcr.io/acme/billing:2",…)` appears with its host and docker id;
  - after `RemoveContainer` (fakedocker.go:271) the version changes, and an old `have` gets the full body without the container;
  - a `pocketcloud.auth` label value never appears.
- **`TestSearchIndexKeepsSecretsOut`:** a stack env marker, a site git token and domain basic auth, created through the routes, are absent from the body.

## 11 Real-Docker check (amd64 VM, headless only)

1. **Setup.** Build the panel and agent from the branch, enrol one real agent on the VM, and create a viewer and an admin.
2. **Items.**
   - Create 1,100 containers: `for i in $(seq -w 1 1100); do docker create --name pcs-$i --label pcs.load=1 busybox:1.37 sleep 1d; done`. Created containers need no shim, and the agent lists them because it calls `all=1` (dockerapi/client.go:231-235). Start 40 of them.
   - Through the panel: 3 to 20 compose stacks, 5 to 10 static sites, and internal-TLS domains with certificates.
   - Confirm `containers` holds at least 1,100 records, and every kind is non-empty.
3. **Route.** `curl` it 50 times as the viewer (full and `have`). Record the p50 and p95 of the total time and of `Server-Timing`, the raw and gzipped bytes, and the `Content-Encoding: gzip` and `Cache-Control: no-store` headers.
4. **Headless Chromium** (a Playwright scratch script, not committed; its source goes in the PR). Run as viewer and admin, in cs and en, under the LAN emulation (2 ms, 100 Mbit), then again with `Emulation.setCPUThrottlingRate {rate:4}`:
   - **Cold open:** after `data-overview-state=filled`, press `/` and read `pc:search:ready`. 10 runs; report p50 and p95.
   - **Typing:** 20 queries typed at 100-120 ms per character ("pcs-0999", "nginx", "busybox", "web", "zzzz", "domeny", "10.", a docker id prefix, a certificate name, …). The p95 of `pc:search:results` must be under 200 ms.
   - **Keyboard journeys:** §7 flows 1, 2, 3 and 11. Check the URL and `document.activeElement` (`main`, or the `?domain=` row).
   - **`/` stays text** in the stack editor (CodeMirror), the admin terminal (xterm) and the Audit filter.
   - **axe** injected into the open dialog.
   - **Budget:** resource entries show no `/api/pc/search` during the Overview's cold load.
5. **Freshness and recents.**
   - `docker rm -f pcs-0500`: it is gone within 1 s of reopening, and from Recent.
   - `docker rename pcs-0501 renamed-x`: it is found by its new name.
   - A new `docker run` appears on the next open.
6. **Secrets.** Seed an env marker, a git token, a `pocketcloud.auth` label and domain basic auth, then `curl` the route as a viewer and grep: none is found.
7. **Evidence.** Keep the tables, the axe output, and screenshots of the header field (cs and en), the groups, Recent, no results and a 390 px viewport. Clean up with `docker rm -f $(docker ps -aq -f label=pcs.load=1)`.

## 12 Build plan (every commit says "Part of #35"; branch from #34 after it merges)

**CONTRACT** (one agent, merged first)
- `internal/panel/search.go`:
  - the wire types (`searchTable{Cols,Rows,Truncated}`, the response);
  - `searchKinds` (collection plus allowlist);
  - `bindSearchRoutes` with Gzip, and a handler that returns empty rows.
- `panel.go`: one line after :316.
- `web/src/lib/search/types.ts`.
- Typed stubs:
  - `lib/search/{fold,match,store,recent,pages}.ts`;
  - `lib/shortcuts.ts`;
  - `api.searchIndex(have?)` in `lib/api.ts`.
- `en.json` and `cs.json`: all of §8.
- `docs/architecture.md`: §9 in full, with placeholders for the numbers.

**Parallel parts (disjoint files)**
- **A. Route (Go):** `internal/panel/search.go` (the body), `search_test.go`, `search_load_test.go`, `internal/e2e/search_test.go`.
- **B. Engine (TypeScript, no React):** `lib/search/{fold,match,store,recent,pages}.ts`, `lib/shortcuts.ts`, and their tests.
- **C. UI:**
  - `components/GlobalSearch.tsx` and its test;
  - `components/Layout.tsx` (provider, `main#main`, the `PageHead` slot, visit recording) and `Layout.test.tsx`;
  - `pages/EdgeProxy.tsx` and its test;
  - `pages/OverviewLoad.test.tsx`;
  - `styles/app.css`.

**Integration**
1. Merge A, B and C.
2. Run `go build ./...`, `go test -race` without e2e, the 3 e2e shards, golangci-lint, and web lint, `format:check`, test, build and audit.
3. Run the VM check (§11).
4. Put the real numbers into architecture.md in the same PR.

## 13 Owner questions (the build takes the default in bold)

1. Trigger: **a field-styled button that opens a modal dialog**, or an inline dropdown under a real input?
2. **Mod+K as well as `/`**, never in the terminal or the code editor, and on Mac text fields only ⌘K.
3. Data: **a gzipped index route with client matching**, or a route that matches each query on the server (fresher, but costs an RTT per keystroke)?
4. Preload: **on intent only** (hover, focus, shortcut), or at idle after load?
5. Recent items: **detail pages visited anywhere plus items opened from search, 8 per user, kept across sign-out**, with Clear recent.
6. Freshness: **revalidate on every open and every 30 s while open, with no realtime.**
7. **A Pages group** (filtered by role) in results.
8. Domains open **their edge's proxy row (`?domain=`)**, with the site and stack in the sub-line.
9. Searchable: **IPs, image, project, service, docker id and fingerprint prefixes; server and stack names only as context; never labels, env or compose.**
10. **5 per group with "Show all" (up to 50); groups ordered by best match, ties in a fixed order; no fuzzy matching.**
11. More kinds (databases, backup jobs, DNS records, alerts): **not in #35.**
12. **Escape closes in one press.**
13. A "Skip to content" link: **not in #35.**
14. Phones: **no extra sidebar button.**
15. Ctrl/⌘+Enter **opens in a new tab.**
