// mcp-broker dashboard. Plain DOM, no framework: everything an agent can influence (approval
// summaries, tool names, stderr) is inserted as text, never as HTML.
"use strict";

const $ = (sel, root = document) => root.querySelector(sel);

function h(tag, props, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (k === "value" || (k in el && typeof v !== "string")) el[k] = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c === undefined || c === null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

// fill replaces el's children, flattening arrays and skipping empty values like h does.
function fill(el, ...children) {
  el.replaceChildren(...h("div", {}, ...children).childNodes);
}

async function api(method, path, body) {
  const opts = { method, headers: { "X-Mcpb": "1" } };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  const resp = await fetch("/ui/api/" + path, opts);
  if (resp.status === 401) {
    location.href = "/ui/login";
    throw new Error("signed out");
  }
  const data = await resp.json().catch(() => ({}));
  if (!resp.ok) throw new Error(data.error || resp.statusText);
  return data;
}

let toastTimer;
function toast(msg, bad) {
  const t = $("#toast");
  t.textContent = msg;
  t.className = bad ? "bad" : "";
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (t.hidden = true), bad ? 8000 : 3500);
}

// run wraps a button action: disables it while running and reports errors.
async function run(btn, fn) {
  if (btn) btn.disabled = true;
  try {
    return await fn();
  } catch (e) {
    toast(e.message, true);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function reloadSummary(res) {
  const parts = ["Saved and applied."];
  if (res.unloaded && res.unloaded.length) parts.push("Restarted on next use: " + res.unloaded.join(", ") + ".");
  if (res.restart && res.restart.length) parts.push("Needs a broker restart: " + res.restart.join(", ") + ".");
  const errs = (res.issues || []).filter((i) => i.startsWith("error"));
  if (errs.length) parts.push(errs.join("\n"));
  return parts.join("\n");
}

const ago = (t) => {
  const s = Math.round((Date.now() - new Date(t)) / 1000);
  if (s < 60) return s + "s ago";
  if (s < 3600) return Math.round(s / 60) + "m ago";
  if (s < 86400) return Math.round(s / 3600) + "h ago";
  return new Date(t).toLocaleDateString();
};
const lines = (s) => s.split("\n").map((x) => x.trim()).filter(Boolean);
const kv = (s) => {
  const out = {};
  for (const l of lines(s)) {
    const i = l.indexOf("=");
    if (i > 0) out[l.slice(0, i).trim()] = l.slice(i + 1).trim();
  }
  return Object.keys(out).length ? out : undefined;
};
const kvText = (m) => Object.entries(m || {}).map(([k, v]) => k + "=" + v).join("\n");
const field = (label, input, hint) => h("div", {}, h("label", {}, label), input, hint && h("div", { class: "hint" }, hint));

function dialog(title, body, actions) {
  const d = h("dialog", {}, h("h2", {}, title), body, h("div", { class: "row", style: "justify-content:flex-end;margin-top:14px" }, actions(() => d.close())));
  d.addEventListener("close", () => d.remove());
  document.body.append(d);
  d.showModal();
  return d;
}

// ---- folding and groups ----

// What is folded is a per-browser convenience, so it lives in localStorage, not the config.
const foldKey = "mcpb.folded";
let folded = {};
try { folded = JSON.parse(localStorage.getItem(foldKey) || "{}") || {}; } catch { folded = {}; }
const isFolded = (key, dflt) => (key in folded ? folded[key] : dflt);
function setFolded(key, v) {
  folded[key] = v;
  try { localStorage.setItem(foldKey, JSON.stringify(folded)); } catch { /* private window */ }
}

// fold builds a block whose head toggles its body. Clicks on buttons in the head act on
// the button, not the fold.
function fold(key, dflt, cls, head, body) {
  const arrow = h("span", { class: "chev", "aria-hidden": "true" });
  const bodyEl = h("div", { class: "fold-body" }, body);
  const headEl = h("div", { class: "fold-head", role: "button", tabindex: "0" }, arrow, head);
  const el = h("div", { class: cls + " fold" }, headEl, bodyEl);
  const set = (v) => {
    el.classList.toggle("folded", v);
    headEl.setAttribute("aria-expanded", String(!v));
    bodyEl.hidden = v;
  };
  const toggle = (ev) => {
    if (ev.target.closest("button, a, input, select")) return;
    const v = !el.classList.contains("folded");
    setFolded(key, v);
    set(v);
  };
  headEl.addEventListener("click", toggle);
  headEl.addEventListener("keydown", (ev) => {
    if (ev.target.closest("button, a, input, select")) return;
    if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); toggle(ev); }
  });
  set(isFolded(key, dflt));
  return el;
}

// foldAll folds or unfolds matching blocks under root.
function foldAll(root, v, sel = ".fold") {
  for (const el of root.querySelectorAll(sel)) {
    const head = el.querySelector(":scope > .fold-head");
    if (el.classList.contains("folded") !== v) head.click();
  }
}

// grouped lays items out under collapsible group headings, named groups first, then the
// ungrouped ones. section is "connectors" or "profiles"; card(item) renders one item.
// descs (connectors only) maps group names to {description}, which agents are shown.
function grouped(section, items, nameOf, card, admin, headExtra, descs) {
  const groups = new Map();
  for (const it of items) {
    const g = it.group || "";
    if (!groups.has(g)) groups.set(g, []);
    groups.get(g).push(it);
  }
  const names = [...groups.keys()].filter(Boolean).sort((a, b) => a.localeCompare(b));
  if (groups.has("")) names.push("");
  if (names.length === 1 && names[0] === "") return groups.get("").map(card);
  return names.map((g) => {
    const members = groups.get(g);
    const desc = descs && g ? (descs[g] || {}).description || "" : "";
    const head = h("div", { class: "row grow" },
      h("span", { class: "group-name" }, g || "Ungrouped"),
      h("span", { class: "muted" }, String(members.length)),
      desc && h("span", { class: "muted head-desc" }, desc),
      headExtra && headExtra(members),
      h("span", { class: "grow" }),
      admin && section === "connectors" && g && h("button", { class: "link", title: "Assign a shared policy template to every plugin in this group", onclick: () => templateDialog(g, members, items) }, "Template…"),
      admin && descs && g && h("button", { class: "link", title: "What list_connectors tells agents about this group", onclick: () => describeGroup(g, desc) }, desc ? "Edit description" : "Describe"),
      admin && g && h("button", { class: "link", onclick: () => groupDialog(section, items, nameOf, { rename: g }) }, "Rename"),
      admin && g && h("button", { class: "link", onclick: (ev) => setGroup(ev.target, section, members.map(nameOf), "", g) }, "Ungroup"));
    return fold(section + ":group:" + g, false, "group", head, [desc && h("div", { class: "hint group-desc" }, "Agents read: ", desc), ...members.map(card)]);
  });
}

// templateDialog assigns (or clears) a policy template on every plugin in a group.
function templateDialog(groupName, members, allItems) {
  const id = "tmpls-" + Math.random().toString(36).slice(2);
  const existing = [...new Set((allItems || []).map((i) => (i.def && i.def.template) || i.template || "").filter(Boolean))].sort();
  const dl = h("datalist", { id }, existing.map((t) => h("option", { value: t })));
  const current = [...new Set(members.map((m) => (m.def && m.def.template) || m.template || "").filter(Boolean))];
  const input = h("input", { value: current.length === 1 ? current[0] : "", list: id, placeholder: groupName.toLowerCase().replace(/[^a-z0-9_.-]+/g, "-") });
  dialog("Template for group " + groupName,
    h("div", {}, dl,
      field("Template name", input, "Plugins with the same template share tool policy rules under a template hierarchy in Policies (individual plugins can still override). Leave empty to clear.")),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        toast(reloadSummary(await api("POST", "templates", { names: members.map((m) => m.name), template: input.value.trim() })));
        close();
        route();
      }) }, "Save and apply")]);
  input.focus();
}

async function setGroup(btn, section, names, group, from) {
  await run(btn, async () => {
    toast(reloadSummary(await api("POST", "groups", { section, names, group, from })));
    route();
  });
}

// describeGroup edits what agents are told about a connector group.
function describeGroup(group, current) {
  const input = h("textarea", { value: current, placeholder: "One connector per AWS account; pick by account number or profile name." });
  dialog("Describe group " + group,
    h("div", {}, field("Description", input, "Shown to agents above this group's connectors in list_connectors. Say what the connectors have in common and how to tell them apart. Empty removes it.")),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        toast(reloadSummary(await api("PUT", "groups/" + encodeURIComponent(group), { description: input.value.trim() })));
        close();
        route();
      }) }, "Save and apply"),
    ]);
  input.focus();
}

// groupList is a datalist of the groups in use, for group inputs.
function groupList(items) {
  const id = "groups-" + Math.random().toString(36).slice(2);
  const gs = [...new Set(items.map((i) => i.group).filter(Boolean))].sort();
  return { id, el: h("datalist", { id }, gs.map((g) => h("option", { value: g }))) };
}

// groupDialog creates a group (opts empty), renames one (opts.rename) or moves one item
// (opts.move). Creating picks members with checkboxes.
function groupDialog(section, items, nameOf, opts = {}) {
  const dl = groupList(items);
  const current = opts.rename ?? (opts.move ? items.find((i) => nameOf(i) === opts.move).group || "" : "");
  const input = h("input", { value: current, list: dl.id, placeholder: "ArtCraft MCPs" });
  const picks = opts.rename !== undefined || opts.move ? [] : items.map((i) =>
    h("label", {}, h("input", { type: "checkbox", value: nameOf(i) }), nameOf(i), i.group && h("span", { class: "muted" }, " (" + i.group + ")")));
  const title = opts.rename !== undefined ? "Rename group " + opts.rename : opts.move ? "Group for " + opts.move : "New group";
  dialog(title,
    h("div", {}, dl.el,
      field("Group name", input, opts.move ? "Pick an existing group or type a new one. Empty takes it out of any group." : "Written as group: on each member in broker.yaml."),
      picks.length > 0 && [h("label", {}, "Members"), h("div", { class: "checks col" }, picks)]),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        const g = input.value.trim();
        let names;
        if (opts.rename !== undefined) names = items.filter((i) => i.group === opts.rename).map(nameOf);
        else if (opts.move) names = [opts.move];
        else names = picks.map((l) => l.querySelector("input")).filter((c) => c.checked).map((c) => c.value);
        if (!opts.move && !g) throw new Error("Give the group a name.");
        if (!names.length) throw new Error("Pick at least one member.");
        toast(reloadSummary(await api("POST", "groups", { section, names, group: g, from: opts.rename })));
        close();
        route();
      }) }, "Save and apply"),
    ]);
  input.focus();
}

// connectorTree is connectors as a tick-box tree under their groups: each group folds and
// has a tick box for its members (partly ticked when some are), and a filter narrows the
// tree by name, group, alias, tag or description. All / None and a group's tick box act on
// what the filter shows. items are {name, group, desc, aliases, tags}; opts.checked lists
// the ticked names, opts.onchange runs after any change, opts.rowExtra(item) adds to a row,
// and opts.key keeps each group's fold state apart from other trees.
function connectorTree(items, opts = {}) {
  const ticked = new Set(opts.checked || []);
  const boxes = items.map((c) => h("input", { type: "checkbox", value: c.name, checked: ticked.has(c.name) }));
  const itemOf = new Map(boxes.map((b, i) => [b, items[i]]));
  const rows = new Map(); // tick box -> its row
  const shown = (b) => !rows.get(b) || !rows.get(b).hidden;
  const groupsUI = [];
  const count = h("span", { class: "muted" });
  const sync = () => {
    for (const g of groupsUI) {
      const n = g.members.filter((b) => b.checked).length;
      g.box.checked = n === g.members.length;
      g.box.indeterminate = n > 0 && n < g.members.length;
      g.count.textContent = n + "/" + g.members.length;
    }
    count.textContent = boxes.filter((b) => b.checked).length + " of " + boxes.length + " selected";
    if (opts.onchange) opts.onchange();
  };
  const all = (on) => { boxes.forEach((b) => { if (shown(b)) b.checked = on; }); sync(); };
  const tree = h("div", { class: "skill-tree" });
  const grouped = new Map();
  for (const b of boxes) {
    const g = itemOf.get(b).group || "";
    if (!grouped.has(g)) grouped.set(g, []);
    grouped.get(g).push(b);
  }
  const groupNames = [...grouped.keys()].filter(Boolean).sort((a, b) => a.localeCompare(b));
  if (grouped.has("")) groupNames.push("");
  for (const g of groupNames) {
    const members = grouped.get(g);
    const ui = { members, count: h("span", { class: "muted" }) };
    ui.box = h("input", { type: "checkbox", title: "Tick or untick every connector in " + (g || "Ungrouped"),
      onchange: (ev) => { members.forEach((b) => { if (shown(b)) b.checked = ev.target.checked; }); sync(); } });
    const memberRows = members.map((b) => {
      const c = itemOf.get(b);
      const row = h("label", { class: "skill-row" }, b, h("span", { class: "skill-name" }, c.name),
        (c.tags || []).map((t) => h("span", { class: "pill small", title: "Tag (roles can select tag:" + t + ")" }, t)),
        opts.rowExtra && opts.rowExtra(c),
        h("span", { class: "muted skill-desc", title: c.desc || "" }, c.desc || ""));
      rows.set(b, row);
      return row;
    });
    const head = h("div", { class: "row grow" }, ui.box, h("span", { class: "group-name" }, g || "Ungrouped"), ui.count);
    ui.el = fold((opts.key || "tree") + ":group:" + g, false, "group", head, memberRows);
    groupsUI.push(ui);
    tree.append(ui.el);
  }
  if (!boxes.length) tree.append(h("div", { class: "muted", style: "padding:8px 0" }, "No connectors yet."));
  boxes.forEach((b) => b.addEventListener("change", sync));
  const filter = h("input", { type: "search", placeholder: "Filter by name, group, tag, alias or description" });
  filter.addEventListener("input", () => {
    const q = filter.value.trim().toLowerCase();
    for (const g of groupsUI) {
      let hits = 0;
      for (const b of g.members) {
        const c = itemOf.get(b);
        const hay = [c.name, c.group, c.desc, ...(c.aliases || []), ...(c.tags || [])].join(" ").toLowerCase();
        const hit = !q || hay.includes(q);
        rows.get(b).hidden = !hit;
        if (hit) hits++;
      }
      g.el.hidden = hits === 0;
      if (q && hits) {
        // Show the matches without changing the group's remembered fold state.
        g.el.classList.remove("folded");
        g.el.querySelector(":scope > .fold-body").hidden = false;
      }
    }
  });
  const toolbar = (title) => h("div", { class: "row", style: "margin-top:10px" }, h("b", {}, title), count, h("span", { class: "grow" }),
    h("button", { class: "link", onclick: () => all(true) }, "All"), h("button", { class: "link", onclick: () => all(false) }, "None"),
    h("button", { class: "link", onclick: () => foldAll(tree, false) }, "Expand"), h("button", { class: "link", onclick: () => foldAll(tree, true) }, "Collapse"));
  sync();
  return {
    el: tree, filter, boxes, toolbar, rows,
    selected: () => boxes.filter((b) => b.checked).map((b) => b.value),
    set: (names) => { const s = new Set(names); boxes.forEach((b) => (b.checked = s.has(b.value))); sync(); },
  };
}

// seesTree shows plugins (read-only) under their groups: one foldable line per group with
// its plugins as clickable pills that jump straight to each plugin on the Plugins tab.
// groupOf maps connector → group.
function seesTree(key, names, groupOf) {
  const byGroup = new Map();
  for (const n of names) {
    const g = groupOf[n] || "";
    if (!byGroup.has(g)) byGroup.set(g, []);
    byGroup.get(g).push(n);
  }
  const gs = [...byGroup.keys()].filter(Boolean).sort((a, b) => a.localeCompare(b));
  if (byGroup.has("")) gs.push("");
  return h("div", { class: "sees-tree" }, gs.map((g) => fold(key + ":" + g, false, "sees-group",
    h("div", { class: "row" }, h("span", { class: "sees-name" }, g || "Ungrouped"), h("span", { class: "muted small" }, String(byGroup.get(g).length))),
    h("div", { class: "sees-pills" }, byGroup.get(g).map((c) => h("a", {
      class: "pill pill-link",
      href: "#connectors",
      title: "Open " + c + " in Plugins",
      onclick: () => openPlugin(c, groupOf[c] || ""),
    }, c))))));
}

// Jump helpers: unfold the target card (and group) and scroll/highlight it after navigation.
let pendingFocus = null;
let pendingPolicyRole = "";
function openRole(name) {
  setFolded("roles:" + name, false);
  pendingFocus = { page: "roles", key: "roles:" + name };
}
function openPlugin(name, group) {
  if (group !== undefined) setFolded("connectors:group:" + group, false);
  setFolded("connectors:" + name, false);
  pendingFocus = { page: "connectors", key: "connectors:" + name };
}
function openProfile(name, group, connector) {
  if (connector) setFolded("profiles:plugin:" + connector, false);
  if (group !== undefined) setFolded("profiles:group:" + group, false);
  setFolded("profiles:" + name, false);
  pendingFocus = { page: "profiles", key: "profiles:" + name };
}
function openPolicyRole(roleName) {
  pendingPolicyRole = roleName || "";
  setFolded("policies:calls", false);
}
function focusPending(page, root) {
  if (!pendingFocus || pendingFocus.page !== page) return;
  const targetKey = pendingFocus.key;
  pendingFocus = null;
  const el = [...root.querySelectorAll("[data-focus-key]")].find((n) => n.dataset.focusKey === targetKey);
  if (!el) return;
  el.scrollIntoView({ behavior: "smooth", block: "center" });
  el.classList.add("focus-flash");
  setTimeout(() => el.classList.remove("focus-flash"), 1600);
}

// ---- state and routing ----

let me = { admin: false };
const publicPages = ["approvals", "profiles"];
let pageTimer; // a page's refresh loop, cleared on navigation
const pages = {};

async function refreshStatus() {
  try {
    me = await api("GET", "status");
  } catch {
    return;
  }
  $("#version").textContent = me.version;
  const up = $("#update-btn");
  up.hidden = !(me.admin && me.update);
  if (me.update) up.textContent = "Update to " + me.update.version;
  const al = $("#audit-alert");
  const au = me.audit || { ok: true };
  al.hidden = au.ok;
  if (!au.ok) {
    al.textContent = au.refuse ? "Audit log failing: tool calls refused" : "Audit log failing: calls unaudited";
    al.title = au.error + "\n" + au.path + "\nsince " + new Date(au.since).toLocaleString();
  }
  const b = $("#pending-badge");
  b.hidden = !me.pending_approvals;
  b.textContent = me.pending_approvals;
  // The tab title shows waiting approvals too, so they're seen from other tabs.
  document.title = me.pending_approvals ? "(" + me.pending_approvals + ") Approval needed · mcp-broker" : "mcp-broker";
  for (const a of document.querySelectorAll("nav a[data-admin]")) a.hidden = !me.admin;
}

// updateDialog offers the newer release the tray found. Installing restarts the tray, so
// the page waits for a broker reporting the new version, then reloads.
function updateDialog() {
  const u = me.update;
  if (!u) return;
  const running = (me.profiles || []).filter((p) => ["starting", "ready", "unhealthy"].includes(p.state)).map((p) => p.profile);
  dialog("Update mcp-broker?", h("div", {},
    h("p", {}, "From ", h("b", {}, me.version), " to ", h("b", {}, u.version), ". ",
      h("a", { href: u.url, target: "_blank", rel: "noopener" }, "Release notes")),
    h("p", { class: "muted" }, "The tray downloads the release, checks it against its checksums, replaces mcp-broker.exe and mcp-broker-tray.exe, and restarts. ",
      "Agents reconnect by themselves; calls in flight and pending approvals are lost."),
    running.length > 0 && h("p", { class: "warn" }, "Running profiles stop: " + running.join(", ") + ".")),
  (close) => [
    h("button", { onclick: close }, "Cancel"),
    h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
      await api("POST", "update");
      close();
      toast("Updating to " + u.version + "… the page reloads when the broker is back.");
      waitForVersion(u.version);
    }) }, "Update and restart")]);
}

async function waitForVersion(v) {
  for (let i = 0; i < 90; i++) {
    await new Promise((r) => setTimeout(r, 2000));
    try {
      const r = await fetch("/ui/api/status", { headers: { "X-Mcpb": "1" } });
      if (r.status === 401) { location.href = "/ui/login"; return; }
      if (r.ok && (await r.json()).version === v) { location.reload(); return; }
    } catch { /* restarting */ }
  }
  toast("The broker hasn't come back as " + v + ". Check the tray.", true);
}

function route() {
  let page = location.hash.slice(1) || (me.admin ? "agents" : "approvals");
  if (page === "plugins") page = "connectors";
  if (page === "runners") page = "profiles";
  if (page === "policies") page = "tools";
  if (!pages[page] || (!publicPages.includes(page) && !me.admin)) page = "approvals";
  for (const a of document.querySelectorAll("nav a")) a.classList.toggle("active", a.dataset.page === page);
  const main = $("#page");
  fill(main, h("p", { class: "muted" }, "Loading…"));
  current = page;
  clearInterval(pageTimer);
  pages[page](main)
    .then(() => focusPending(page, main))
    .catch((e) => fill(main, h("p", { class: "error" }, e.message)));
}
let current = "";

// ---- approvals ----

