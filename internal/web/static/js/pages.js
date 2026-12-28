// Home, Library, Queue and History.
"use strict";

const STAGES = [["waiting", "Waiting"], ["testing", "Testing"], ["converting", "Converting"], ["checking", "Checking"], ["review", "Your OK"], ["swapping", "Swapping"], ["done", "Done"]];
const STAGE_NOW = { waiting: "Waiting", testing: "Testing quality", converting: "Converting", checking: "Checking it plays", review: "Waiting for your OK", swapping: "Swapping", undoing: "Putting it back", done: "Done", left: "Left alone", failed: "Didn't work", undone: "Put back" };
const PILL = { waiting: "waiting", testing: "downloading", converting: "downloading", checking: "finishing", review: "pending", swapping: "finishing", undoing: "finishing", done: "done", left: "waiting", failed: "failed", undone: "waiting" };
const VERDICT = { convert: ["pending", "Worth converting"], tidy: ["downloading", "Extra tracks"], leave: ["done", "Leave alone"], look: ["attention", "Needs a look"] };
const stageName = (j) => (j.tidy && j.stage === "converting" ? "Removing tracks" : STAGE_NOW[j.stage]);
const spill = (c, t) => `<span class="spill2 ${c}">${esc(t)}</span>`;
const poster = (x) => `<span class="rposter">${x.poster ? `<img src="${esc(x.poster)}" alt="" loading="lazy">` : `<span class="ph">${x.app === "sonarr" ? RI.tv : RI.film}</span>`}${x.app ? `<span class="rtype">${x.app === "sonarr" ? "TV" : "FILM"}</span>` : ""}</span>`;
const nameOf = (x) => `${esc(x.title || x.name)}${x.label ? ` <span class="yr">${esc(x.label)}</span>` : x.year ? ` <span class="yr">${x.year}</span>` : ""}`;

function tracker(stage, tidy) {
  const steps = tidy ? STAGES.filter(([k]) => k !== "testing").map(([k, l]) => [k, k === "converting" ? "Tidying" : l]) : STAGES;
  const i = steps.findIndex(([k]) => k === stage);
  return `<ol class="strack" aria-label="Progress">${steps.map(([, l], n) => `<li class="${n < i || stage === "done" ? "done" : n === i ? "now" : ""}"${n === i ? ' aria-current="step"' : ""}><i></i><span>${l}</span></li>`).join("")}</ol>`;
}

function liveBar(j, live) {
  if (live.jobId !== j.id) return "";
  const p = Math.round(live.progress * 100);
  return `<div class="rprog"><div class="pline"><span class="hi">${esc(live.stage === j.stage ? stageName(j) : STAGE_NOW[live.stage] || "")} ${p}%</span><span class="eta">${live.holding ? "" : live.left > 0 ? esc(mins(live.left)) + " left" : ""}</span></div>
    <div class="pbar ${live.holding ? "held" : ""}" role="progressbar" aria-valuenow="${p}" aria-valuemin="0" aria-valuemax="100"><i style="width:${Math.max(p, 1)}%"></i></div>${live.holding ? `<div class="pstate"><span class="b">${esc(live.holding)}</span></div>` : ""}</div>`;
}

