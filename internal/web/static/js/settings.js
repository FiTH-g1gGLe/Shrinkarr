// Settings and the setup wizard. Both use the same forms.
"use strict";

const NAMES = { radarr: "Radarr", sonarr: "Sonarr", sabnzbd: "SABnzbd" };
const PORTS = { radarr: "http://localhost:7878", sonarr: "http://localhost:8989", sabnzbd: "http://localhost:8080/sabnzbd" };
const WHY = { radarr: "Knows your films, and gets told when one has shrunk.", sonarr: "Knows your TV shows, and gets told when an episode has shrunk.", sabnzbd: "Optional. Conversions pause while it unpacks downloads." };
const toggle = (id, on, title, text) => `<div class="glass hset"><div><strong>${title}</strong>${text ? `<div class="small dim">${text}</div>` : ""}</div><label class="switch"><input type="checkbox" id="${id}" ${on ? "checked" : ""} aria-label="${title}"><span class="slider"></span></label></div>`;

function appForm(root, app, s, auto) {
  const n = NAMES[app];
  root.innerHTML = `<div class="row"><button class="btn sm" data-find type="button">Find ${n} automatically</button><span class="small dim" data-found></span></div>
    <label class="field"><span>Address</span><input type="url" data-url value="${esc(s.url || "")}" placeholder="${PORTS[app]}"></label>
    <label class="field"><span>API key</span><input type="password" data-key autocomplete="off" placeholder="${s.hasKey ? `Saved (${esc(s.keyHint)}). Leave blank to keep it.` : "Paste the API key"}"><small>${app === "sabnzbd" ? "SABnzbd → Config → General → API Key" : `${n} → Settings → General → API Key`}</small></label>
    <div class="row"><button class="btn sm" data-test type="button">Test connection</button></div><div data-msg></div>`;
  const u = qs("[data-url]", root), k = qs("[data-key]", root), msg = qs("[data-msg]", root);
  const body = () => ({ url: u.value.trim(), apiKey: k.value.trim() });
  const test = async () => {
    try { const r = await api(`/settings/${app}/test`, { method: "POST", body: body() }); msg.innerHTML = `<div class="notice ok">Connected to ${n} ${esc(r.version)}</div>`; return true; }
    catch (e) { msg.innerHTML = `<div class="notice error">${esc(e.message)}</div>`; return false; }
  };
  const find = async () => {
    const d = await api(`/settings/detect/${app}`), o = qs("[data-found]", root);
    if (d.found) { u.value = d.url; k.value = d.apiKey; o.textContent = "Found it on this computer."; await test(); } else o.textContent = d.note || "Not found.";
  };
  act(qs("[data-test]", root), "Testing…", test);
  act(qs("[data-find]", root), "Looking…", find);
  if (auto && !s.url) find().catch(() => {});
  return { filled: () => !!(u.value.trim() && (k.value.trim() || s.hasKey)), save: async () => { if (!(await test())) throw new Error(`${n} isn't connecting yet.`); await api(`/settings/${app}`, { method: "PUT", body: { enabled: true, ...body() } }); } };
}

function foldersForm(root, list) {
  let folders = [...list], here = "";
  const draw = () => {
    qs("[data-list]", root).innerHTML = folders.length ? folders.map((f, i) => `<div class="glass lib"><span class="path">${esc(f)}</span><button class="btn sm" data-rm="${i}" type="button">Remove</button></div>`).join("") : `<p class="muted">No folders yet.</p>`;
    qsa("[data-rm]", root).forEach((b) => { b.onclick = () => { folders.splice(+b.dataset.rm, 1); draw(); }; });
  };
  const go = async (p) => {
    const box = qs("[data-dirs]", root);
    try {
      const d = await api("/folders/browse?path=" + encodeURIComponent(p));
      here = d.path; qs("[data-here]", root).textContent = here || "Choose a drive"; qs("[data-add]", root).disabled = !here;
      box.innerHTML = (here ? `<button type="button" data-p="${esc(d.parent)}">Up a level</button>` : "") + d.dirs.map((x) => `<button type="button" data-p="${esc(x.path)}">${esc(x.name)}</button>`).join("");
      qsa("[data-p]", box).forEach((b) => { b.onclick = () => go(b.dataset.p); });
    } catch (e) { toast(e.message, "error"); }
  };
  root.innerHTML = `<div class="liblist" data-list></div><details class="pickd"><summary>Add another folder</summary><p class="small dim" data-here></p><div class="dirs" data-dirs></div><button class="btn sm" data-add type="button">Add this folder</button></details>`;
  qs("details", root).ontoggle = (e) => { if (e.target.open && !here) go(""); };
  qs("[data-add]", root).onclick = () => { if (!folders.includes(here)) folders.push(here); draw(); };
  draw();
  return { get: () => folders, set: (l) => { folders = l; draw(); }, save: () => api("/settings/folders", { method: "PUT", body: { folders } }) };
}