pages.approvals = async (main) => {
  const [pending, all] = await Promise.all([api("GET", "approvals"), api("GET", "approvals?all=1")]);
  const decided = all.approvals.filter((e) => e.status !== "pending").sort((a, b) => new Date(b.created) - new Date(a.created));
  const cards = pending.approvals.map((e) =>
    h("div", { class: "card" },
      h("h3", {}, e.summary),
      h("div", { class: "muted" },
        "Agent ", h("b", {}, e.agent),
        e.connector && [" · ", e.connector, "/", e.tool],
        e.class && [" · class ", h("span", { class: "pill approve" }, e.class)]),
      e.reason && h("div", { class: "hint" }, e.reason),
      e.args && expandable(e.id + ":args", "Arguments (" + fmtBytes(new TextEncoder().encode(e.args).length) + ")", e.args),
      e.detail && expandable(e.id + ":plan", "Plan", e.detail),
      h("div", { class: "row", style: "margin-top:10px" },
        h("button", { class: "approve", onclick: (ev) => decide(ev.target, e.id, true) }, "Approve"),
        me.admin && e.kind === "tool.call" && h("button", {
          title: "Approve this call, and let " + e.agent + "'s role call " + e.tool + " without asking from now on",
          onclick: (ev) => decideAlways(ev.target, e),
        }, "Approve + always allow"),
        h("button", { class: "deny", onclick: (ev) => decide(ev.target, e.id, false) }, "Deny"),
        h("span", { class: "muted grow countdown", "data-created": e.created, "data-expires": e.expires }, "expires " + new Date(e.expires).toLocaleTimeString())),
      h("div", { class: "expiry-bar" }, h("div", { class: "expiry-fill", "data-created": e.created, "data-expires": e.expires }))));
  const tickCountdowns = () => {
    for (const el of main.querySelectorAll("[data-expires]")) {
      const end = new Date(el.dataset.expires), start = new Date(el.dataset.created);
      const left = Math.max(0, Math.round((end - Date.now()) / 1000));
      const frac = Math.max(0, Math.min(1, (end - Date.now()) / (end - start)));
      if (el.classList.contains("expiry-fill")) {
        el.style.width = (frac * 100).toFixed(1) + "%";
        el.classList.toggle("low", frac < 0.25);
      } else {
        el.textContent = left ? "expires in " + fmtSecs(left) + " (" + end.toLocaleTimeString() + "), then it is denied" : "expired";
      }
    }
  };
  const timing = me.admin ? await approvalTiming() : null;
  fill(main,
    h("div", { class: "row spread" }, h("h2", {}, "Waiting for you"), browserAlertToggle()),
    cards.length ? cards : h("div", { class: "card empty" }, "Nothing waiting for approval."),
    timing,
    decided.length > 0 && [
      h("h2", { style: "margin-top:24px" }, "Recently decided"),
      h("div", { class: "card table-wrap" }, h("table", {},
        h("tr", {}, h("th", {}, "When"), h("th", {}, "Agent"), h("th", {}, "Request"), h("th", {}, "Outcome")),
        decided.map((e) => h("tr", {},
          h("td", {}, ago(e.created)), h("td", {}, e.agent), h("td", {}, e.summary),
          h("td", {}, h("span", { class: "pill " + (e.status === "approved" ? "allow" : "deny") }, e.status), e.channel && h("span", { class: "muted" }, " via " + e.channel))))))],
  );
  tickCountdowns();
  if (cards.length) pageTimer = setInterval(tickCountdowns, 1000);
};

// expandable is a collapsible block of text (textContent, never HTML) that stays open
// when the page redraws, so a new approval arriving doesn't close what someone is reading.
const openBlocks = new Set();
function expandable(key, label, text) {
  const d = h("details", { class: "args", open: openBlocks.has(key) },
    h("summary", {}, label), h("pre", { class: "args-text" }, text));
  d.addEventListener("toggle", () => { if (d.open) openBlocks.add(key); else openBlocks.delete(key); });
  return d;
}

function fmtBytes(n) {
  return n < 1024 ? n + " B" : (n / 1024).toFixed(n < 10240 ? 1 : 0) + " KB";
}

async function decide(btn, id, approve) {
  await run(btn, async () => {
    await api("POST", "approvals/" + id, { approve });
    toast(approve ? "Approved" : "Denied");
  });
  refreshStatus();
  if (current === "approvals") route();
}

// decideAlways approves the call and writes an allow rule for the tool to the agent's role.
async function decideAlways(btn, e) {
  const tree = await api("GET", "tree").catch(() => ({ agents: [] }));
  const ag = tree.agents.find((a) => a.name === e.agent);
  if (!(await confirmRisky(e.connector + "/" + e.tool, e.class, ag ? ag.role : "of " + e.agent, ag && ag.shares))) return;
  await run(btn, async () => {
    toast("Approved. " + reloadSummary(await api("POST", "approvals/" + e.id, { approve: true, always: true })));
  });
  refreshStatus();
  if (current === "approvals") route();
}

// fmtSecs writes seconds as 45s, 2m 5s or 1h 30m.
function fmtSecs(n) {
  n = Math.round(n);
  if (n < 60) return n + "s";
  if (n < 3600) return Math.floor(n / 60) + "m" + (n % 60 ? " " + (n % 60) + "s" : "");
  return Math.floor(n / 3600) + "h" + (Math.floor(n % 3600 / 60) ? " " + Math.floor(n % 3600 / 60) + "m" : "");
}

// Browser alerts: an optional system notification from this tab when an approval arrives,
// which stays up until dismissed. Whether it is on is a per-browser choice.
const alertKey = "mcpb.browserAlerts";
function browserAlertsOn() {
  try {
    return localStorage.getItem(alertKey) === "1" && "Notification" in window && Notification.permission === "granted";
  } catch { return false; }
}
function browserAlertToggle() {
  if (!("Notification" in window)) return null;
  const box = h("input", { type: "checkbox", checked: browserAlertsOn() });
  box.addEventListener("change", async () => {
    if (box.checked && (await Notification.requestPermission()) !== "granted") {
      box.checked = false;
      toast("This browser won't show notifications for this page. Over plain HTTP from another computer, browsers only allow them for localhost.", true);
    }
    try { localStorage.setItem(alertKey, box.checked ? "1" : "0"); } catch { /* private window */ }
  });
  return h("label", { class: "inline-check", title: "Show a system notification from this browser when an approval arrives, even with this tab in the background. It stays until you dismiss it." },
    box, "Alert me in this browser");
}
function browserAlert(e) {
  if (e.status !== "pending" || !(e.channels || []).includes("dashboard") || !browserAlertsOn()) return;
  try {
    const n = new Notification("Approval needed: " + e.agent, { body: e.summary, tag: e.id, requireInteraction: true });
    n.onclick = () => { window.focus(); location.hash = "approvals"; n.close(); };
  } catch { /* some browsers only allow notifications from a service worker */ }
}

// approvalTiming is the Approvals page card that sets how long approvals wait, how agents
// wait for them, and how often the tray reminds. It stays as it is while it has unsaved
// edits, so a new approval re-drawing the page doesn't throw them away.
let timingEl = null;
async function approvalTiming() {
  if (timingEl && timingEl.dataset.dirty === "1") return timingEl;
  const { settings, defaults } = await api("GET", "settings/approvals");
  const s = { ...settings };
  const spec = [
    { key: "timeout", label: "Time to answer", min: 10, max: 3600, step: 10, hardMax: 86400,
      hint: "How long an approval waits for you. When it runs out, the call is denied.", presets: [60, 120, 300, 900, 3600] },
    { key: "wait", label: "Each call waits", min: 1, max: 600, step: 1, hardMax: 600,
      hint: "How long one agent call holds on for your answer before it returns \"pending\". Keep it under the agent app's own tool-call timeout, or the app gives up first.", presets: [15, 25, 45, 90] },
    { key: "check_every", label: "Then agents check every", min: 1, max: 600, step: 1, hardMax: 86400,
      hint: "Agents are told to pause this long between checks instead of calling again straight away. Each check also waits up to \"each call waits\" for your answer.", presets: [5, 15, 30, 60] },
    { key: "remind", label: "Remind me every", min: 0, max: 900, step: 5, hardMax: 86400, off: true,
      hint: "Shows the tray notification again while an approval waits. Off shows it once.", presets: [0, 30, 60, 120] },
  ];
  const ctl = {};
  const err = h("div", { class: "error" });
  const save = h("button", { class: "primary", disabled: true }, "Save and apply");
  const summary = h("p", { class: "timeline-summary" });
  const tl = h("div", { class: "timeline" });
  const el = h("div", { class: "card" });
  timingEl = el;

  const problems = () => {
    if (s.timeout < 1) return "Time to answer must be at least a second.";
    if (s.wait < 1 || s.wait > 600) return "Each call waits between 1 second and 10 minutes.";
    if (s.check_every < 1 || s.check_every > s.timeout) return "Agents check at least once before the approval expires: keep \"check every\" under the time to answer.";
    if (s.remind && (s.remind < 10 || s.remind > s.timeout)) return "Reminders come at most every 10 seconds, and before the approval expires.";
    return "";
  };
  const update = (fromUser) => {
    for (const sp of spec) {
      const c = ctl[sp.key];
      c.range.value = Math.min(s[sp.key], sp.max);
      if (document.activeElement !== c.num) c.num.value = s[sp.key];
      c.text.textContent = sp.off && !s[sp.key] ? "off" : fmtSecs(s[sp.key]);
      for (const b of c.chips) b.classList.toggle("on", Number(b.dataset.v) === s[sp.key]);
    }
    const p = problems();
    err.textContent = p;
    const changed = spec.some((sp) => s[sp.key] !== settings[sp.key]);
    save.disabled = !!p || !changed;
    el.dataset.dirty = changed ? "1" : "0";
    if (fromUser !== false) drawTimeline();
  };

  const drawTimeline = () => {
    const T = Math.max(s.timeout, 1), W = Math.max(Math.min(s.wait, T), 1), R = Math.max(s.check_every, 1);
    const pct = (t) => (Math.min(t, T) / T * 100).toFixed(3) + "%";
    const agentLane = h("div", { class: "tl-lane" });
    let t = 0, calls = 0, drawn = 0;
    while (t < T) {
      calls++;
      if (drawn < 120) {
        agentLane.append(h("div", { class: "tl-block tl-wait" + (calls === 1 ? " first" : ""), style: "left:" + pct(t) + ";width:" + pct(Math.min(W, T - t)),
          title: (calls === 1 ? "The call itself" : "Check " + (calls - 1)) + ": waits up to " + fmtSecs(Math.min(W, T - t)) + " for your answer (from " + fmtSecs(t) + ")" }));
        drawn++;
      }
      t += W;
      if (t >= T) break;
      t += R;
    }
    const youLane = h("div", { class: "tl-lane" });
    const bells = [0];
    if (s.remind > 0) for (let k = s.remind; k < T - 2; k += s.remind) { bells.push(k); if (bells.length > 200) break; }
    for (const b of bells) youLane.append(h("div", { class: "tl-bell" + (b ? " again" : ""), style: "left:" + pct(b), title: (b ? "Reminder" : "First notification") + " at " + fmtSecs(b) }));
    youLane.append(h("div", { class: "tl-answer", style: "left:0;width:100%" }));
    fill(tl,
      h("div", { class: "tl-legend" },
        h("span", {}, h("i", { class: "sw first" }), "the call waits for you"), h("span", {}, h("i", { class: "sw again" }), "a check, waiting again"),
        h("span", {}, h("i", { class: "sw gap" }), "agent pauses"), h("span", {}, h("i", { class: "sw bell" }), "notification"),
        h("span", {}, h("i", { class: "sw answer" }), "you can answer")),
      h("div", { class: "tl-row" }, h("div", { class: "tl-label" }, "Agent"), agentLane),
      h("div", { class: "tl-row" }, h("div", { class: "tl-label" }, "You"), youLane),
      h("div", { class: "tl-row" }, h("div", { class: "tl-label" }), h("div", { class: "tl-axis" },
        h("span", { style: "left:0" }, "0"), h("span", { style: "left:50%" }, fmtSecs(T / 2)),
        h("span", { class: "tl-end", style: "left:100%" }, fmtSecs(T) + " · denied"))));
    const remindText = s.remind > 0 ? "the tray notifies you " + bells.length + " time" + (bells.length > 1 ? "s" : "") + " (first, then every " + fmtSecs(s.remind) + ")" : "the tray notifies you once";
    fill(summary,
      "An agent's call waits ", h("b", {}, fmtSecs(W)), " for you. If you haven't answered, it gets \"pending\" and checks back every ",
      h("b", {}, fmtSecs(R)), ", waiting up to ", fmtSecs(W), " each time: about ", h("b", {}, String(calls)), " call", calls > 1 ? "s" : "", " in all. Meanwhile ", remindText,
      ". Answer any time in the shaded span; after ", h("b", {}, fmtSecs(T)), " the approval is denied.");
  };

  const rows = spec.map((sp) => {
    const range = h("input", { type: "range", min: sp.min, max: sp.max, step: sp.step, "aria-label": sp.label });
    const num = h("input", { type: "number", min: sp.min, max: sp.hardMax, step: 1, class: "num", "aria-label": sp.label + " in seconds" });
    const text = h("span", { class: "tl-value" });
    const chips = sp.presets.map((v) => h("button", { type: "button", class: "chip", "data-v": v, onclick: () => { s[sp.key] = v; update(); } }, sp.off && !v ? "Off" : fmtSecs(v)));
    range.addEventListener("input", () => { s[sp.key] = Number(range.value); update(); });
    num.addEventListener("input", () => { if (num.value !== "") { s[sp.key] = Math.max(0, Math.round(Number(num.value))); update(); } });
    num.addEventListener("blur", () => update(false));
    ctl[sp.key] = { range, num, text, chips };
    return h("div", { class: "timing-row" },
      h("div", { class: "timing-head" }, h("b", {}, sp.label), text),
      h("div", { class: "timing-ctl" }, range, num, h("span", { class: "muted small" }, "s")),
      h("div", { class: "row chips" }, chips),
      h("div", { class: "hint" }, sp.hint));
  });

  save.addEventListener("click", (ev) => run(ev.target, async () => {
    toast(reloadSummary(await api("PUT", "settings/approvals", s)));
    el.dataset.dirty = "0";
    route();
  }));
  const reset = h("button", { onclick: () => { Object.assign(s, defaults); update(); } }, "Defaults");
  const undo = h("button", { onclick: () => { Object.assign(s, settings); update(); } }, "Undo changes");

  fill(el, fold("approvals:timing", false, "", h("h3", {}, "Timing and reminders"), [
    h("p", { class: "muted" }, "How long approvals wait for you, and how agents wait for your answer without failing or calling again and again. Changes apply at once."),
    tl, summary,
    h("div", { class: "timing-grid" }, rows),
    h("div", { class: "hint" }, "Agents that ask inside their own app (elicitation) keep one call open for the whole time to answer instead."),
    err,
    h("div", { class: "row", style: "margin-top:10px" }, save, undo, reset)]));
  update();
  return el;
}

// ---- profiles ----

const stateClass = { ready: "allow", starting: "approve", updating: "approve", stopping: "approve", unhealthy: "deny", exited: "deny" };

pages.profiles = async (main) => {
  const render = async () => {
    const data = await api("GET", "profiles");
    const conns = data.connectors || [];
    const card = (p) => {
      const el = fold("profiles:" + p.profile, false, "card",
        h("h3", {}, p.profile,
          h("span", { class: "pill " + (stateClass[p.state] || "") }, p.state),
          p.connector && h("a", {
            class: "pill pill-link",
            href: "#connectors",
            title: "Open linked plugin " + p.connector,
            onclick: () => openPlugin(p.connector),
          }, "plugin: " + p.connector),
          p.adopted && h("span", { class: "pill" }, "adopted")), [
        p.description && h("div", {}, p.description),
        h("div", { class: "muted" },
          p.pid ? "pid " + p.pid + " · " : "", p.uptime ? "up " + p.uptime + " · " : "",
          p.ports && p.ports.length ? "ports " + p.ports.join(", ") : "",
          p.exit_code !== undefined && p.exit_code !== null ? " · exit code " + p.exit_code : ""),
        p.health && h("div", { class: "hint" }, p.health),
        data.admin && h("div", { class: "hint" }, "Visible to roles: ",
          (p.roles || []).length
            ? p.roles.map((rn) => h("a", { class: "pill pill-link", href: "#roles", onclick: () => openRole(rn) }, rn))
            : "none"),
        p.error && h("div", { class: "bad" }, p.error),
        h("div", { class: "row", style: "margin-top:8px" },
          data.admin && ["starting", "ready", "unhealthy"].includes(p.state)
            ? h("button", { class: "danger", onclick: (ev) => profileAction(ev.target, p.profile, "stop") }, "Stop")
            : data.admin && h("button", { class: "primary", disabled: p.state === "updating" || p.state === "stopping", onclick: () => showPlan(p.profile, "start") }, "Start…"),
          data.admin && h("button", { disabled: p.state !== "stopped" && p.state !== "exited", onclick: () => showPlan(p.profile, "update") }, "Update…"),
          h("button", { onclick: () => showLogs(p.profile) }, "Logs"),
          data.admin && p.def && h("button", { onclick: () => editProfile(p.profile, p.def, data.profiles, { running: isLive(p.state), connectors: conns }) }, "Edit"),
          data.admin && p.def && h("button", { onclick: () => editProfile(null, p.def, data.profiles, { from: p.profile, connectors: conns }) }, "Duplicate"),
          data.admin && h("button", { onclick: () => groupDialog("profiles", data.profiles, (x) => x.profile, { move: p.profile }) }, "Group…"),
          data.admin && h("button", { class: "danger", disabled: isLive(p.state), title: isLive(p.state) ? "Stop it first" : undefined, onclick: (ev) => removeProfile(ev.target, p.profile) }, "Remove")),
        (p.issues || []).map((i) => h("div", { class: i.startsWith("error") ? "bad" : "warn" }, i))]);
      el.dataset.focusKey = "profiles:" + p.profile;
      return el;
    };
    const byPlugin = new Map();
    const standalone = [];
    for (const p of data.profiles) {
      if (p.connector) {
        if (!byPlugin.has(p.connector)) byPlugin.set(p.connector, []);
        byPlugin.get(p.connector).push(p);
      } else {
        standalone.push(p);
      }
    }
    const pluginGroups = [...byPlugin.keys()].sort((a, b) => a.localeCompare(b)).map((conn) => {
      const members = byPlugin.get(conn);
      const head = h("div", { class: "row grow" },
        h("span", { class: "group-name" }, conn),
        h("span", { class: "muted" }, String(members.length)),
        h("span", { class: "grow" }),
        data.admin && h("button", { class: "link", onclick: () => editProfile(null, { connector: conn }, data.profiles, { connectors: conns }) }, "+ Add runner"),
        data.admin && h("a", { class: "pill pill-link", href: "#connectors", onclick: () => openPlugin(conn) }, "Open plugin"));
      return fold("profiles:plugin:" + conn, false, "group", head, members.map(card));
    });
    const standaloneCards = standalone.length
      ? (pluginGroups.length && standalone.every((p) => !p.group)
        ? [fold("profiles:group:", false, "group",
            h("div", { class: "row grow" }, h("span", { class: "group-name" }, "Ungrouped"), h("span", { class: "muted" }, String(standalone.length))),
            standalone.map(card))]
        : grouped("profiles", standalone, (x) => x.profile, card, data.admin))
      : [];
    const cards = [...pluginGroups, ...standaloneCards];
    fill(main,
      h("div", { class: "row spread" }, h("h2", {}, "Runners"),
        h("div", { class: "row" },
          cards.length > 0 && h("button", { class: "link", onclick: () => foldAll(main, false) }, "Expand all"),
          cards.length > 0 && h("button", { class: "link", onclick: () => foldAll(main, true) }, "Collapse all"),
          data.admin && cards.length > 0 && h("button", { onclick: () => groupDialog("profiles", data.profiles, (x) => x.profile) }, "New group"),
          data.admin && h("button", { class: "primary", onclick: () => editProfile(null, {}, data.profiles, { connectors: conns }) }, "Add runner"))),
      h("p", { class: "muted" }, "Supervised local processes and scripts the broker starts, health-checks and always stops, child processes included. Link a runner to a plugin (like comfy) so visibility and policies stay tied together."),
      cards.length ? cards : h("div", { class: "card empty" }, "No runners configured yet."));
  };
  await render();
  pageTimer = setInterval(() => current === "profiles" && !document.querySelector("dialog") && render().catch(() => {}), 3000);
};

const isLive = (state) => ["starting", "ready", "unhealthy", "stopping", "updating"].includes(state);

