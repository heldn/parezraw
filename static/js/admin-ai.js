// Admin review page: Gemini pre-review panel. Builds every node with
// textContent (never innerHTML) because model output is untrusted text.
(function () {
  "use strict";

  var panel = document.querySelector("[data-ai-review]");
  if (!panel) return;
  var body = panel.querySelector("[data-ai-body]");
  var runBtn = panel.querySelector("[data-ai-run]");
  var csrfMeta = document.querySelector('meta[name="csrf-token"]');
  var t = function (key) { return panel.getAttribute("data-t-" + key) || ""; };

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }

  function clear() { while (body.firstChild) body.removeChild(body.firstChild); }

  function message(text, cls) {
    clear();
    body.appendChild(el("p", "adm-hint " + (cls || ""), text));
  }

  function currentLevel(key) {
    var sel = document.querySelector('select[name="flag_' + CSS.escape(key) + '"]');
    return sel ? parseInt(sel.value, 10) : null;
  }

  function applySuggestions(list, statusNode) {
    list.forEach(function (s) {
      var sel = document.querySelector('select[name="flag_' + CSS.escape(s.key) + '"]');
      if (sel) sel.value = String(s.level);
      var note = document.querySelector('input[name="note_' + CSS.escape(s.key) + '"]');
      if (note && !note.value.trim() && s.level > 0) note.value = s.reason || "";
    });
    statusNode.textContent = t("applied");
  }

  function render(data) {
    clear();
    var rv = data.review || {};
    var labels = data.labels || {};

    var head = el("div", "ai-review-summary");
    var risk = rv.risk || "medium";
    head.appendChild(el("span", "badge ai-risk ai-risk-" + risk, t("risk-" + risk)));
    head.appendChild(el("span", null, " " + (rv.summary || "")));
    body.appendChild(head);

    // Issues
    var issues = rv.issues || [];
    body.appendChild(el("h3", "ai-review-sub", t("issues")));
    if (!issues.length) {
      body.appendChild(el("p", "adm-hint", t("no-issues")));
    } else {
      var ul = el("ul", "ai-issues");
      issues.forEach(function (it) {
        var li = el("li", "ai-issue ai-issue-" + (it.severity || "warn"));
        li.appendChild(el("strong", null, (it.field || "") + ": "));
        li.appendChild(document.createTextNode(it.message || ""));
        ul.appendChild(li);
      });
      body.appendChild(ul);
    }

    // Poster
    var p = rv.poster || {};
    if (p.checked) {
      body.appendChild(el("h3", "ai-review-sub", t("poster")));
      var verdict = p.inappropriate ? t("poster-bad") : (p.matches_title ? t("poster-ok") : t("poster-mismatch"));
      var cls = p.inappropriate ? "ai-issue-bad" : (p.matches_title ? "ai-issue-info" : "ai-issue-warn");
      var pp = el("p", "ai-issue " + cls, verdict);
      if (p.note) pp.appendChild(document.createTextNode(" — " + p.note));
      body.appendChild(pp);
    }

    // Flag suggestions
    var sugg = rv.flag_suggestions || [];
    if (sugg.length) {
      body.appendChild(el("h3", "ai-review-sub", t("flags")));
      var list = el("ul", "ai-flags");
      sugg.forEach(function (s) {
        var li = el("li", "ai-flag");
        var cur = currentLevel(s.key);
        if (cur !== null && cur !== s.level) li.classList.add("ai-flag-diff");
        li.appendChild(el("span", "badge level-" + s.level, String(s.level)));
        li.appendChild(el("strong", null, " " + (labels[s.key] || s.key)));
        if (cur !== null && cur !== s.level) {
          li.appendChild(el("span", "ai-flag-was", " (" + t("submitted") + ": " + cur + ")"));
        }
        if (s.reason) li.appendChild(el("span", "ai-flag-reason", " — " + s.reason));
        list.appendChild(li);
      });
      body.appendChild(list);

      var actions = el("div", "admin-actions");
      var apply = el("button", "btn btn-secondary btn-sm", t("apply"));
      apply.type = "button";
      var status = el("span", "adm-hint");
      apply.addEventListener("click", function () { applySuggestions(sugg, status); });
      actions.appendChild(apply);
      actions.appendChild(status);
      body.appendChild(actions);
    }

    var foot = [];
    if (rv.model) foot.push(rv.model);
    if (data.cached) foot.push(t("cached"));
    if (foot.length) body.appendChild(el("p", "adm-hint ai-review-foot", foot.join(" · ")));
  }

  function run(refresh) {
    message(t("loading"));
    if (runBtn) runBtn.disabled = true;
    var url = panel.getAttribute("data-url") + (refresh ? "?refresh=1" : "");
    fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: { "X-CSRF-Token": csrfMeta ? csrfMeta.getAttribute("content") : "", "Accept": "application/json" }
    })
      .then(function (resp) {
        return resp.json().catch(function () { return {}; }).then(function (data) {
          if (resp.status === 429) throw new Error("quota");
          if (!resp.ok) throw new Error("failed");
          return data;
        });
      })
      .then(render)
      .catch(function (err) {
        message(err && err.message === "quota" ? t("quota") : t("error"), "ai-issue-bad");
      })
      .then(function () { if (runBtn) runBtn.disabled = false; });
  }

  if (runBtn) runBtn.addEventListener("click", function () { run(true); });
  if (panel.getAttribute("data-autorun") === "1") run(false);
})();