async function protectForm(root, after) {
  const p = await api("/protection");
  root.innerHTML = `<p>The usual TRaSH and Recyclarr rules mark 1080p H.265 files down. Without this, Radarr or Sonarr could decide a file Shrinkarr made is a bad copy, and download it all over again.</p>
    <p class="muted">Turning this on adds one custom format, <strong>${esc(p.format)}</strong>, to Radarr and Sonarr and scores it ${nf(p.score)} in every quality profile. It only matches files made here. Your rules against badly made H.265 downloads stay as they are, and if a Recyclarr sync resets the score, Shrinkarr puts it back.</p>
    ${p.apps.length ? `<div class="liblist">${p.apps.map((a) => `<div class="glass lib"><span>${appIcon(a.app, 18)} ${esc(a.app)}</span>${a.error ? `<span class="small bad">${esc(a.error)}</span>` : spill(a.on ? "done" : "pending", a.on ? "Protected" : "Not yet")}</div>`).join("")}</div>` : `<div class="notice info">Radarr and Sonarr aren't connected, so there's nothing to protect.</div>`}
    ${p.apps.length ? `<div class="row" style="margin-top:16px"><button class="btn ${p.on ? "" : "primary"}" data-go type="button">${p.on ? "Turn protection off" : "Turn protection on"}</button></div>` : ""}`;
  act(qs("[data-go]", root), "One moment…", async () => { await api("/protection", { method: "POST", body: { on: !p.on } }); toast(p.on ? "Protection is off" : "Protected", "ok"); await protectForm(root, after); if (after) after(); });
  return p;
}

async function plexForm(root, s, after) {
  if (!s.plex.linked) {
    root.innerHTML = `<button class="btn plex" id="pl" type="button">${I.plex} Sign in with Plex</button><p class="hint">Use the account that owns the server.</p>`;
    qs("#pl", root).onclick = (e) => plexSignIn(e.currentTarget, "/settings/plex/link", async () => plexForm(root, await api("/settings"), after));
    return;
  }
  root.innerHTML = `<div class="liblist" id="psv"><span class="spinner"></span></div>${s.plex.serverName ? `<div class="notice ok">Connected to ${esc(s.plex.serverName)}</div>` : ""}`;
  try {
    const l = await api("/settings/plex/servers");
    qs("#psv", root).innerHTML = l.length ? l.map((x) => `<div class="glass lib"><strong>${esc(x.name)}</strong><button class="btn sm primary" data-m="${esc(x.machineId)}" type="button">Use this</button></div>`).join("") : `<div class="notice warn">That Plex account doesn't own a server.</div>`;
    qsa("[data-m]", root).forEach((b) => act(b, "Connecting…", async () => { const r = await api("/settings/plex/server", { method: "POST", body: { machineId: b.dataset.m } }); toast("Connected to " + r.serverName, "ok"); if (after) await after(); }));
  } catch (e) { qs("#psv", root).innerHTML = `<div class="notice error">${esc(e.message)}</div>`; }
}