// words splits a command line into arguments: spaces separate them, "double" or 'single'
// quotes keep spaces in one. Backslashes are literal, so Windows paths type as they are.
function words(s) {
  const out = [];
  let cur = null, q = null;
  for (const c of s) {
    if (q) {
      if (c === q) q = null;
      else cur += c;
    } else if (c === '"' || c === "'") {
      q = c;
      cur = cur || "";
    } else if (/\s/.test(c)) {
      if (cur !== null) out.push(cur), (cur = null);
    } else {
      cur = (cur || "") + c;
    }
  }
  if (q) throw new Error("Unclosed " + q + " in: " + s);
  if (cur !== null) out.push(cur);
  return out;
}
// unwords is the reverse: quotes only the arguments that need it.
const unwords = (args) => args.map((a) => (a === "" || /[\s"']/.test(a) ? (a.includes('"') ? "'" + a + "'" : '"' + a + '"') : a)).join(" ");

// editProfile edits a profile (name set), adds one (name null), or duplicates one
// (opts.from). Fields left empty are left out of broker.yaml, so the broker's defaults apply.
function editProfile(name, def, items, opts = {}) {
  const dl = groupList(items || []);
  const taken = new Set((items || []).map((i) => i.profile));
  const unique = (base) => {
    if (!taken.has(base)) return base;
    for (let i = 2; ; i++) if (!taken.has(base + "-" + i)) return base + "-" + i;
  };
  const hl = def.health || {}, st = def.stop || {};
  const check = (on) => h("input", { type: "checkbox", checked: !!on });
  const conns = [...(opts.connectors || [])];
  if (def.connector && !conns.includes(def.connector)) conns.unshift(def.connector);
  const f = {
    name: h("input", { value: name || (opts.from ? unique(opts.from + "-copy") : ""), disabled: !!name, placeholder: "comfyui" }),
    description: h("input", { value: def.description || "" }),
    group: h("input", { value: def.group || "", list: dl.id, placeholder: "none" }),
    connector: h("select", {},
      h("option", { value: "", selected: !def.connector || undefined }, "None (standalone runner)"),
      conns.map((c) => h("option", { value: c, selected: def.connector === c || undefined }, c))),
    command: h("input", { value: def.command || "", placeholder: "C:\\app\\venv\\Scripts\\python.exe" }),
    args: h("textarea", { value: (def.args || []).join("\n"), rows: 6 }),
    cwd: h("input", { value: def.cwd || "" }),
    env: h("textarea", { value: kvText(def.env), placeholder: "NAME=value" }),
    env_file: h("input", { value: def.env_file || "", placeholder: "G:\\Ai\\.env" }),
    path_prepend: h("textarea", { value: (def.path_prepend || []).join("\n"), rows: 2 }),
    ports: h("input", { value: (def.ports || []).join(", "), placeholder: "8188" }),
    requires_paths: h("textarea", { value: (def.requires_paths || []).join("\n"), rows: 2 }),
    network_exposed: check(def.network_exposed),
    console: check(def.console),
    detach: check(def.detach),
    http: h("input", { value: hl.http || "", placeholder: "http://127.0.0.1:8188/system_stats" }),
    interval: h("input", { value: hl.interval || "", placeholder: "3s" }),
    start_timeout: h("input", { value: hl.start_timeout || "", placeholder: "2m" }),
    log_ready_regex: h("input", { value: hl.log_ready_regex || "" }),
    graceful: h("select", {}, ["", "ctrl_break", "sigterm", "none"].map((g) =>
      h("option", { value: g, selected: (st.graceful || "") === g }, g || "default (CTRL_BREAK on Windows, SIGTERM elsewhere)"))),
    stop_timeout: h("input", { value: st.timeout || "", placeholder: "20s" }),
    update: h("textarea", { value: (def.update || []).map(unwords).join("\n"), rows: 8, style: "font-family:monospace" }),
  };
  const box = (el, label) => h("label", {}, el, label);
  dialog(name ? "Edit " + name : opts.from ? "Duplicate " + opts.from : "Add runner",
    h("div", {},
      opts.running && h("p", { class: "warn" }, name + " is running. It keeps its current settings until it is stopped and started again."),
      opts.from && h("p", { class: "hint" }, "A copy of ", h("b", {}, opts.from), ". Runners on the same port can't run at the same time."),
      h("div", { class: "grid2" }, field("Name", f.name), field("Group", f.group, "A heading on this page only.")),
      dl.el,
      field("Linked plugin", f.connector, "Optional: tie this runner to a plugin (e.g. comfy). Only roles that can see the plugin see this runner, and agents see the link."),
      field("Description", f.description, "Shown to agents in list_profiles."),
      field("Command", f.command),
      field("Arguments", f.args, "One per line. ${NAME} takes a value from the env file or the environment."),
      h("div", { class: "grid2" }, field("Working directory", f.cwd), field("Ports", f.ports, "Comma-separated. Start is refused while another process holds one.")),
      field("Env file", f.env_file, "KEY=value lines, read fresh on every start and update; values are redacted everywhere."),
      field("Environment", f.env, "NAME=value, one per line. Put secrets in the env file instead."),
      h("div", { class: "grid2" },
        field("Prepend to PATH", f.path_prepend, "Folders, one per line."),
        field("Requires paths", f.requires_paths, "Start is refused until these exist (drives not always mounted).")),
      h("div", { class: "checks", style: "margin-top:10px" },
        box(f.network_exposed, "Listens beyond this PC (start always asks)"), box(f.console, "Own console window"), box(f.detach, "Detach (not supported yet: runs stop with the broker)")),
      h("h3", {}, "Health"),
      field("HTTP check", f.http, "Ready once this URL answers 2xx."),
      h("div", { class: "grid2" }, field("Check every", f.interval), field("Give up starting after", f.start_timeout)),
      field("Ready when the log matches", f.log_ready_regex, "A regular expression; an alternative or addition to the HTTP check."),
      h("h3", {}, "Stop"),
      h("div", { class: "grid2" }, field("Graceful stop", f.graceful), field("Kill after", f.stop_timeout)),
      h("h3", {}, "Update"),
      field("Update steps", f.update, "One command per line, run in order by Update…; the first failure stops the rest. Quote arguments with spaces in \"double\" or 'single' quotes. ${NAME} works here too, e.g. git reset --hard ${COMFYUI_VERSION}.")),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        const n = f.name.value.trim();
        if (!n) throw new Error("Give the profile a name.");
        const ports = f.ports.value.split(",").map((p) => p.trim()).filter(Boolean).map((p) => {
          const v = Number(p);
          if (!Number.isInteger(v) || v < 1 || v > 65535) throw new Error("Not a port: " + p);
          return v;
        });
        const body = {
          description: f.description.value.trim() || undefined,
          group: f.group.value.trim() || undefined,
          connector: f.connector.value || undefined,
          cwd: f.cwd.value.trim() || undefined,
          command: f.command.value.trim(),
          args: lines(f.args.value),
          env_file: f.env_file.value.trim() || undefined,
          env: kv(f.env.value),
          path_prepend: lines(f.path_prepend.value),
          ports,
          requires_paths: lines(f.requires_paths.value),
          network_exposed: f.network_exposed.checked,
          console: f.console.checked,
          detach: f.detach.checked,
          health: { http: f.http.value.trim(), interval: f.interval.value.trim(), start_timeout: f.start_timeout.value.trim(), log_ready_regex: f.log_ready_regex.value.trim() },
          stop: { graceful: f.graceful.value, timeout: f.stop_timeout.value.trim() },
          update: lines(f.update.value).map(words),
        };
        toast(reloadSummary(await api("PUT", "profiles/" + encodeURIComponent(n) + (name ? "" : "?new=1"), body)));
        close();
        route();
      }) }, "Save and apply"),
    ]);
}

async function removeProfile(btn, name) {
  if (!confirm("Remove the profile " + name + " from broker.yaml? The previous file is kept as broker.yaml.bak.")) return;
  await run(btn, async () => {
    toast(reloadSummary(await api("DELETE", "profiles/" + encodeURIComponent(name))));
    route();
  });
}

async function profileAction(btn, name, action) {
  await run(btn, async () => {
    const st = await api("POST", "profiles/" + encodeURIComponent(name) + "/" + action);
    toast(name + ": " + st.state);
    route();
  });
}

async function showPlan(name, action) {
  const data = await api("GET", "profiles/" + encodeURIComponent(name) + "/plan?for=" + action);
  const blocked = (data.plan.blocking || []).length > 0;
  dialog((action === "start" ? "Start " : "Update ") + name,
    h("div", {}, h("pre", {}, data.text), data.plan.network_exposed && h("p", { class: "warn" }, "This listens beyond this PC.")),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", disabled: blocked, onclick: (ev) => run(ev.target, async () => {
        const st = await api("POST", "profiles/" + encodeURIComponent(name) + "/" + action);
        toast(name + ": " + st.state);
        close();
        route();
      }) }, action === "start" ? "Start" : "Run update"),
    ]);
}

function showLogs(name) {
  const pre = h("pre", { style: "max-height:60vh;overflow:auto" }, "Loading…");
  let timer;
  const load = async () => {
    const data = await api("GET", "profiles/" + encodeURIComponent(name) + "/logs?n=500");
    const atBottom = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 20;
    pre.textContent = data.lines.length ? data.lines.join("\n") : "(no output)";
    if (atBottom) pre.scrollTop = pre.scrollHeight;
  };
  const d = dialog("Logs: " + name, pre, (close) => [h("button", { class: "primary", onclick: close }, "Close")]);
  d.addEventListener("close", () => clearInterval(timer));
  load().then(() => (pre.scrollTop = pre.scrollHeight));
  timer = setInterval(() => load().catch(() => {}), 2000);
}

// ---- connectors ----

pages.connectors = async (main) => {
  const data = await api("GET", "connectors");
  const head = h("div", { class: "card" },
    h("div", { class: "row spread" },
      h("div", {}, h("div", {}, "MCP endpoint ", h("code", {}, me.url)), h("div", { class: "muted" }, "Config ", h("code", {}, me.config), " · up since ", new Date(me.started).toLocaleString())),
      h("div", { class: "row" },
        h("button", { onclick: (ev) => run(ev.target, async () => { toast(reloadSummary(await api("POST", "reload"))); route(); }) }, "Reload config"),
        h("button", { onclick: () => importDialog() }, "Import…"),
        h("button", { onclick: () => awsProfiles() }, "AWS profiles…"),
        h("button", { class: "primary", onclick: () => editConnector(null, {}, data.classes, items) }, "Add connector"))));
  const items = data.connectors.map((c) => ({ ...c, group: c.def.group || "" }));
  const nameOf = (c) => c.name;
  const card = (c) => {
    const def = c.def;
    const loaded = c.instances.filter((i) => i.loaded);
    const bad = (c.issues || []).some((i) => i.startsWith("error"));
    const auth = (c.instances.find((i) => i.auth) || {}).auth || "";
    const el = fold("connectors:" + c.name, true, "card",
      h("h3", {}, c.name,
        h("span", { class: "pill" }, def.url ? "remote" : "local"),
        loaded.length ? h("span", { class: "pill on" }, "loaded") : h("span", { class: "pill" }, "idle"),
        auth && h("span", { class: "pill " + (auth === "signed in" ? "on" : "approve") }, auth),
        (def.tags || []).map((t) => h("span", { class: "pill" }, "tag:" + t)),
        def.template && h("span", { class: "pill", title: "Shares tool policies under template:" + def.template }, "template:" + def.template),
        (c.profiles || []).length > 0 && h("span", { class: "pill", title: "Linked runners" }, c.profiles.length + " runner" + (c.profiles.length === 1 ? "" : "s")),
        bad && h("span", { class: "pill deny" }, "error"),
        c.needs_description && h("span", { class: "pill approve", title: "Agents see a description made up from the server's tools" }, "no description"),
        c.agent_description && h("span", { class: "muted head-desc" }, c.agent_description)), [
      c.needs_description
        ? h("div", { class: "hint" }, "No description, so agents see one made up from the server: ", h("i", {}, c.agent_description), " ",
          h("button", { class: "link", onclick: () => editConnector(c.name, def, data.classes, items, { agentDescription: c.agent_description }) }, "Write one"))
        : h("div", {}, def.description),
      (def.aliases || []).length > 0 && h("div", { class: "hint" }, "Aliases: ", def.aliases.map((a) => h("span", { class: "pill" }, a))),
      h("pre", {}, def.url || [def.command, ...(def.args || [])].join(" ")),
      loaded.map((i) => h("div", { class: "row muted" },
        i.key, " · ", i.tools + " tools", i.pid ? " · pid " + i.pid : "",
        h("button", { class: "link", onclick: (ev) => run(ev.target, async () => { await api("POST", "connectors/" + encodeURIComponent(i.key) + "/unload"); route(); }) }, "Unload"))),
      h("div", { class: "hint" }, "Visible to: ", c.visible_to.length ? c.visible_to.map((a) => h("span", { class: "pill" }, a)) : "no agent"),
      (c.profiles || []).length > 0 && h("div", { class: "hint" }, "Runners: ",
        c.profiles.map((pr) => h("a", {
          class: "pill pill-link " + (stateClass[pr.state] || ""),
          href: "#profiles",
          title: "Open runner " + pr.name + (pr.state ? " (" + pr.state + ")" : ""),
          onclick: () => openProfile(pr.name, undefined, c.name),
        }, pr.name + (pr.state ? " · " + pr.state : "")))),
      (c.issues || []).map((i) => h("div", { class: i.startsWith("error") ? "bad" : "warn" }, i)),
      c.instances.some((i) => i.stderr && i.stderr.length) && h("details", {}, h("summary", { class: "muted" }, "Recent stderr"),
        c.instances.map((i) => h("pre", {}, (i.stderr || []).join("\n")))),
      h("div", { class: "row", style: "margin-top:8px" },
        auth && auth !== "signed in" && h("button", { class: "primary", onclick: (ev) => signIn(ev.target, c.name) }, "Sign in"),
        auth === "signed in" && h("button", { onclick: (ev) => run(ev.target, async () => {
          if (!confirm("Sign out of " + c.name + "? Agents can't use it until you sign in again.")) return;
          await api("POST", "connectors/" + encodeURIComponent(c.name) + "/oauth/signout");
          toast("Signed out of " + c.name + ".");
          route();
        }) }, "Sign out"),
        h("button", { onclick: () => editConnector(c.name, def, data.classes, items, { agentDescription: c.needs_description ? c.agent_description : "" }) }, "Edit"),
        h("button", { onclick: () => editConnector(null, def, data.classes, items, { from: c.name, awsProfile: c.aws_profile }) }, "Duplicate"),
        h("button", { onclick: () => groupDialog("connectors", items, nameOf, { move: c.name }) }, "Group…"),
        h("button", { class: "danger", onclick: (ev) => removeConnector(ev.target, c.name) }, "Remove"))]);
    el.dataset.focusKey = "connectors:" + c.name;
    return el;
  };
  const cards = grouped("connectors", items, nameOf, card, true, null, data.groups || {});
  const tools = cards.length > 0 && h("div", { class: "row", style: "justify-content:flex-end;margin-bottom:8px" },
    h("button", { class: "link", onclick: () => foldAll(main, false) }, "Expand all"),
    h("button", { class: "link", onclick: () => foldAll(main, true) }, "Collapse all"),
    h("button", { onclick: () => groupDialog("connectors", items, nameOf) }, "New group"));
  fill(main, head, tools, cards.length ? cards : h("div", { class: "card empty" }, "No connectors yet."));
};

// editConnector edits a connector (name set), adds one (name null), or duplicates one
// (opts.from: the source; def is its definition). Saving a new one never replaces an
// existing name, and the server refuses one that launches the same server as another.
function editConnector(name, def, classes, items, opts = {}) {
  let renamed = false;
  const remote = !!def.url;
  const dl = groupList(items || []);
  const taken = new Set((items || []).map((i) => i.name));
  const unique = (base) => {
    if (!taken.has(base)) return base;
    for (let i = 2; ; i++) if (!taken.has(base + "-" + i)) return base + "-" + i;
  };
  const tmplListId = "tmpls-" + Math.random().toString(36).slice(2);
  const existingTmpls = [...new Set((items || []).map((i) => (i.def && i.def.template) || "").filter(Boolean))].sort();
  const tmplDL = h("datalist", { id: tmplListId }, existingTmpls.map((t) => h("option", { value: t })));
  const f = {
    name: h("input", { value: name || (opts.from ? unique(opts.from + "-copy") : ""), placeholder: "excel-live" }),
    // An import's old "Imported from …" placeholder is dropped, so saving writes a real one.
    description: h("input", { value: (def.description || "").startsWith("Imported from ") ? "" : def.description || "",
      placeholder: opts.agentDescription || "what it is for, e.g. \"Strapi CMS for the t-shirt shop\"" }),
    aliases: h("input", { value: (def.aliases || []).join(", "), placeholder: "BBAD, 123456789012, body corporate" }),
    tags: h("input", { value: (def.tags || []).join(", "), placeholder: "office, files" }),
    group: h("input", { value: def.group || "", list: dl.id, placeholder: "none" }),
    template: h("input", { value: def.template || "", list: tmplListId, placeholder: "none (e.g. aws)" }),
    kind: h("select", {}, h("option", { value: "local", selected: !remote }, "Local: start a command (stdio)"), h("option", { value: "remote", selected: remote }, "Remote: Streamable HTTP URL")),
    command: h("input", { value: def.command || "", placeholder: "uv, node, C:\\path\\server.exe" }),
    args: h("textarea", { value: (def.args || []).join("\n") }),
    cwd: h("input", { value: def.cwd || "" }),
    env: h("textarea", { value: kvText(def.env), placeholder: "NAME=value" }),
    env_file: h("input", { value: def.env_file || "", placeholder: "G:\\secrets\\.env.thing" }),
    url: h("input", { value: def.url || "", placeholder: "https://host/mcp" }),
    headers: h("textarea", { value: kvText(def.headers), placeholder: "Authorization=Bearer ${API_TOKEN}" }),
    idle_unload: h("input", { value: def.idle_unload || "", placeholder: "30m" }),
    instance: h("select", {}, h("option", { value: "" }, "shared: one process for every agent"), h("option", { value: "per_agent", selected: def.instance === "per_agent" }, "per_agent: one process per agent")),
    tool_classes: h("textarea", { value: kvText(def.tool_classes), placeholder: "get-page=read\nsend-mail=external" }),
  };
  const local = h("div", {},
    field("Command", f.command),
    field("Arguments", f.args, "One per line."),
    field("Working directory", f.cwd));
  const rem = h("div", {},
    field("URL", f.url),
    field("Headers", f.headers, "NAME=value, one per line. Values may use ${NAME} from the env file and are always treated as secret." +
      (def.oauth ? " This connector's oauth settings in broker.yaml are kept; an Authorization header replaces them." : "")));
  const sync = () => { local.hidden = f.kind.value !== "local"; rem.hidden = f.kind.value === "local"; };
  f.kind.addEventListener("change", sync);
  sync();
  // Duplicating an AWS connector: picking another profile rewrites it everywhere it
  // appears (--profile, AWS_PROFILE, the region metadata, the name and description).
  let awsPick = null;
  if (opts.awsProfile) {
    let cur = opts.awsProfile;
    awsPick = h("select", {}, h("option", { value: cur }, cur + " (loading…)"));
    api("GET", "aws").then((data) => {
      const byName = Object.fromEntries(data.profiles.map((p) => [p.name, p]));
      fill(awsPick, data.profiles.map((p) => h("option", { value: p.name, selected: p.name === cur, disabled: !!p.attached && p.name !== cur },
        p.name + " (" + p.kind + (p.region ? ", " + p.region : "") + ")" + (p.attached ? " — attached as " + p.attached : ""))));
      awsPick.addEventListener("change", () => {
        const next = byName[awsPick.value];
        const args = lines(f.args.value);
        for (let i = 0; i < args.length; i++) {
          if (args[i] === "--profile" && i + 1 < args.length) args[i + 1] = next.name;
          else if (args[i].startsWith("AWS_REGION=") && next.region) args[i] = "AWS_REGION=" + next.region;
        }
        f.args.value = args.join("\n");
        const env = kv(f.env.value) || {};
        if ("AWS_PROFILE" in env) env.AWS_PROFILE = next.name;
        f.env.value = kvText(env);
        f.name.value = unique("aws-" + next.name.replace(/[^A-Za-z0-9_.-]+/g, "-"));
        f.description.value = f.description.value.split(cur).join(next.name);
        cur = next.name;
      });
    }).catch((e) => toast(e.message, true));
  }
  dialog(name ? "Edit " + name : opts.from ? "Duplicate " + opts.from : "Add connector",
    h("div", {},
      opts.from && h("p", { class: "hint" }, "A copy of ", h("b", {}, opts.from), ". Change what makes it a different server: an argument, an env value or the URL. An exact copy of an existing server is refused."),
      awsPick && field("AWS profile", awsPick, "Profiles already attached are greyed out."),
      h("div", { class: "grid2" },
        field("Name", f.name, name ? "Changing the name updates role visibility, tool rules, global policies and OAuth tokens." : ""),
        field("Tags", f.tags, "Roles can select connectors by tag:<name>.")),
      dl.el, tmplDL,
      h("div", { class: "grid2" },
        field("Group", f.group, "list_connectors lists it under this group. It doesn't change policy."),
        field("Policy template", f.template, "Plugins with the same template share tool rules under a template hierarchy in Policies.")),
      field("Description", f.description, "Shown to agents in list_connectors: say what it reaches and what it's for, so an agent picks it from the user's words." +
        (opts.agentDescription ? " Empty, agents see the made-up one shown." : "")),
      field("Aliases", f.aliases, "Comma-separated other names people use for it (an account number, a site's name). Shown to agents; no effect on policy."),
      field("Kind", f.kind), local, rem,
      field("Environment", f.env, "NAME=value, one per line. Put secrets in an env file instead: broker.yaml holds no secrets."),
      field("Env file", f.env_file, "KEY=value lines passed to the server; values are redacted everywhere."),
      h("div", { class: "grid2" }, field("Unload when idle for", f.idle_unload), field("Instances", f.instance)),
      field("Tool classes", f.tool_classes, "tool=class overrides, one per line. Classes: " + (classes || ["read", "write", "destructive", "external", "spend", "exec"]).join(", ") + ".")),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        const n = f.name.value.trim();
        if (!n) throw new Error("Give the plugin a name.");
        const isLocal = f.kind.value === "local";
        const body = {
          description: f.description.value.trim() || undefined,
          group: f.group.value.trim() || undefined,
          template: f.template.value.trim() || undefined,
          aliases: f.aliases.value.split(",").map((t) => t.trim()).filter(Boolean),
          tags: f.tags.value.split(",").map((t) => t.trim()).filter(Boolean),
          command: isLocal ? f.command.value.trim() : undefined,
          args: isLocal ? lines(f.args.value) : undefined,
          cwd: isLocal ? f.cwd.value.trim() || undefined : undefined,
          env: kv(f.env.value),
          env_file: f.env_file.value.trim() || undefined,
          url: isLocal ? undefined : f.url.value.trim(),
          headers: isLocal ? undefined : kv(f.headers.value),
          // Not editable here, but kept (and copied by Duplicate) unless a header replaces it.
          oauth: isLocal || Object.keys(kv(f.headers.value) || {}).some((k) => k.toLowerCase() === "authorization") ? undefined : def.oauth,
          idle_unload: f.idle_unload.value.trim() || undefined,
          instance: f.instance.value || undefined,
          tool_classes: kv(f.tool_classes.value),
        };
        if (isLocal && !body.command) throw new Error("Set a command for a local plugin.");
        if (!isLocal && !body.url) throw new Error("Set a URL for a remote plugin.");
        if (name && n !== name) {
          await api("POST", "connectors/" + encodeURIComponent(name) + "/rename", { name: n });
          setFolded("connectors:" + n, isFolded("connectors:" + name, true));
          name = n; // if the save below fails, a retry must not rename again
          renamed = true;
        }
        try {
          toast(reloadSummary(await api("PUT", "connectors/" + encodeURIComponent(n) + (name ? "" : "?new=1"), body)));
        } catch (e) {
          if (renamed) route(); // the page behind still shows the old name
          throw e;
        }
        close();
        route();
      }) }, "Save and apply"),
    ]);
}

