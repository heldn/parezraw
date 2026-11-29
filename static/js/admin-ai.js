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

// Admin review page: third-party content signals (AniList tags, age ratings,
// TMDB keywords, DoesTheDogDie warnings, Wikidata Kurdish titles).
// Untrusted upstream text, so nodes are built with textContent only.
(function () {
  "use strict";

  var panel = document.querySelector("[data-signals]");
  if (!panel) return;
  var body = panel.querySelector("[data-signals-body]");
  var csrfMeta = document.querySelector('meta[name="csrf-token"]');
  var t = function (key) { return panel.getAttribute("data-t-" + key) || ""; };

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }
  function clear() { while (body.firstChild) body.removeChild(body.firstChild); }
  function section(title) {
    body.appendChild(el("h3", "ai-review-sub", title));
    var wrap = el("div", "signal-chips");
    body.appendChild(wrap);
    return wrap;
  }
  function safeHttps(u) {
    return typeof u === "string" && /^https:\/\//.test(u) ? u : "";
  }

  function fillTitle(name, value, btn) {
    var input = document.querySelector('input[name="' + name + '"]');
    if (!input) return;
    input.value = value;
    btn.disabled = true;
  }

  function render(s) {
    clear();
    if (!s) { body.appendChild(el("p", "adm-hint", t("none"))); return; }

    if (s.is_adult) body.appendChild(el("p", "ai-issue ai-issue-bad", t("adult")));

    var kt = s.kurdish_titles || {};
    if (kt.ckb || kt.kmr) {
      var tw = section(t("titles"));
      [["ckb", "title_ckb"], ["kmr", "title_kmr"]].forEach(function (pair) {
        var v = kt[pair[0]];
        if (!v) return;
        var chip = el("span", "chip signal-chip", pair[0] + ": " + v + " ");
        var input = document.querySelector('input[name="' + pair[1] + '"]');
        if (input && input.value.trim() !== v) {
          var b = el("button", "btn btn-secondary btn-sm", "↵");
          b.type = "button";
          b.title = pair[1];
          b.addEventListener("click", function () { fillTitle(pair[1], v, b); });
          chip.appendChild(b);
        }
        tw.appendChild(chip);
      });
    }

    if (s.age_rating) {
      var aw = section(t("age"));
      aw.appendChild(el("span", "badge level-2", s.age_rating));
      if (s.age_rating_guide) aw.appendChild(el("span", "adm-hint", " " + s.age_rating_guide));
    }

    if (s.certifications && s.certifications.length) {
      var cw = section(t("certs"));
      s.certifications.forEach(function (c) {
        var chip = el("span", "chip signal-chip", c.country + ": " + c.rating);
        chip.dir = "ltr";
        cw.appendChild(chip);
      });
    }

    if (s.tags && s.tags.length) {
      var gw = section(t("tags"));
      s.tags.forEach(function (tag) {
        var cls = "chip signal-chip" + (tag.adult ? " signal-adult" : "") + (tag.spoiler ? " signal-spoiler" : "");
        var chip = el("span", cls, tag.name + " " + tag.rank + "%");
        chip.dir = "auto";
        chip.title = (tag.category || "") + (tag.spoiler ? " · " + t("spoiler") : "");
        gw.appendChild(chip);
      });
    }

    if (s.warnings && s.warnings.length) {
      body.appendChild(el("h3", "ai-review-sub", t("warnings")));
      var ul = el("ul", "ai-issues");
      s.warnings.forEach(function (w) {
        var li = el("li", "signal-warning", w.topic);
        li.dir = "auto"; // English upstream text inside RTL pages
        li.appendChild(el("span", "ai-flag-was", " — " + w.yes + "✓ / " + w.no + "✗" + (w.severity ? " · " + w.severity : "")));
        ul.appendChild(li);
      });
      body.appendChild(ul);
      // Attribution is required by the DoesTheDogDie API terms wherever its data is shown.
      var attr = el("p", "adm-hint signal-attribution");
      var a = el("a", null, s.attribution || "Powered by DoesTheDogDie.com");
      a.href = safeHttps(s.warnings_url) || safeHttps(s.attribution_url) || "https://www.doesthedogdie.com";
      a.target = "_blank";
      a.rel = "noopener";
      attr.appendChild(a);
      body.appendChild(attr);
    }

    if (s.keywords && s.keywords.length) {
      var kw = section(t("keywords"));
      var kwText = el("span", "adm-hint", s.keywords.join(" · "));
      kwText.dir = "auto";
      kw.appendChild(kwText);
    }

    if (s.sources && s.sources.length) {
      body.appendChild(el("p", "adm-hint ai-review-foot", t("sources") + ": " + s.sources.join(", ")));
    }
  }

  var loaded = false;
  function load() {
    if (loaded) return;
    loaded = true;
    clear();
    body.appendChild(el("p", "adm-hint", t("loading")));
    fetch(panel.getAttribute("data-url"), {
      method: "POST",
      credentials: "same-origin",
      headers: { "X-CSRF-Token": csrfMeta ? csrfMeta.getAttribute("content") : "", "Accept": "application/json" }
    })
      .then(function (resp) {
        if (!resp.ok) throw new Error("failed");
        return resp.json();
      })
      .then(function (data) { render(data && data.signals); })
      .catch(function () {
        loaded = false;
        clear();
        body.appendChild(el("p", "adm-hint ai-issue-bad", t("error")));
      });
  }

  if (panel.open) load();
  panel.addEventListener("toggle", function () { if (panel.open) load(); });
})();