// ---------- setup wizard ----------
const STEPS = ["account", "plex", "radarr", "sonarr", "folders", "protect", "done"];
async function renderWizard(step) {
  clearTimers();
  const i = STEPS.indexOf(step), go = (n) => renderWizard(STEPS[i + n]);
  const s = step === "account" ? {} : await api("/settings");
  const [title, lead] = {
    account: ["Welcome to Shrinkarr", "It makes big films and TV smaller while keeping them looking good. First, make your sign-in."],
    plex: ["Connect Plex", "So nothing gets swapped while someone's watching it, and conversions pause when Plex is busy."],
    radarr: ["Connect Radarr", WHY.radarr], sonarr: ["Connect Sonarr", WHY.sonarr],
    folders: ["Your folders", "Shrinkarr looks through these. Looking never changes anything."],
    protect: ["Stop repeat downloads", "One small rule keeps Radarr and Sonarr happy with the smaller files."],
    done: ["Ready to look around", "Shrinkarr will scan your library now. Nothing gets converted until you choose something, and it'll ask for your OK before each swap."],
  }[step];
  $app.innerHTML = `<div class="center"><div class="glass wizard"><div class="logo"><div>${LOCKUP(32)}<div class="tag">Same show, less space.</div></div></div>
    <div class="steps">${STEPS.map((_, n) => `<i class="${n < i ? "done" : n === i ? "now" : ""}"></i>`).join("")}</div><h1>${title}</h1><p class="lead">${lead}</p><div id="w"></div>
    <div class="nav-btns"><div>${i > 1 ? `<button class="btn" id="back">Back</button>` : ""}</div><div class="row">${["plex", "radarr", "sonarr"].includes(step) ? `<button class="btn" id="skip">Skip</button>` : ""}<button class="btn primary" id="next">${step === "done" ? "Start scanning" : "Continue"}</button></div></div></div></div>`;
  const w = qs("#w"), next = qs("#next");
  if (qs("#back")) qs("#back").onclick = () => go(-1);
  if (qs("#skip")) qs("#skip").onclick = () => go(1);
  let save = async () => {};
  if (step === "account") {
    w.innerHTML = `<label class="field"><span>Username</span><input type="text" id="u" autocomplete="username" autocapitalize="none" spellcheck="false"></label><label class="field"><span>Password</span><input type="password" id="p1" autocomplete="new-password"><small>At least 8 characters.</small></label><label class="field"><span>Password again</span><input type="password" id="p2" autocomplete="new-password"></label>`;
    save = async () => { if (qs("#p1").value !== qs("#p2").value) throw new Error("The passwords don't match."); await api("/setup/account", { method: "POST", body: { username: qs("#u").value, password: qs("#p1").value } }); state.status = await api("/status"); state.user = { username: state.status.username }; };
  } else if (step === "plex") {
    await plexForm(w, s, async () => renderWizard("radarr"));
    save = async () => { if (!(await api("/settings")).plex.serverName) throw new Error("Choose your server first, or press Skip."); };
  } else if (NAMES[step]) save = appForm(w, step, s[step], true).save;
  else if (step === "folders") {
    const f = foldersForm(w, s.folders);
    if (!s.folders.length) api("/folders/suggest").then((l) => { if (l && !f.get().length) f.set(l); }).catch(() => {});
    save = f.save;
  } else if (step === "protect") {
    await protectForm(w);
    save = async () => { const p = await api("/protection"); if (p.apps.length && !p.on && !(await ask("Carry on without it?", "Files won't be swapped in until protection is on. You can turn it on later in Settings.", "Carry on"))) throw new Error("Protection is still off."); };
  } else save = async () => { await api("/settings/complete", { method: "POST", body: {} }); };
  act(next, "One moment…", async () => { await save(); if (step === "done") { location.hash = "#/home"; await boot(); } else await go(1); });
}

// ---------- settings ----------
const LINE = (d) => `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${d}</svg>`;
const MENU = [["general", "General", LINE('<path d="M21 4h-7M10 4H3M21 12h-9M8 12H3M21 20h-5M12 20H3M14 2v4M8 10v4M16 18v4"/>')], ["convert", "Conversions", LINE('<path d="M9 3v6H3M21 9h-6V3M15 21v-6h6M3 15h6v6"/>')], ["folders", "Folders", LINE('<path d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>')],
  ["protection", "Protection", LINE('<path d="M12 3l7.5 3v5.5c0 4.5-3 7.8-7.5 9.5-4.5-1.7-7.5-5-7.5-9.5V6z"/><path d="M9 12l2 2 4-4"/>')], ["plex", "Plex"], ["radarr", "Radarr"], ["sonarr", "Sonarr"], ["sabnzbd", "SABnzbd"], ["discord", "Discord"], ["health", "Health", LINE('<path d="M19.5 13.6 12 21l-7.5-7.4A5 5 0 0 1 12 6.6a5 5 0 0 1 7.5 7z"/><path d="M3.5 12h4l1.5-3 3 6 1.5-3h7"/>')]];