// awsProfiles attaches profiles from ~/.aws/config: each becomes its own connector running
// AWS's signing proxy as that profile.
// importDialog brings servers over from client configs: uploaded or pasted files
// (.mcp.json, claude_desktop_config.json, ~/.claude.json, VS Code mcp.json, Codex
// config.toml, Cursor, Gemini, Windsurf) and, optionally, the configs on this computer.
// The broker plans it: servers already here are left alone, and the same server with
// other settings becomes a variant in the same group.
function importDialog() {
  const files = [];
  const fileInput = h("input", { type: "file", multiple: true, accept: ".json,.jsonc,.toml,application/json" });
  const fileList = h("div", { class: "hint" });
  const paste = h("textarea", { rows: 6, placeholder: '{"mcpServers": {...}}  or a Codex [mcp_servers.x] block' });
  const scan = h("input", { type: "checkbox" });
  const showFiles = () => fill(fileList, files.length ? ["Files: ", files.map((f) => h("span", { class: "pill" }, f.name))] : "");
  fileInput.addEventListener("change", async () => {
    for (const f of fileInput.files) files.push({ name: f.name, content: await f.text() });
    fileInput.value = "";
    showFiles();
  });
  const body = h("div", {});
  let request = null; // what the plan was made from, reused for updates and the import
  let plan = null;
  const rows = new Map(); // item id -> inputs

  const choices = () => {
    const out = {};
    for (const [id, r] of rows) {
      out[id] = { skip: !r.include.checked, name: r.name.value.trim(), tags: r.tags.value.split(",").map((t) => t.trim()).filter(Boolean), group: r.group.value.trim(), description: r.description.value.trim() };
    }
    return out;
  };
  const statusPill = { new: ["new", "on"], variant: ["variant", "approve"], existing: ["already here", ""], skip: ["skipped", "deny"] };

  const showPlan = () => {
    rows.clear();
    const sources = h("div", { class: "hint" }, plan.sources.map((s) => h("div", { class: s.error ? "bad" : "" },
      h("code", {}, s.name), " · ", s.client, " · ", s.error ? s.error : s.servers + " server(s)")));
    const order = { variant: 0, new: 1, existing: 2, skip: 3 };
    const items = [...plan.items].sort((a, b) => order[a.status] - order[b.status]);
    const cards = items.map((it) => {
      const [label, cls] = statusPill[it.status];
      const head = h("div", { class: "row" }, h("span", { class: "pill " + cls }, label), h("b", {}, it.server),
        h("span", { class: "muted" }, " from ", h("code", {}, it.source.split(/[\\/]/).pop()), it.scope ? " · project " + it.scope : ""));
      const what = h("pre", {}, it.entry.url || [it.entry.command, ...(it.entry.args || [])].join(" "));
      const extra = [
        it.variant_of && h("div", {}, "Same server as ", h("b", {}, it.variant_of), " with other settings:",
          h("ul", {}, (it.diffs || []).map((d) => h("li", {}, d)))),
        it.status === "existing" && h("div", { class: "muted" }, "Already here as ", h("b", {}, it.name), ". Nothing to import.",
          (it.diffs || []).length ? " (" + it.diffs.join("; ") + ")" : ""),
        it.skip && h("div", { class: "warn" }, it.skip),
        (it.also || []).length > 0 && h("div", { class: "hint" }, "Also in: ", it.also.map((p) => h("code", {}, p.split(/[\\/]/).pop())).flatMap((x) => [x, " "])),
        (it.notes || []).map((n) => h("div", { class: "warn" }, n)),
      ];
      if (it.status !== "new" && it.status !== "variant" && !(it.status === "skip" && it.skip === "left out")) {
        return h("div", { class: "card import-item muted-card" }, head, what, extra);
      }
      const r = {
        include: h("input", { type: "checkbox", checked: it.skip !== "left out" && !it.disabled }),
        name: h("input", { value: it.name, size: 24 }),
        tags: h("input", { value: (it.entry.tags || []).join(", "), placeholder: "none", size: 18 }),
        group: h("input", { value: it.entry.group || "", placeholder: "none", size: 18 }),
        description: h("input", { value: it.entry.description || "", placeholder: "what it is for, e.g. \"Strapi CMS for the t-shirt shop\"" }),
      };
      rows.set(it.id, r);
      return h("div", { class: "card import-item" },
        h("div", { class: "row spread" }, head, h("label", { class: "checks" }, r.include, "import")),
        what,
        h("div", { class: "row import-fields" },
          h("label", {}, "Name ", r.name), h("label", {}, "Tags ", r.tags), h("label", {}, "Group ", r.group)),
        h("div", { class: "row import-fields" }, h("label", { class: "grow" }, "Description ", r.description)),
        h("div", { class: "hint" }, "Agents pick connectors by name, description and aliases. Without a description they see one made from the server's tool names."),
        it.groups_existing && h("div", { class: "hint" }, it.variant_of + " has no group yet; importing this puts it in the same group."),
        (it.secrets || []).length > 0 && h("div", { class: "hint" }, "Secrets to the env file, not broker.yaml: ", it.secrets.map((s) => h("code", {}, s)).flatMap((x) => [x, " "])),
        it.entry.env && Object.keys(it.entry.env).length > 0 && h("div", { class: "hint" }, "Env: ", Object.entries(it.entry.env).map(([k, v]) => h("code", {}, k + "=" + v)).flatMap((x) => [x, " "])),
        h("div", { class: "hint" }, "Visible to: ", it.visible.length ? it.visible.map((a) => h("span", { class: "pill" }, a)) : "no agent (add a tag a role selects, or edit roles)"),
        extra);
    });
    const counts = plan.items.reduce((m, it) => ((m[it.status] = (m[it.status] || 0) + 1), m), {});
    fill(body,
      sources,
      h("p", {}, ["new", "variant", "existing", "skip"].filter((s) => counts[s]).map((s) => h("span", { class: "pill " + statusPill[s][1] }, counts[s] + " " + statusPill[s][0]))),
      cards.length ? cards : h("div", { class: "empty" }, "No servers found."));
  };

  const preview = async (btn) => run(btn, async () => {
    if (!request) {
      const all = [...files];
      if (paste.value.trim()) all.push({ name: "pasted", content: paste.value });
      request = { files: all, scan: scan.checked };
    }
    plan = await api("POST", "import/plan", { ...request, choices: plan ? choices() : {} });
    showPlan();
    step2();
  });

  fill(body,
    h("p", { class: "muted" }, "Add client configs: ", h("code", {}, ".mcp.json"), ", ", h("code", {}, "claude_desktop_config.json"), ", ",
      h("code", {}, "~/.claude.json"), " (with its projects), VS Code ", h("code", {}, "mcp.json"), ", Codex ", h("code", {}, "config.toml"),
      ", Cursor, Gemini or Windsurf. Servers already here are left alone; the same server with different env or options is offered as a variant in the same group. Secrets go to env files, never broker.yaml."),
    h("label", {}, "Files"), fileInput, fileList,
    h("label", {}, "Or paste"), paste,
    h("label", { class: "checks", style: "margin-top:10px" }, scan, "Also scan this computer (Claude, VS Code, Codex, Cursor, Gemini, Windsurf, and Claude Code's projects)"));

  let actions;
  const d = dialog("Import servers", body, (close) => {
    actions = h("div", { class: "row" },
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => preview(ev.target) }, "Preview"));
    return actions;
  });
  d.classList.add("wide");

  const step2 = () => fill(actions,
    h("button", { onclick: () => d.close() }, "Cancel"),
    h("button", { onclick: () => { request = null; plan = null; d.close(); importDialog(); } }, "Start over"),
    h("button", { onclick: (ev) => preview(ev.target) }, "Update preview"),
    h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
      const n = [...rows.values()].filter((r) => r.include.checked).length;
      if (!n) throw new Error("Nothing selected to import.");
      const res = await api("POST", "import/apply", { ...request, choices: choices() });
      d.close();
      toast("Imported " + (res.added || []).join(", ") + ". " + reloadSummary(res.reload));
      route();
    }) }, "Import selected"));
}

async function awsProfiles() {
  const data = await api("GET", "aws");
  const kindNote = { sso: "SSO: run aws sso login when the session lapses", process: "credential process (certificates): no sign-in", "assume-role": "assumes a role", keys: "static keys", unknown: "" };
  const rows = data.profiles.map((p) => {
    const ro = h("input", { type: "checkbox", checked: !!p.read_only });
    return h("tr", {},
      h("td", {}, h("b", {}, p.name),
        (p.account_id || p.role) && h("div", {}, [p.account_id, p.role && "role " + p.role].filter(Boolean).join(" · ")),
        h("div", { class: "hint" }, kindNote[p.kind] || p.kind)),
      h("td", {}, p.region || h("span", { class: "muted" }, "none")),
      h("td", {}, p.attached ? h("span", { class: "pill on" }, p.attached) : h("span", { class: "muted" }, "not attached")),
      h("td", {}, h("label", { class: "checks", title: "Only when the IAM role itself can't write: run_script then runs without approval" }, ro, "read-only role")),
      h("td", {}, h("div", { class: "row" },
        h("button", { class: p.attached ? "" : "primary", onclick: (ev) => run(ev.target, async () => {
          toast(reloadSummary(await api("POST", "aws/" + encodeURIComponent(p.name) + "/attach", { read_only: ro.checked })));
          document.querySelector("dialog")?.close();
          route();
        }) }, p.attached ? "Update" : "Attach"),
        p.attached && h("button", { class: "danger", onclick: (ev) => { document.querySelector("dialog")?.close(); removeConnector(ev.target, p.attached); } }, "Detach"))));
  });
  dialog("AWS profiles",
    h("div", {},
      h("p", { class: "muted" }, "Profiles in ", h("code", {}, data.config), ". Attaching one adds a connector that reaches ", h("code", {}, data.endpoint),
        " signed as that profile, tagged aws and grouped under AWS, described to agents by account, role and region. Update rewrites it but keeps a description, aliases and group you set. Keys never go into broker.yaml: the proxy reads them the way the AWS CLI does."),
      data.profiles.length ? h("div", { class: "table-wrap" }, h("table", {},
        h("tr", {}, h("th", {}, "Profile"), h("th", {}, "Region"), h("th", {}, "Connector"), h("th", {}, "Policy"), h("th", {}, "")), rows))
        : h("div", { class: "empty" }, "No AWS profiles found.")),
    (close) => [h("button", { class: "primary", onclick: close }, "Close")]);
}

// signIn opens the connector's sign-in page. The authorization server sends the browser
// back to localhost on the broker's computer, so it has to be that computer's browser.
async function signIn(btn, name) {
  const local = ["localhost", "127.0.0.1", "[::1]"].includes(location.hostname);
  if (!local && !confirm("The sign-in returns to localhost on the broker's computer, so finish it in a browser there. Get the link anyway?")) return;
  const tab = window.open("", "_blank"); // before the await, so it isn't blocked as a popup
  await run(btn, async () => {
    try {
      const res = await api("POST", "connectors/" + encodeURIComponent(name) + "/oauth/signin");
      if (tab) tab.location = res.url;
      else window.location = res.url;
      toast("Sign in to " + name + " in the new tab; the broker uses the token as soon as you finish.");
    } catch (e) {
      if (tab) tab.close();
      throw e;
    }
  });
}

async function removeConnector(btn, name) {
  if (!confirm("Remove connector " + name + " from broker.yaml? A backup is kept as broker.yaml.bak.")) return;
  await run(btn, async () => {
    toast(reloadSummary(await api("DELETE", "connectors/" + encodeURIComponent(name))));
    route();
  });
}

// ---- agents ----

const SVG_NS = "http://www.w3.org/2000/svg";
let svgSeq = 0;
function svgEl(tag, attrs, ...children) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v !== undefined && v !== null) el.setAttribute(k, String(v));
  }
  for (const c of children.flat(Infinity)) {
    if (c) el.append(c);
  }
  return el;
}

const AGENT_ICONS = [
  { id: "claude", label: "Claude" },
  { id: "vscode", label: "VS Code" },
  { id: "codex", label: "Codex" },
  { id: "cursor", label: "Cursor" },
  { id: "gemini", label: "Gemini" },
  { id: "antigravity", label: "Antigravity" },
  { id: "windsurf", label: "Windsurf" },
  { id: "copilot", label: "Copilot" },
  { id: "container", label: "Container" },
  { id: "wsl", label: "Terminal" },
  { id: "network", label: "Network" },
  { id: "generic", label: "Agent" },
];

const ROLE_ICONS = [
  { id: "crown", label: "Owner" },
  { id: "code", label: "Coder" },
  { id: "shield", label: "Sandbox" },
  { id: "eye", label: "Viewer" },
  { id: "lock", label: "Locked" },
  { id: "globe", label: "Web" },
  { id: "briefcase", label: "Work" },
  { id: "wrench", label: "Tools" },
  { id: "sparkles", label: "Creative" },
  { id: "mail", label: "Mail" },
  { id: "key", label: "Key" },
  { id: "user", label: "Person" },
];

// iconPicker builds a visual tile grid (including an Auto option) and returns { el, value }.
function iconPicker(options, initial, autoKind, renderFn, onPick) {
  let cur = initial || "";
  const grid = h("div", { class: "icon-grid" });
  const draw = () => {
    const tiles = [{ id: "", label: "Auto", preview: autoKind }, ...options.map((o) => ({ ...o, preview: o.id }))];
    fill(grid, tiles.map((t) => h("button", {
      type: "button",
      class: "icon-opt" + (cur === t.id ? " on" : ""),
      "aria-pressed": String(cur === t.id),
      onclick: () => { cur = t.id; draw(); if (onPick) onPick(cur); },
    }, renderFn(t.preview, t.label), h("span", {}, t.label))));
  };
  draw();
  return { el: grid, value: () => cur, setAuto: (k) => { autoKind = k; draw(); } };
}

// detectAgentType infers an agent's client type from its explicit icon, name, matched
// process paths, and source CIDRs so every agent card shows a recognizable icon.
function detectAgentType(a, ignoreExplicit) {
  const name = (a.name || "").toLowerCase();
  const explicit = !ignoreExplicit && a.def && a.def.icon ? a.def.icon : "";
  const procs = ((a.def && a.def.match && a.def.match.process) || []).join(" ").toLowerCase();
  const froms = (a.def && a.def.match && a.def.match.from) || [];
  const match = (raw) => {
    const s = raw.replace(/_/g, " ");
    if (/claude|anthropic/.test(s)) return "claude";
    if (/vscode|vs[- ]?code|code\.exe|code - insiders/.test(s)) return "vscode";
    if (/codex|openai|chatgpt|\bgpt\b/.test(s)) return "codex";
    if (/cursor/.test(s)) return "cursor";
    if (/antigravity|\bagy\b/.test(s)) return "antigravity";
    if (/gemini/.test(s)) return "gemini";
    if (/windsurf|codeium/.test(s)) return "windsurf";
    if (/copilot|github/.test(s)) return "copilot";
    if (/wslc|docker|podman|container|kube|k8s|dllhost\.exe/.test(s)) return "container";
    if (/\bwsl\b|linux|ubuntu|debian|bash|shell|terminal|\bcli\b/.test(s)) return "wsl";
    if (/\blan\b|remote|network|tailscale|vpn|phone|mobile/.test(s)) return "network";
    return "";
  };
  let kind = explicit || match(name) || match(procs);
  if (!kind && froms.length) {
    if (froms.some((f) => /^172\.(1[6-9]|2\d|3[01])\./.test(f))) kind = "wsl";
    else if (froms.some((f) => !/^127\.|^::1\b/.test(f))) kind = "network";
  }
  kind = kind || "generic";
  const titles = {
    claude: /code/.test(name) ? "Claude Code" : /desktop/.test(name) ? "Claude Desktop" : "Claude",
    vscode: "VS Code",
    codex: "Codex / OpenAI",
    cursor: "Cursor",
    antigravity: "Antigravity",
    gemini: "Gemini",
    windsurf: "Windsurf",
    copilot: "GitHub Copilot",
    container: "Container / wslc",
    wsl: "WSL / Terminal",
    network: "Network / LAN",
    generic: "Agent",
  };
  return { kind, title: titles[kind] || "Agent" };
}

function renderAgentIcon(kind, title) {
  const s = (children) => svgEl("svg", { viewBox: "0 0 24 24", "aria-hidden": "true" }, children);
  let icon;
  switch (kind) {
    case "claude": {
      // Iconic 10-ray Claude starburst in Anthropic terracotta.
      const rays = [];
      for (let i = 0; i < 10; i++) {
        const ang = ((i * 36 + 15) * Math.PI) / 180;
        const r = i % 2 === 0 ? 9.6 : 7.5;
        rays.push(svgEl("line", {
          x1: 12, y1: 12,
          x2: (12 + r * Math.cos(ang)).toFixed(2),
          y2: (12 + r * Math.sin(ang)).toFixed(2),
          stroke: "#D97757", "stroke-width": 2.05, "stroke-linecap": "round",
        }));
      }
      rays.push(svgEl("circle", { cx: 12, cy: 12, r: 2.3, fill: "#D97757" }));
      icon = s(rays);
      break;
    }
    case "vscode":
      icon = s([
        svgEl("path", { d: "M17.2 21.6L3.2 8.8L5 7.2L17.2 16.8Z", fill: "#0065A9" }),
        svgEl("path", { d: "M17.2 2.4L3.2 15.2L5 16.8L17.2 7.2Z", fill: "#007ACC" }),
        svgEl("path", { d: "M17.2 2.4L21.2 4.3V19.7L17.2 21.6Z", fill: "#1F9CF0" }),
      ]);
      break;
    case "codex": {
      const petals = [];
      for (let i = 0; i < 6; i++) {
        petals.push(svgEl("path", {
          d: "M15.2 10.2L8 6A3.8 3.8 0 0 1 15.2 5.5",
          fill: "none", stroke: "currentColor", "stroke-width": 1.75, "stroke-linecap": "round", "stroke-linejoin": "round",
          transform: `rotate(${i * 60} 12 12)`,
        }));
      }
      icon = s(petals);
      break;
    }
    case "cursor":
      icon = s([
        svgEl("path", { d: "M12 2L20.5 7L12 12L3.5 7Z", fill: "currentColor", opacity: 0.28 }),
        svgEl("path", { d: "M3.5 7L12 12V22L3.5 17Z", fill: "currentColor", opacity: 0.58 }),
        svgEl("path", { d: "M20.5 7L12 12V22L20.5 17Z", fill: "currentColor" }),
        svgEl("path", { d: "M12 6.4L17 9.4L12 18.2L10.6 12.4L6.8 10.2Z", fill: "var(--surface)" }),
      ]);
      break;
    case "gemini": {
      const gid = "ag-gem-" + ++svgSeq;
      icon = s([
        svgEl("defs", {}, svgEl("linearGradient", { id: gid, x1: "0%", y1: "0%", x2: "100%", y2: "100%" },
          svgEl("stop", { offset: "0%", "stop-color": "#4285F4" }),
          svgEl("stop", { offset: "55%", "stop-color": "#7B6CE6" }),
          svgEl("stop", { offset: "100%", "stop-color": "#D96570" }))),
        svgEl("path", { d: "M12 2C12.3 7.6 16.4 11.7 22 12C16.4 12.3 12.3 16.4 12 22C11.7 16.4 7.6 12.3 2 12C7.6 11.7 11.7 7.6 12 2Z", fill: `url(#${gid})` }),
      ]);
      break;
    }
    case "antigravity": {
      const gid = "ag-agy-" + ++svgSeq;
      icon = s([
        svgEl("defs", {}, svgEl("linearGradient", { id: gid, x1: "0%", y1: "0%", x2: "100%", y2: "100%" },
          svgEl("stop", { offset: "0%", "stop-color": "#4285F4" }),
          svgEl("stop", { offset: "100%", "stop-color": "#7B61FF" }))),
        svgEl("path", { d: "M4.5 19.5C7 12.2 9.4 4 12 4s5 8.2 7.5 15.5c-2.6-3.3-5-4.9-7.5-4.9s-4.9 1.6-7.5 4.9Z", fill: `url(#${gid})` }),
      ]);
      break;
    }
    case "windsurf":
      icon = s([
        svgEl("path", { d: "M3 7.5c3-2.2 6-2.2 9 0s6 2.2 9 0", fill: "none", stroke: "#09B6A2", "stroke-width": 2.3, "stroke-linecap": "round" }),
        svgEl("path", { d: "M3 12.5c3-2.2 6-2.2 9 0s6 2.2 9 0", fill: "none", stroke: "#09B6A2", "stroke-width": 2.3, "stroke-linecap": "round", opacity: 0.78 }),
        svgEl("path", { d: "M3 17.5c3-2.2 6-2.2 9 0s6 2.2 9 0", fill: "none", stroke: "#09B6A2", "stroke-width": 2.3, "stroke-linecap": "round", opacity: 0.55 }),
      ]);
      break;
    case "copilot":
      icon = s([
        svgEl("path", { d: "M5 10a7 7 0 0 1 14 0v1.5h1a1.5 1.5 0 0 1 1.5 1.5v2A1.5 1.5 0 0 1 20 16.5h-1.2A4.5 4.5 0 0 1 14.5 20h-5a4.5 4.5 0 0 1-4.3-3.5H4A1.5 1.5 0 0 1 2.5 15v-2A1.5 1.5 0 0 1 4 11.5h1V10Z", fill: "none", stroke: "currentColor", "stroke-width": 1.7, "stroke-linejoin": "round" }),
        svgEl("rect", { x: 8, y: 12, width: 2.4, height: 4, rx: 1.2, fill: "currentColor" }),
        svgEl("rect", { x: 13.6, y: 12, width: 2.4, height: 4, rx: 1.2, fill: "currentColor" }),
      ]);
      break;
    case "container":
      icon = s([
        svgEl("path", { d: "M12 2.8L20 7.4v9.2L12 21.2 4 16.6V7.4L12 2.8Z", fill: "none", stroke: "#2496ED", "stroke-width": 1.8, "stroke-linejoin": "round" }),
        svgEl("path", { d: "M4 7.4L12 12l8-4.6M12 12v9.2", fill: "none", stroke: "#2496ED", "stroke-width": 1.8, "stroke-linejoin": "round" }),
      ]);
      break;
    case "wsl":
      icon = s([
        svgEl("rect", { x: 2.5, y: 4, width: 19, height: 16, rx: 3, fill: "none", stroke: "#2E8B57", "stroke-width": 1.8 }),
        svgEl("path", { d: "M6.5 9.5L10 12l-3.5 2.5M12 14.5h5", fill: "none", stroke: "#2E8B57", "stroke-width": 1.9, "stroke-linecap": "round", "stroke-linejoin": "round" }),
      ]);
      break;
    case "network":
      icon = s([
        svgEl("circle", { cx: 12, cy: 12, r: 9, fill: "none", stroke: "var(--accent)", "stroke-width": 1.8 }),
        svgEl("ellipse", { cx: 12, cy: 12, rx: 4, ry: 9, fill: "none", stroke: "var(--accent)", "stroke-width": 1.6 }),
        svgEl("path", { d: "M3.5 9.5h17M3.5 14.5h17", fill: "none", stroke: "var(--accent)", "stroke-width": 1.6 }),
      ]);
      break;
    default:
      icon = s([
        svgEl("path", { d: "M12 3v3.5", stroke: "var(--muted)", "stroke-width": 1.8, "stroke-linecap": "round" }),
        svgEl("rect", { x: 4, y: 6.5, width: 16, height: 12.5, rx: 3.5, fill: "none", stroke: "var(--muted)", "stroke-width": 1.8 }),
        svgEl("circle", { cx: 9.2, cy: 12.8, r: 1.4, fill: "var(--muted)" }),
        svgEl("circle", { cx: 14.8, cy: 12.8, r: 1.4, fill: "var(--muted)" }),
      ]);
      break;
  }
  return h("span", { class: "agent-icon", title }, icon);
}