// ---------- home ----------
function pageHome(main) {
  main.innerHTML = `<div id="home"><div class="skeleton" style="height:180px"></div></div>`;
  const box = qs("#home");
  let last = "";
  const draw = async () => {
    let h;
    try { h = await api("/home"); } catch (e) { box.innerHTML = `<div class="notice error">${esc(e.message)}</div>`; return; }
    setBadge(h.review);
    const key = JSON.stringify(h);
    if (key === last || !box.isConnected || qs(".btn:disabled", box)) return;
    last = key;
    const s = h.scan, A = h.actions, L = h.live;
    const scanning = s.running ? `<div class="glass scanbox"><div class="pline"><span class="hi">${esc(s.phase)}</span><span class="eta">${s.phase === "Reading files" ? `${nf(s.done)} of ${nf(s.found)}` : `${nf(s.found)} so far`}</span></div><div class="pbar"><i style="width:${s.phase === "Reading files" && s.found ? Math.max(1, (s.done / s.found) * 100) : 3}%"></i></div><div class="small dim ell">${esc(s.current || "")}</div></div>` : "";
    const left = !h.eta ? "" : (() => { const d = h.eta / 3600 / h.hoursADay; return `${d < 1 ? "Less than a day" : d < 14 ? "About " + plural(Math.round(d), "day") : d < 70 ? "About " + plural(Math.round(d / 7), "week") : "About " + plural(Math.round(d / 30), "month")} to go${h.hoursADay < 24 ? ` at ${h.hoursADay} hours a night` : ""}, and roughly ${sz(h.could)} more to save`; })();
    // One main button: whatever makes sense right now.
    const go = h.paused ? ["primary", I.play, "Carry on", () => api("/pause", { method: "POST", body: { on: false } })]
      : h.canStart && !h.job && h.nextCount ? ["primary", I.play, "Start now", () => api("/run", { method: "POST", body: { on: true } })]
      : h.job || h.auto || h.queued ? ["", I.pause, "Pause", () => api("/pause", { method: "POST", body: { on: true } })] : null;
    const head = h.saved > 0 ? [sz(h.saved), `saved so far, from ${plural(h.done, "title")}`] : h.files ? ["About " + sz(h.could), "could be saved. That's a rough guess until files are tested"] : ["Let's have a look", "Scan your library to see what's worth shrinking"];
    box.innerHTML = `
      <div class="homehead"><div><div class="bignum">${esc(head[0])}</div><p class="muted">${esc(head[1])}</p>${left ? `<p class="small dim">${esc(left)}</p>` : ""}</div>
        <div class="row">${go ? `<button class="btn ${go[0]}" id="gobtn">${go[1]} ${go[2]}</button>` : ""}<button class="btn" id="scan">${I.refresh} ${s.running ? "Stop scan" : "Scan library"}</button></div></div>
      ${h.problems ? `<a class="glass callout trouble" href="#/history?show=problems">${I.warn}<span><strong>${plural(h.problems, "title")} had a problem</strong><span class="small muted">See what went wrong, and try again</span></span>${I.chev}</a>` : ""}
      ${s.warnings && s.warnings.length ? `<div class="notice warn">${s.warnings.map(esc).join("<br>")}</div>` : ""}
      ${h.review ? `<a class="glass callout" href="#/queue">${I.hand}<span><strong>${plural(h.review, "title is", "titles are")} waiting for your OK</strong><span class="small muted">Compare before and after, then swap them in</span></span>${I.chev}</a>` : ""}
      ${scanning}
      ${h.job ? `<h2>Working on now</h2><div class="req2">${poster(h.job)}<div class="rbody"><div class="rtop"><span class="t">${nameOf(h.job)}</span>${spill(PILL[h.job.stage], stageName(h.job))}</div><div class="s">${sz(h.job.size)} to start with${h.job.tracks ? `. ${esc(h.job.tracks)}` : ""}</div>${tracker(h.job.stage, h.job.tidy)}${liveBar(h.job, L)}</div></div>`
    : `<div class="pstate idle"><span class="sd ${h.paused ? "attention" : "searching"}"></span><strong>${esc(L.idle || "Getting ready")}</strong>${!h.auto && h.files ? `<span class="b">Automatic mode is off. You can turn it on in <a href="#/settings/convert">Settings</a> once you've tried a few.</span>` : ""}</div>`}
      ${h.startedEarly ? `<p class="small muted">Started early. Your normal hours take over again at ${String(h.from).padStart(2, "0")}:00. <button class="btn sm" id="norun">Go back to them now</button></p>` : ""}
      ${h.files ? `<h2>Your library</h2><div class="split" aria-hidden="true">${["convert", "tidy", "leave", "look"].map((k) => (A[k].size ? `<i class="${k}" style="flex:${A[k].size / h.total}"></i>` : "")).join("")}</div>
      <div class="rstats g4">${[["convert", "pending"], ["tidy", "tidy"], ["leave", "completed"], ["look", "look"]].map(([k, c]) => `<a class="rstat ${c}" href="#/library?show=${k}"><span class="k"><i></i>${VERDICT[k][1]}</span><span class="n">${nf(A[k].count)}</span><span class="d">${sz(A[k].size)}</span></a>`).join("")}</div>
      <div class="twocol"><section><h2>What it's made of</h2><div class="glass rows">${h.kinds.slice(0, 7).map((k) => `<div><span>${esc(k.name)}</span><span class="dim">${nf(k.count)} · ${sz(k.size)}</span></div>`).join("")}<div><span>No English sound</span><a href="#/library?show=noenglish">${nf(h.noEnglish)}</a></div><div><span>No English subtitles</span><a href="#/library?show=nosubs">${nf(h.noSubs)}</a></div><div><span>No track that suits TV speakers</span><a href="#/library?show=dolby">${nf(h.noDolby)}</a></div><div><span>Originals being kept</span><span class="dim">${sz(h.held)}</span></div></div></section>
      <section><h2>Next in line</h2><div class="glass rows">${h.next.length ? h.next.map((n) => `<div><span class="ell">${nameOf(n)}</span><span class="dim">about ${sz(n.saving)}</span></div>`).join("") + (h.nextCount > h.next.length ? `<div><a href="#/library?show=todo">See all ${nf(h.nextCount)}</a><span></span></div>` : "") : `<div><span class="muted">There's nothing to do right now.</span></div>`}</div></section></div>` : ""}`;
    act(qs("#scan"), "One moment…", async () => { await api("/scan", { method: s.running ? "DELETE" : "POST", body: s.running ? undefined : {} }); last = ""; setTimeout(draw, 300); });
    act(qs("#gobtn", box), "One moment…", async () => { await go[3](); last = ""; setTimeout(draw, 600); });
    act(qs("#norun"), "One moment…", async () => { await api("/run", { method: "POST", body: { on: false } }); toast("Back to your normal hours. Anything under way will finish", "ok"); last = ""; setTimeout(draw, 600); });
  };
  every(draw, 2000);
}