async function pageSettings(main, sec) {
  main.innerHTML = `<div class="page-head"><div><h1>Settings</h1><div class="small dim">Shrinkarr ${esc(state.status.version)}</div></div></div>
    <div class="settings"><nav class="glass menu" aria-label="Settings">${MENU.map(([k, l, i]) => `<a href="#/settings/${k}" class="${k === sec ? "on" : ""}"><span class="mi">${i || appIcon(k, 16)}</span><span class="ml">${l}</span></a>`).join("")}</nav><section class="glass panel" id="panel"><span class="spinner"></span></section></div>`;
  const P = qs("#panel");
  let s;
  try { s = await api("/settings"); } catch (e) { P.innerHTML = `<div class="notice error">${esc(e.message)}</div>`; return; }
  if (!P.isConnected) return;
  const save = `<div class="row" style="margin-top:22px"><button class="btn primary" id="save">Save changes</button></div>`;
  const onSave = (fn) => act(qs("#save"), "Saving…", async () => { await fn(); toast("Saved", "ok"); });

  if (sec === "general") {
    P.innerHTML = `<h2>Run in the background</h2><div id="bg"></div><h2>Updates</h2><div id="upd" class="small muted">Checking…</div>
      <h2>Look</h2><div class="field-label">Accent colour</div><div class="swatches">${ACCENTS.map(([k, c, l]) => `<button type="button" class="swatch ${s.accent === k ? "on" : ""}" data-acc="${k}"><span class="sw" style="background:${c}"></span>${l}</button>`).join("")}</div>
      <div class="field-label" style="margin-top:18px">Background</div><div class="themes">${[["navy", "Midnight", "Deep navy"], ["black", "Graphite", "Neutral dark grey"]].map(([k, l, d]) => `<button type="button" class="theme-opt ${s.theme === k ? "on" : ""}" data-th="${k}"><span class="tprev ${k}"><i></i><i></i><i></i></span><span><strong>${l}</strong><span class="small dim">${d}</span></span></button>`).join("")}</div>
      <h2>Password</h2><label class="field"><span>Current password</span><input type="password" id="po" autocomplete="current-password"></label><label class="field"><span>New password</span><input type="password" id="pn" autocomplete="new-password"></label><div class="row"><button class="btn" id="pw">Change password</button><button class="btn" id="so">Sign out</button></div>`;
    qs("#so").onclick = signOut;
    const look = async () => { document.documentElement.dataset.accent = s.accent; document.documentElement.dataset.theme = s.theme; qsa("[data-acc]").forEach((x) => x.classList.toggle("on", x.dataset.acc === s.accent)); qsa("[data-th]").forEach((x) => x.classList.toggle("on", x.dataset.th === s.theme)); try { await api("/settings/look", { method: "PUT", body: { accent: s.accent, theme: s.theme } }); } catch (e) { toast(e.message, "error"); } };
    qsa("[data-acc]").forEach((b) => { b.onclick = () => { s.accent = b.dataset.acc; look(); }; });
    qsa("[data-th]").forEach((b) => { b.onclick = () => { s.theme = b.dataset.th; look(); }; });
    act(qs("#pw"), "Saving…", async () => { await api("/settings/password", { method: "PUT", body: { old: qs("#po").value, new: qs("#pn").value } }); qs("#po").value = qs("#pn").value = ""; toast("Password changed", "ok"); });
    background(qs("#bg")); updates(qs("#upd"));
  } else if (sec === "convert") {
    const r = s.rules, num = (id, l, v, u, h, a = "") => `<label class="field"><span>${l}</span><input type="number" id="${id}" value="${v}" ${a}><small>${[u, h].filter(Boolean).join(". ")}</small></label>`;
    const hrs = (v) => Array.from({ length: 24 }, (_, h) => `<option value="${h}" ${h === v ? "selected" : ""}>${String(h).padStart(2, "0")}:00</option>`).join("");
    P.innerHTML = `<h2>Best of both</h2><p class="lead">Every file is tested first. Shrinkarr picks the smallest version that still passes the picture checks, and leaves the file alone if nothing does.</p>
      ${toggle("auto", s.auto, "Convert automatically", s.doneCount < 3 ? `Unlocks once you've approved 3 titles yourself. So far: ${s.doneCount}.` : "Works through new arrivals, then the biggest savings.")}
      ${toggle("review", s.review, "Ask me before each swap", "Shows before and after, and waits for your OK.")}
      ${toggle("reviewTidy", s.reviewTidy, "Ask about tracks-only files too", "When only extra tracks were removed, before and after look exactly the same, so these normally go straight in once they're checked.")}
      <h2>Sound and subtitles</h2>
      ${toggle("englishOnly", s.englishOnly, "English only", "Keeps the best English sound and the English subtitles, and removes the rest, commentary and audio description included. If there's no English sound, the original sound stays. Unlabelled tracks are left alone.")}
      ${toggle("fetchSubs", s.fetchSubs, "Get missing English subtitles", "Asks Plex to download them, a few at a time.")}
      ${toggle("findEnglish", s.findEnglish, "Replace English titles that have no English sound", "Asks Radarr or Sonarr to look for another copy. They decide what to fetch, by their own rules.")}
      <h2>Originals</h2>
      ${toggle("deleteNow", s.deleteNow, "Delete originals straight away", "Once the new file has passed every check, and Radarr, Sonarr and Plex have seen it. There's no undo after that. Foreign films that lose their own language are still kept for the number of days below.")}
      <h2>When</h2><div class="grid2"><label class="field"><span>Start from</span><select id="from">${hrs(s.from)}</select></label><label class="field"><span>Nothing new after</span><select id="to">${hrs(s.to)}</select></label></div><p class="hint">Only for automatic work. Things you add yourself start straight away.</p>
      <label class="field"><span>Pause when</span><select id="pauseFor"><option value="transcode" ${s.pauseFor === "transcode" ? "selected" : ""}>Plex is converting for someone</option><option value="any" ${s.pauseFor === "any" ? "selected" : ""}>Anyone is watching anything</option></select></label>
      <div class="grid2">${num("settleDays", "Leave new arrivals alone for", s.settleDays, "days", "In case a better copy turns up", 'min="0" max="365"')}${num("holdDays", "Keep originals for", s.holdDays, "days", "When they aren't deleted straight away", 'min="1" max="365"')}</div>
      <h2>Method</h2>${[["auto", "Choose for me", s.intel === "ok" ? "Uses Bert's Intel chip" : s.intel ? "The Intel chip isn't available here, so software is used" : "Checking the Intel chip…"], ["intel", "Intel chip", "Fast"], ["software", "Software", "Slow, but usually a bit smaller"]].map(([k, l, d]) => `<label class="choice"><input type="radio" name="method" value="${k}" ${s.method === k ? "checked" : ""}><span><strong>${l}</strong><small>${esc(d.replace("Bert's", "the"))}</small></span></label>`).join("")}
      <details class="adv"><summary>Advanced</summary><div class="grid2">${num("minVmaf", "Picture score to reach", r.minVmaf, "0 to 100", "95 is very close to the original", 'min="80" max="99" step="0.5"')}${num("minWorst", "Worst moments must reach", r.minWorst, "0 to 100", "", 'min="60" max="99" step="0.5"')}${num("minDetail", "Fine detail and grain to keep", r.minDetail, "%", "Higher leaves more grainy films alone", 'min="0" max="95"')}${num("minSavePct", "Skip if it saves less than", r.minSavePct, "%", "", 'min="5" max="90"')}
        ${num("over1080", "Look at 1080p above", r.over1080, "Mbps", "", 'min="1" step="0.5"')}${num("over720", "Look at 720p above", r.over720, "Mbps", "", 'min="1" step="0.5"')}${num("overSD", "Look at smaller pictures above", r.overSD, "Mbps", "", 'min="0.5" step="0.5"')}${num("holdCapGB", "Most originals to keep at once", s.holdCapGB, "GB", "", 'min="50"')}${num("minFreeGB", "Always leave free", s.minFreeGB, "GB", "", 'min="20"')}</div></details>${save}`;
    const n = (id) => Number(qs("#" + id).value);
    onSave(async () => {
      if (!qs("#review").checked && s.review && !(await ask("Swap without asking?", "Files that pass every check get swapped in by themselves." + (qs("#deleteNow").checked ? " Their originals are deleted, with no undo." : " Originals are still kept.") + "", "Yes, that's fine"))) throw new Error("Not changed.");
      await api("/settings/convert", { method: "PUT", body: { auto: qs("#auto").checked, review: qs("#review").checked, reviewTidy: qs("#reviewTidy").checked, englishOnly: qs("#englishOnly").checked, fetchSubs: qs("#fetchSubs").checked, findEnglish: qs("#findEnglish").checked, deleteNow: qs("#deleteNow").checked, from: n("from"), to: n("to"), pauseFor: qs("#pauseFor").value, settleDays: n("settleDays"), holdDays: n("holdDays"), holdCapGB: n("holdCapGB"), minFreeGB: n("minFreeGB"), method: qs("[name=method]:checked").value,
        rules: Object.fromEntries(["minVmaf", "minWorst", "minDetail", "minSavePct", "over1080", "over720", "overSD"].map((k) => [k, n(k)])) } });
      s = await api("/settings");
    });
  } else if (sec === "folders") {
    P.innerHTML = `<h2>Folders</h2><p class="lead">Use your DrivePool drive, not the separate disks.</p><div id="ff"></div>${save}`;
    const f = foldersForm(qs("#ff"), s.folders); onSave(async () => { await f.save(); await api("/scan", { method: "POST", body: {} }).catch(() => {}); });
  } else if (sec === "protection") { P.innerHTML = `<h2>Re-download protection</h2><div id="pf"></div>`; await protectForm(qs("#pf")); }
  else if (sec === "plex") { P.innerHTML = `<h2>Plex</h2><p class="lead">Nothing gets swapped while it's being watched, and conversions pause when Plex is busy.</p><div id="px"></div>`; await plexForm(qs("#px"), s, () => pageSettings(main, "plex")); }
  else if (NAMES[sec]) {
    P.innerHTML = `<h2>${NAMES[sec]}</h2><p class="lead">${WHY[sec]}</p><div id="af"></div>${save}${s[sec].enabled ? `<div class="danger-zone"><button class="btn sm danger" id="off">Disconnect ${NAMES[sec]}</button></div>` : ""}`;
    const f = appForm(qs("#af"), sec, s[sec], true); onSave(f.save);
    act(qs("#off"), "One moment…", async () => { if (!(await ask(`Disconnect ${NAMES[sec]}?`, "You can connect it again whenever you like.", "Disconnect", true))) return; await api("/settings/" + sec, { method: "PUT", body: { enabled: false, url: s[sec].url, apiKey: "" } }); pageSettings(main, sec); });
  } else if (sec === "discord") {
    P.innerHTML = `<h2>Discord</h2>${toggle("don", s.discord.enabled, "Send messages to Discord", "A summary each morning at 9, and a message when something needs you.")}${toggle("every", s.discord.every, "Tell me about every file", "Also sends a message each time one is finished.")}<label class="field"><span>Channel webhook address</span><input type="password" id="hook" autocomplete="off" placeholder="${s.discord.hasWebhook ? `Saved (${esc(s.discord.hint)}). Leave blank to keep it.` : "https://discord.com/api/webhooks/…"}"><small>In Discord: channel settings → Integrations → Webhooks → Copy Webhook URL.</small></label><button class="btn sm" id="dt">Send a test message</button>${save}`;
    act(qs("#dt"), "Sending…", async () => { await api("/settings/discord/test", { method: "POST", body: { webhook: qs("#hook").value } }); toast("Sent. Check your channel", "ok"); });
    onSave(() => api("/settings/discord", { method: "PUT", body: { enabled: qs("#don").checked, every: qs("#every").checked, webhook: qs("#hook").value } }));
  } else if (sec === "health") {
    P.innerHTML = `<div class="row between"><h2 style="margin:0">Health</h2><button class="btn sm" id="re">${I.refresh} Check again</button></div><div class="checks" id="hc" style="margin-top:16px"><span class="spinner"></span></div><h2>What's been happening</h2><div id="ev"></div>`;
    qs("#re").onclick = () => pageSettings(main, "health");
    const c = await api("/health").catch((e) => [{ name: "Shrinkarr", status: "error", message: e.message }]);
    if (qs("#hc")) qs("#hc").innerHTML = c.map((x) => `<div class="glass checkrow"><div class="ic ${x.status}">${x.status === "ok" ? I.check : x.status === "off" ? "–" : "!"}</div><div><strong class="path">${esc(x.name)}</strong><div class="small">${esc(x.message)}</div>${x.fix ? `<div class="fix">${esc(x.fix)}</div>` : ""}</div></div>`).join("");
    const ev = await api("/events").catch(() => []);
    if (qs("#ev")) qs("#ev").innerHTML = ev.length ? `<div class="rows glass">${ev.slice(0, 60).map((e) => `<div><span><strong>${esc(e.title)}</strong><br><span class="small muted">${esc(e.detail)}</span></span><span class="small dim">${when(e.at)}</span></div>`).join("")}</div>` : `<p class="muted">Nothing yet.</p>`;
  }
}

async function background(root) {
  const b = await api("/system/background").catch(() => null);
  if (!b || !root.isConnected) return;
  if (!b.supported) { root.innerHTML = `<p class="muted">${esc(b.note || "Not available on this system.")}</p>`; return; }
  root.innerHTML = `<div class="glass hset"><div><strong>${b.running ? "Running in the background" : "Only runs while its window is open"}</strong><div class="small dim">${b.running ? "Starts with Windows." : "Turn this on and Shrinkarr starts with Windows. Windows will ask you to allow it, on the server itself."}</div></div><button class="btn sm ${b.installed ? "" : "primary"}" id="bgb">${b.installed ? "Turn off" : "Turn on"}</button></div>`;
  act(qs("#bgb", root), "Waiting for Windows…", async () => { await api("/system/background", { method: "POST", body: { on: !b.installed } }); toast(b.installed ? "Turned off. Start Shrinkarr by hand from now on" : "Say yes to Windows on the server. This page comes back by itself", "ok"); setTimeout(() => location.reload(), 12000); });
}

async function updates(root) {
  const u = await api("/update").catch((e) => ({ error: e.message }));
  if (!root.isConnected) return;
  root.innerHTML = u.available ? `<div class="glass hset"><div><strong>Version ${esc(u.latest)} is ready</strong>${u.soon ? `<div class="small dim">It'll update when this file is finished.</div>` : u.busy ? `<div class="small dim">A file is being worked on. It'll be left to finish first.</div>` : ""}</div>${u.soon ? `<button class="btn sm" id="uc">Don't</button>` : `<button class="btn sm primary" id="ug">${u.busy ? "Update when it's finished" : "Update now"}</button>`}</div>` : `${esc(u.error || "You're on the newest version.")} <a href="https://github.com/FiTH-g1gGLe/Shrinkarr/releases" target="_blank" rel="noopener">See all versions</a><div class="row" style="margin-top:10px"><button class="btn sm" id="uk">Check again</button></div>`;
  act(qs("#uk", root), "Checking…", async () => { await api("/update?check=1"); updates(root); });
  act(qs("#uc", root), "One moment…", async () => { await api("/update/install", { method: "POST", body: { cancel: true } }); updates(root); });
  act(qs("#ug", root), "Updating…", async () => {
    const r = await api("/update/install", { method: "POST", body: {} });
    if (r.soon) { toast("It'll update when this file is finished", "ok"); updates(root); return; }
    toast("Updated. Restarting…", "ok"); setTimeout(() => location.reload(), 9000);
  });
}