function agentIcon(a) {
  const { kind, title } = detectAgentType(a);
  return renderAgentIcon(kind, title);
}

function detectRoleType(r, ignoreExplicit) {
  if (!ignoreExplicit && r && r.icon) return r.icon;
  const s = ((r && r.name) || "").toLowerCase().replace(/_/g, " ");
  if (/owner|admin|root|super/.test(s)) return "crown";
  if (/coder|dev|engineer|build/.test(s)) return "code";
  if (/sandbox|safe|restrict|limit/.test(s)) return "shield";
  if (/viewer|read|audit|observ|guest/.test(s)) return "eye";
  if (/anon|lock|none|deny/.test(s)) return "lock";
  if (/web|browser|internet|remote|lan/.test(s)) return "globe";
  if (/work|office|business|corp|finance/.test(s)) return "briefcase";
  if (/ops|infra|devops|tool|aws|cloud/.test(s)) return "wrench";
  if (/media|creative|art|design|\bai\b/.test(s)) return "sparkles";
  if (/mail|email|comms|chat/.test(s)) return "mail";
  if (/key|secret|service|trusted/.test(s)) return "key";
  return "user";
}

function renderRoleIcon(kind, title, cls = "agent-icon") {
  const s = (children) => svgEl("svg", { viewBox: "0 0 24 24", "aria-hidden": "true" }, children);
  let icon;
  switch (kind) {
    case "crown":
      icon = s([
        svgEl("path", { d: "M3 17.5L5 7.5l4.5 4.2L12 5.5l2.5 6.2L19 7.5l2 10H3Z", fill: "none", stroke: "#D97706", "stroke-width": 1.85, "stroke-linejoin": "round" }),
        svgEl("line", { x1: 4, y1: 20, x2: 20, y2: 20, stroke: "#D97706", "stroke-width": 1.85, "stroke-linecap": "round" }),
      ]);
      break;
    case "code":
      icon = s([
        svgEl("path", { d: "M8.5 7.5L3.5 12l5 4.5M15.5 7.5l5 4.5-5 4.5M13.5 5.5l-3 13", fill: "none", stroke: "#2F6FDE", "stroke-width": 1.9, "stroke-linecap": "round", "stroke-linejoin": "round" }),
      ]);
      break;
    case "shield":
      icon = s([
        svgEl("path", { d: "M12 3L4.5 6.2v5.3c0 4.8 3.2 8.2 7.5 9.5 4.3-1.3 7.5-4.7 7.5-9.5V6.2L12 3Z", fill: "none", stroke: "#0D9488", "stroke-width": 1.85, "stroke-linejoin": "round" }),
        svgEl("path", { d: "M9 12.2l2 2 4.2-4.4", fill: "none", stroke: "#0D9488", "stroke-width": 1.85, "stroke-linecap": "round", "stroke-linejoin": "round" }),
      ]);
      break;
    case "eye":
      icon = s([
        svgEl("path", { d: "M2.5 12S6 5.8 12 5.8 21.5 12 21.5 12 18 18.2 12 18.2 2.5 12 2.5 12Z", fill: "none", stroke: "#6366F1", "stroke-width": 1.85, "stroke-linejoin": "round" }),
        svgEl("circle", { cx: 12, cy: 12, r: 2.8, fill: "none", stroke: "#6366F1", "stroke-width": 1.85 }),
      ]);
      break;
    case "lock":
      icon = s([
        svgEl("rect", { x: 5, y: 10.5, width: 14, height: 10, rx: 2.5, fill: "none", stroke: "var(--muted)", "stroke-width": 1.85 }),
        svgEl("path", { d: "M8 10.5V7.5a4 4 0 0 1 8 0v3", fill: "none", stroke: "var(--muted)", "stroke-width": 1.85, "stroke-linecap": "round" }),
      ]);
      break;
    case "globe":
      icon = s([
        svgEl("circle", { cx: 12, cy: 12, r: 9, fill: "none", stroke: "#0284C7", "stroke-width": 1.8 }),
        svgEl("ellipse", { cx: 12, cy: 12, rx: 4, ry: 9, fill: "none", stroke: "#0284C7", "stroke-width": 1.6 }),
        svgEl("path", { d: "M3.5 9.5h17M3.5 14.5h17", fill: "none", stroke: "#0284C7", "stroke-width": 1.6 }),
      ]);
      break;
    case "briefcase":
      icon = s([
        svgEl("rect", { x: 3, y: 7.5, width: 18, height: 12.5, rx: 2.2, fill: "none", stroke: "#7C3AED", "stroke-width": 1.85 }),
        svgEl("path", { d: "M8.5 7.5V5.5a1.5 1.5 0 0 1 1.5-1.5h4a1.5 1.5 0 0 1 1.5 1.5v2M3 12.5h18", fill: "none", stroke: "#7C3AED", "stroke-width": 1.75 }),
      ]);
      break;
    case "wrench":
      icon = s([
        svgEl("path", { d: "M14.7 6.3a4.5 4.5 0 0 0-5.4 5.9L4 17.5a1.7 1.7 0 0 0 2.4 2.4l5.3-5.3a4.5 4.5 0 0 0 5.9-5.4l-2.6 2.6-2.4-2.4 2.1-3.1Z", fill: "none", stroke: "#EA580C", "stroke-width": 1.8, "stroke-linejoin": "round" }),
      ]);
      break;
    case "sparkles":
      icon = s([
        svgEl("path", { d: "M10.5 3.5c.3 3.4 2.6 5.7 6 6-3.4.3-5.7 2.6-6 6-.3-3.4-2.6-5.7-6-6 3.4-.3 5.7-2.6 6-6Z", fill: "none", stroke: "#C026D3", "stroke-width": 1.75, "stroke-linejoin": "round" }),
        svgEl("path", { d: "M18 14c.2 1.7 1.3 2.8 3 3-1.7.2-2.8 1.3-3 3-.2-1.7-1.3-2.8-3-3 1.7-.2 2.8-1.3 3-3Z", fill: "#C026D3" }),
      ]);
      break;
    case "mail":
      icon = s([
        svgEl("rect", { x: 3, y: 5.5, width: 18, height: 13, rx: 2.2, fill: "none", stroke: "#16A34A", "stroke-width": 1.85 }),
        svgEl("path", { d: "M3.8 7l8.2 5.8L20.2 7", fill: "none", stroke: "#16A34A", "stroke-width": 1.8, "stroke-linecap": "round", "stroke-linejoin": "round" }),
      ]);
      break;
    case "key":
      icon = s([
        svgEl("circle", { cx: 8.2, cy: 12, r: 4.2, fill: "none", stroke: "#CA8A04", "stroke-width": 1.85 }),
        svgEl("path", { d: "M12.4 12H21M17.5 12v3M20.5 12v2.2", fill: "none", stroke: "#CA8A04", "stroke-width": 1.85, "stroke-linecap": "round" }),
      ]);
      break;
    default:
      icon = s([
        svgEl("circle", { cx: 12, cy: 8.2, r: 3.6, fill: "none", stroke: "currentColor", "stroke-width": 1.85 }),
        svgEl("path", { d: "M4.8 19.5c.8-3.6 3.6-5.5 7.2-5.5s6.4 1.9 7.2 5.5", fill: "none", stroke: "currentColor", "stroke-width": 1.85, "stroke-linecap": "round" }),
      ]);
      break;
  }
  return h("span", { class: cls, title }, icon);
}

function roleIcon(r, cls = "agent-icon") {
  const kind = detectRoleType(r);
  const label = (ROLE_ICONS.find((x) => x.id === kind) || {}).label || "Role";
  return renderRoleIcon(kind, label, cls);
}

pages.agents = async (main) => {
  const data = await api("GET", "agents");
  const roleNames = data.roles.map((r) => r.name);
  const roleByName = Object.fromEntries(data.roles.map((r) => [r.name, r]));
  const cards = data.agents.map((a) => {
    const summary = [
      a.visible.length ? a.visible.length + " connector" + (a.visible.length === 1 ? "" : "s") : "no connectors",
      a.tokens.length ? a.tokens.length + " token" + (a.tokens.length === 1 ? "" : "s") : "",
    ].filter(Boolean).join(" · ");
    const rObj = roleByName[a.def.role] || { name: a.def.role };
    return fold("agents:card:" + a.name, true, "card agent-card",
      h("h3", {},
        agentIcon(a),
        a.name,
        h("a", {
          class: "pill pill-link",
          href: "#roles",
          title: "Open role " + a.def.role + " in Roles",
          onclick: () => openRole(a.def.role),
        }, roleIcon(rObj, "role-ico-sm"), "role " + a.def.role),
        a.def.mcp === false && h("span", { class: "pill", title: "This agent is refused on /mcp and works through the HTTP API and its skills" }, "MCP off · HTTP API + skills"),
        !a.tokens.length && h("span", { class: "pill approve", title: "No token created yet: this agent cannot connect" }, "no token"),
        h("span", { class: "muted head-desc" }, summary)), [
      h("div", { class: "muted" },
        a.def.match.process && a.def.match.process.length ? ["Process: ", a.def.match.process.map((p) => h("code", {}, p)), " "] : "Any process. ",
        a.def.match.from && a.def.match.from.length ? ["From: ", a.def.match.from.join(", "), ". "] : "",
        "Approvals via ", (a.def.approvals || []).join(", "), "."),
      h("div", { class: "sees" },
        h("div", { class: "hint" }, "Sees ", a.visible.length ? a.visible.length + " connector" + (a.visible.length === 1 ? "" : "s") : "no connectors",
          " through role ", h("a", { href: "#roles", onclick: () => openRole(a.def.role) }, a.def.role)),
        a.visible.length > 0 && seesTree("agents:" + a.name, a.visible, data.connector_groups || {})),
      h("div", { style: "margin-top:8px" },
        h("b", {}, "Tokens "),
        a.tokens.length ? "" : h("span", { class: "warn" }, "none: this agent cannot connect yet"),
        a.saved_token && h("span", { class: "muted" }, " · saved for the local shim"),
        a.tokens.map((t) => h("div", { class: "row muted" }, h("code", {}, t.id), "created " + ago(t.created), t.label && "· " + t.label,
          h("button", { class: "link danger", onclick: (ev) => revokeToken(ev.target, t.id) }, "Revoke")))),
      h("div", { class: "row", style: "margin-top:8px" },
        h("button", { class: "primary", onclick: () => newToken(a.name) }, "New token"),
        h("button", { onclick: () => clientConfig(a.name, a.saved_token) }, "Client config…"),
        h("button", { disabled: !a.visible.length, title: "Download skills that let this agent use its connectors over the HTTP API, without MCP", onclick: () => skillsDialog(a.name, a.visible, a.def.mcp === false) }, "Skills…"),
        h("button", { onclick: () => editAgent(a.name, a.def, roleNames, data.channels) }, "Edit"),
        h("button", { class: "danger", onclick: (ev) => removeAgent(ev.target, a.name) }, "Remove"))]);
  });
  fill(main,
    h("div", { class: "row spread" }, h("h2", {}, "Agents"),
      h("div", { class: "row" },
        cards.length > 0 && h("button", { class: "link", onclick: () => foldAll(main, false, ".agent-card.fold") }, "Expand all"),
        cards.length > 0 && h("button", { class: "link", onclick: () => foldAll(main, true, ".agent-card.fold") }, "Collapse all"),
        h("button", { title: "Download the skill that teaches any agent the broker's HTTP API", onclick: () => skillsDialog(null) }, "API skill…"),
        h("button", { class: "primary", onclick: () => editAgent(null, { role: roleNames[0], match: {}, approvals: ["tray", "dashboard"] }, roleNames, data.channels) }, "Add agent"))),
    cards.length ? cards : h("div", { class: "card empty" }, "No agents yet."),
    h("p", { class: "muted" }, "What an agent sees and may do comes from its role: ", h("a", { href: "#roles" }, "edit roles on the Roles tab"), "."));
};

// ---- roles ----

// seg3 is an Allow / Ask / Deny switch. A missing value is Deny, as in the policy engine.
function seg3(cur, onpick) {
  return h("div", { class: "seg", role: "group" }, ["allow", "approve", "deny"].map((a) => h("button", {
    type: "button",
    class: (cur || "deny") === a ? "on " + a : "",
    "aria-pressed": String((cur || "deny") === a),
    onclick: (ev) => (cur || "deny") !== a && onpick(ev.target, a),
  }, actLabel[a])));
}

const classHelp = {
  read: "Looks things up; changes nothing",
  write: "Creates or changes things",
  destructive: "Deletes or overwrites",
  external: "Sends to people or the internet (mail, posts)",
  spend: "Costs money",
  exec: "Runs commands or code",
};

pages.roles = async (main) => {
  const data = await api("GET", "roles");
  const items = data.connectors.map((c) => ({ name: c.name, group: c.group, tags: c.tags, desc: c.description }));
  fill(main,
    h("div", { class: "row spread" }, h("h2", {}, "Roles"),
      h("div", { class: "row" },
        h("button", { class: "link", onclick: () => foldAll(main, true, ".role-card.fold") }, "Collapse all"),
        h("button", { class: "primary", onclick: () => addRole(data) }, "Add role"))),
    h("p", { class: "muted" }, "A role decides which plugins its agents see. ",
      "Tick plugins or whole groups on or off; changes save automatically, and a ticked group also covers plugins added to it later. ",
      "Hand-written selectors (such as ", h("code", {}, "!tag:mail"), ") are preserved. ",
      "Default permissions, plugin policies and runner policies live on the ", h("a", { href: "#tools" }, "Policies"), " tab."),
    // Built-in anonymous last; with several roles they start folded, showing just their heads.
    [...data.roles].sort((a, b) => (a.builtin - b.builtin) || a.name.localeCompare(b.name))
      .map((r) => roleCard(r, data, items, data.roles.length > 2)));
};

// inTurn runs saves from every role card one after another: each rewrites broker.yaml, and
// the broker refuses one that overlaps another.
let lastRoleSave = Promise.resolve();
function inTurn(fn) {
  const p = lastRoleSave.then(fn);
  lastRoleSave = p.catch(() => {});
  return p;
}

function roleCard(r, data, items, foldDefault) {
  let lastSaved = new Set(r.visible);
  let saving = false;
  let queued = false;
  let reverting = false;
  const statusPill = h("span", { class: "pill approve", hidden: true }, "saving…");
  const countPill = h("span", { class: "pill" });
  let ct = null; // the tree calls onchange while it is being built

  const updateCount = () => {
    countPill.textContent = ct.selected().length + "/" + items.length + " plugins";
  };

  const persist = async () => {
    if (saving) { queued = true; return; }
    const sel = ct.selected();
    if (sel.length === lastSaved.size && sel.every((x) => lastSaved.has(x))) return;
    saving = true;
    statusPill.hidden = false;
    drawRoleProfiles();
    try {
      const res = await inTurn(() => api("PUT", "roles/" + encodeURIComponent(r.name), { visible: sel }));
      lastSaved = new Set(sel);
      r.visible = sel;
      toast(reloadSummary(res));
      // A linked runner comes and goes with its plugin, and Duplicate copies the selectors,
      // so ask what the role has now.
      const now = (await api("GET", "roles")).roles.find((x) => x.name === r.name);
      if (now) {
        visibleProfiles = new Set(now.visible_profiles || []);
        r.connectors = now.connectors;
      }
    } catch (e) {
      toast(e.message, true);
      reverting = true;
      ct.set([...lastSaved]);
      reverting = false;
      updateCount();
    } finally {
      saved();
    }
  };

  // saved ends a save and starts the one that waited for it, if any.
  const saved = () => {
    saving = false;
    statusPill.hidden = true;
    drawRoleProfiles();
    if (queued) {
      queued = false;
      persist();
    }
  };

  const allProfiles = data.profiles || [];
  let visibleProfiles = new Set(r.visible_profiles || []);
  const profRowsEl = h("div", { class: "skill-tree" });
  const profCountEl = h("span", { class: "muted" });

  const drawRoleProfiles = () => {
    if (!allProfiles.length) return;
    const selConns = new Set(ct.selected());
    let enabledVisible = 0;
    fill(profRowsEl, allProfiles.map((p) => {
      const blocked = !!(p.connector && !selConns.has(p.connector));
      const checked = !blocked && visibleProfiles.has(p.name);
      if (checked) enabledVisible++;
      const cb = h("input", {
        type: "checkbox",
        checked,
        disabled: blocked || saving || undefined,
        onchange: async () => {
          const want = cb.checked;
          saving = true;
          statusPill.hidden = false;
          for (const x of profRowsEl.querySelectorAll("input")) x.disabled = true;
          try {
            const res = await inTurn(() => api("POST", "roles/" + encodeURIComponent(r.name) + "/profile", { profile: p.name, visible: want }));
            if (want) visibleProfiles.add(p.name);
            else visibleProfiles.delete(p.name);
            toast(reloadSummary(res));
          } catch (e) {
            toast(e.message, true);
          } finally {
            saved();
          }
        },
      });
      return h("label", { class: "skill-row" + (blocked ? " disabled" : "") },
        cb,
        h("span", { class: "skill-name" }, p.name),
        p.connector && h("span", { class: "pill small" }, "plugin: " + p.connector),
        blocked
          ? h("span", { class: "muted skill-desc" }, "enable plugin " + p.connector + " above first")
          : h("span", { class: "muted skill-desc", title: p.description || "" }, p.description || ""));
    }));
    profCountEl.textContent = enabledVisible + " of " + allProfiles.length + " visible";
  };

  const ctree = connectorTree(items, {
    key: "roles:" + r.name,
    checked: r.visible,
    onchange: () => {
      if (!ct || reverting) return;
      updateCount();
      persist();
      drawRoleProfiles();
    },
  });
  ct = ctree;
  updateCount();
  drawRoleProfiles();

  const users = r.agents.length
    ? r.agents.map((a) => h("span", { class: "pill" }, a))
    : h("span", { class: "muted small" }, r.builtin ? "unidentified loopback connections" : "no agent uses this role");
  const head = h("div", { class: "row grow" }, h("h3", {}, roleIcon(r), r.name), countPill, statusPill, h("span", { class: "muted small" }, "used by"), users);

  const body = [
    h("div", { class: "role-tree" }, ct.toolbar("Plugins this role sees"), ct.filter, ct.el),
    allProfiles.length > 0 && h("div", { class: "role-profiles" },
      h("div", { class: "row" }, h("b", {}, "Runners this role sees"), profCountEl),
      h("div", { class: "hint" }, "Runners linked to a plugin require that plugin to be ticked above. Changes save automatically."),
      profRowsEl),
    h("div", { class: "row", style: "margin-top:12px" },
      h("span", { class: "grow" }),
      h("button", {
        disabled: r.builtin || undefined,
        title: r.builtin ? "Built in" : "Rename this role",
        onclick: () => renameRoleDialog(r),
      }, "Rename…"),
      h("button", { onclick: () => editRoleIcon(r) }, "Icon…"),
      h("button", { onclick: () => addRole(data, r) }, "Duplicate"),
      h("button", {
        class: "danger", disabled: r.builtin || r.agents.length > 0 || undefined,
        title: r.builtin ? "Built in" : r.agents.length ? "Give " + r.agents.join(", ") + " another role first" : "Remove this role",
        onclick: (ev) => confirm("Remove role " + r.name + "?") && run(ev.target, async () => { toast(reloadSummary(await api("DELETE", "roles/" + encodeURIComponent(r.name)))); route(); }),
      }, "Remove")),
  ];
  const el = fold("roles:" + r.name, foldDefault, "card role-card", head, body);
  el.dataset.focusKey = "roles:" + r.name;
  return el;
}

function renameRoleDialog(r) {
  const input = h("input", { value: r.name, placeholder: "reviewer" });
  dialog("Rename role " + r.name,
    h("div", {},
      field("New name", input, "Letters, digits, '.', '_' and '-'. Agents using this role are updated automatically.")),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        const n = input.value.trim();
        if (!n) throw new Error("Give the role a name.");
        if (n === r.name) { close(); return; }
        toast(reloadSummary(await api("POST", "roles/" + encodeURIComponent(r.name) + "/rename", { name: n })));
        setFolded("roles:" + n, isFolded("roles:" + r.name, false));
        try { if (localStorage.getItem(treeRoleKey) === r.name) localStorage.setItem(treeRoleKey, n); } catch { /* private window */ }
        close();
        route();
      }) }, "Rename")]);
  input.focus();
  input.select();
}

function editRoleIcon(r) {
  const autoKind = detectRoleType(r, true);
  let closeDialog = () => {};
  const picker = iconPicker(ROLE_ICONS, r.icon || "", autoKind, (k, l) => renderRoleIcon(k, l), async (chosen) => {
    await run(null, async () => {
      toast(reloadSummary(await api("PUT", "roles/" + encodeURIComponent(r.name), { icon: chosen })));
      closeDialog();
      route();
    });
  });
  dialog("Icon for role " + r.name,
    h("div", {},
      h("div", { class: "hint" }, "Pick an icon for this role. Auto picks one from the role's name."),
      picker.el),
    (close) => {
      closeDialog = close;
      return [h("button", { onclick: close }, "Close")];
    });
}

