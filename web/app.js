/* localBuffer UI — plain ES2020, no build step, no dependencies. */
(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const api = (path, opts) => fetch(path, { credentials: "same-origin", ...opts });

  const state = {
    room: roomFromPath(),
    items: [],
    online: 0,
    stats: null,
    config: null,
    pending: new Map(), // client-side cards for uploads in flight
    es: null,
  };

  function roomFromPath() {
    const m = location.pathname.match(/^\/r\/([^/]+)/);
    return m ? decodeURIComponent(m[1]).toLowerCase() : "main";
  }

  /* ---------- device identity ------------------------------------------ */

  const ADJECTIVES = ["swift", "calm", "bright", "quiet", "amber", "cobalt", "violet", "brisk", "lucky", "warm"];
  const NOUNS = ["falcon", "otter", "maple", "comet", "harbor", "lantern", "pebble", "willow", "ember", "cedar"];

  function deviceName() {
    let name = localStorage.getItem("lb-device");
    if (!name) {
      const pick = (a) => a[Math.floor(Math.random() * a.length)];
      name = `${pick(ADJECTIVES)}-${pick(NOUNS)}`;
      localStorage.setItem("lb-device", name);
    }
    return name;
  }

  /* ---------- formatting ------------------------------------------------ */

  function humanSize(bytes) {
    if (bytes === 0) return "0 B";
    if (!bytes) return "";
    const units = ["B", "KB", "MB", "GB", "TB"];
    const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)));
    const value = bytes / Math.pow(1024, i);
    return `${value >= 100 || i === 0 ? Math.round(value) : value.toFixed(1)} ${units[i]}`;
  }

  function timeAgo(iso) {
    const secs = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000);
    if (secs < 10) return "just now";
    if (secs < 60) return `${Math.floor(secs)}s ago`;
    if (secs < 3600) return `${Math.floor(secs / 60)}m ago`;
    if (secs < 86400) return `${Math.floor(secs / 3600)}h ago`;
    return `${Math.floor(secs / 86400)}d ago`;
  }

  function expiryLabel(item) {
    if (item.pinned) return "kept";
    if (!item.expiresAt) return "";
    const mins = (new Date(item.expiresAt).getTime() - Date.now()) / 60000;
    if (mins <= 0) return "expiring";
    if (mins < 60) return `expires in ${Math.ceil(mins)}m`;
    if (mins < 60 * 48) return `expires in ${Math.round(mins / 60)}h`;
    return `expires in ${Math.round(mins / 1440)}d`;
  }

  function icon(name, cls = "ic") {
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("class", cls);
    const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
    use.setAttribute("href", `#i-${name}`);
    svg.appendChild(use);
    return svg;
  }

  /* ---------- toasts ---------------------------------------------------- */

  function toast(message, { error = false, action = null, timeout = 4000 } = {}) {
    const el = document.createElement("div");
    el.className = "toast" + (error ? " err" : "");
    el.append(document.createTextNode(message));
    if (action) {
      const btn = document.createElement("button");
      btn.textContent = action.label;
      btn.onclick = () => { el.remove(); action.run(); };
      el.append(btn);
    }
    $("toasts").append(el);
    setTimeout(() => el.remove(), timeout);
    return el;
  }

  /* ---------- rendering ------------------------------------------------- */

  const URL_RE = /(https?:\/\/[^\s<>"']+)/g;

  // Builds a text block with clickable links, using DOM nodes only so nothing
  // from the buffer is ever parsed as HTML.
  function textBlock(text) {
    const pre = document.createElement("pre");
    pre.className = "item-text";
    let last = 0;
    for (const match of text.matchAll(URL_RE)) {
      if (match.index > last) pre.append(text.slice(last, match.index));
      const a = document.createElement("a");
      a.href = match[0];
      a.textContent = match[0];
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      pre.append(a);
      last = match.index + match[0].length;
    }
    pre.append(text.slice(last));
    return pre;
  }

  function actionButton(iconName, title, onClick, extraClass = "") {
    const b = document.createElement("button");
    b.className = "icon-btn " + extraClass;
    b.title = title;
    b.setAttribute("aria-label", title);
    b.append(icon(iconName));
    b.onclick = onClick;
    return b;
  }

  function flashDone(button) {
    const original = button.firstChild;
    button.replaceChildren(icon("check"));
    button.classList.add("done");
    setTimeout(() => {
      button.replaceChildren(original);
      button.classList.remove("done");
    }, 1200);
  }

  async function copyItem(item, button) {
    let text = item.text;
    if (item.kind === "file") {
      text = new URL(rawURL(item, true), location.href).href;
    } else if (item.truncated) {
      text = await (await api(rawURL(item))).text();
    }
    try {
      await navigator.clipboard.writeText(text);
      flashDone(button);
    } catch {
      // Clipboard access needs a secure context; fall back to a selection.
      const ta = document.createElement("textarea");
      ta.value = text;
      document.body.append(ta);
      ta.select();
      const ok = document.execCommand("copy");
      ta.remove();
      ok ? flashDone(button) : toast("Could not copy — select the text manually", { error: true });
    }
  }

  const rawURL = (item, download = false) =>
    `/api/items/${encodeURIComponent(item.id)}/raw${download ? "?dl=1" : ""}`;

  function previewBlock(item) {
    const wrap = document.createElement("div");
    wrap.className = "item-preview";
    const mime = item.mime || "";
    if (mime.startsWith("image/")) {
      const img = document.createElement("img");
      img.src = rawURL(item);
      img.alt = item.name || "image";
      img.loading = "lazy";
      img.onclick = () => openViewer(item);
      wrap.append(img);
    } else if (mime.startsWith("video/")) {
      const v = document.createElement("video");
      v.src = rawURL(item);
      v.controls = true;
      v.preload = "metadata";
      wrap.append(v);
    } else if (mime.startsWith("audio/")) {
      const a = document.createElement("audio");
      a.src = rawURL(item);
      a.controls = true;
      a.preload = "metadata";
      wrap.append(a);
    } else {
      return null;
    }
    return wrap;
  }

  function itemCard(item) {
    const li = document.createElement("li");
    li.className = "item" + (item.pinned ? " pinned" : "");
    li.dataset.id = item.id;

    const isImage = (item.mime || "").startsWith("image/");
    const thumb = document.createElement("div");
    thumb.className = "item-icon";
    if (isImage) {
      const img = document.createElement("img");
      img.src = rawURL(item);
      img.alt = "";
      img.loading = "lazy";
      thumb.append(img);
    } else {
      thumb.append(icon(item.kind === "text" ? "text" : "file", "ic ic-lg"));
    }

    const main = document.createElement("div");
    main.className = "item-main";

    const head = document.createElement("div");
    head.className = "item-head";
    const title = document.createElement("span");
    title.className = "item-title";
    title.textContent = item.kind === "text"
      ? (item.text.split("\n").find((l) => l.trim()) || "text").slice(0, 90)
      : item.name;
    head.append(title);

    const actions = document.createElement("div");
    actions.className = "item-actions";
    actions.append(actionButton("copy", item.kind === "text" ? "Copy text" : "Copy link",
      (e) => copyItem(item, e.currentTarget)));
    actions.append(actionButton("download", "Download", () => {
      const a = document.createElement("a");
      a.href = rawURL(item, true);
      a.download = item.name || "note.txt";
      a.click();
    }));
    actions.append(actionButton("pin", item.pinned ? "Unpin (allow expiry)" : "Pin (keep forever)",
      () => togglePin(item), item.pinned ? "on" : ""));
    actions.append(actionButton("trash", "Delete", () => removeItem(item), "danger"));
    head.append(actions);

    const meta = document.createElement("div");
    meta.className = "item-meta";
    const parts = [timeAgo(item.createdAt)];
    if (item.from) parts.push(`from ${item.from}`);
    if (item.size) parts.push(humanSize(item.size));
    const exp = expiryLabel(item);
    if (exp) parts.push(exp);
    parts.forEach((p, i) => {
      if (i) meta.append(Object.assign(document.createElement("span"), { className: "sep", textContent: "·" }));
      meta.append(Object.assign(document.createElement("span"), { textContent: p }));
    });

    main.append(head, meta);

    if (item.kind === "text") {
      const block = textBlock(item.truncated ? item.text + "\n…" : item.text);
      main.append(block);
    } else if (item.inline) {
      const preview = previewBlock(item);
      if (preview) main.append(preview);
    }

    li.append(thumb, main);
    return li;
  }

  function pendingCard(job) {
    const li = document.createElement("li");
    li.className = "item uploading";
    const thumb = document.createElement("div");
    thumb.className = "item-icon";
    thumb.append(icon("image", "ic ic-lg"));

    const main = document.createElement("div");
    main.className = "item-main";
    const head = document.createElement("div");
    head.className = "item-head";
    head.append(Object.assign(document.createElement("span"), { className: "item-title", textContent: job.name }));
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = `uploading · ${humanSize(job.loaded)} of ${humanSize(job.size)}`;
    const bar = document.createElement("div");
    bar.className = "progress";
    const fill = document.createElement("i");
    fill.style.width = `${job.size ? (job.loaded / job.size) * 100 : 0}%`;
    bar.append(fill);

    main.append(head, meta, bar);
    li.append(thumb, main);
    return li;
  }

  function render() {
    const list = $("items");
    list.replaceChildren();
    for (const job of state.pending.values()) list.append(pendingCard(job));
    for (const item of state.items) list.append(itemCard(item));

    const total = state.items.length;
    $("feed-count").textContent = total === 0 ? "Buffer" : `Buffer · ${total} item${total === 1 ? "" : "s"}`;
    const bits = [];
    bits.push(`${state.online} device${state.online === 1 ? "" : "s"} online`);
    if (state.stats) bits.push(`${humanSize(state.stats.bytes)} stored`);
    $("feed-meta").textContent = bits.join(" · ");
    $("empty").classList.toggle("hidden", total > 0 || state.pending.size > 0);
    $("room-name").textContent = state.room;
    document.title = total ? `(${total}) localBuffer · ${state.room}` : `localBuffer · ${state.room}`;

    const ttl = state.config?.ttlSeconds
      ? `items expire after ${Math.round(state.config.ttlSeconds / 3600)}h`
      : "items are kept until deleted";
    $("foot-stats").textContent = `${ttl} · max upload ${humanSize(state.config?.maxUpload || 0)}`;
  }

  /* ---------- server calls ---------------------------------------------- */

  async function loadItems() {
    const res = await api(`/api/items?room=${encodeURIComponent(state.room)}`);
    if (res.status === 401) return showLogin();
    const data = await res.json();
    applyState(data);
  }

  function applyState(data) {
    state.items = data.items || [];
    state.online = data.online || 0;
    state.stats = data.stats || null;
    render();
  }

  function connectEvents() {
    state.es?.close();
    const es = new EventSource(`/api/events?room=${encodeURIComponent(state.room)}`);
    state.es = es;
    es.addEventListener("state", (e) => {
      setStatus("live");
      applyState(JSON.parse(e.data));
    });
    es.onopen = () => setStatus("live");
    es.onerror = () => setStatus("down");
  }

  function setStatus(kind) {
    const el = $("status");
    el.className = "status " + kind;
    $("status-text").textContent = kind === "live" ? "live" : kind === "down" ? "reconnecting" : "connecting";
  }

  async function sendText(text) {
    if (!text.trim()) return;
    const res = await api(`/api/items?room=${encodeURIComponent(state.room)}`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Device": deviceName() },
      body: JSON.stringify({ text }),
    });
    if (res.status === 401) return showLogin();
    if (!res.ok) return toast((await res.json()).error || "Could not send", { error: true });
    return (await res.json()).items[0];
  }

  // One request per file so each card gets its own progress bar and a failure
  // never takes the whole batch down with it.
  function uploadFile(file) {
    const jobId = `up-${Math.random().toString(36).slice(2)}`;
    state.pending.set(jobId, { name: file.name, size: file.size, loaded: 0 });
    render();

    return new Promise((resolve) => {
      const xhr = new XMLHttpRequest();
      xhr.open("POST", `/api/items?room=${encodeURIComponent(state.room)}`);
      xhr.setRequestHeader("X-Device", deviceName());
      xhr.upload.onprogress = (e) => {
        const job = state.pending.get(jobId);
        if (job) { job.loaded = e.loaded; render(); }
      };
      xhr.onload = () => {
        state.pending.delete(jobId);
        if (xhr.status === 401) { showLogin(); }
        else if (xhr.status >= 400) {
          let msg = `Upload of ${file.name} failed`;
          try { msg = JSON.parse(xhr.responseText).error || msg; } catch { /* keep default */ }
          toast(msg, { error: true });
        }
        render();
        resolve();
      };
      xhr.onerror = () => {
        state.pending.delete(jobId);
        toast(`Upload of ${file.name} failed`, { error: true });
        render();
        resolve();
      };
      const form = new FormData();
      form.append("file", file, file.name || "pasted-file");
      xhr.send(form);
    });
  }

  async function uploadFiles(files) {
    const list = [...files];
    if (!list.length) return;
    const max = state.config?.maxUpload || 0;
    const tooBig = list.filter((f) => max > 0 && f.size > max);
    if (tooBig.length) {
      toast(`${tooBig[0].name} is larger than the ${humanSize(max)} limit`, { error: true });
    }
    for (const file of list.filter((f) => !tooBig.includes(f))) await uploadFile(file);
  }

  async function removeItem(item) {
    state.items = state.items.filter((i) => i.id !== item.id);
    render();
    const res = await api(`/api/items/${encodeURIComponent(item.id)}`, { method: "DELETE" });
    if (!res.ok) loadItems();
  }

  async function togglePin(item) {
    const res = await api(`/api/items/${encodeURIComponent(item.id)}/pin`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ pinned: !item.pinned }),
    });
    if (!res.ok) toast("Could not update the pin", { error: true });
  }

  /* ---------- dialogs --------------------------------------------------- */

  function showLogin() {
    const dlg = $("dlg-login");
    if (!dlg.open) dlg.showModal();
    $("login-password").focus();
  }

  $("login-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const password = $("login-password").value;
    const res = await api("/api/login", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ password }),
    });
    if (!res.ok) {
      const err = $("login-error");
      err.textContent = res.status === 429 ? "Too many attempts — wait a moment." : "Wrong password.";
      err.classList.remove("hidden");
      return;
    }
    $("dlg-login").close();
    $("login-password").value = "";
    boot();
  });

  async function openQR() {
    const dlg = $("dlg-qr");
    $("qr-token-row").classList.toggle("hidden", !state.config?.authRequired);
    await refreshQR();
    if (!dlg.open) dlg.showModal();
  }

  async function refreshQR() {
    const withToken = $("qr-token").checked;
    const res = await api(`/api/share?room=${encodeURIComponent(state.room)}&token=${withToken}`);
    if (!res.ok) return;
    const { urls } = await res.json();
    const select = $("qr-url");
    const previous = select.value;
    select.replaceChildren();
    for (const url of urls) {
      const opt = document.createElement("option");
      opt.value = url;
      // Tokens make the URL unreadable; show just the host in the picker.
      opt.textContent = url.split("?")[0];
      select.append(opt);
    }
    if (urls.includes(previous)) select.value = previous;
    paintQR();
  }

  function paintQR() {
    const url = $("qr-url").value;
    if (url) $("qr-img").src = `/api/qr?text=${encodeURIComponent(url)}`;
  }

  function openViewer(item) {
    const body = $("viewer-body");
    const img = document.createElement("img");
    img.src = rawURL(item);
    img.alt = item.name || "";
    body.replaceChildren(img);
    $("dlg-view").showModal();
  }

  async function openRooms() {
    $("room-input").value = state.room;
    const list = $("room-list");
    list.replaceChildren();
    try {
      const res = await api("/api/rooms");
      if (res.ok) {
        const { rooms } = await res.json();
        for (const room of rooms) {
          const li = document.createElement("li");
          const b = document.createElement("button");
          b.type = "button";
          b.textContent = `#${room.name} · ${room.items}`;
          b.onclick = () => switchRoom(room.name);
          li.append(b);
          list.append(li);
        }
      }
    } catch { /* the room list is a convenience, not a requirement */ }
    $("dlg-room").showModal();
    $("room-input").select();
  }

  function switchRoom(name) {
    const room = (name || "main").trim().toLowerCase().replace(/[^a-z0-9_-]/g, "-").slice(0, 40) || "main";
    $("dlg-room").close();
    if (room === state.room) return;
    state.room = room;
    history.pushState({}, "", `/r/${encodeURIComponent(room)}`);
    state.items = [];
    render();
    loadItems();
    connectEvents();
  }

  /* ---------- wiring ---------------------------------------------------- */

  function bindUI() {
    const input = $("text-input");
    const send = $("btn-send");

    input.addEventListener("input", () => { send.disabled = !input.value.trim(); });
    input.addEventListener("keydown", (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key === "Enter") { e.preventDefault(); send.click(); }
    });
    send.addEventListener("click", async () => {
      const text = input.value;
      input.value = "";
      send.disabled = true;
      const item = await sendText(text);
      if (!item) input.value = text; // put it back so nothing is lost
    });

    $("btn-attach").addEventListener("click", () => $("file-input").click());
    $("file-input").addEventListener("change", (e) => {
      uploadFiles(e.target.files);
      e.target.value = "";
    });

    // Paste anywhere: files upload immediately, text is sent with an undo.
    document.addEventListener("paste", async (e) => {
      if ($("dlg-login").open) return;
      const files = [...(e.clipboardData?.files || [])];
      if (files.length) {
        e.preventDefault();
        uploadFiles(files);
        return;
      }
      if (document.activeElement === input) return; // let the textarea do its job
      const text = e.clipboardData?.getData("text/plain");
      if (!text?.trim()) return;
      e.preventDefault();
      const item = await sendText(text);
      if (item) {
        toast("Text sent", { action: { label: "Undo", run: () => removeItem(item) } });
      }
    });

    // Drag and drop anywhere on the page.
    let dragDepth = 0;
    const overlay = $("drop-overlay");
    document.addEventListener("dragenter", (e) => {
      if (![...(e.dataTransfer?.types || [])].includes("Files")) return;
      dragDepth++;
      overlay.classList.add("on");
    });
    document.addEventListener("dragleave", () => {
      if (--dragDepth <= 0) { dragDepth = 0; overlay.classList.remove("on"); }
    });
    document.addEventListener("dragover", (e) => e.preventDefault());
    document.addEventListener("drop", (e) => {
      e.preventDefault();
      dragDepth = 0;
      overlay.classList.remove("on");
      if (e.dataTransfer?.files?.length) uploadFiles(e.dataTransfer.files);
    });

    $("btn-qr").addEventListener("click", openQR);
    $("btn-empty-qr").addEventListener("click", openQR);
    $("qr-url").addEventListener("change", paintQR);
    $("qr-token").addEventListener("change", refreshQR);
    $("qr-copy").addEventListener("click", async (e) => {
      try {
        await navigator.clipboard.writeText($("qr-url").value);
        flashDone(e.currentTarget.closest("button"));
      } catch { toast("Could not copy the link", { error: true }); }
    });

    $("btn-zip").addEventListener("click", () => {
      if (!state.items.length) return toast("Nothing to download yet");
      location.href = `/api/rooms/${encodeURIComponent(state.room)}/zip`;
    });

    $("btn-clear").addEventListener("click", async () => {
      if (!state.items.length) return;
      if (!confirm(`Clear #${state.room}? Pinned items are kept.`)) return;
      const res = await api(`/api/rooms/${encodeURIComponent(state.room)}/clear`, { method: "POST" });
      if (res.ok) {
        const { removed } = await res.json();
        toast(`Removed ${removed} item${removed === 1 ? "" : "s"}`);
      }
    });

    $("room-btn").addEventListener("click", openRooms);
    $("room-form").addEventListener("submit", (e) => {
      e.preventDefault();
      switchRoom($("room-input").value);
    });

    $("btn-theme").addEventListener("click", () => {
      const current = document.documentElement.getAttribute("data-theme");
      const preferDark = matchMedia("(prefers-color-scheme: dark)").matches;
      const next = current ? (current === "dark" ? "light" : "dark") : (preferDark ? "light" : "dark");
      document.documentElement.setAttribute("data-theme", next);
      localStorage.setItem("lb-theme", next);
    });

    $("btn-logout").addEventListener("click", async () => {
      await api("/api/logout", { method: "POST" });
      location.reload();
    });

    for (const btn of document.querySelectorAll("[data-close]")) {
      btn.addEventListener("click", () => btn.closest("dialog").close());
    }

    const device = $("device-name");
    device.value = deviceName();
    device.addEventListener("change", () => {
      const name = device.value.trim().slice(0, 40) || deviceName();
      localStorage.setItem("lb-device", name);
      device.value = name;
    });

    window.addEventListener("popstate", () => {
      state.room = roomFromPath();
      loadItems();
      connectEvents();
    });

    // Refresh relative timestamps without hammering the server.
    setInterval(() => { if (state.items.length) render(); }, 30000);

    // A tab that comes back from sleep may have missed events.
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "visible") loadItems();
    });
  }

  /* ---------- boot ------------------------------------------------------ */

  function applyTheme() {
    const saved = localStorage.getItem("lb-theme");
    if (saved) document.documentElement.setAttribute("data-theme", saved);
  }

  async function boot() {
    let config;
    try {
      config = await (await api("/api/config")).json();
    } catch {
      setStatus("down");
      toast("Cannot reach the server", { error: true });
      return;
    }
    state.config = config;

    if (config.authRequired && !config.authenticated) {
      $("app").classList.add("hidden");
      showLogin();
      return;
    }
    $("app").classList.remove("hidden");
    $("btn-logout").classList.toggle("hidden", !config.authRequired);
    setStatus("connecting");
    await loadItems();
    connectEvents();
  }

  applyTheme();
  bindUI();
  boot();
})();
