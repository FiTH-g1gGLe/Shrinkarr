// The app frame: start-up, menu, page routing and signing in.
"use strict";

async function boot() {
  clearTimers();
  try { state.status = await api("/status"); } catch (e) {
    $app.innerHTML = `<div class="center"><div class="glass wizard"><h1>Can't reach Shrinkarr</h1><p class="muted">${esc(e.message)}</p><button class="btn primary" id="again">Try again</button></div></div>`;
    qs("#again").onclick = boot;
    return;
  }
  const s = state.status;
  document.documentElement.dataset.accent = s.accent || "teal";
  document.documentElement.dataset.theme = s.theme || "navy";
  state.user = s.signedIn ? { username: s.username } : null;
  if (!s.hasAccount) return renderWizard("account");
  if (!state.user) return renderLogin();
  if (!s.setupComplete) return renderWizard("plex");
  renderShell();
  route();
}

window.addEventListener("hashchange", () => { if (state.user && state.status && state.status.setupComplete) route(); });

const PAGES = [["home", "Home", I.discover], ["library", "Library", RI.film], ["queue", "Queue", I.requests], ["history", "History", I.clock], ["settings", "Settings", I.settings]];

function renderShell() {
  const u = state.user.username;
  $app.innerHTML = `<div class="shell">
    <nav class="nav" aria-label="Main">
      <a href="#/home" class="brand" aria-label="Shrinkarr home">${LOCKUP(28)}</a>
      ${PAGES.map(([k, l, i]) => `<a class="item" data-page="${k}" href="#/${k}">${i}<span class="label">${l}</span>${k === "queue" ? `<span class="badge" id="qbadge" hidden></span>` : ""}</a>`).join("")}
      <div class="spacer"></div>
      <button class="item me" id="me"><span class="avatar initial">${esc(u.slice(0, 1).toUpperCase())}</span><span class="label"><span class="who">${esc(u)}</span><span class="role">Sign out</span></span></button>
    </nav>
    <main id="main"></main></div>`;
  qs("#me").onclick = async () => { if (await ask("Sign out?", "Conversions carry on in the background.", "Sign out")) signOut(); };
}

function route() {
  if (!qs("main")) renderShell();
  clearTimers();
  qsa(".modal-bg").forEach((m) => m.remove());
  window.scrollTo(0, 0);
  const [path, query] = location.hash.replace(/^#\/?/, "").split("?");
  const parts = path.split("/").filter(Boolean), page = parts[0] || "home";
  qsa(".nav a.item").forEach((a) => a.classList.toggle("active", a.dataset.page === page));
  const main = qs("main"), p = new URLSearchParams(query || "");
  ({ home: () => pageHome(main), library: () => pageLibrary(main, p), queue: () => pageQueue(main), history: () => pageHistory(main, p), settings: () => pageSettings(main, parts[1] || "general") }[page] || (() => pageHome(main)))();
}

const setBadge = (n) => { const b = qs("#qbadge"); if (b) { b.hidden = !n; b.textContent = n; b.title = "Waiting for your OK"; } };

// Plex sign-in in a pop-up window. path decides what it's for.
async function plexSignIn(btn, path, after) {
  const pop = window.open("about:blank", "plexauth", "width=620,height=720");
  busy(btn, true, "Waiting for Plex…");
  try {
    const pin = await api("/auth/plex/pin", { method: "POST", body: {} });
    if (pop) pop.location.href = pin.url; else window.open(pin.url, "_blank");
    for (const t = Date.now(); Date.now() - t < 180000;) {
      await new Promise((r) => setTimeout(r, 1500));
      const closed = pop && pop.closed;
      if ((await api(path, { method: "POST", body: { id: pin.id }, allow401: true })).done) { if (pop) pop.close(); await after(); return; }
      if (closed && Date.now() - t > 5000) throw new Error("The Plex window was closed before signing in.");
    }
    throw new Error("Plex sign-in timed out. Try again.");
  } catch (e) { if (pop && !pop.closed) pop.close(); toast(e.message, "error"); } finally { if (btn.isConnected) busy(btn, false); }
}

function renderLogin() {
  $app.innerHTML = `<div class="center"><div class="glass wizard login">
    <h1 class="brandhead">${LOCKUP(54)}</h1><div class="tag">Same show, less space.</div>
    <form id="f" class="signin-form"><label class="field"><span>Username</span><input type="text" id="u" autocomplete="username" autocapitalize="none" spellcheck="false" required></label>
    <label class="field"><span>Password</span><input type="password" id="p" autocomplete="current-password" required></label><div id="err"></div>
    <button class="btn primary wide" type="submit" id="go">Sign in</button></form>
    ${state.status.plexSignIn ? `<div class="or"><span>or</span></div><button class="btn plex wide" id="plex">${I.plex} Sign in with Plex</button>` : ""}</div></div>`;
  const pb = qs("#plex"); if (pb) pb.onclick = () => plexSignIn(pb, "/auth/plex/check", boot);
  qs("#f").onsubmit = async (e) => {
    e.preventDefault(); busy(qs("#go"), true, "Signing in…"); qs("#err").innerHTML = "";
    try { await api("/auth/login", { method: "POST", body: { username: qs("#u").value, password: qs("#p").value }, allow401: true }); await boot(); }
    catch (x) { qs("#err").innerHTML = `<div class="notice error">${esc(x.message)}</div>`; busy(qs("#go"), false); }
  };
  qs("#u").focus();
}

async function signOut() { await api("/auth/logout", { method: "POST", body: {} }).catch(() => {}); location.hash = ""; boot(); }