// addRole creates a role, empty or as a copy of from (its icon, selectors, classes and
// profile actions; per-tool rules are not copied).
function addRole(data, from) {
  const name = h("input", { placeholder: "reviewer", value: from ? from.name + "-copy" : "" });
  const copy = h("select", {}, h("option", { value: "" }, "Nothing (sees no connectors, every call denied)"),
    data.roles.map((r) => h("option", { value: r.name, selected: from && from.name === r.name }, r.name)));
  const picker = iconPicker(ROLE_ICONS, from ? from.icon || "" : "", detectRoleType({ name: name.value }, true), (k, l) => renderRoleIcon(k, l));
  name.addEventListener("input", () => picker.setAuto(detectRoleType({ name: name.value }, true)));
  dialog("Add role", h("div", {},
    field("Name", name, "Letters, digits, '.', '_' and '-'."),
    field("Start from", copy, "Copies the plugins it sees and default permissions. Per-tool rules are not copied."),
    h("label", {}, "Icon"),
    picker.el),
  (close) => [
    h("button", { onclick: close }, "Cancel"),
    h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
      const n = name.value.trim();
      if (!n) throw new Error("Give the role a name.");
      const src = data.roles.find((r) => r.name === copy.value);
      const body = src ? { connectors: src.connectors, classes: src.classes, profiles: src.profiles } : { connectors: [] };
      const ic = picker.value();
      if (ic) body.icon = ic;
      toast(reloadSummary(await api("PUT", "roles/" + encodeURIComponent(n) + "?new=1", body)));
      setFolded("roles:" + n, false);
      close();
      location.hash = "roles";
      route();
    }) }, "Create")]);
  name.focus();
}

function editAgent(name, def, roles, channels) {
  let renamed = false;
  const f = {
    name: h("input", { value: name || "", placeholder: "vscode" }),
    role: h("select", {}, roles.map((r) => h("option", { value: r, selected: r === def.role }, r))),
    process: h("textarea", { value: (def.match.process || []).join("\n"), placeholder: "*\\Code.exe" }),
    from: h("textarea", { value: (def.match.from || []).join("\n"), placeholder: "127.0.0.0/8" }),
  };
  const autoKindOf = () => detectAgentType({ name: f.name.value, def: { match: { process: lines(f.process.value), from: lines(f.from.value) } } }, true).kind;
  const picker = iconPicker(AGENT_ICONS, def.icon || "", autoKindOf(), (k, l) => renderAgentIcon(k, l));
  f.name.addEventListener("input", () => picker.setAuto(autoKindOf()));
  f.process.addEventListener("input", () => picker.setAuto(autoKindOf()));
  const chans = channels.map((c) => h("input", { type: "checkbox", value: c, checked: (def.approvals || []).includes(c) }));
  const mcp = h("input", { type: "checkbox", checked: def.mcp !== false });
  dialog(name ? "Edit " + name : "Add agent",
    h("div", {},
      h("div", { class: "grid2" },
        field("Name", f.name, name ? "Renaming keeps existing tokens and renames the saved shim file; update any client using --agent " + name + "." : ""),
        field("Role", f.role)),
      h("label", {}, "Icon"),
      picker.el,
      field("Process match", f.process, "Glob patterns on executable paths, one per line. The connection must come from a process whose parent chain includes a match. Loopback only."),
      field("Source networks", f.from, "CIDRs the token may be used from, one per line. Empty means any allowed source."),
      h("label", {}, "Approval channels"),
      h("div", { class: "checks" }, chans.map((c) => h("label", {}, c, c.value))),
      h("div", { class: "hint" }, "Only give elicitation to interactive apps you sit in front of: a headless agent could approve its own requests."),
      h("div", { class: "checks", style: "margin-top:10px" }, h("label", {}, mcp, "MCP endpoint")),
      h("div", { class: "hint" }, "Untick to refuse this agent on /mcp. Its token keeps working on the HTTP API (/api/v1), which it uses through the skills from Skills…; elicitation is then unavailable, so give it tray or dashboard approvals.")),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        const n = f.name.value.trim();
        if (!n) throw new Error("Give the agent a name.");
        const body = {
          role: f.role.value,
          match: { process: lines(f.process.value), from: lines(f.from.value) },
          approvals: chans.filter((c) => c.checked).map((c) => c.value),
        };
        const ic = picker.value();
        if (ic) body.icon = ic;
        if (!mcp.checked) body.mcp = false;
        if (name && n !== name) {
          await api("POST", "agents/" + encodeURIComponent(name) + "/rename", { name: n });
          setFolded("agents:card:" + n, isFolded("agents:card:" + name, true));
          name = n; // if the save below fails, a retry must not rename again
          renamed = true;
        }
        try {
          toast(reloadSummary(await api("PUT", "agents/" + encodeURIComponent(n), body)));
        } catch (e) {
          if (renamed) route(); // the page behind still shows the old name
          throw e;
        }
        close();
        route();
      }) }, "Save and apply"),
    ]);
}

// skillsDialog downloads skills: an agent's connector skills, or (agent null) just the
// mcp-broker-api skill, which teaches any agent the broker's HTTP API. Skills either call
// this broker's API (an agent that can't or mayn't use MCP, here or on another computer
// that reaches this broker) or each connector's server directly (a computer where no
// broker runs). They come laid out for the chosen agent type.
async function skillsDialog(agent, visible, mcpOff) {
  const { formats } = await api("GET", "skills/formats");
  const format = h("select", {}, formats.map((f) => h("option", { value: f.id }, f.title)));
  const target = h("select", {},
    h("option", { value: "broker" }, "This broker's HTTP API"),
    agent && h("option", { value: "direct" }, "Each server directly (no broker on that computer)"));
  const base = h("input", { value: location.origin + "/api/v1" });
  const portable = h("input", { type: "checkbox" });
  const meta = h("input", { type: "checkbox", checked: true });
  let ct;
  if (agent) {
    const byName = {};
    for (const c of (await api("GET", "connectors")).connectors) byName[c.name] = c;
    ct = connectorTree((visible || []).map((n) => {
      const c = byName[n] || {};
      const d = c.def || {};
      return { name: n, group: d.group, desc: c.agent_description, aliases: d.aliases, tags: d.tags };
    }), { key: "skills", checked: visible || [] });
  }
  const install = h("div", { class: "hint" });
  const targetHint = h("div", { class: "hint" });
  const brokerOnly = h("div", {},
    field("Broker address the skills use", base, "Where the agent reaches this broker: change it for another computer, WSL or a central office broker. MCP_BROKER_API overrides it where the agent runs."),
    h("div", { class: "checks", style: "margin-top:8px" },
      h("label", { title: "Leave out this computer's token file path; the agent then reads MCP_BROKER_TOKEN (or asks the user)" }, portable, "For another computer (no local token file)"),
      agent && h("label", { title: "The skill that teaches the whole HTTP API" }, meta, "Include mcp-broker-api")));
  const out = h("div", {});
  const draw = () => {
    const f = formats.find((x) => x.id === format.value);
    fill(install, "Install: ", f ? f.install : "");
    const direct = target.value === "direct";
    brokerOnly.hidden = direct;
    fill(targetHint, direct
      ? ["Each skill carries its server's settings (server.json) and a small client (Python 3.8+ or Windows PowerShell 5.1, nothing to install). ",
        h("b", {}, "No secrets are included"), ": the skills name the environment variables to set on that computer. The broker's policies, approvals and audit don't apply there. Servers that need an OAuth sign-in can't be used this way."]
      : ["Calls go through this broker with ", agent ? h("b", {}, agent) : "an agent", "'s token, so its policies, approvals and audit apply. ",
        "Works with MCP on or off: the token is good for both. The broker must be running and reachable at the address above."]);
  };
  for (const el of [format, target]) el.addEventListener("change", draw);
  draw();
  dialog(agent ? "Skills for " + agent : "API skill (mcp-broker-api)",
    h("div", {},
      agent
        ? h("p", { class: "muted" }, "One skill per connector, so ", agent, " can use them without an MCP client, here or on a computer you copy or email the files to.")
        : h("p", { class: "muted" }, "The skill that teaches an agent mcp-broker's HTTP API: list connectors, call tools, handle approvals and app profiles. It is all an agent needs when it can't use MCP (or isn't allowed to). Connectors start on the first call; they don't need to be running."),
      h("div", { class: "grid2" }, field("Agent type", format), agent ? field("Calls go to", target) : h("div", {})),
      install,
      targetHint,
      brokerOnly,
      agent && [
        ct.toolbar("Connectors"),
        ct.filter,
        ct.el,
        h("div", { class: "hint" }, "The broker starts each connector to read its tools and schemas; one that won't start gets the tool list it last had."),
        mcpOff === false && h("div", { class: "hint" }, "MCP is on for ", agent, ". That's fine: the skills work either way. To make it skills-only, untick MCP endpoint under Edit."),
      ],
      out),
    (close) => [
      h("button", { onclick: close }, "Close"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        const p = new URLSearchParams({ format: format.value, target: agent ? target.value : "broker" });
        if (target.value !== "direct" || !agent) {
          p.set("base", base.value.trim());
          if (portable.checked) p.set("portable", "1");
        }
        if (agent) {
          const picked = ct.selected();
          if (!picked.length && (!meta.checked || target.value === "direct")) throw new Error("Pick at least one connector.");
          p.set("agent", agent);
          p.set("connectors", picked.length === ct.boxes.length ? "" : picked.length ? picked.join(",") : "none");
          if (!meta.checked) p.set("meta", "0");
          fill(out, h("div", { class: "hint" }, "Starting ", picked.length, " connector(s) and writing skills…"));
        }
        const resp = await fetch("/ui/api/skills?" + p, { method: "POST", headers: { "X-Mcpb": "1" } });
        if (resp.status === 401) { location.href = "/ui/login"; return; }
        if (!resp.ok) {
          const data = await resp.json().catch(() => ({}));
          throw new Error(data.error || resp.statusText);
        }
        let report = [];
        try { report = JSON.parse(resp.headers.get("X-Mcpb-Skills") || "[]") || []; } catch { /* no report */ }
        const cd = resp.headers.get("Content-Disposition") || "";
        const m = /filename="([^"]+)"/.exec(cd);
        const file = m ? m[1] : "mcp-broker-skills.zip";
        const url = URL.createObjectURL(await resp.blob());
        const a = h("a", { href: url, download: file });
        document.body.append(a);
        a.click();
        a.remove();
        fill(out,
          h("div", { class: "row spread", style: "margin-top:10px" }, h("b", {}, "Downloaded ", h("code", {}, file)), h("a", { href: url, download: file }, "Download again")),
          report.length > 0 && h("div", { class: "table-wrap" }, h("table", {},
            h("tr", {}, h("th", {}, "Connector"), h("th", {}, "Skill"), h("th", {}, "Tools"), h("th", {}, "From")),
            report.map((c) => h("tr", {},
              h("td", {}, c.connector), h("td", {}, h("code", {}, c.skill)), h("td", {}, String(c.tools)),
              h("td", {}, c.source === "live" ? "running connector" : c.source === "cache" ? h("span", { class: "warn", title: c.error }, "last-seen list (no schemas)") : h("span", { class: "warn", title: c.error }, "no tools known"),
                c.error && h("div", { class: "hint" }, c.error)))))));
        toast("Downloaded " + file);
      }) }, "Generate and download"),
    ]);
}

// copyText copies to the clipboard, or selects the text where the page can't (plain HTTP
// from another machine).
async function copyText(text, pre) {
  try {
    await navigator.clipboard.writeText(text);
    toast("Copied");
  } catch {
    const r = document.createRange();
    r.selectNodeContents(pre);
    getSelection().removeAllRanges();
    getSelection().addRange(r);
    toast("Selected: press Ctrl+C to copy");
  }
}

// clientConfig shows the snippet a client (Claude Code, Codex, VS Code, ...) needs to
// connect as agent. The same snippets come from: mcp-broker client-config <harness>.
async function clientConfig(agent, savedToken) {
  const { harnesses } = await api("GET", "agents/" + encodeURIComponent(agent) + "/client-config");
  const pick = h("select", {}, harnesses.map((x) => h("option", { value: x.id, selected: x.default_agent === agent || undefined }, x.title)));
  const useHTTP = h("input", { type: "checkbox" });
  const wsl = h("input", { type: "checkbox" });
  const out = h("div", {});
  const draw = async () => {
    const hs = harnesses.find((x) => x.id === pick.value);
    useHTTP.disabled = !hs.http;
    if (!hs.http) useHTTP.checked = false;
    wsl.disabled = useHTTP.checked;
    const p = new URLSearchParams({ harness: pick.value });
    if (useHTTP.checked) p.set("http", "1");
    if (wsl.checked && !useHTTP.checked) p.set("wsl", "1");
    try {
      const { snippet: sn } = await api("GET", "agents/" + encodeURIComponent(agent) + "/client-config?" + p);
      const pre = h("pre", { class: "snippet" }, sn.text);
      const cmd = sn.command && h("pre", { class: "snippet" }, sn.command);
      fill(out,
        h("div", { class: "row spread" }, h("div", { class: "hint" }, "Paste into ", h("b", {}, sn.harness.file)),
          h("button", { onclick: () => copyText(sn.text, pre) }, "Copy")),
        pre,
        cmd && [h("div", { class: "row spread" }, h("div", { class: "hint" }, "Or run"), h("button", { onclick: () => copyText(sn.command, cmd) }, "Copy")), cmd],
        (sn.notes || []).map((n) => h("div", { class: "hint" }, n)),
        !sn.http && !savedToken && h("div", { class: "warn" }, "No saved token for ", agent, " yet: use New token with \"Save it for the local shim\" ticked."));
    } catch (e) {
      fill(out, h("div", { class: "bad" }, e.message));
    }
  };
  for (const el of [pick, useHTTP, wsl]) el.addEventListener("change", draw);
  dialog("Client config for " + agent,
    h("div", {},
      field("Client", pick),
      h("div", { class: "checks", style: "margin-top:8px" },
        h("label", { title: "Connect over Streamable HTTP with a bearer token from the client's environment, instead of the stdio shim" }, useHTTP, "HTTP instead of the shim"),
        h("label", { title: "The client runs inside WSL and starts the shim by its /mnt/<drive>/ path" }, wsl, "Client runs in WSL")),
      out),
    (close) => [h("button", { onclick: close }, "Close")]);
  await draw();
}

function newToken(agent) {
  const label = h("input", { placeholder: "laptop, wsl, ..." });
  const save = h("input", { type: "checkbox", checked: true });
  dialog("New token for " + agent,
    h("div", {}, field("Label", label),
      h("div", { class: "checks", style: "margin-top:10px" }, h("label", {}, save, "Save it for the local shim (agent-tokens/" + agent + ".token)")),
      h("div", { class: "hint" }, "Leave this on for clients on this PC. For WSL, containers or another machine, turn it off and copy the token there.")),
    (close) => [
      h("button", { onclick: close }, "Cancel"),
      h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
        const res = await api("POST", "agents/" + encodeURIComponent(agent) + "/tokens", { label: label.value.trim(), save: save.checked });
        close();
        dialog("Token created",
          h("div", {},
            h("p", {}, "This is the only time the token is shown."),
            h("div", { class: "secret" }, res.token),
            res.saved_to && h("p", { class: "muted" }, "Saved to ", h("code", {}, res.saved_to)),
            res.save_error && h("p", { class: "bad" }, "Saving failed: " + res.save_error)),
          (close2) => [
            h("button", { onclick: () => navigator.clipboard.writeText(res.token).then(() => toast("Copied")) }, "Copy"),
            h("button", { class: "primary", onclick: () => { close2(); route(); } }, "Done"),
          ]);
      }) }, "Create"),
    ]);
}

async function revokeToken(btn, id) {
  if (!confirm("Revoke token " + id + "? Clients using it are refused from their next request.")) return;
  await run(btn, async () => { await api("DELETE", "tokens/" + encodeURIComponent(id)); toast("Revoked"); route(); });
}

async function removeAgent(btn, name) {
  if (!confirm("Remove agent " + name + " and revoke its tokens?")) return;
  await run(btn, async () => { toast(reloadSummary(await api("DELETE", "agents/" + encodeURIComponent(name)))); route(); });
}

// ---- tools: per-agent policy tree ----

const actLabel = { allow: "Allow", approve: "Ask", deny: "Deny" };
const strictness = { allow: 0, approve: 1, deny: 2 };
// Classes whose tools can change or leak things: allowing them without asking gets a warning.
const riskyClass = new Set(["destructive", "external", "spend", "exec"]);
const treeRoleKey = "mcpb.treeRole";
// "Asking you every time" lists only recent asks, and Dismiss hides it until the next one.
const hotDismissKey = "mcpb.hotDismissed"; // role → newest ask time when dismissed
const hotDays = 7;

// confirmRisky asks before allowing a tool of a risky class without approval.
function confirmRisky(what, cls, role, shares) {
  if (!riskyClass.has(cls)) return Promise.resolve(true);
  return new Promise((resolve) => {
    let ok = false;
    const d = dialog("Allow " + what + " without asking?",
      h("div", {},
        h("p", {}, "This is a ", h("b", {}, cls), " tool. Allowing it means every call runs straight away, whatever its arguments."),
        h("p", { class: "muted" }, "Applies to role ", h("b", {}, role), shares && shares.length ? " (also " + shares.join(", ") + ")" : "",
          ". Credentials are the real limit, such as a read-only AWS role.")),
      (close) => [
        h("button", { onclick: close }, "Cancel"),
        h("button", { class: "primary", onclick: () => { ok = true; close(); } }, "Allow without asking")]);
    d.addEventListener("close", () => resolve(ok));
  });
}

// seg is an Inherit / Allow / Ask / Deny switch for one rule. Choices laxer than a floor
// are disabled: the floor would override them.
function seg(cur, floor, onpick) {
  return h("div", { class: "seg", role: "group" }, ["", "allow", "approve", "deny"].map((a) => {
    const blocked = a && floor && strictness[a] < strictness[floor];
    return h("button", {
      class: (cur || "") === a ? "on " + (a || "inherit") : "",
      disabled: blocked || undefined,
      "aria-pressed": String((cur || "") === a),
      title: blocked ? "A global floor keeps this at " + actLabel[floor] + " or stricter" : a ? "Rule: " + actLabel[a] : "No rule: follow the class and connector settings",
      onclick: (ev) => (cur || "") !== a && onpick(ev.target, a),
    }, a ? actLabel[a] : "Inherit");
  }));
}

// Context cost: estimated tokens (JSON bytes / 4), banded light / medium / heavy. The band
// is always written out as well as coloured.
const fmtTok = (n) => (n < 1000 ? String(n) : (n / 1000).toFixed(n < 10000 ? 1 : 0).replace(/\.0$/, "") + "K");
const costLevel = (n) => (n < 2000 ? "light" : n <= 10000 ? "medium" : "heavy");
const levelPill = { light: "allow", medium: "approve", heavy: "deny" };
function costPill(tokens, sized, what) {
  if (!tokens) return null;
  const lvl = costLevel(tokens);
  return h("span", {
    class: "pill cost " + levelPill[lvl],
    title: "Estimated context " + what + ": about " + tokens.toLocaleString() + " tokens (JSON bytes / 4; models tokenize differently)." +
      (sized === false ? " Some tools' sizes aren't known yet: Refresh tools to measure them." : ""),
  }, "~" + fmtTok(tokens) + (sized === false ? "+" : "") + " tokens · " + lvl);
}

const useText = (t) => [
  t.asked ? "asked " + t.asked + "×" + (t.approved === t.asked ? ", all approved" : ", approved " + t.approved) : t.calls ? t.calls + " call" + (t.calls > 1 ? "s" : "") : "",
  t.last ? ago(t.last) : "",
].filter(Boolean).join(" · ");