// ---------- library ----------
function pageLibrary(main, params) {
  const st = { show: params.has("show") ? params.get("show") : "todo", type: "", sort: "saving", q: "", page: 0 };
  main.innerHTML = `<div class="page-head"><div><h1>Library</h1><div class="muted">What Shrinkarr would do with each file, and why.</div></div></div>
    <div class="chips">${[["todo", "To do"], ["convert", "Worth converting"], ["tidy", "Extra tracks"], ["leave", "Leave alone"], ["look", "Needs a look"], ["noenglish", "No English sound"], ["nosubs", "No English subtitles"], ["unlabelled", "Unlabelled sound"], ["dolby", "No TV-friendly sound"], ["", "Everything"]].map(([k, l]) => `<button class="chip ${k === st.show ? "on" : ""}" data-show="${k}">${l}</button>`).join("")}</div>
    <div class="ltools"><input type="search" id="q" placeholder="Search" aria-label="Search the library"><select id="type" aria-label="Films or TV"><option value="">Films and TV</option><option value="movie">Films</option><option value="tv">TV</option></select>
    <select id="sort" aria-label="Sort by"><option value="saving">Biggest saving</option><option value="size">Largest</option><option value="name">Name</option></select></div>
    <div id="bulk"></div><div id="list" class="list"></div><div class="pager" id="pager"></div>`;
  let turn = 0;
  const load = async () => {
    const me = ++turn;
    let r;
    try { r = await api("/library?" + new URLSearchParams(st)); } catch (e) { qs("#list").innerHTML = `<div class="notice error">${esc(e.message)}</div>`; return; }
    if (me !== turn || !qs("#list")) return;
    st.page = Math.max(r.page, 0);
    qs("#list").innerHTML = r.rows.length ? r.rows.map((f, i) => `<button class="lrow" data-i="${i}">${poster(f)}<span class="lmain"><span class="t">${nameOf(f)}</span><span class="s">${esc(f.reason)}</span><span class="small dim">${esc([f.res, f.codec, f.info.hdr, f.sound].filter(Boolean).join(" · "))}</span></span>
      <span class="lsize"><b>${sz(f.size)}</b>${(f.action === "convert" || f.action === "tidy") && f.saving > 5e6 ? `<span class="save">about ${sz(f.saving)} less</span>` : spill(VERDICT[f.action][0], f.never ? "Never touch" : VERDICT[f.action][1])}</span></button>`).join("") : `<div class="empty"><p>${st.q ? "Nothing matches that." : "Nothing here."}</p></div>`;
    const all = ["todo", "convert", "tidy"].includes(st.show) && r.total > 1;
    qs("#bulk").innerHTML = all ? `<div class="glass hset bulk"><span><strong>${plural(r.total, "file")}</strong> <span class="muted">${st.q ? "match your search" : "in this list"}</span></span><button class="btn sm primary" id="doall">Do them all</button></div>` : "";
    act(qs("#doall"), "Counting…", () => addAll({ show: st.show, q: st.q, type: st.type }));
    qsa("[data-i]", qs("#list")).forEach((b) => { b.onclick = () => fileBox(r.rows[+b.dataset.i], load); });
    qs("#pager").innerHTML = r.pages > 1 ? `<button class="btn sm" id="pp" ${st.page ? "" : "disabled"}>Previous</button><span class="small muted">Page ${st.page + 1} of ${r.pages} · ${nf(r.total)} files</span><button class="btn sm" id="pn" ${st.page + 1 < r.pages ? "" : "disabled"}>Next</button>` : r.total ? `<span class="small muted">${plural(r.total, "file")}</span>` : "";
    if (qs("#pp")) { qs("#pp").onclick = () => { st.page--; load(); window.scrollTo(0, 0); }; qs("#pn").onclick = () => { st.page++; load(); window.scrollTo(0, 0); }; }
  };
  qsa("[data-show]").forEach((b) => { b.onclick = () => { st.show = b.dataset.show; st.page = 0; qsa("[data-show]").forEach((x) => x.classList.toggle("on", x === b)); load(); }; });
  let t; qs("#q").oninput = (e) => { clearTimeout(t); t = setTimeout(() => { st.q = e.target.value; st.page = 0; load(); }, 250); };
  qs("#type").onchange = (e) => { st.type = e.target.value; st.page = 0; load(); };
  qs("#sort").onchange = (e) => { st.sort = e.target.value; st.page = 0; load(); };
  load();
}

