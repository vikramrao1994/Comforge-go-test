// HookRelay dashboard enhancements. Everything here is optional: pages work
// without JavaScript. Kept deliberately small (theme, copy, confirm, toasts).
(function () {
  "use strict";
  var KEY = "hookrelay-theme";
  var media = window.matchMedia("(prefers-color-scheme: dark)");

  function saved() { try { return localStorage.getItem(KEY) || "system"; } catch (e) { return "system"; } }
  function apply(pref) {
    var t = pref === "system" ? (media.matches ? "dark" : "light") : pref;
    document.documentElement.setAttribute("data-theme", t);
    document.querySelectorAll("[data-theme-label]").forEach(function (el) {
      el.textContent = "Theme: " + pref;
    });
  }
  media.addEventListener("change", function () { if (saved() === "system") apply("system"); });

  function toast(kind, message) {
    var box = document.getElementById("toasts");
    if (!box) return;
    var el = document.createElement("div");
    el.className = "toast toast-" + kind;
    el.setAttribute("role", kind === "error" ? "alert" : "status");
    el.textContent = message;
    var close = document.createElement("button");
    close.type = "button"; close.className = "toast-close"; close.setAttribute("aria-label", "Dismiss"); close.textContent = "×";
    el.appendChild(close);
    box.appendChild(el);
    if (kind !== "error") setTimeout(function () { el.remove(); }, 6000);
  }

  // Native <dialog> confirmation. Resolves to true when confirmed.
  function confirmDialog(message, done) {
    var dlg = document.getElementById("confirm-dialog");
    if (!dlg || typeof dlg.showModal !== "function") { done(window.confirm(message)); return; }
    dlg.querySelector("#confirm-body").textContent = message;
    dlg.returnValue = "";
    dlg.addEventListener("close", function onClose() {
      dlg.removeEventListener("close", onClose);
      done(dlg.returnValue === "ok");
    });
    dlg.showModal();
  }

  document.addEventListener("DOMContentLoaded", function () {
    apply(saved());
    // The menu renders open (so it works without JS); collapse it on small screens.
    var nav = document.querySelector(".nav-toggle");
    var narrow = window.matchMedia("(max-width: 900px)");
    if (nav && narrow.matches) nav.removeAttribute("open");
    narrow.addEventListener("change", function (m) { if (nav && !m.matches) nav.setAttribute("open", ""); });
    // Auto-dismiss server-rendered success flashes.
    document.querySelectorAll(".toast:not(.toast-error)").forEach(function (el) {
      setTimeout(function () { el.remove(); }, 6000);
    });
  });

  document.addEventListener("click", function (e) {
    var t = e.target.closest("[data-theme-toggle]");
    if (t) {
      var order = ["system", "light", "dark"];
      var next = order[(order.indexOf(saved()) + 1) % order.length];
      try { localStorage.setItem(KEY, next); } catch (err) {}
      apply(next);
      return;
    }
    var c = e.target.closest("[data-copy]");
    if (c) {
      navigator.clipboard.writeText(c.getAttribute("data-copy")).then(function () {
        var old = c.textContent;
        c.textContent = "Copied";
        setTimeout(function () { c.textContent = old; }, 1500);
      }, function () { toast("error", "Copy failed. Select the text and copy it manually."); });
      return;
    }
    if (e.target.classList.contains("toast-close")) { e.target.parentElement.remove(); return; }
    var all = e.target.closest("[data-select-all]");
    if (all) {
      document.querySelectorAll('input[name="delivery_ids"]').forEach(function (b) { b.checked = all.checked; });
    }
  });

  // Plain (non-htmx) forms that need confirmation.
  document.addEventListener("submit", function (e) {
    var f = e.target;
    if (!f.matches("form[data-confirm]") || f.dataset.confirmed === "1") return;
    e.preventDefault();
    confirmDialog(f.getAttribute("data-confirm"), function (ok) {
      if (ok) { f.dataset.confirmed = "1"; f.requestSubmit ? f.requestSubmit(e.submitter) : f.submit(); delete f.dataset.confirmed; }
    });
  });

  document.addEventListener("change", function (e) {
    if (e.target.matches("select[data-autosubmit]")) e.target.form.requestSubmit();
  });

  // htmx integration: dialog-based hx-confirm and server-sent toasts.
  document.addEventListener("htmx:confirm", function (e) {
    if (!e.detail.question) return;
    e.preventDefault();
    confirmDialog(e.detail.question, function (ok) { if (ok) e.detail.issueRequest(true); });
  });
  document.addEventListener("hookrelay:toast", function (e) { toast(e.detail.kind, e.detail.message); });
  document.addEventListener("htmx:sendError", function () { toast("error", "Network error. Check your connection and retry."); });
  document.addEventListener("htmx:responseError", function (e) {
    if (!e.detail.xhr.getResponseHeader("HX-Trigger")) toast("error", "Request failed (HTTP " + e.detail.xhr.status + ").");
  });
  document.addEventListener("htmx:beforeRequest", function (e) {
    var t = e.detail.target; if (t) t.setAttribute("aria-busy", "true");
  });
  document.addEventListener("htmx:afterRequest", function (e) {
    var t = e.detail.target; if (t) t.removeAttribute("aria-busy");
  });
})();