pages.tools = async (main) => {
  let role = "";
  try { role = localStorage.getItem(treeRoleKey) || ""; } catch { /* private window */ }
  let data;
  let rolesData;
  let floorsData;
  let filter = "";
  let dismissed = {};
  try { dismissed = JSON.parse(localStorage.getItem(hotDismissKey) || "{}") || {}; } catch { /* private window */ }
  const head = h("div", {});
  const floorsBox = h("div", {});
  const roleBar = h("div", {});
  const callsBox = h("div", {});
  const profilesBox = h("div", {});
  const toolsIntro = h("div", {});
  const search = h("input", { placeholder: "Filter tools", type: "search" });
  const tree = h("div", {});

  const sortedRoles = () => [...(rolesData.roles || [])].sort((a, b) => (a.builtin - b.builtin) || a.name.localeCompare(b.name));

  const load = async () => {
    [rolesData, floorsData] = await Promise.all([api("GET", "roles"), api("GET", "floors")]);
    const list = sortedRoles();
    if (pendingPolicyRole) {
      role = pendingPolicyRole;
      pendingPolicyRole = "";
      try { localStorage.setItem(treeRoleKey, role); } catch { /* private window */ }
    }
    if (!role || !list.some((r) => r.name === role)) {
      role = (list.find((r) => r.name === "owner") || list[0] || {}).name || "";
    }
    data = role ? await api("GET", "tree?role=" + encodeURIComponent(role)) : { agents: [], connectors: [], role: "", role_agents: [] };
  };

  const setRule = async (btn, conn, tool, action, cls) => {
    const roleAgents = data.role_agents || [];
    if (action === "allow" && !(await confirmRisky(tool === "*" ? "every " + conn + " tool" : conn + "/" + tool, tool === "*" ? "destructive" : cls, role, roleAgents))) return;
    await run(btn, async () => {
      const r = await api("POST", "rules", { role, connector: conn, tool, action });
      toast(reloadSummary(r));
      await load();
      drawTree();
    });
  };

  const setTemplateRule = async (btn, tmpl, tool, action, cls) => {
    const roleAgents = data.role_agents || [];
    if (action === "allow" && !(await confirmRisky(tool === "*" ? "every tool on template " + tmpl : "template:" + tmpl + "/" + tool, tool === "*" ? "destructive" : cls, role, roleAgents))) return;
    await run(btn, async () => {
      const r = await api("POST", "rules", { role, template: tmpl, tool, action });
      toast(reloadSummary(r));
      await load();
      drawTree();
    });
  };

  const setProfileRule = async (btn, profileName, actionName, action) => {
    const roleAgents = data.role_agents || [];
    if (action === "allow" && (actionName === "*" || actionName === "start" || actionName === "update")) {
      if (!(await confirmRisky(actionName === "*" ? "every action on runner " + profileName : "runner " + profileName + "/" + actionName, "exec", role, roleAgents))) return;
    }
    await run(btn, async () => {
      const r = await api("POST", "rules", { role, profile: profileName, tool: actionName, action });
      toast(reloadSummary(r));
      await load();
      drawProfiles();
    });
  };

  const toolRow = (c, t, withConn) => h("div", { class: "tool-row" + (t.asked && t.action === "approve" ? " hot" : "") },
    h("div", { class: "tool-main" },
      h("div", { class: "row" },
        h("code", {}, withConn ? c.name + "/" + t.name : t.name),
        h("span", { class: "pill " + t.action, title: t.reason }, actLabel[t.action]),
        h("span", { class: "pill" }, t.class),
        t.floor && h("span", { class: "pill lock", title: "A global floor keeps this at " + actLabel[t.floor] + " or stricter" }, "floor: " + actLabel[t.floor]),
        h("span", { class: "muted small" }, useText(t)),
        t.tokens > 0 && h("span", { class: "muted small tok", title: t.action === "deny" ? "Hidden from this role, so it costs it nothing" : "Estimated tokens of describe_tool for this tool (its full description and input schema)" },
          "~" + fmtTok(t.tokens) + (t.action === "deny" ? " (hidden)" : ""))),
      h("div", { class: "tool-why", title: t.description || "" }, t.reason, t.description && [" · ", t.description])),
    seg(t.rule, t.floor, (btn, a) => setRule(btn, c.name, t.name, a, t.class)));

  const match = (c, t) => !filter || (c.name + "/" + t.name).toLowerCase().includes(filter) || (t.description || "").toLowerCase().includes(filter);

  const drawHead = () => {
    fill(head, h("h2", { style: "margin:4px 0 12px" }, "Policies"));
  };

  const drawRoleBar = () => {
    const list = sortedRoles();
    const curRole = list.find((x) => x.name === role);
    const roleSelect = list.length > 0 && h("select", {
      "aria-label": "Role",
      onchange: async (ev) => {
        role = ev.target.value;
        try { localStorage.setItem(treeRoleKey, role); } catch { /* private window */ }
        await run(null, async () => { await load(); drawAll(); });
      },
    }, list.map((x) => h("option", { value: x.name, selected: x.name === role || undefined }, "role: " + x.name)));
    fill(roleBar,
      h("div", { class: "row spread policy-role-bar" },
        h("h3", {}, "Role Policies"),
        h("div", { class: "row" }, curRole && roleIcon(curRole), roleSelect)));
  };

  const drawCalls = () => {
    const r = sortedRoles().find((x) => x.name === role);
    if (!r) {
      fill(callsBox, "");
      return;
    }
    const before = { classes: { ...r.classes }, profiles: { ...r.profiles } };
    const counts = { allow: 0, approve: 0, deny: 0 };
    for (const k of rolesData.classes) counts[before.classes[k] || "deny"]++;
    const sumEl = h("span", { class: "muted head-desc" },
      [counts.allow && counts.allow + " allow", counts.approve && counts.approve + " ask", counts.deny && counts.deny + " deny"].filter(Boolean).join(" · "));

    let secBody;
    const applyChange = async (nextClasses, nextProfiles) => {
      const btns = [...secBody.querySelectorAll("button")];
      btns.forEach((b) => (b.disabled = true));
      try {
        const keep = (m, had) => Object.fromEntries(Object.entries(m).filter(([k, v]) => v !== "deny" || k in had));
        const body = { classes: keep(nextClasses, before.classes) };
        if (rolesData.has_profiles || Object.keys(before.profiles).length) body.profiles = keep(nextProfiles, before.profiles);
        toast(reloadSummary(await api("PUT", "roles/" + encodeURIComponent(r.name), body)));
        await load();
        drawAll();
      } catch (e) {
        toast(e.message, true);
        btns.forEach((b) => (b.disabled = false));
      }
    };

    const classes = h("div", { class: "seg-grid" }, rolesData.classes.map((c) => [
      h("div", {}, h("b", {}, c), h("div", { class: "hint" }, classHelp[c] || "")),
      seg3(before.classes[c], (_btn, a) => applyChange({ ...before.classes, [c]: a }, before.profiles)),
    ]));
    const profiles = (rolesData.has_profiles || Object.keys(r.profiles).length > 0) && h("div", { class: "seg-grid" }, rolesData.profile_actions.map((p) => [
      h("div", {}, h("b", {}, p), p === "kill_foreign" && h("div", { class: "hint" }, "Always asks, whatever this says")),
      seg3(before.profiles[p], (_btn, a) => applyChange(before.classes, { ...before.profiles, [p]: a })),
    ]));

    const usedBy = r.agents.length
      ? ["Applies to role ", h("b", {}, r.name), " (", r.agents.join(", "), "). "]
      : ["Applies to role ", h("b", {}, r.name), r.builtin ? " (unidentified loopback connections). " : " (no agent currently uses this role). "];

    const secHead = h("div", { class: "row grow" },
      h("h3", {}, "Default Permissions"),
      sumEl);
    secBody = h("div", { class: "card" },
      h("div", { class: "hint" }, ...usedBy, "Baseline permissions by action category. Global policies above and plugin/runner policies below can override these."),
      classes,
      profiles && [h("b", { style: "display:block;margin-top:12px" }, "Runners"), profiles]);
    fill(callsBox, fold("policies:calls", false, "policy-section", secHead, secBody));
  };

  const isWildcardFloor = (m) => /[*?\[]/.test(m || "");

  const saveFloors = async (nextFloors, btns = []) => {
    btns.forEach((b) => (b.disabled = true));
    try {
      toast(reloadSummary(await api("PUT", "floors", { floors: nextFloors })));
      await load();
      drawAll();
    } catch (e) {
      toast(e.message, true);
      btns.forEach((b) => (b.disabled = false));
    }
  };

  const editWildcardDialog = (index) => {
    const list = floorsData.floors || [];
    const cur = index >= 0 ? list[index] : { match: "", action: "approve" };
    const pat = h("input", { value: cur.match || "", placeholder: "imap/imap_*account* or */*delete*" });
    const act = h("select", {},
      h("option", { value: "approve", selected: cur.action !== "deny" || undefined }, "Ask (require approval)"),
      h("option", { value: "deny", selected: cur.action === "deny" || undefined }, "Deny (always refuse)"));
    dialog(index >= 0 ? "Edit wildcard policy" : "Add wildcard policy",
      h("div", {},
        field("Wildcard pattern", pat, "Glob on <plugin>/<function> (e.g. */*protect*, imap/imap_*account*) or profile/<name>/<action>."),
        field("Minimum action", act, "Applies to every role. No role rule can be laxer than this.")),
      (close) => [
        h("button", { onclick: close }, "Cancel"),
        h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
          const m = pat.value.trim();
          if (!m || !m.includes("/")) throw new Error("Enter a pattern like <plugin>/<function> (for example */*delete*).");
          const next = list.map((f) => ({ match: f.match, action: f.action }));
          const entry = { match: m, action: act.value };
          if (index >= 0) next[index] = entry;
          else next.push(entry);
          toast(reloadSummary(await api("PUT", "floors", { floors: next })));
          close();
          await load();
          drawAll();
        }) }, "Save and apply")]);
    pat.focus();
  };

  const editToolFloorDialog = (index) => {
    const list = floorsData.floors || [];
    const cur = index >= 0 ? list[index] : { match: "", action: "approve" };
    const slash = (cur.match || "").indexOf("/");
    const curTool = slash > 0 ? cur.match.slice(0, slash) : "";
    const curFn = slash > 0 ? cur.match.slice(slash + 1) : "";
    const knownTools = floorsData.tools || {};
    const pluginNames = Object.keys(knownTools).sort((a, b) => a.localeCompare(b));
    if (curTool && !pluginNames.includes(curTool)) pluginNames.unshift(curTool);
    const toolListId = "fl-tools-" + Math.random().toString(36).slice(2);
    const fnListId = "fl-fns-" + Math.random().toString(36).slice(2);
    const toolDL = h("datalist", { id: toolListId }, pluginNames.map((n) => h("option", { value: n })));
    const fnDL = h("datalist", { id: fnListId });
    const toolIn = h("input", { value: curTool, list: toolListId, placeholder: pluginNames[0] || "sieve" });
    const fnIn = h("input", { value: curFn, list: fnListId, placeholder: "sieve_put_script" });
    const syncFns = () => {
      const fns = knownTools[toolIn.value.trim()] || [];
      fill(fnDL, fns.map((fn) => h("option", { value: fn })));
    };
    toolIn.addEventListener("input", syncFns);
    toolIn.addEventListener("change", syncFns);
    syncFns();
    const act = h("select", {},
      h("option", { value: "approve", selected: cur.action !== "deny" || undefined }, "Ask (require approval)"),
      h("option", { value: "deny", selected: cur.action === "deny" || undefined }, "Deny (always refuse)"));
    dialog(index >= 0 ? "Edit global tool policy" : "Add global tool policy",
      h("div", {},
        toolDL, fnDL,
        h("div", { class: "grid2" },
          field("Tool (plugin)", toolIn, "Pick a plugin or type its name."),
          field("Function", fnIn, "Pick a known function or type its exact name.")),
        field("Minimum action", act, "Applies to every role. No role rule can be laxer than this.")),
      (close) => [
        h("button", { onclick: close }, "Cancel"),
        h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
          const t = toolIn.value.trim(), fn = fnIn.value.trim();
          if (!t || !fn) throw new Error("Enter both a tool (plugin) and a function name.");
          const m = t + "/" + fn;
          const next = list.map((f) => ({ match: f.match, action: f.action }));
          const entry = { match: m, action: act.value };
          if (index >= 0) next[index] = entry;
          else next.push(entry);
          toast(reloadSummary(await api("PUT", "floors", { floors: next })));
          close();
          await load();
          drawAll();
        }) }, "Save and apply")]);
    (curTool ? fnIn : toolIn).focus();
  };

  const drawFloors = () => {
    const list = floorsData.floors || [];
    const indexed = list.map((f, idx) => ({ f, idx }));
    const wildcards = indexed.filter(({ f }) => isWildcardFloor(f.match));
    const exacts = indexed.filter(({ f }) => !isWildcardFloor(f.match));
    let bodyEl;

    const floorRow = (f, idx, label, onEdit) => {
      const seg2 = h("div", { class: "seg", role: "group" }, ["approve", "deny"].map((a) => h("button", {
        type: "button",
        class: f.action === a ? "on " + a : "",
        "aria-pressed": String(f.action === a),
        onclick: () => {
          if (f.action === a) return;
          const next = list.map((x, i) => ({ match: x.match, action: i === idx ? a : x.action }));
          saveFloors(next, [...bodyEl.querySelectorAll("button")]);
        },
      }, actLabel[a])));
      return h("div", { class: "floor-row" },
        h("code", {}, label),
        seg2,
        h("button", { class: "link", onclick: onEdit }, "Edit"),
        h("button", { class: "link danger", onclick: () => {
          if (!confirm("Remove global policy " + f.match + "?")) return;
          const next = list.filter((_, i) => i !== idx).map((x) => ({ match: x.match, action: x.action }));
          saveFloors(next, [...bodyEl.querySelectorAll("button")]);
        } }, "Remove"));
    };

    const byTool = new Map();
    for (const item of exacts) {
      const s = item.f.match.indexOf("/");
      const tool = s > 0 ? item.f.match.slice(0, s) : item.f.match;
      const fn = s > 0 ? item.f.match.slice(s + 1) : "";
      if (!byTool.has(tool)) byTool.set(tool, []);
      byTool.get(tool).push({ ...item, fn });
    }
    const toolNames = [...byTool.keys()].sort((a, b) => a.localeCompare(b));

    const adminRoles = new Set(floorsData.admin_roles || []);
    const allRoles = floorsData.roles || [];
    let savingAdminRoles = false;
    const toggleAdminRole = async (roleName, checked, cb) => {
      if (savingAdminRoles) {
        cb.checked = !checked;
        return;
      }
      savingAdminRoles = true;
      const next = new Set(adminRoles);
      if (checked) next.add(roleName);
      else next.delete(roleName);
      const boxes = [...bodyEl.querySelectorAll(".admin-role-item input")];
      boxes.forEach((b) => (b.disabled = true));
      try {
        toast(reloadSummary(await api("PUT", "auth/admin-roles", { admin_roles: [...next] })));
        await load();
        drawFloors();
      } catch (e) {
        cb.checked = !checked;
        toast(e.message, true);
      } finally {
        savingAdminRoles = false;
        boxes.forEach((b) => (b.disabled = false));
      }
    };

    const secHead = h("div", { class: "row grow" },
      h("h3", {}, "Global Policies"),
      h("span", { class: "muted small" }, String(list.length) + " floor" + (list.length === 1 ? "" : "s") + " · " + adminRoles.size + " admin role" + (adminRoles.size === 1 ? "" : "s")));
    bodyEl = h("div", { class: "card" },
      h("div", { class: "policy-subhead first" },
        h("b", {}, "Admin Access"),
        h("span", { class: "muted small" }, adminRoles.size ? adminRoles.size + " role" + (adminRoles.size === 1 ? "" : "s") : "master token only"),
        h("span", { class: "grow" }),
        h("a", { class: "link small", href: "#auth" }, "Auth settings →")),
      h("div", { class: "hint" }, "Roles allowed to sign into the dashboard with an agent token and access admin tabs (including Auth). The master dashboard token always has admin access."),
      allRoles.length
        ? h("div", { class: "admin-role-grid" }, allRoles.map((r) => {
            const cb = h("input", {
              type: "checkbox",
              checked: adminRoles.has(r.name),
              onchange: () => toggleAdminRole(r.name, cb.checked, cb),
            });
            return h("label", { class: "admin-role-item" },
              cb,
              roleIcon(r, "agent-icon small"),
              h("span", {}, r.name),
              r.agents && r.agents.length ? h("span", { class: "muted small" }, "(" + r.agents.length + ")") : "");
          }))
        : h("div", { class: "muted small", style: "padding:4px 0" }, "No roles defined yet."),
      h("div", { class: "policy-subhead" },
        h("b", {}, "Wildcard Policies"),
        h("span", { class: "muted small" }, String(wildcards.length)),
        h("span", { class: "grow" }),
        h("button", { class: "link", onclick: () => editWildcardDialog(-1) }, "+ Add wildcard")),
      h("div", { class: "hint" }, "Apply to every role and can only make a call stricter. Tools matching a global policy cannot be set to Allow below."),
      wildcards.length
        ? h("div", { class: "floor-list" }, wildcards.map(({ f, idx }) => floorRow(f, idx, f.match, () => editWildcardDialog(idx))))
        : h("div", { class: "muted small", style: "padding:4px 0" }, "No wildcard policies."),
      h("div", { class: "policy-subhead" },
        h("b", {}, "Tool"),
        h("span", { class: "muted small" }, String(exacts.length)),
        h("span", { class: "grow" }),
        h("button", { class: "link", onclick: () => editToolFloorDialog(-1) }, "+ Add tool policy")),
      toolNames.length
        ? toolNames.map((tool) => h("div", { class: "floor-group" },
            h("div", { class: "floor-group-name" }, tool),
            h("div", { class: "floor-group-rows" },
              byTool.get(tool).map(({ f, idx, fn }) => floorRow(f, idx, fn || f.match, () => editToolFloorDialog(idx))))))
        : h("div", { class: "muted small", style: "padding:4px 0" }, "No per-tool global policies."));
    fill(floorsBox, fold("policies:global", false, "policy-section", secHead, bodyEl));
  };

  const drawTree = () => {
    if (!role) {
      fill(toolsIntro, "");
      fill(tree, h("div", { class: "card empty" }, "No roles configured. Add one on the Roles tab."));
      return;
    }
    const roleAgents = data.role_agents || [];
    const discoverAgent = roleAgents[0] || "";
    fill(toolsIntro,
      h("p", { class: "muted", style: "margin-top:0" },
        "What each tool does for role ", h("b", {}, role),
        roleAgents.length ? [" (", h("b", {}, roleAgents.join(", ")), ")"] : "",
        ": ",
        h("span", { class: "pill allow" }, "Allow"), " runs, ", h("span", { class: "pill approve" }, "Ask"), " waits for your approval, ",
        h("span", { class: "pill deny" }, "Deny"), " is refused and hidden. A rule on a tool beats one on its plugin."));

    const conns = data.connectors || [];
    // Tools that keep asking and nobody has decided on: an explicit Ask rule is a decision,
    // asks older than hotDays are stale, and Dismiss hides asks up to the newest one shown.
    // Dismiss saves the newest ask's server time, so the browser's clock can't skew it.
    const since = Math.max(Date.now() - hotDays * 864e5, Date.parse(dismissed[role] || "") || 0);
    const hot = conns.flatMap((c) => c.tools.filter((t) => t.asked && t.action === "approve" &&
      t.rule !== "approve" && c.rule !== "approve" && t.last && Date.parse(t.last) > since && match(c, t)).map((t) => [c, t]))
      .sort((a, b) => b[1].asked - a[1].asked);
    const dismissHot = () => {
      dismissed[role] = hot.map(([, t]) => t.last).reduce((a, b) => (Date.parse(a) > Date.parse(b) ? a : b));
      try { localStorage.setItem(hotDismissKey, JSON.stringify(dismissed)); } catch { /* private window */ }
      drawTree();
    };
    const card = (c) => {
      const tools = c.tools.filter((t) => match(c, t));
      const n = { allow: 0, approve: 0, deny: 0 };
      for (const t of c.tools) n[t.action]++;
      const asked = c.tools.reduce((s, t) => s + (t.action === "approve" ? t.asked || 0 : 0), 0);
      const known = Boolean(c.seen || c.tools.length); // a bare 0 would render as text
      // While filtering, matches show open without touching the remembered fold state.
      return fold(filter ? "tools:filter:" + c.name : "tools:role:" + role + ":" + c.name, !filter, "card", [
        h("h3", {}, c.name,
          c.live ? h("span", { class: "pill on" }, "running") : known ? h("span", { class: "pill", title: "Tool list from " + new Date(c.seen).toLocaleString() }, "as of " + ago(c.seen)) : h("span", { class: "pill" }, "tools unknown"),
          known && h("span", { class: "muted small" }, [n.allow && n.allow + " allow", n.approve && n.approve + " ask", n.deny && n.deny + " deny"].filter(Boolean).join(" · ")),
          known && costPill(c.tokens, c.sized, "of load_connector " + c.name + " (its default summary)"),
          known && c.full_tokens > 0 && h("span", { class: "muted small tok", title: "load_connector with detail full: every tool's description and input schema" }, "full ~" + fmtTok(c.full_tokens)),
          asked > 0 && h("span", { class: "pill approve" }, "asked " + asked + "×")),
        !c.live && h("button", {
          class: "link", title: "Start " + c.name + " to read its current tool list; it stops again when idle",
          onclick: (ev) => run(ev.target, async () => {
            ev.target.textContent = "Starting…";
            const r = await api("POST", "tree/" + encodeURIComponent(c.name) + "/load?agent=" + encodeURIComponent(discoverAgent));
            toast(c.name + ": " + r.tools + " tools");
            await load();
            drawTree();
          }),
        }, known ? "Refresh tools" : "Load tools"),
        h("span", { class: "muted small" }, "All tools:"),
        seg(c.rule, "", (btn, a) => setRule(btn, c.name, "*", a, ""))], [
        c.description && h("div", { class: "muted" }, c.description),
        !known && h("div", { class: "hint" }, "This plugin hasn't run since the broker began saving tool lists. Load tools starts it to read them; a rule for all of its tools works without that."),
        known && h("div", { class: "tool-list" }, tools.length ? tools.map((t) => toolRow(c, t)) : h("div", { class: "muted" }, "No tools match.")),
      ]);
    };
    const tmplByName = Object.fromEntries((data.templates || []).map((t) => [t.name, t]));
    const tmplToolRow = (tm, t) => h("div", { class: "tool-row" },
      h("div", { class: "tool-main" },
        h("div", { class: "row" },
          h("code", {}, t.name),
          h("span", { class: "pill " + t.action, title: t.reason }, actLabel[t.action]),
          h("span", { class: "pill" }, t.class),
          t.floor && h("span", { class: "pill lock", title: "A global floor keeps this at " + actLabel[t.floor] + " or stricter" }, "floor: " + actLabel[t.floor])),
        h("div", { class: "tool-why", title: t.description || "" }, t.reason, t.description && [" · ", t.description])),
      seg(t.rule, t.floor, (btn, a) => setTemplateRule(btn, tm.name, t.name, a, t.class)));

    const templateCard = (tm, members) => {
      const tools = tm.tools.filter((t) => !filter || ("template:" + tm.name + "/" + t.name).toLowerCase().includes(filter) || (t.description || "").toLowerCase().includes(filter));
      const n = { allow: 0, approve: 0, deny: 0 };
      for (const t of tm.tools) n[t.action]++;
      return [
        fold(filter ? "tools:tmpl:filter:" + tm.name : "tools:tmpl:" + role + ":" + tm.name, !filter, "card template-card", [
          h("h3", {},
            "Template: " + tm.name,
            h("span", { class: "pill" }, members.length + " plugin" + (members.length === 1 ? "" : "s")),
            tm.tools.length > 0 && h("span", { class: "muted small" }, [n.allow && n.allow + " allow", n.approve && n.approve + " ask", n.deny && n.deny + " deny"].filter(Boolean).join(" · "))),
          h("span", { class: "muted small" }, "All tools:"),
          seg(tm.rule, "", (btn, a) => setTemplateRule(btn, tm.name, "*", a, ""))], [
          h("div", { class: "hint" }, "Shared rules for all ", h("b", {}, tm.name), " plugins below. Individual plugins override any tool you change on them."),
          tm.tools.length
            ? h("div", { class: "tool-list" }, tools.length ? tools.map((t) => tmplToolRow(tm, t)) : h("div", { class: "muted" }, "No tools match."))
            : h("div", { class: "hint" }, "Load tools on any ", tm.name, " plugin below to populate shared template tools."),
        ]),
        h("div", { class: "template-children" }, members.map(card)),
      ];
    };

    const renderGroupBody = (members) => {
      const byTmpl = new Map();
      const plain = [];
      for (const c of members) {
        if (c.template && tmplByName[c.template]) {
          if (!byTmpl.has(c.template)) byTmpl.set(c.template, []);
          byTmpl.get(c.template).push(c);
        } else {
          plain.push(c);
        }
      }
      const out = [];
      for (const tName of [...byTmpl.keys()].sort((a, b) => a.localeCompare(b))) {
        out.push(...templateCard(tmplByName[tName], byTmpl.get(tName)));
      }
      for (const c of plain) out.push(card(c));
      return out;
    };

    const visible = filter ? conns.filter((c) => c.tools.some((t) => match(c, t)) || c.name.toLowerCase().includes(filter) || (c.template || "").toLowerCase().includes(filter)) : conns;
    const sum = (cs) => cs.reduce((s, c) => s + (c.tokens || 0), 0);
    const groupCost = (members) => costPill(sum(members), members.every((c) => c.sized), "of loading every connector in this group");
    const everything = (data.broker_tokens || 0) + sum(conns);

    const groupsMap = new Map();
    for (const c of visible) {
      const g = c.group || "";
      if (!groupsMap.has(g)) groupsMap.set(g, []);
      groupsMap.get(g).push(c);
    }
    const gNames = [...groupsMap.keys()].filter(Boolean).sort((a, b) => a.localeCompare(b));
    if (groupsMap.has("")) gNames.push("");
    const groupedTree = gNames.length === 1 && gNames[0] === ""
      ? renderGroupBody(groupsMap.get(""))
      : gNames.map((g) => {
          const members = groupsMap.get(g);
          const gHead = h("div", { class: "row grow" },
            h("span", { class: "group-name" }, g || "Ungrouped"),
            h("span", { class: "muted" }, String(members.length)),
            groupCost(members));
          return fold("tools:group:" + g, false, "group", gHead, renderGroupBody(members));
        });

    fill(tree,
      data.broker_tokens > 0 && h("div", { class: "card context-card" },
        h("div", { class: "row" }, h("b", {}, "Broker context"), costPill(data.broker_tokens, true, "every agent in this role starts with")),
        h("div", { class: "hint" }, "The meta-tools and instructions role ", role, " starts with: only the ones it is allowed to use. ",
          "load_connector lists a connector's tools one line each (the figure on each plugin); describe_tool then fetches one tool's schema (the figure on each tool). ",
          "Denying a tool hides it from both. Listing every plugin would come to about ", h("b", {}, fmtTok(everything)), " tokens.")),
      hot.length > 0 && h("div", { class: "card hot-list" },
        h("div", { class: "row spread" },
          h("h3", {}, "Asking you every time"),
          h("button", { class: "link", title: "Hide this list until one of these tools asks again", onclick: dismissHot }, "Dismiss")),
        h("div", { class: "hint" }, "Tools called under role ", role, " in the last " + hotDays + " days that still need approval. ",
          "Set Allow to stop the prompts, or Ask to keep them and drop the tool from this list."),
        h("div", { class: "tool-list" }, hot.map(([c, t]) => toolRow(c, t, true)))),
      visible.length ? groupedTree : h("div", { class: "card empty" }, conns.length ? "No plugins match." : "This role sees no plugins."));
  };

  const drawProfiles = () => {
    const profs = data.profiles || [];
    if (!role || !profs.length) {
      fill(profilesBox, "");
      return;
    }
    const card = (p) => {
      const n = { allow: 0, approve: 0, deny: 0 };
      for (const a of p.actions) n[a.action]++;
      const headItems = [
        h("h3", {}, p.name,
          p.connector && h("a", {
            class: "pill pill-link",
            href: "#connectors",
            title: "Open linked plugin " + p.connector,
            onclick: () => openPlugin(p.connector),
          }, "plugin: " + p.connector),
          p.state && h("span", { class: "pill " + (stateClass[p.state] || "") }, p.state),
          p.blocked_by_plugin
            ? h("span", { class: "pill" }, "plugin not in role")
            : !p.visible
              ? h("span", { class: "pill deny" }, "hidden")
              : h("span", { class: "muted small" }, [n.allow && n.allow + " allow", n.approve && n.approve + " ask", n.deny && n.deny + " deny"].filter(Boolean).join(" · "))),
        !p.blocked_by_plugin && h("span", { class: "muted small" }, "All actions:"),
        !p.blocked_by_plugin && seg(p.rule, "", (btn, a) => setProfileRule(btn, p.name, "*", a)),
      ];
      const bodyItems = [
        p.description && h("div", { class: "muted" }, p.description),
        p.blocked_by_plugin
          ? h("div", { class: "hint" }, "Linked to plugin ", h("b", {}, p.connector), ". Enable ", p.connector, " on role ",
              h("a", { href: "#roles", onclick: () => openRole(role) }, role), " to allow access to this profile.")
          : h("div", { class: "tool-list" }, p.actions.map((act) => h("div", { class: "tool-row" },
              h("div", { class: "tool-main" },
                h("div", { class: "row" },
                  h("code", {}, act.name),
                  h("span", { class: "pill " + act.action, title: act.reason }, actLabel[act.action]),
                  act.floor && h("span", { class: "pill lock", title: "A floor or hard guard keeps this at " + actLabel[act.floor] + " or stricter" }, "floor: " + actLabel[act.floor])),
                h("div", { class: "tool-why" }, act.reason)),
              seg(act.rule, act.floor, (btn, a) => setProfileRule(btn, p.name, act.name, a))))),
      ];
      return fold("policies:prof:" + role + ":" + p.name, true, "card", headItems, bodyItems);
    };
    const byPlugin = new Map();
    const standalone = [];
    for (const p of profs) {
      if (p.connector) {
        if (!byPlugin.has(p.connector)) byPlugin.set(p.connector, []);
        byPlugin.get(p.connector).push(p);
      } else {
        standalone.push(p);
      }
    }
    const pluginGroups = [...byPlugin.keys()].sort((a, b) => a.localeCompare(b)).map((conn) => {
      const members = byPlugin.get(conn);
      const head = h("div", { class: "row grow" },
        h("span", { class: "group-name" }, conn),
        h("span", { class: "muted" }, String(members.length)),
        h("span", { class: "grow" }),
        h("a", { class: "pill pill-link", href: "#connectors", onclick: () => openPlugin(conn) }, "Open plugin"));
      return fold("policies:prof:plugin:" + conn, false, "group", head, members.map(card));
    });
    const standaloneCards = standalone.length
      ? (pluginGroups.length && standalone.every((p) => !p.group)
        ? [fold("policies:prof:group:", false, "group",
            h("div", { class: "row grow" }, h("span", { class: "group-name" }, "Ungrouped"), h("span", { class: "muted" }, String(standalone.length))),
            standalone.map(card))]
        : grouped("policies:prof", standalone, (p) => p.name, card, false))
      : [];
    const secBody = h("div", {},
      h("p", { class: "muted", style: "margin-top:0" },
        "Per-runner overrides for role ", h("b", {}, role), ". Runners linked to a plugin (such as ", h("code", {}, "comfy"), ") are only available when that plugin is enabled on the role."),
      ...pluginGroups,
      ...standaloneCards);
    const secHead = h("div", { class: "row grow" },
      h("h3", {}, "Runner Policies"),
      h("span", { class: "muted small" }, String(profs.length)),
      h("span", { class: "grow" }),
      h("button", { class: "link", onclick: () => foldAll(secBody, false) }, "Expand all"),
      h("button", { class: "link", onclick: () => foldAll(secBody, true) }, "Collapse all"));
    fill(profilesBox, fold("policies:profiles", false, "policy-section", secHead, secBody));
  };

  const drawAll = () => { drawHead(); drawFloors(); drawRoleBar(); drawCalls(); drawTree(); drawProfiles(); };

  search.addEventListener("input", () => { filter = search.value.trim().toLowerCase(); drawTree(); });
  await load();
  const toolsSection = fold("policies:tools", false, "policy-section",
    h("div", { class: "row grow" },
      h("h3", {}, "Plugin Policies"),
      h("span", { class: "grow" }),
      h("button", { class: "link", onclick: () => foldAll(tree, false) }, "Expand all"),
      h("button", { class: "link", onclick: () => foldAll(tree, true) }, "Collapse all")),
    [toolsIntro, h("div", { class: "row", style: "margin-bottom:10px" }, search), tree]);
  fill(main, head, floorsBox, roleBar, callsBox, toolsSection, profilesBox);
  drawAll();
};