// addAll asks first, then queues a whole group of files.
async function addAll(pick) {
  const n = await api("/bulk/add", { method: "POST", body: { ...pick, dry: true } });
  if (!n.count) { toast("There's nothing there to add"); return; }
  if (!(await ask(`Add ${plural(n.count, "file")}?`, `${n.total > n.count ? `That's the first ${nf(n.count)} of ${nf(n.total)}, biggest savings first. ` : ""}About ${sz(n.saving)} to save. They're done one at a time, starting straight away, whatever your hours say.`, "Add them"))) return;
  const r = await api("/bulk/add", { method: "POST", body: pick });
  toast(`Added ${plural(r.count, "file")}`, "ok");
  location.hash = "#/queue";
}

const kv = (k, v) => (v ? `<div><span>${k}</span><span>${v}</span></div>` : "");
function fileBox(f, after) {
  const tidy = f.action === "tidy", can = !f.jobId && !f.info.err && (tidy || !f.info.hdr && !f.info.interlaced && !f.info.ours && f.res !== "4K");
  const se = f.app === "sonarr" && /^S(\d+)E/.exec(f.label || ""), show = f.app === "sonarr" && f.arrId && !f.never;
  const m = modal(`<h2>${nameOf(f)}</h2><p>${spill(VERDICT[f.action][0], VERDICT[f.action][1])}</p><p class="muted">${esc(f.reason)}.</p>
    <div class="rows plain">${kv("Size", sz(f.size))}${f.action === "convert" || tidy ? kv("Rough guess after", sz(f.estSize)) : ""}${kv("Picture", esc([f.res, f.codec, f.info.hdr, f.mbps ? f.mbps.toFixed(1) + " Mbps" : ""].filter(Boolean).join(" · ")))}${kv("Sound", esc(f.sound))}${kv("Subtitles", f.info.subs ? plural(f.info.subs.length, "track") : "None in the file")}${f.action === "convert" && f.tracks ? kv("Tracks", esc(f.tracks)) : ""}${f.needsDolby ? kv("TV speakers", "A Dolby Digital Plus track gets added if it's converted") : ""}</div>
    ${f.noEnglish ? `<div class="notice warn">None of the sound is in English.${f.copyNote ? ` ${esc(f.copyNote)}.` : ""}${f.arrId ? `<div class="row" style="margin-top:10px"><button class="btn sm" data-find="copy">Ask ${f.app === "sonarr" ? "Sonarr" : "Radarr"} for an English copy</button></div>` : ""}</div>` : ""}
    ${f.unlabelled ? `<div class="notice info">The sound isn't labelled with a language, so it's left as it is.</div>` : ""}
    ${f.noSubs ? `<div class="notice info">There are no English subtitles.${f.subNote ? ` ${esc(f.subNote)}.` : ""}<div class="row" style="margin-top:10px"><button class="btn sm" data-find="subs">Get them with Plex</button></div></div>` : f.subNote ? `<p class="small dim">${esc(f.subNote)}.</p>` : ""}
    ${show ? `<div class="row" id="more">${se ? `<button class="btn sm" data-group="${+se[1]}">All of season ${+se[1]}</button>` : ""}<button class="btn sm" data-group="-1">The whole show</button></div>` : ""}
    <p class="small dim path">${esc(f.path)}</p>
    <div class="foot"><button class="btn" id="nev">${f.never ? "Allow again" : "Never touch"}</button>${can && !f.never ? `<button class="btn primary" id="conv">${tidy ? "Remove extra tracks" : f.action === "convert" ? "Test and convert" : "Try it anyway"}</button>` : f.jobId ? `<a class="btn primary" href="#/queue">In the queue</a>` : ""}</div>`);
  qsa("[data-find]", m.el).forEach((b) => act(b, "Asking…", async () => { const r = await api("/file/find", { method: "POST", body: { path: f.path, what: b.dataset.find } }); toast(r.note, "ok"); m.close(); after(); }));
  qsa("[data-group]", m.el).forEach((b) => act(b, "Counting…", () => addAll({ show: "todo", app: f.app, arrId: f.arrId, season: +b.dataset.group })));
  act(qs("#nev", m.el), "Saving…", async () => { await api("/file/never", { method: "POST", body: { path: f.path, on: !f.never } }); m.close(); after(); });
  act(qs("#conv", m.el), "Adding…", async () => { await api("/jobs", { method: "POST", body: { path: f.path } }); m.close(); toast("Added to the queue", "ok"); location.hash = "#/queue"; });
}

// ---------- queue ----------
function scoreLine(j) {
  const b = j.test && j.test.best;
  const f = j.finished;
  if (f) return `<div class="scores"><span><b>${f.vmaf.toFixed(1)}</b> picture score</span><span><b>${f.low.toFixed(1)}</b> in the worst place</span><span>Compared in ${plural(f.spots, "place")}</span>${b ? `<span><b>${Math.round(b.detail)}%</b> of fine detail kept</span>` : ""}</div>`;
  return b ? `<div class="scores"><span><b>${b.vmaf.toFixed(1)}</b> picture score</span><span><b>${b.worst.toFixed(1)}</b> in the worst moments</span><span><b>${Math.round(b.detail)}%</b> of fine detail kept</span></div>` : "";
}

function pageQueue(main) {
  main.innerHTML = `<div class="page-head"><div><h1>Queue</h1><div class="muted">Nothing in your library changes until a file has been checked and swapped in.</div></div></div><div id="qtop"></div><div id="q" class="list"></div>`;
  const box = qs("#q");
  let last = "";
  const draw = async () => {
    let r;
    try { r = await api("/jobs"); } catch (e) { box.innerHTML = `<div class="notice error">${esc(e.message)}</div>`; return; }
    if (!box.isConnected || qs(".btn:disabled", box)) return;
    setBadge(r.review);
    const key = JSON.stringify(r);
    if (key === last) return;
    last = key;
    qs("#qtop").innerHTML = r.review > 1 || r.waiting > 1 ? `<div class="glass hset bulk"><span class="muted">${[r.review ? `${nf(r.review)} waiting for your OK` : "", r.waiting ? `${nf(r.waiting)} still to start` : ""].filter(Boolean).join(" · ")}</span><span class="row">${r.waiting > 1 ? `<button class="btn sm" id="clr">Clear the queue</button>` : ""}${r.review > 1 ? `<button class="btn sm primary" id="okall">OK all ${nf(r.review)}</button>` : ""}</span></div>` : "";
    act(qs("#okall"), "One moment…", async () => {
      const del = (await api("/settings")).deleteNow;
      if (!(await ask(`Swap in all ${nf(r.review)}?`, `Every one has passed its checks.${del ? " Their originals are deleted once your other apps have seen the new files. There's no undo." : ""}`, "Swap them in"))) return;
      const n = await api("/bulk/approve", { method: "POST", body: {} }); toast(`Swapping in ${plural(n.count, "title")}`, "ok"); last = ""; setTimeout(draw, 500);
    });
    act(qs("#clr"), "One moment…", async () => {
      if (!(await ask("Clear the queue?", "Takes out everything that hasn't started. Nothing happens to your files, and automatic mode can still pick them later.", "Clear it"))) return;
      const n = await api("/bulk/clear", { method: "POST", body: {} }); toast(`Took out ${plural(n.count, "file")}`, "ok"); last = ""; setTimeout(draw, 300);
    });
    box.innerHTML = r.jobs.length ? r.jobs.map((j) => {
      const live = r.live.jobId === j.id, rev = j.stage === "review";
      return `<div class="req2" data-id="${j.id}">${poster(j)}<div class="rbody"><div class="rtop"><span class="t">${nameOf(j)}</span>${spill(PILL[j.stage], rev && j.approved ? "Ready to swap" : stageName(j))}</div>
        <div class="s">${rev || j.newSize ? `${sz(j.size)} → <b class="save">${sz(j.newSize)}</b>, ${pct(j.newSize, j.size)}% smaller` : `${sz(j.size)} · ${j.manual ? "added by you" : "picked automatically"}`}</div>${j.tracks ? `<div class="small dim">${esc(j.tracks)}${j.tidy ? ". The picture isn't touched" : ""}</div>` : ""}
        ${tracker(j.stage, j.tidy)}${liveBar(j, r.live)}${rev ? scoreLine(j) : ""}${j.note ? `<div class="pstate"><span class="b">${esc(j.note)}</span></div>` : ""}
        <div class="racts">${live ? `<button class="btn sm danger" data-a="stop">Stop</button>` : ""}${j.stage === "waiting" && !live ? `<button class="btn sm" data-a="discard">Remove</button><button class="btn sm" data-a="next">Do this next</button>` : ""}${rev ? `${j.test && j.test.frames ? `<button class="btn sm" data-cmp>Compare</button>` : ""}<button class="btn sm" data-a="discard">Keep the original</button>${j.approved ? "" : `<button class="btn sm primary" data-a="approve">Swap it in</button>`}` : ""}</div></div></div>`;
    }).join("") + (r.more ? `<p class="muted center-t">and ${nf(r.more)} more</p>` : "") : `<div class="empty"><p>The queue's empty.</p><a class="btn primary" href="#/library?show=todo">Find something to convert</a></div>`;
    qsa("[data-id]", box).forEach((el) => {
      const j = r.jobs.find((x) => x.id === +el.dataset.id), c = qs("[data-cmp]", el);
      if (c) c.onclick = () => compare(j, draw);
      qsa("[data-a]", el).forEach((b) => act(b, "One moment…", async () => { await doJob(j, b.dataset.a); last = ""; setTimeout(draw, 200); }));
    });
  };
  every(draw, 2000);
}

async function doJob(j, a) {
  const gone = a === "approve" && !j.foreign && (await api("/settings")).deleteNow;
  const q = { approve: gone && ["Swap it in?", "The original is deleted once your other apps have seen the new file. There's no undo.", "Swap it in"], stop: ["Stop this conversion?", "The original stays as it is.", "Stop", true], undo: ["Put the original back?", "The smaller version is deleted, and this title gets marked Never touch.", "Put it back", true], "delete-original": ["Delete the original now?", "You won't be able to undo this one. The smaller version stays.", "Delete original", true] }[a];
  if (q && !(await ask(...q))) return;
  const r = await api(`/jobs/${j.id}/${a}`, { method: "POST", body: {} });
  toast(r.waiting ? r.waiting + ". It'll swap by itself when it can" : { approve: "Swapped in", undo: "The original is back", discard: "Kept the original", stop: "Stopped", "delete-original": "Original deleted", retry: "Back in the queue", next: "It's next", dismiss: "Left alone" }[a], "ok");
}

function compare(j, after) {
  const n = j.test.frames, clip = (w) => `/api/v1/jobs/${j.id}/picture/${w}.mp4`, src = (w, i) => `/api/v1/jobs/${j.id}/picture/${w}${i}.jpg`;
  let i = 0;
  const m = modal(`<div class="cmphead"><h2>${nameOf(j)}</h2><span class="muted">${sz(j.size)} → ${sz(j.newSize)}</span></div>
    ${j.clips ? `<div class="tabs" id="kind"><button data-m="0" class="on">Pictures</button><button data-m="1">Play it</button></div>` : ""}
    <div id="vids" hidden><video id="vid" playsinline controls preload="metadata"></video><div class="row between cmpfoot"><div class="tabs"><button data-v="before">Before</button><button data-v="after" class="on">After</button></div><span class="small muted">10 seconds, with sound. Repacked to play here, so judge fine grain by the pictures.</span></div></div>
    <div id="pics"><div class="cmp" id="cmp"><img id="ca" alt="After"><img id="cb" alt="Before"><span class="tag l">Before</span><span class="tag r">After</span><input type="range" min="0" max="100" value="50" aria-label="Slide between before and after"></div>
    <div class="row between cmpfoot"><div class="tabs">${Array.from({ length: n }, (_, k) => `<button data-k="${k}">${k + 1}</button>`).join("")}</div><label class="check"><input type="checkbox" id="zoom"> Actual size</label></div></div>${scoreLine(j)}
    <div class="foot"><button class="btn" id="no">Keep the original</button><button class="btn primary" id="yes">Swap it in</button></div>`, { wide: true });
  const vid = qs("#vid", m.el);
  qsa("[data-m]", m.el).forEach((b) => { b.onclick = () => {
    const play = b.dataset.m === "1";
    qsa("[data-m]", m.el).forEach((x) => x.classList.toggle("on", x === b));
    qs("#vids", m.el).hidden = !play; qs("#pics", m.el).hidden = play;
    if (play) { if (!vid.src) vid.src = clip("after"); vid.play().catch(() => {}); } else vid.pause();
  }; });
  // Switching keeps your place, so the same moment can be seen both ways.
  qsa("[data-v]", m.el).forEach((b) => { b.onclick = () => {
    const at = vid.currentTime, on = !vid.paused;
    qsa("[data-v]", m.el).forEach((x) => x.classList.toggle("on", x === b));
    vid.src = clip(b.dataset.v);
    vid.onloadedmetadata = () => { vid.currentTime = at; if (on) vid.play().catch(() => {}); };
  }; });
  const el = qs("#cmp", m.el), slide = qs("input", el);
  const cut = () => { el.style.setProperty("--x", slide.value + "%"); };
  const show = (k) => { i = k; qs("#ca", el).src = src("after", i); qs("#cb", el).src = src("before", i); qsa("[data-k]", m.el).forEach((b) => b.classList.toggle("on", +b.dataset.k === i)); };
  slide.oninput = cut; cut(); show(0);
  qsa("[data-k]", m.el).forEach((b) => { b.onclick = () => show(+b.dataset.k); });
  qs("#zoom", m.el).onchange = (e) => el.classList.toggle("zoom", e.target.checked);
  act(qs("#yes", m.el), "Swapping…", async () => { await doJob(j, "approve"); m.close(); after(); });
  act(qs("#no", m.el), "One moment…", async () => { await doJob(j, "discard"); m.close(); after(); });
}

// ---------- history ----------
function pageHistory(main, params) {
  let bad = params.get("show") === "problems";
  main.innerHTML = `<div class="page-head"><div><h1>History</h1><div class="muted">Everything that's been done. You can undo a swap while the original is still being kept.</div></div></div><div class="chips"><button class="chip" data-h="">Everything</button><button class="chip" data-h="1">Problems</button></div><div id="htop"></div><div id="h" class="list"></div>`;
  qsa("[data-h]").forEach((b) => { b.onclick = () => { bad = !!b.dataset.h; draw(); }; });
  const draw = async () => {
    const box = qs("#h"); let r;
    try { r = await api("/jobs?show=" + (bad ? "problems" : "history")); } catch (e) { box.innerHTML = `<div class="notice error">${esc(e.message)}</div>`; return; }
    if (!box) return;
    qsa("[data-h]").forEach((b) => { b.classList.toggle("on", !!b.dataset.h === bad); if (b.dataset.h) b.textContent = r.problems ? `Problems (${nf(r.problems)})` : "Problems"; });
    const failed = bad ? r.jobs.filter((j) => j.stage === "failed").length : 0;
    qs("#htop").innerHTML = failed > 1 ? `<div class="glass hset bulk"><span class="muted">${plural(failed, "title")} didn't work</span><span class="row"><button class="btn sm" id="dis">Leave them all alone</button><button class="btn sm primary" id="again">Try all again</button></span></div>` : "";
    act(qs("#again"), "Adding…", async () => { const n = await api("/bulk/retry", { method: "POST", body: {} }); toast(`${plural(n.count, "title")} back in the queue`, "ok"); location.hash = "#/queue"; });
    act(qs("#dis"), "One moment…", async () => { await api("/bulk/dismiss", { method: "POST", body: {} }); draw(); });
    box.innerHTML = r.jobs.length ? r.jobs.map((j) => `<div class="req2" data-id="${j.id}">${poster(j)}<div class="rbody"><div class="rtop"><span class="t">${nameOf(j)}</span>${spill(PILL[j.stage], STAGE_NOW[j.stage])}</div>
      <div class="s">${j.stage === "done" ? `${sz(j.size)} → <b class="save">${sz(j.newSize)}</b>, ${pct(j.newSize, j.size)}% smaller${j.tracks ? `. ${esc(j.tracks)}` : ""}` : esc(j.note || "")}</div>
      <div class="small dim">${when(j.ended)}${j.seconds ? ` · ${j.tidy ? "tidied" : "converted"} in ${esc(mins(j.seconds))}` : ""}${j.method ? ` · ${j.method === "intel" ? "Intel chip" : "software"}` : ""}${j.stage === "done" && !j.held ? " · original deleted" : ""}${j.held && new Date(j.holdUntil) < new Date() ? " · original goes once your apps have seen the new file" : j.held ? ` · original kept until ${new Date(j.holdUntil).toLocaleDateString("en-GB", { day: "numeric", month: "short" })}` : ""}</div>
      ${j.warning ? `<div class="pstate bad"><span>${esc(j.warning)}</span></div>` : ""}
      <div class="racts">${j.held ? `<button class="btn sm" data-a="delete-original">Delete original now</button><button class="btn sm" data-a="undo">Undo</button>` : ""}${["failed", "left"].includes(j.stage) ? `<button class="btn sm" data-a="retry">Try again</button>` : ""}${bad && j.stage === "failed" ? `<button class="btn sm" data-a="dismiss">Leave it alone</button>` : ""}</div></div></div>`).join("") : `<div class="empty"><p>${bad ? "No problems." : "Nothing yet."}</p></div>`;
    qsa("[data-id]", box).forEach((el) => qsa("[data-a]", el).forEach((b) => act(b, "One moment…", async () => { await doJob(r.jobs.find((x) => x.id === +el.dataset.id), b.dataset.a); if (b.dataset.a === "retry") location.hash = "#/queue"; else draw(); })));
  };
  draw();
}
