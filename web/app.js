(() => {
  "use strict";

  const SHORT_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

  const bodyData = document.body.dataset;
  const botTimezone = bodyData.timezone || "UTC";
  const initialBotToday = bodyData.today || new Date().toISOString().slice(0, 10);
  const initialBotTodayTitle = bodyData.todayTitle || initialBotToday;
  const parsedServerNowMs = Number(bodyData.serverNowMs);
  const serverClockOffsetMs = Number.isFinite(parsedServerNowMs) && parsedServerNowMs > 0
    ? parsedServerNowMs - Date.now()
    : 0;

  const state = {
    usersById: new Map(),
    usingFallback: false,
    fallbackUserIds: [],
    lastStats: null,
    editingUserId: null,
    lastSyncedToday: initialBotToday,
  };

  // DOM references
  const els = {
    todayTitle: document.getElementById("today-title"),
    todayIso: document.getElementById("today-iso"),
    dailyOpsTodayTitle: document.getElementById("daily-ops-today-title"),

    healthPill: document.getElementById("health-pill"),
    readyPill: document.getElementById("ready-pill"),
    refreshHealthBtn: document.getElementById("refresh-health-btn"),

    createThreadBtn: document.getElementById("create-thread-btn"),
    threadResult: document.getElementById("thread-result"),
    sendRemindersBtn: document.getElementById("send-reminders-btn"),
    remindersResult: document.getElementById("reminders-result"),

    scanForm: document.getElementById("scan-history-form"),
    scanDate: document.getElementById("scan-date"),
    scanTodayBtn: document.getElementById("scan-today-btn"),
    scanYesterdayBtn: document.getElementById("scan-yesterday-btn"),
    scanBtn: document.getElementById("scan-history-btn"),
    scanResult: document.getElementById("scan-result"),

    statsForm: document.getElementById("stats-form"),
    statsPeriod: document.getElementById("stats-period"),
    statsDate: document.getElementById("stats-date"),
    loadStatsBtn: document.getElementById("load-stats-btn"),
    toggleRawStatsBtn: document.getElementById("toggle-raw-stats-btn"),
    postStatsBtn: document.getElementById("post-stats-btn"),
    statsPostResult: document.getElementById("stats-post-result"),
    statsError: document.getElementById("stats-error"),
    statsMeta: document.getElementById("stats-meta"),
    statsTitle: document.getElementById("stats-title"),
    statsRange: document.getElementById("stats-range"),
    statsTableWrap: document.getElementById("stats-table-wrap"),
    statsTbody: document.getElementById("stats-tbody"),
    statsEmpty: document.getElementById("stats-empty"),
    statsRawWrap: document.getElementById("stats-raw-wrap"),
    statsRawPre: document.getElementById("stats-raw-pre"),
    copyRawStatsBtn: document.getElementById("copy-raw-stats-btn"),

    refreshUsersBtn: document.getElementById("refresh-users-btn"),
    usersFallbackBanner: document.getElementById("users-fallback-banner"),
    usersFallbackTitle: document.getElementById("users-fallback-title"),
    usersFallbackBody: document.getElementById("users-fallback-body"),
    usersFallbackChips: document.getElementById("users-fallback-chips"),
    importFallbackBtn: document.getElementById("import-fallback-btn"),
    userForm: document.getElementById("user-form"),
    userIdInput: document.getElementById("user-id-input"),
    userNameInput: document.getElementById("user-name-input"),
    saveUserBtn: document.getElementById("save-user-btn"),
    cancelEditBtn: document.getElementById("cancel-edit-btn"),
    usersStatus: document.getElementById("users-status"),
    usersTableWrap: document.getElementById("users-table-wrap"),
    usersTbody: document.getElementById("users-tbody"),
    usersEmpty: document.getElementById("users-empty"),

    confirmDialog: document.getElementById("confirm-dialog"),
    confirmTitle: document.getElementById("confirm-title"),
    confirmMessage: document.getElementById("confirm-message"),
    confirmCancelBtn: document.getElementById("confirm-cancel-btn"),
    confirmOkBtn: document.getElementById("confirm-ok-btn"),
  };

  // Helpers
  function resolveApiPath(path) {
    const pathname = window.location.pathname || "/";
    const base = pathname.endsWith("/") ? pathname : `${pathname}/`;
    return `${base}${path.replace(/^\/+/, "")}`;
  }

  function getBotToday(nowDate = new Date(Date.now() + serverClockOffsetMs)) {
    try {
      const parts = new Intl.DateTimeFormat("en-US", {
        timeZone: botTimezone,
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
      }).formatToParts(nowDate);

      let year = NaN;
      let month = NaN;
      let day = NaN;
      for (const part of parts) {
        if (part.type === "year") year = Number(part.value);
        if (part.type === "month") month = Number(part.value);
        if (part.type === "day") day = Number(part.value);
      }

      if (!Number.isNaN(year) && month >= 1 && month <= 12 && day >= 1 && day <= 31) {
        const iso = `${String(year).padStart(4, "0")}-${String(month).padStart(2, "0")}-${String(day).padStart(2, "0")}`;
        const title = `${SHORT_MONTHS[month - 1]} ${day}`;
        return { iso, title };
      }
    } catch {
      // Fall back to server-rendered values if Intl does not recognize the timezone.
    }
    return { iso: initialBotToday, title: initialBotTodayTitle };
  }

  function syncBotTodayUI() {
    const current = getBotToday();
    if (els.todayTitle) els.todayTitle.textContent = current.title;
    if (els.todayIso) els.todayIso.textContent = current.iso;
    if (els.dailyOpsTodayTitle) els.dailyOpsTodayTitle.textContent = current.title;

    if (current.iso !== state.lastSyncedToday) {
      if (els.scanDate && els.scanDate.value === state.lastSyncedToday) {
        els.scanDate.value = current.iso;
      }
      if (els.statsDate && els.statsDate.value === state.lastSyncedToday) {
        els.statsDate.value = current.iso;
      }
      state.lastSyncedToday = current.iso;
    }
    return current;
  }

  function shiftISODate(isoDate, deltaDays) {
    const parts = isoDate.split("-").map(Number);
    if (parts.length !== 3 || parts.some(Number.isNaN)) {
      return isoDate;
    }
    const dt = new Date(Date.UTC(parts[0], parts[1] - 1, parts[2] + deltaDays));
    return dt.toISOString().slice(0, 10);
  }

  function formatUserLabel(userId) {
    const name = state.usersById.get(userId);
    return name ? `${name} (${userId})` : userId;
  }

  function formatUserList(ids) {
    if (!Array.isArray(ids) || ids.length === 0) {
      return "None";
    }
    return ids.map(formatUserLabel).join(", ");
  }

  function formatNullableInt(val) {
    return val === null || val === undefined ? "—" : String(val);
  }

  function formatNullableFloat(val) {
    return val === null || val === undefined ? "—" : Number(val).toFixed(2);
  }

  function el(tag, props = {}, children = []) {
    const node = document.createElement(tag);
    if (props.className) node.className = props.className;
    if (props.text !== undefined) node.textContent = props.text;
    if (props.attrs) {
      for (const [k, v] of Object.entries(props.attrs)) {
        node.setAttribute(k, v);
      }
    }
    for (const child of children) {
      if (child !== null && child !== undefined) {
        node.appendChild(typeof child === "string" ? document.createTextNode(child) : child);
      }
    }
    return node;
  }

  function kvLine(label, value, monoValue = false) {
    const valEl = el("strong", {
      className: monoValue ? "mono" : "",
      text: String(value),
    });
    return el("div", { className: "result-kv" }, [`${label}: `, valEl]);
  }

  function renderResultBox(container, variant, badgeText, badgeClass, titleText, detailNodes = []) {
    container.hidden = false;
    container.className = `result-box result-${variant}`;
    container.replaceChildren();

    const header = el("div", { className: "result-header" }, [
      badgeText ? el("span", { className: `badge badge-${badgeClass}`, text: badgeText }) : null,
      el("span", { text: titleText }),
    ]);
    container.appendChild(header);

    if (detailNodes.length > 0) {
      container.appendChild(el("div", { className: "result-details" }, detailNodes));
    }
  }

  function renderErrorBox(container, err) {
    const statusLabel = err.status ? `HTTP ${err.status}` : "Error";
    renderResultBox(container, "error", statusLabel, "red", err.message || "Request failed");
  }

  function setBusy(button, busy, busyLabel) {
    if (!button) return;
    if (busy) {
      if (!button.dataset.idleLabel) {
        button.dataset.idleLabel = button.textContent.trim();
      }
      button.disabled = true;
      if (busyLabel) {
        button.textContent = busyLabel;
      }
    } else {
      button.disabled = false;
      if (button.dataset.idleLabel) {
        button.textContent = button.dataset.idleLabel;
      }
    }
  }

  async function apiRequest(path, options = {}) {
    const fetchOpts = {
      method: options.method || "GET",
      headers: { Accept: "application/json" },
    };
    if (options.body !== undefined) {
      fetchOpts.headers["Content-Type"] = "application/json";
      fetchOpts.body = JSON.stringify(options.body);
    }

    let response;
    try {
      response = await fetch(resolveApiPath(path), fetchOpts);
    } catch (networkErr) {
      const err = new Error(`Network error: ${networkErr.message || "unable to reach server"}`);
      err.status = 0;
      throw err;
    }

    const text = await response.text();
    let data = null;
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        data = null;
      }
    }

    if (!response.ok) {
      const msg = (data && typeof data.error === "string" && data.error)
        ? data.error
        : `Request failed with status ${response.status}`;
      const err = new Error(msg);
      err.status = response.status;
      err.data = data;
      throw err;
    }

    return { status: response.status, data };
  }

  function confirmAction({ title, message, confirmLabel = "Confirm", danger = false }) {
    return new Promise((resolve) => {
      const dialog = els.confirmDialog;
      if (!dialog || typeof dialog.showModal !== "function") {
        resolve(window.confirm(`${title}\n\n${message}`));
        return;
      }

      els.confirmTitle.textContent = title;
      els.confirmMessage.textContent = message;
      els.confirmOkBtn.textContent = confirmLabel;
      els.confirmOkBtn.className = danger ? "btn btn-danger" : "btn btn-primary";

      let settled = false;
      const finish = (value) => {
        if (settled) return;
        settled = true;
        cleanup();
        if (dialog.open) dialog.close();
        resolve(value);
      };

      const onOk = () => finish(true);
      const onCancel = () => finish(false);
      const onDialogCancel = (ev) => {
        ev.preventDefault();
        finish(false);
      };
      const onBackdropClick = (ev) => {
        if (ev.target === dialog) finish(false);
      };

      const cleanup = () => {
        els.confirmOkBtn.removeEventListener("click", onOk);
        els.confirmCancelBtn.removeEventListener("click", onCancel);
        dialog.removeEventListener("cancel", onDialogCancel);
        dialog.removeEventListener("click", onBackdropClick);
      };

      els.confirmOkBtn.addEventListener("click", onOk);
      els.confirmCancelBtn.addEventListener("click", onCancel);
      dialog.addEventListener("cancel", onDialogCancel);
      dialog.addEventListener("click", onBackdropClick);

      dialog.showModal();
      els.confirmOkBtn.focus();
    });
  }

  // Health & readiness
  function setPill(pillEl, stateClass, text) {
    pillEl.className = `pill pill-${stateClass}`;
    const spans = pillEl.querySelectorAll("span");
    if (spans.length > 1) {
      spans[1].textContent = text;
    }
  }

  async function refreshHealth() {
    setBusy(els.refreshHealthBtn, true, "Checking…");
    try {
      const [healthRes, readyRes] = await Promise.allSettled([
        apiRequest("healthz"),
        apiRequest("readyz"),
      ]);

      if (healthRes.status === "fulfilled" && healthRes.value.data?.status === "ok") {
        setPill(els.healthPill, "ok", "Server: OK");
      } else {
        setPill(els.healthPill, "err", "Server: Error");
      }

      if (readyRes.status === "fulfilled" && readyRes.value.data?.status === "ok") {
        setPill(els.readyPill, "ok", "Database: Ready");
      } else {
        const msg = readyRes.status === "rejected" && readyRes.reason?.status === 503
          ? "Database: Not ready"
          : "Database: Error";
        setPill(els.readyPill, "err", msg);
      }
    } finally {
      setBusy(els.refreshHealthBtn, false);
    }
  }

  // Daily thread
  async function handleCreateThread() {
    const today = syncBotTodayUI();
    const confirmed = await confirmAction({
      title: "Create Daily thread",
      message: `Create today's Daily thread (${today.title}, ${today.iso}) in Discord if it does not already exist?`,
      confirmLabel: "Create thread",
    });
    if (!confirmed) return;

    setBusy(els.createThreadBtn, true, "Creating…");
    try {
      const { data } = await apiRequest("threads", { method: "POST" });
      const created = Boolean(data.created);
      renderResultBox(
        els.threadResult,
        created ? "ok" : "warn",
        created ? "Created" : "Exists",
        created ? "green" : "yellow",
        created
          ? `Created Daily thread "${data.thread_name}"`
          : `Daily thread "${data.thread_name}" already exists`,
        [
          kvLine("Thread ID", data.thread_id, true),
          kvLine("Date", `${data.date} (${data.timezone})`, true),
        ]
      );
    } catch (err) {
      renderErrorBox(els.threadResult, err);
    } finally {
      setBusy(els.createThreadBtn, false);
    }
  }

  // Send reminder
  async function handleSendReminders() {
    const today = syncBotTodayUI();
    const confirmed = await confirmAction({
      title: "Send Reminder",
      message: `Check today's Daily thread (${today.title}, ${today.iso}) and post a Reminder in Discord for any missing Tracked users?`,
      confirmLabel: "Send Reminder",
    });
    if (!confirmed) return;

    setBusy(els.sendRemindersBtn, true, "Sending…");
    try {
      const { data } = await apiRequest("reminders", { method: "POST" });
      let variant = "ok";
      let badge = "Sent";
      let badgeClass = "green";
      let title = `Reminder posted in "${data.thread_name}"`;

      if (data.action === "skipped_complete") {
        variant = "ok";
        badge = "Complete";
        badgeClass = "green";
        title = `All Tracked users submitted in "${data.thread_name}" — no Reminder needed`;
      } else if (data.action === "skipped_already_reminded") {
        variant = "warn";
        badge = "Skipped";
        badgeClass = "yellow";
        title = `Already reminded today in "${data.thread_name}"`;
      }

      const details = [
        kvLine("Complete", `${(data.complete || []).length} — ${formatUserList(data.complete)}`),
        kvLine("Missing", `${(data.missing || []).length} — ${formatUserList(data.missing)}`),
      ];
      if (data.message_id) {
        details.push(kvLine("Message ID", data.message_id, true));
      }
      if (data.message) {
        details.push(kvLine("Message", data.message));
      }

      renderResultBox(els.remindersResult, variant, badge, badgeClass, title, details);
    } catch (err) {
      renderErrorBox(els.remindersResult, err);
    } finally {
      setBusy(els.sendRemindersBtn, false);
    }
  }

  // History scan
  async function handleScanHistory(event) {
    event.preventDefault();
    const date = els.scanDate.value.trim();
    if (!date) return;

    setBusy(els.scanBtn, true, "Scanning Discord…");
    try {
      const { data } = await apiRequest(`history/${encodeURIComponent(date)}`, {
        method: "PUT",
      });
      const details = [
        kvLine("Thread", `${data.thread_name} (${data.thread_source})`),
        kvLine("Thread ID", data.thread_id, true),
        kvLine("Saved rows", `${data.submission_rows} submission(s), ${data.reminder_rows} reminder(s)`),
        kvLine("Complete", `${(data.complete || []).length} — ${formatUserList(data.complete)}`),
        kvLine("Missing", `${(data.missing || []).length} — ${formatUserList(data.missing)}`),
      ];
      if (data.reminded_at) {
        details.push(kvLine("Reminded at", data.reminded_at, true));
      }

      renderResultBox(
        els.scanResult,
        "ok",
        "Scanned",
        "green",
        `History scan recorded for ${data.date}`,
        details
      );

      if (state.lastStats) {
        loadStats({ silentPostReset: true });
      }
    } catch (err) {
      renderErrorBox(els.scanResult, err);
    } finally {
      setBusy(els.scanBtn, false);
    }
  }

  // Stats report
  function renderStats(data) {
    state.lastStats = data;
    els.statsError.hidden = true;

    els.statsMeta.hidden = false;
    els.statsTitle.textContent = data.title || `${data.period} stats`;
    els.statsRange.textContent = `${data.start_date} → ${data.end_date} (excl.) · ${data.timezone}`;

    els.statsRawPre.textContent = data.table || "";
    els.toggleRawStatsBtn.disabled = !data.table;

    const users = Array.isArray(data.users) ? data.users : [];
    els.statsTbody.replaceChildren();

    if (users.length === 0) {
      els.statsTableWrap.hidden = true;
      els.statsEmpty.hidden = false;
      return;
    }

    els.statsEmpty.hidden = true;
    els.statsTableWrap.hidden = false;

    for (const row of users) {
      const displayName = row.display_name || state.usersById.get(row.user_id) || "";
      const userCellChildren = displayName
        ? [
            el("span", { className: "user-cell-name", text: displayName }),
            el("span", { className: "user-cell-id mono", text: row.user_id }),
          ]
        : [el("span", { className: "user-cell-name mono", text: row.user_id })];

      const tr = el("tr", {}, [
        el("td", {}, userCellChildren),
        el("td", { className: "num", text: formatNullableInt(row.best) }),
        el("td", { className: "num", text: formatNullableInt(row.worst) }),
        el("td", { className: "num", text: formatNullableFloat(row.avg) }),
        el("td", { className: "num", text: String(row.misses ?? 0) }),
        el("td", { className: "num", text: formatNullableFloat(row.adjusted_avg) }),
        el("td", { className: "num", text: String(row.days_reminded ?? 0) }),
      ]);
      els.statsTbody.appendChild(tr);
    }
  }

  async function loadStats(opts = {}) {
    const period = els.statsPeriod.value;
    const date = els.statsDate.value.trim();
    if (!period || !date) return;

    if (!opts.silentPostReset) {
      els.statsPostResult.hidden = true;
    }

    setBusy(els.loadStatsBtn, true, "Loading…");
    try {
      const params = new URLSearchParams({ period, date });
      const { data } = await apiRequest(`stats?${params.toString()}`);
      renderStats(data);
    } catch (err) {
      els.statsMeta.hidden = true;
      els.statsTableWrap.hidden = true;
      els.statsEmpty.hidden = true;
      els.statsRawWrap.hidden = true;
      els.toggleRawStatsBtn.disabled = true;
      els.toggleRawStatsBtn.setAttribute("aria-pressed", "false");
      renderErrorBox(els.statsError, err);
    } finally {
      setBusy(els.loadStatsBtn, false);
    }
  }

  async function handlePostStats() {
    const period = els.statsPeriod.value;
    const date = els.statsDate.value.trim();
    if (!period || !date) return;

    const confirmed = await confirmAction({
      title: "Post Stats report to Discord",
      message: `Compute and post the ${period} Stats report for reference date ${date} (${botTimezone}) to the Discord channel?`,
      confirmLabel: "Post to Discord",
    });
    if (!confirmed) return;

    setBusy(els.postStatsBtn, true, "Posting…");
    try {
      const { data } = await apiRequest("stats/reports", {
        method: "POST",
        body: { period, date },
      });
      renderStats(data);
      const details = [
        kvLine("Channel ID", data.channel_id, true),
      ];
      if (data.message_id) {
        details.push(kvLine("Message ID", data.message_id, true));
      }
      renderResultBox(
        els.statsPostResult,
        "ok",
        "Posted",
        "green",
        `Posted "${data.title}" to Discord`,
        details
      );
    } catch (err) {
      renderErrorBox(els.statsPostResult, err);
    } finally {
      setBusy(els.postStatsBtn, false);
    }
  }

  function handleToggleRawStats() {
    const nextVisible = els.statsRawWrap.hidden;
    els.statsRawWrap.hidden = !nextVisible;
    els.toggleRawStatsBtn.setAttribute("aria-pressed", String(nextVisible));
  }

  async function handleCopyRawStats() {
    const text = els.statsRawPre.textContent || "";
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
      const prev = els.copyRawStatsBtn.textContent;
      els.copyRawStatsBtn.textContent = "Copied!";
      window.setTimeout(() => {
        els.copyRawStatsBtn.textContent = prev;
      }, 1500);
    } catch {
      const range = document.createRange();
      range.selectNodeContents(els.statsRawPre);
      const selection = window.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
    }
  }

  // Tracked users
  function getUnmigratedFallbackIds() {
    return state.fallbackUserIds.filter((id) => !state.usersById.has(id));
  }

  function resetUserForm() {
    state.editingUserId = null;
    els.userIdInput.value = "";
    els.userIdInput.readOnly = false;
    els.userNameInput.value = "";
    els.saveUserBtn.textContent = "Save user";
    els.saveUserBtn.dataset.idleLabel = "Save user";
    els.cancelEditBtn.hidden = true;
  }

  function startEditUser(user) {
    state.editingUserId = user.user_id;
    els.userIdInput.value = user.user_id;
    els.userIdInput.readOnly = true;
    els.userNameInput.value = user.display_name;
    els.saveUserBtn.textContent = "Update name";
    els.saveUserBtn.dataset.idleLabel = "Update name";
    els.cancelEditBtn.hidden = false;
    els.userNameInput.focus();
    els.userNameInput.select();
  }

  function renderUsers(data) {
    const users = Array.isArray(data.users) ? data.users : [];
    const fallbackIds = Array.isArray(data.fallback_user_ids) ? data.fallback_user_ids : [];
    state.usersById = new Map(users.map((u) => [u.user_id, u.display_name]));
    state.usingFallback = Boolean(data.using_fallback);
    state.fallbackUserIds = fallbackIds;

    // Fallback / unmigrated config users banner
    const unmigratedIds = getUnmigratedFallbackIds();
    if (unmigratedIds.length > 0) {
      els.usersFallbackBanner.hidden = false;
      els.usersFallbackBanner.className = state.usingFallback ? "banner banner-warn" : "banner banner-info";

      if (state.usingFallback) {
        els.usersFallbackTitle.textContent = "Using config.json fallback";
        els.usersFallbackBody.replaceChildren(
          "No Tracked users are stored in SQLite yet. The bot is falling back to ",
          el("span", { className: "mono", text: "tracked_user_ids" }),
          " from config. Saving a single user disables fallback for all other IDs below:"
        );
        els.importFallbackBtn.textContent = `Import all (${unmigratedIds.length})`;
        els.importFallbackBtn.dataset.idleLabel = `Import all (${unmigratedIds.length})`;
      } else {
        els.usersFallbackTitle.textContent = "Config users not tracked in SQLite";
        els.usersFallbackBody.replaceChildren(
          "Because SQLite has Tracked users, ",
          el("span", { className: "mono", text: "config.json" }),
          " fallback is inactive. These ",
          el("span", { className: "mono", text: "tracked_user_ids" }),
          " are not currently tracked in Reminders, History scans, or Stats reports:"
        );
        els.importFallbackBtn.textContent = `Import remaining (${unmigratedIds.length})`;
        els.importFallbackBtn.dataset.idleLabel = `Import remaining (${unmigratedIds.length})`;
      }

      els.usersFallbackChips.replaceChildren();
      for (const id of unmigratedIds) {
        const chip = el("button", {
          className: "chip-btn",
          text: `+ ${id}`,
          attrs: {
            type: "button",
            title: `Pre-fill Discord User ID ${id}`,
          },
        });
        chip.addEventListener("click", () => {
          resetUserForm();
          els.userIdInput.value = id;
          els.userNameInput.focus();
        });
        els.usersFallbackChips.appendChild(chip);
      }
    } else {
      els.usersFallbackBanner.hidden = true;
    }

    // Table
    els.usersTbody.replaceChildren();
    if (users.length === 0) {
      els.usersTableWrap.hidden = true;
      els.usersEmpty.hidden = false;
      return;
    }

    els.usersEmpty.hidden = true;
    els.usersTableWrap.hidden = false;

    for (const user of users) {
      const editBtn = el("button", {
        className: "btn btn-ghost btn-sm",
        text: "Edit",
        attrs: { type: "button" },
      });
      editBtn.addEventListener("click", () => startEditUser(user));

      const removeBtn = el("button", {
        className: "btn btn-danger-ghost btn-sm",
        text: "Remove",
        attrs: { type: "button" },
      });
      removeBtn.addEventListener("click", () => handleDeleteUser(user, removeBtn));

      const tr = el("tr", {}, [
        el("td", { className: "user-cell-name", text: user.display_name }),
        el("td", { className: "mono", text: user.user_id }),
        el("td", { className: "actions-col" }, [
          el("div", { className: "row-actions" }, [editBtn, removeBtn]),
        ]),
      ]);
      els.usersTbody.appendChild(tr);
    }
  }

  async function loadUsers() {
    setBusy(els.refreshUsersBtn, true, "Loading…");
    try {
      const { data } = await apiRequest("users");
      renderUsers(data);
    } catch (err) {
      renderErrorBox(els.usersStatus, err);
    } finally {
      setBusy(els.refreshUsersBtn, false);
    }
  }

  async function handleImportFallbackUsers() {
    const targets = getUnmigratedFallbackIds();
    if (targets.length === 0) return;

    const confirmed = await confirmAction({
      title: "Import config.json users into SQLite",
      message: `Import ${targets.length} Tracked user(s) from config.json into SQLite?\n\nIDs: ${targets.join(", ")}\n\nEach user's Discord User ID will be used as their initial display name so none are dropped. You can rename them afterwards with Edit.`,
      confirmLabel: `Import ${targets.length} user(s)`,
    });
    if (!confirmed) return;

    setBusy(els.importFallbackBtn, true, "Importing…");
    const imported = [];
    const failed = [];
    try {
      for (const id of targets) {
        try {
          await apiRequest(`users/${encodeURIComponent(id)}`, {
            method: "PUT",
            body: { display_name: id },
          });
          imported.push(id);
        } catch (err) {
          failed.push(`${id}: ${err.message}`);
        }
      }

      if (failed.length === 0) {
        renderResultBox(
          els.usersStatus,
          "ok",
          "Imported",
          "green",
          `Imported ${imported.length} Tracked user(s) from config.json`,
          [kvLine("Imported IDs", imported.join(", "), true)]
        );
      } else {
        const details = [];
        if (imported.length > 0) {
          details.push(kvLine("Imported", imported.join(", "), true));
        }
        details.push(kvLine("Failed", failed.join("; ")));
        renderResultBox(
          els.usersStatus,
          "warn",
          "Partial",
          "yellow",
          `Imported ${imported.length} of ${targets.length} config user(s)`,
          details
        );
      }

      await loadUsers();
      if (state.lastStats) {
        loadStats({ silentPostReset: true });
      }
    } finally {
      setBusy(els.importFallbackBtn, false);
    }
  }

  async function handleSaveUser(event) {
    event.preventDefault();
    const userId = els.userIdInput.value.trim();
    const displayName = els.userNameInput.value.trim();
    if (!userId || !displayName) return;

    if (state.usingFallback) {
      const droppedFallbackIds = state.fallbackUserIds.filter((id) => id !== userId);
      if (droppedFallbackIds.length > 0) {
        const confirmed = await confirmAction({
          title: "Disable config.json fallback?",
          message: `Saving this first Tracked user in SQLite disables config.json fallback.\n\n${droppedFallbackIds.length} other config user(s) will stop being tracked in Reminders, History scans, and Stats reports until added to SQLite:\n${droppedFallbackIds.join(", ")}\n\nTip: Cancel and use "Import all" to keep tracking everyone.`,
          confirmLabel: "Save only this user",
          danger: true,
        });
        if (!confirmed) return;
      }
    }

    const wasEditing = state.editingUserId === userId;
    setBusy(els.saveUserBtn, true, "Saving…");
    try {
      const { data } = await apiRequest(`users/${encodeURIComponent(userId)}`, {
        method: "PUT",
        body: { display_name: displayName },
      });
      resetUserForm();
      renderResultBox(
        els.usersStatus,
        "ok",
        wasEditing ? "Updated" : "Saved",
        "green",
        `${wasEditing ? "Updated" : "Saved"} Tracked user "${data.display_name}"`,
        [kvLine("Discord User ID", data.user_id, true)]
      );
      await loadUsers();
      if (state.lastStats) {
        loadStats({ silentPostReset: true });
      }
    } catch (err) {
      renderErrorBox(els.usersStatus, err);
    } finally {
      setBusy(els.saveUserBtn, false);
    }
  }

  async function handleDeleteUser(user, button) {
    const confirmed = await confirmAction({
      title: "Remove Tracked user",
      message: `Stop tracking "${user.display_name}" (${user.user_id})?\nPast Submissions will be retained in history.`,
      confirmLabel: "Remove user",
      danger: true,
    });
    if (!confirmed) return;

    setBusy(button, true, "Removing…");
    try {
      const { data } = await apiRequest(`users/${encodeURIComponent(user.user_id)}`, {
        method: "DELETE",
      });
      if (state.editingUserId === user.user_id) {
        resetUserForm();
      }
      const warnings = Array.isArray(data.warnings) ? data.warnings : [];
      const details = [kvLine("Discord User ID", data.user_id, true)];
      for (const warning of warnings) {
        details.push(kvLine("Warning", warning));
      }

      renderResultBox(
        els.usersStatus,
        warnings.length > 0 ? "warn" : "ok",
        warnings.length > 0 ? "Removed (Warning)" : "Removed",
        warnings.length > 0 ? "yellow" : "green",
        `Removed Tracked user "${user.display_name}"`,
        details
      );
      await loadUsers();
      if (state.lastStats) {
        loadStats({ silentPostReset: true });
      }
    } catch (err) {
      renderErrorBox(els.usersStatus, err);
      setBusy(button, false);
    }
  }

  // Event bindings
  els.refreshHealthBtn.addEventListener("click", refreshHealth);
  els.createThreadBtn.addEventListener("click", handleCreateThread);
  els.sendRemindersBtn.addEventListener("click", handleSendReminders);

  els.scanTodayBtn.addEventListener("click", () => {
    const today = syncBotTodayUI();
    els.scanDate.value = today.iso;
  });
  els.scanYesterdayBtn.addEventListener("click", () => {
    const today = syncBotTodayUI();
    els.scanDate.value = shiftISODate(today.iso, -1);
  });
  els.scanForm.addEventListener("submit", handleScanHistory);

  els.statsForm.addEventListener("submit", (ev) => {
    ev.preventDefault();
    loadStats();
  });
  els.toggleRawStatsBtn.addEventListener("click", handleToggleRawStats);
  els.postStatsBtn.addEventListener("click", handlePostStats);
  els.copyRawStatsBtn.addEventListener("click", handleCopyRawStats);

  els.refreshUsersBtn.addEventListener("click", loadUsers);
  els.importFallbackBtn.addEventListener("click", handleImportFallbackUsers);
  els.userForm.addEventListener("submit", handleSaveUser);
  els.cancelEditBtn.addEventListener("click", resetUserForm);

  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") {
      syncBotTodayUI();
    }
  });
  window.setInterval(syncBotTodayUI, 30 * 1000);

  // Initial load
  syncBotTodayUI();
  Promise.all([refreshHealth(), loadUsers()]).then(() => {
    loadStats();
  });
})();