// ---- auth ----

pages.auth = async (main) => {
  const data = await api("GET", "auth");
  const srv = data.server || {};
  const dash = data.dashboard || {};
  const clientIP = data.client_ip || "";
  const sess = data.session || {};

  const serverPayload = (overrides = {}) => ({
    listen: listenIn.value.trim(),
    allowed_sources: [...allowedSources],
    firewall_profile: fwIn.value,
    tls_cert_file: certIn.value.trim(),
    tls_key_file: keyIn.value.trim(),
    tokens_file: tokensIn.value.trim(),
    max_result_bytes: Number(maxBytesIn.value) || 0,
    ...overrides,
  });

  let allowedSources = [...(srv.allowed_sources || [])];
  let adminFrom = [...(dash.admin_from || [])];

  const listenIn = h("input", { value: srv.listen || "", placeholder: "0.0.0.0:8765" });
  const fwIn = h("select", {}, ["private", "domain", "public", "none"].map((p) =>
    h("option", { value: p, selected: (srv.firewall_profile || "private") === p || undefined }, p)));
  const certIn = h("input", { value: srv.tls_cert_file || "", placeholder: "secrets/tls/broker.crt" });
  const keyIn = h("input", { value: srv.tls_key_file || "", placeholder: "secrets/tls/broker.key" });
  const tokensIn = h("input", { value: srv.tokens_file || "", placeholder: "tokens.yaml" });
  const maxBytesIn = h("input", { type: "number", min: 0, step: 1024, value: String(srv.max_result_bytes || 4194304) });
  const dashTokenIn = h("input", { value: dash.token_file || "", placeholder: "dashboard.token" });

  const cidrEditor = (listRef, setList, presets, onSave, placeholder) => {
    const box = h("div", {});
    const input = h("input", { placeholder: placeholder || "192.168.1.0/24 or 192.168.1.20" });
    const draw = () => {
      const items = listRef();
      const addVal = async (val, btn) => {
        const v = val.trim();
        if (!v) return;
        if (items.includes(v)) { toast(v + " is already listed"); return; }
        const next = [...items, v];
        await run(btn, async () => {
          await onSave(next);
          setList(next);
          input.value = "";
          draw();
        });
      };
      const addBtn = h("button", { type: "button", onclick: (ev) => addVal(input.value, ev.target) }, "Add");
      input.onkeydown = (ev) => { if (ev.key === "Enter") { ev.preventDefault(); addVal(input.value, addBtn); } };
      const chips = presets.filter((p) => !items.includes(p.value));
      fill(box,
        h("div", { class: "cidr-list" },
          items.map((cidr) => h("span", { class: "cidr-chip" },
            h("code", {}, cidr),
            h("button", {
              type: "button",
              class: "link danger",
              title: "Remove " + cidr,
              onclick: (ev) => run(ev.target, async () => {
                const next = items.filter((x) => x !== cidr);
                await onSave(next);
                setList(next);
                draw();
              }),
            }, "×")))),
        h("div", { class: "cidr-add" }, input, addBtn),
        chips.length ? h("div", { class: "row chips" },
          h("span", { class: "muted small" }, "Quick add:"),
          chips.map((p) => h("button", {
            type: "button",
            class: "chip",
            onclick: (ev) => addVal(p.value, ev.target),
          }, "+ " + p.label))) : "");
    };
    draw();
    return box;
  };

  const clientCIDR = clientIP ? (clientIP.includes(":") ? clientIP + "/128" : clientIP + "/32") : "";
  const srvPresets = [
    clientCIDR && { label: "This device (" + clientCIDR + ")", value: clientCIDR },
    { label: "127.0.0.0/8", value: "127.0.0.0/8" },
    { label: "::1/128", value: "::1/128" },
    { label: "192.168.0.0/16", value: "192.168.0.0/16" },
    { label: "10.0.0.0/8", value: "10.0.0.0/8" },
    { label: "172.16.0.0/12", value: "172.16.0.0/12" },
    { label: "100.64.0.0/10 (Tailscale)", value: "100.64.0.0/10" },
  ].filter(Boolean);
  const dashPresets = [
    clientCIDR && { label: "This device (" + clientCIDR + ")", value: clientCIDR },
    { label: "127.0.0.0/8", value: "127.0.0.0/8" },
    { label: "::1/128", value: "::1/128" },
  ].filter(Boolean);

  const srvSourcesEditor = cidrEditor(
    () => allowedSources,
    (v) => { allowedSources = v; },
    srvPresets,
    async (next) => { toast(reloadSummary(await api("PUT", "auth/server", serverPayload({ allowed_sources: next })))); },
    "192.168.0.0/16 or 100.64.0.0/10"
  );

  const dashAdminFromEditor = cidrEditor(
    () => adminFrom,
    (v) => { adminFrom = v; },
    dashPresets,
    async (next) => {
      toast(reloadSummary(await api("PUT", "auth/dashboard", {
        admin_from: next,
        token_file: dashTokenIn.value.trim(),
      })));
    },
    "192.168.176.20/32"
  );

  const srvSourcesCard = fold("auth:server:sources", false, "card",
    h("div", { class: "row grow" },
      h("h3", {}, "Allowed Sources"),
      h("span", { class: "muted small" }, "server.allowed_sources")),
    [
      h("div", { class: "hint" }, "Networks and IPs permitted to connect to the broker (/mcp, /api/v1, and approvals on /ui). Non-loopback clients always require a token. Changes apply immediately."),
      srvSourcesEditor,
    ]);

  const srvNetworkCard = fold("auth:server:network", false, "card",
    h("div", { class: "row grow" },
      h("h3", {}, "Network & TLS"),
      h("span", { class: "muted small" }, "server.listen · firewall · tls")),
    [
      h("div", { class: "grid2" },
        field("Listen address", listenIn, "Host and port (e.g. 0.0.0.0:8765). Changing requires a broker restart."),
        field("Firewall profile", fwIn, "Windows firewall profile the tray creates its inbound rule for.")),
      h("div", { class: "grid2" },
        field("TLS certificate file", certIn, "Path to PEM certificate (relative to broker.yaml or absolute). Restart needed."),
        field("TLS key file", keyIn, "Path to PEM private key. Must be set together with certificate.")),
      h("div", { class: "grid2" },
        field("Agent tokens file", tokensIn, "Leave empty for default (tokens.yaml). Effective: " + (srv.tokens_file_effective || "tokens.yaml") + ". Restart needed."),
        field("Max tool result bytes", maxBytesIn, "Maximum size of a single tool response in bytes (default 4194304 = 4 MiB).")),
      h("div", { class: "row", style: "margin-top:12px" },
        h("button", {
          type: "button",
          class: "primary",
          onclick: (ev) => run(ev.target, async () => {
            toast(reloadSummary(await api("PUT", "auth/server", serverPayload())));
          }),
        }, "Save server settings")),
    ]);

  const serverSection = fold("auth:server", false, "policy-section",
    h("div", { class: "row grow" }, h("h3", {}, "Server")),
    [srvSourcesCard, srvNetworkCard]);

  const adminRoles = dash.admin_roles || [];
  const dashSection = fold("auth:dashboard", false, "policy-section",
    h("div", { class: "row grow" }, h("h3", {}, "Dashboard")),
    [
      h("div", { class: "card" },
        h("div", { class: "auth-sub first" },
          h("h3", {}, "Admin From ", h("span", { class: "muted small" }, "dashboard.admin_from")),
          h("div", { class: "hint" }, "IPs and subnets allowed to open admin tabs (Agents, Plugins, Roles, Policies, Auth, Config, Audit). Other allowed sources only see Approvals and Runners. Changes apply immediately."),
          dashAdminFromEditor),
        h("div", { class: "auth-sub" },
          h("h3", {}, "Admin Token & Roles"),
          h("div", { class: "grid2" },
            field("Admin token file", dashTokenIn, "Leave empty for default (dashboard.token). Effective: " + (dash.token_file_effective || "dashboard.token") + ". Restart needed."),
            h("div", { class: "field" },
              h("label", {}, "Admin Access Roles"),
              h("div", { class: "row", style: "margin-top:6px" },
                adminRoles.length
                  ? adminRoles.map((rn) => h("span", { class: "pill on" }, rn))
                  : h("span", { class: "muted small" }, "Master token only"),
                h("a", { class: "link small", href: "#tools" }, "Manage in Global Policies →")),
              h("div", { class: "hint" }, "Agents with these roles can sign into the dashboard with their agent token to access admin tabs."))),
          h("div", { class: "row", style: "margin-top:12px" },
            h("button", {
              type: "button",
              class: "primary",
              onclick: (ev) => run(ev.target, async () => {
                toast(reloadSummary(await api("PUT", "auth/dashboard", {
                  admin_from: adminFrom,
                  token_file: dashTokenIn.value.trim(),
                })));
              }),
            }, "Save dashboard settings")))),
    ]);

  const sessLine = sess.agent
    ? ["Signed in as agent ", h("b", {}, sess.agent), " (role ", h("b", {}, sess.role), ")"]
    : ["Signed in with master ", h("code", {}, "dashboard.token")];

  fill(main,
    h("div", { class: "row spread" },
      h("h2", {}, "Auth"),
      h("div", { class: "muted small" }, ...sessLine, clientIP ? [" · from ", h("code", {}, clientIP)] : "")),
    h("p", { class: "muted", style: "margin-top:0" }, "Control network access, TLS, and broker admin permissions stored in broker.yaml."),
    serverSection,
    dashSection);
};

// ---- raw config ----

pages.config = async (main) => {
  const data = await api("GET", "config");
  let hash = data.hash;
  const text = h("textarea", { class: "code", spellcheck: false, value: data.text });
  const out = h("div", {});
  const show = (ok, msg, issues) => fill(out,
    h("div", { class: ok ? "ok" : "bad" }, msg),
    (issues || []).map((i) => h("div", { class: i.startsWith("error") ? "bad" : "warn" }, i)));
  fill(main,
    h("div", { class: "row spread" },
      h("div", {}, h("h2", {}, "broker.yaml"), h("div", { class: "muted" }, h("code", {}, data.path))),
      h("div", { class: "row" },
        h("button", { onclick: (ev) => run(ev.target, async () => {
          const r = await api("POST", "config/check", { text: text.value });
          show(r.ok, r.ok ? "Valid." : r.error, r.issues);
        }) }, "Check"),
        h("button", { class: "primary", onclick: (ev) => run(ev.target, async () => {
          const r = await api("PUT", "config", { text: text.value, hash });
          hash = (await api("GET", "config")).hash;
          show(true, reloadSummary(r), r.issues);
        }) }, "Save and apply"))),
    h("p", { class: "muted" }, "Changes are validated before saving; the previous file is kept as broker.yaml.bak. Edits made in another editor are picked up automatically."),
    out, text);
};

// ---- audit ----

pages.audit = async (main) => {
  const agent = h("input", { placeholder: "agent" });
  const kind = h("select", {}, ["", "tool_call", "approval", "admin", "connection", "process_start", "stop", "config_changed", "health"].map((k) => h("option", { value: k }, k || "any kind")));
  const outcome = h("select", {}, ["", "ran", "failed", "denied", "timed_out", "cancelled", "pending", "refused"].map((k) => h("option", { value: k }, k || "any outcome")));
  const q = h("input", { placeholder: "text" });
  const body = h("div", { class: "card table-wrap" });
  const outcomePill = { ran: "allow", failed: "deny", denied: "deny", refused: "deny", timed_out: "approve", cancelled: "approve", pending: "approve" };
  const load = async () => {
    const p = new URLSearchParams({ n: 300, agent: agent.value.trim(), kind: kind.value, outcome: outcome.value, q: q.value.trim() });
    const data = await api("GET", "audit?" + p);
    fill(body, data.events.length ? h("table", {},
      h("tr", {}, h("th", {}, "Time"), h("th", {}, "Kind"), h("th", {}, "Agent"), h("th", {}, "What"), h("th", {}, "Policy"), h("th", {}, "Outcome"), h("th", {}, "Detail")),
      data.events.map((e) => h("tr", {},
        h("td", {}, new Date(e.ts).toLocaleString()), h("td", {}, e.kind), h("td", {}, e.agent || e.source || ""),
        h("td", {}, e.kind === "admin" ? [e.action, e.target].filter(Boolean).join(" ")
          : [e.connector, e.tool].filter(Boolean).join("/") + (e.class ? " (" + e.class + ")" : "")),
        h("td", {}, e.decision && h("span", { class: "pill " + ({ allow: "allow", approve: "approve", deny: "deny", refused: "deny" }[e.decision] || "") }, e.decision), e.channel && " via " + e.channel),
        h("td", {}, e.outcome && h("span", { class: "pill " + (outcomePill[e.outcome] || "") }, e.outcome.replace("_", " "))),
        h("td", {}, e.error ? h("span", { class: "bad" }, e.error) : e.detail || "")))) : h("div", { class: "empty" }, "No matching events."));
  };
  for (const el of [agent, q]) el.addEventListener("keydown", (ev) => ev.key === "Enter" && load());
  kind.addEventListener("change", load);
  outcome.addEventListener("change", load);
  fill(main,
    h("div", { class: "row" }, h("h2", { class: "grow" }, "Audit log"), agent, kind, outcome, q, h("button", { onclick: load }, "Refresh")),
    body);
  await load();
};

// ---- start ----

function listen() {
  const es = new EventSource("/ui/api/events");
  es.addEventListener("approval", (ev) => {
    try { browserAlert(JSON.parse(ev.data)); } catch { /* not an entry */ }
    refreshStatus();
    if (current === "approvals") route();
  });
  es.onerror = () => { es.close(); setTimeout(listen, 5000); };
}

window.addEventListener("hashchange", route);
$("#update-btn").addEventListener("click", updateDialog);
refreshStatus().then(() => { route(); listen(); });
setInterval(refreshStatus, 15000);
