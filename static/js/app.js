(function () {
  "use strict";

  // Mount-point prefix (empty when served at the root), from <meta name="base-path">.
  var BASE = (document.querySelector('meta[name="base-path"]') || {}).content || "";

  // Mobile navigation toggle
  var navToggle = document.querySelector("[data-nav-toggle]");
  var navLinks = document.querySelector("[data-nav-links]");
  var navActions = document.querySelector("[data-nav-actions]");
  if (navToggle && navLinks) {
    navToggle.addEventListener("click", function () {
      var expanded = navToggle.getAttribute("aria-expanded") === "true";
      navToggle.setAttribute("aria-expanded", expanded ? "false" : "true");
      navLinks.classList.toggle("open", !expanded);
      if (navActions) { navActions.classList.toggle("open", !expanded); }
    });
  }

  // Account dropdown menu: close on outside click or Escape
  var userMenu = document.querySelector("[data-user-menu]");
  if (userMenu) {
    document.addEventListener("click", function (e) {
      if (userMenu.open && !userMenu.contains(e.target)) {
        userMenu.open = false;
      }
    });
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && userMenu.open) {
        userMenu.open = false;
      }
    });
  }

  // "/" shortcut to focus the main search box
  var primarySearch = document.querySelector("[data-live-search]");
  if (primarySearch) {
    document.addEventListener("keydown", function (e) {
      if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey) return;
      var tag = (document.activeElement && document.activeElement.tagName) || "";
      if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || (document.activeElement && document.activeElement.isContentEditable)) {
        return;
      }
      e.preventDefault();
      primarySearch.focus();
      if (primarySearch.select) { primarySearch.select(); }
    });
  }

  // Admin "featured": find a work by title instead of typing its numeric id.
  var picker = document.querySelector("[data-work-picker]");
  if (picker) {
    var pInput = picker.querySelector("[data-picker-input]");
    var pResults = picker.querySelector("[data-picker-results]");
    var pChosen = picker.querySelector("[data-picker-chosen]");
    var pId = document.querySelector("[data-picker-id]");
    var pTimer = null;
    var pSeq = 0;
    function renderPicker(items) {
      pResults.textContent = "";
      if (!items.length) {
        var none = document.createElement("p");
        none.className = "work-card-sub";
        none.textContent = picker.getAttribute("data-empty") || "";
        pResults.appendChild(none);
        return;
      }
      items.forEach(function (it) {
        var b = document.createElement("button");
        b.type = "button";
        b.className = "picker-item";
        var name = document.createElement("span");
        name.textContent = it.title + (it.release_year ? " (" + it.release_year + ")" : "");
        var meta = document.createElement("small");
        meta.className = "work-card-sub";
        meta.textContent = it.media_type_label + " · " + it.level_label + " · #" + it.id;
        b.appendChild(name);
        b.appendChild(meta);
        if (it.max_level >= 2) {
          b.disabled = true;
          b.title = picker.getAttribute("data-level-note") || "";
        }
        b.addEventListener("click", function () {
          if (pId) { pId.value = it.id; }
          pChosen.textContent = "✓ " + it.title + " · #" + it.id;
          pChosen.hidden = false;
          pResults.textContent = "";
        });
        pResults.appendChild(b);
      });
    }
    pInput.addEventListener("input", function () {
      clearTimeout(pTimer);
      var q = pInput.value.trim();
      if (q.length < 2) { pResults.textContent = ""; return; }
      pTimer = setTimeout(function () {
        var seq = ++pSeq;
        fetch(BASE + "/api/search?limit=10&q=" + encodeURIComponent(q), { credentials: "same-origin" })
          .then(function (r) { return r.ok ? r.json() : { results: [] }; })
          .then(function (data) { if (seq === pSeq) { renderPicker((data && data.results) || []); } })
          .catch(function () { if (seq === pSeq) { renderPicker([]); } });
      }, 250);
    });
  }

  // Home filters: bottom sheet on phones (the plain bar stays on larger screens / without JS).
  var sheet = document.querySelector("[data-filter-sheet]");
  var sheetOpen = document.querySelector("[data-filter-open]");
  var sheetBackdrop = document.querySelector("[data-filter-backdrop]");
  if (sheet && sheetOpen) {
    sheet.classList.add("sheet-ready");
    sheetOpen.hidden = false;
    function setSheet(open) {
      sheet.classList.toggle("open", open);
      if (sheetBackdrop) { sheetBackdrop.hidden = !open; }
      sheetOpen.setAttribute("aria-expanded", open ? "true" : "false");
      document.body.classList.toggle("sheet-lock", open);
    }
    sheetOpen.addEventListener("click", function () { setSheet(true); });
    var sheetClose = sheet.querySelector("[data-filter-close]");
    if (sheetClose) { sheetClose.addEventListener("click", function () { setSheet(false); }); }
    if (sheetBackdrop) { sheetBackdrop.addEventListener("click", function () { setSheet(false); }); }
    document.addEventListener("keydown", function (e) { if (e.key === "Escape") { setSheet(false); } });
  }

  // Language switcher redirect
  var langSelect = document.querySelector("[data-lang-switch]");
  if (langSelect) {
    langSelect.addEventListener("change", function () {
      var opt = langSelect.options[langSelect.selectedIndex];
      if (opt && opt.value) {
        window.location.assign(opt.value);
      }
    });
  }

  // Auto-submit filter form when controls change
  document.querySelectorAll("[data-auto-submit]").forEach(function (el) {
    el.addEventListener("change", function () {
      if (el.form) {
        el.form.submit();
      }
    });
  });

  // Live instant search dropdown (uses textContent only — no innerHTML XSS)
  document.querySelectorAll("[data-live-search]").forEach(function (input) {
    var wrap = input.closest(".search-box-wrap");
    if (!wrap) return;
    var dropdown = wrap.querySelector("[data-live-dropdown]");
    if (!dropdown) return;

    var timer = null;
    var activeLang = document.documentElement.getAttribute("lang") || "ckb";
    var seq = 0;

    function closeDropdown() {
      dropdown.classList.remove("open");
      dropdown.textContent = "";
    }

    input.addEventListener("input", function () {
      var q = input.value.trim();
      clearTimeout(timer);
      if (q.length < 2) {
        closeDropdown();
        return;
      }
      var currentSeq = ++seq;
      timer = setTimeout(function () {
        var url = BASE + "/api/search?q=" + encodeURIComponent(q) + "&lang=" + encodeURIComponent(activeLang) + "&limit=8";
        fetch(url, { headers: { Accept: "application/json" } })
          .then(function (resp) {
            if (!resp.ok) throw new Error("search failed");
            return resp.json();
          })
          .then(function (data) {
            if (currentSeq !== seq) return;
            var items = Array.isArray(data.results) ? data.results : [];
            dropdown.textContent = "";
            if (items.length === 0) {
              closeDropdown();
              return;
            }
            items.forEach(function (item) {
              var link = document.createElement("a");
              link.className = "live-item";
              link.href = item.url || ("/work/" + encodeURIComponent(item.slug || ""));

              if (item.poster_path) {
                var img = document.createElement("img");
                img.className = "live-thumb";
                img.src = item.poster_path;
                img.alt = "";
                link.appendChild(img);
              } else {
                var ph = document.createElement("div");
                ph.className = "live-thumb";
                link.appendChild(ph);
              }

              var meta = document.createElement("div");
              meta.className = "live-meta";
              var title = document.createElement("div");
              title.className = "live-title";
              title.textContent = item.title || item.slug || "";
              meta.appendChild(title);

              var sub = document.createElement("div");
              sub.className = "live-sub";
              var parts = [];
              if (item.media_type_label) parts.push(item.media_type_label);
              if (item.release_year) parts.push(String(item.release_year));
              sub.textContent = parts.join(" • ");
              meta.appendChild(sub);
              link.appendChild(meta);

              var badge = document.createElement("span");
              badge.className = "badge level-" + String(item.max_level || 0);
              badge.textContent = item.level_label || ("L" + String(item.max_level || 0));
              link.appendChild(badge);

              dropdown.appendChild(link);
            });
            dropdown.classList.add("open");
          })
          .catch(function () {
            closeDropdown();
          });
      }, 220);
    });

    input.addEventListener("keydown", function (e) {
      if (e.key === "Escape") {
        closeDropdown();
      }
    });

    document.addEventListener("click", function (e) {
      if (!wrap.contains(e.target)) {
        closeDropdown();
      }
    });
  });

  // Submit page: live preview while typing. Local matches render instantly
  // (free pg_trgm search); external sources are debounced and aborted when the
  // query changes, so rate limits only see one request per settled query.
  var lookupBtn = document.querySelector("[data-lookup-btn]");
  if (lookupBtn) {
    var lookupInput = document.querySelector("[data-lookup-query]");
    var lookupLocalEl = document.querySelector("[data-lookup-local]");
    var lookupResultsEl = document.querySelector("[data-lookup-results]");
    var lookupStatusEl = document.querySelector("[data-lookup-status]");
    var mediaSelect = document.querySelector("[name='media_type']");

    var localTimer = null;
    var externalTimer = null;
    var externalController = null;

    function el(tag, cls) {
      var node = document.createElement(tag);
      if (cls) node.className = cls;
      return node;
    }

    function text(node, val) {
      node.textContent = val || "";
      return node;
    }

    function setField(name, val) {
      var elx = document.querySelector("[name='" + name + "']");
      if (elx && val !== undefined && val !== null && val !== "") {
        elx.value = String(val);
      }
    }

    var texts = {
      review: (lookupLocalEl && lookupLocalEl.dataset.reviewText) || "",
      open: (lookupResultsEl && lookupResultsEl.dataset.openText) || "",
      existing: (lookupResultsEl && lookupResultsEl.dataset.existingText) || ""
    };

    function applyLookup(item) {
      setField("media_type", item.media_type);
      setField("external_source", item.external_source);
      setField("external_id", item.external_id);
      setField("title_en", item.title_en);
      setField("title_ja", item.title_ja);
      setField("title_romaji", item.title_romaji);
      setField("title_ar", item.title_ar);
      setField("synopsis_en", item.synopsis_en);
      setField("release_year", item.release_year || "");
      setField("length_label", item.length_label);
      if (Array.isArray(item.genres) && item.genres.length > 0) {
        setField("genres", item.genres.join(", "));
      }
      setField("poster_url", item.poster_url || "");
      var preview = document.querySelector("[data-poster-preview]");
      if (preview && item.poster_url) {
        preview.src = item.poster_url;
        preview.hidden = false;
      }
      document.dispatchEvent(new CustomEvent("parezraw:lookup-applied", { detail: { source: item.external_source || "" } }));
      fillKurdishTitles(item);
    }

    // Pre-fill empty Sorani/Kurmanji titles from Wikidata (via our server).
    // Never overwrites what the helper already typed.
    function fillKurdishTitles(item) {
      if (!item.external_source || !item.external_id) return;
      var params = new URLSearchParams({
        type: item.media_type || "",
        source: item.external_source,
        id: String(item.external_id),
        title: item.title_en || item.title_romaji || ""
      });
      fetch(BASE + "/api/kurdish-titles?" + params.toString(), { credentials: "same-origin", headers: { "Accept": "application/json" } })
        .then(function (resp) { return resp.ok ? resp.json() : {}; })
        .then(function (data) {
          [["ckb", "title_ckb"], ["kmr", "title_kmr"]].forEach(function (pair) {
            var v = data && data[pair[0]];
            var input = document.querySelector("[name='" + pair[1] + "']");
            if (v && input && !input.value.trim()) {
              input.value = v;
              input.dispatchEvent(new Event("input", { bubbles: true }));
            }
          });
        })
        .catch(function () { /* optional helper; ignore failures */ });
    }

    function posterThumb(src) {
      if (!src) return null;
      var img = el("img", "lookup-thumb");
      img.src = src;
      img.alt = "";
      return img;
    }

    function titleBits(item, extraSource) {
      var bits = [];
      if (item.release_year) bits.push(String(item.release_year));
      if (item.media_label) bits.push(item.media_label);
      if (extraSource) bits.push(extraSource);
      return bits.join(" \u2022 ");
    }

    // Local (or already-cataloged) cards link to the work page instead of
    // re-adding the work: open the page, then rate it.
    function appendReviewLink(info, url) {
      var review = el("a", "lookup-review-link");
      review.href = url;
      review.textContent = texts.review;
      info.appendChild(review);
    }

    function renderLocalCard(container, item) {
      var card = el("a", "lookup-card lookup-card-existing");
      card.href = item.url;
      var thumb = posterThumb(item.poster_path ? BASE + item.poster_path : "");
      if (thumb) card.appendChild(thumb);
      var info = el("div");
      var open = el("span", "lookup-open");
      open.textContent = item.title || item.alt_title || item.slug;
      info.appendChild(open);
      info.appendChild(text(el("div", "live-sub"), titleBits(item, item.level_label)));
      appendReviewLink(info, item.review_url || item.url + "?review=1#reviews");
      card.appendChild(info);
      container.appendChild(card);
    }

    function renderExternalNew(container, item) {
      var btn = el("button", "lookup-card");
      btn.type = "button";
      var thumb = posterThumb(item.poster_url);
      if (thumb) btn.appendChild(thumb);
      var info = el("div");
      info.appendChild(text(el("div"), item.title_en || item.title_romaji || item.title_ja || item.external_id));
      info.appendChild(text(el("div", "live-sub"), titleBits(item, item.external_source)));
      btn.appendChild(info);
      btn.addEventListener("click", function () { applyLookup(item); });
      container.appendChild(btn);
    }

    function renderExternalExisting(container, item) {
      var card = el("div", "lookup-card lookup-card-existing");
      var info = el("div");
      info.appendChild(text(el("div"), item.existing_title || item.title_en || item.title_romaji));
      info.appendChild(text(el("div", "live-sub"), texts.existing));
      var open = el("a", "lookup-open");
      open.href = item.existing_url;
      open.textContent = texts.open;
      info.appendChild(open);
      appendReviewLink(info, item.existing_review_url);
      card.appendChild(info);
      container.appendChild(card);
    }

    function runLocal() {
      var q = lookupInput ? lookupInput.value.trim() : "";
      var mt = mediaSelect ? mediaSelect.value : "anime";
      if (!lookupLocalEl) return;
      clearTimeout(localTimer);
      if (!q) { lookupLocalEl.textContent = ""; return; }
      localTimer = setTimeout(function () {
        fetch(BASE + "/api/search?q=" + encodeURIComponent(q) + "&type=" + encodeURIComponent(mt) + "&limit=5", {
          headers: { Accept: "application/json" }
        })
          .then(function (resp) { return resp.ok ? resp.json() : { results: [] }; })
          .then(function (data) {
            if (externalController) return; // external response will carry fresh locals
            var list = Array.isArray(data.results) ? data.results : [];
            lookupLocalEl.textContent = "";
            list.forEach(function (item) { renderLocalCard(lookupLocalEl, item); });
          })
          .catch(function () { /* preview only; silent */ });
      }, 120);
    }

    function runExternal() {
      var q = lookupInput ? lookupInput.value.trim() : "";
      var mt = mediaSelect ? mediaSelect.value : "anime";
      if (!lookupResultsEl) return;
      clearTimeout(externalTimer);
      if (externalController) { externalController.abort(); externalController = null; }
      lookupResultsEl.textContent = "";
      if (q.length < 3) return;
      externalTimer = setTimeout(function () {
        if (lookupStatusEl) lookupStatusEl.textContent = "...";
        externalController = new AbortController();
        fetch(BASE + "/api/lookup?type=" + encodeURIComponent(mt) + "&q=" + encodeURIComponent(q), {
          headers: { Accept: "application/json" },
          signal: externalController.signal
        })
          .then(function (resp) {
            if (!resp.ok) throw new Error("lookup error");
            return resp.json();
          })
          .then(function (data) {
            externalController = null;
            if (lookupStatusEl) lookupStatusEl.textContent = "";
            lookupResultsEl.textContent = "";
            var list = Array.isArray(data.results) ? data.results : [];
            if (list.length === 0 && lookupLocalEl && !lookupLocalEl.children.length) {
              if (lookupStatusEl) lookupStatusEl.textContent = lookupStatusEl.dataset.emptyText || "";
              return;
            }
            list.forEach(function (item) {
              if (item.existing_slug) renderExternalExisting(lookupResultsEl, item);
              else renderExternalNew(lookupResultsEl, item);
            });
          })
          .catch(function (err) {
            if (err && err.name === "AbortError") return;
            lookupResultsEl.textContent = "";
            if (lookupStatusEl) lookupStatusEl.textContent = lookupStatusEl.dataset.errorText || "";
          });
      }, 500);
    }

    function runAll() {
      runLocal();
      runExternal();
    }

    lookupBtn.addEventListener("click", runAll);
    if (lookupInput) {
      lookupInput.addEventListener("input", runAll);
      lookupInput.addEventListener("keydown", function (e) {
        if (e.key === "Enter") {
          e.preventDefault();
          runAll();
        }
      });
    }
  }

  // Optional auto-translate draft button
  var translateBtn = document.querySelector("[data-translate-btn]");
  if (translateBtn) {
    var translateErr = document.querySelector("[data-translate-error]");
    translateBtn.addEventListener("click", function () {
      var src = document.querySelector("[name='synopsis_en']");
      var dst = document.querySelector("[name='synopsis_ckb']");
      var csrf = document.querySelector("meta[name='csrf-token']");
      if (!src || !dst || !src.value.trim()) return;

      if (translateErr) {
        translateErr.textContent = "";
        translateErr.hidden = true;
      }
      translateBtn.disabled = true;
      fetch(BASE + "/api/translate-draft", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": csrf ? csrf.getAttribute("content") : ""
        },
        body: JSON.stringify({ text: src.value.trim(), target: "ckb" })
      })
        .then(function (resp) {
          if (!resp.ok) throw new Error("translate failed");
          return resp.json();
        })
        .then(function (data) {
          if (data && data.translated_text) {
            dst.value = data.translated_text;
          } else {
            throw new Error("empty translation");
          }
        })
        .catch(function () {
          if (translateErr) {
            translateErr.textContent = translateErr.dataset.errorText || "Translation failed";
            translateErr.hidden = false;
          }
        })
        .finally(function () {
          translateBtn.disabled = false;
        });
    });
  }

  // Submit form: inline poster size validation (<= 5 MB) + local preview
  var submitForm = document.getElementById("submit-form");
  if (submitForm) {
    var posterInput = submitForm.querySelector("[name='poster_file']");
    var posterError = submitForm.querySelector("[data-poster-error]");
    var posterPreview = submitForm.querySelector("[data-poster-preview]");
    var maxPosterBytes = 5 * 1024 * 1024;
    var previewURL = null;

    function validatePosterFile() {
      if (!posterInput || !posterInput.files || posterInput.files.length === 0) {
        if (posterInput) posterInput.setCustomValidity("");
        if (posterError) {
          posterError.textContent = "";
          posterError.hidden = true;
        }
        return true;
      }
      var file = posterInput.files[0];
      if (file.size > maxPosterBytes) {
        var msg = posterInput.dataset.maxError || "File exceeds 5 MB limit";
        posterInput.setCustomValidity(msg);
        if (posterError) {
          posterError.textContent = msg;
          posterError.hidden = false;
        }
        return false;
      }
      posterInput.setCustomValidity("");
      if (posterError) {
        posterError.textContent = "";
        posterError.hidden = true;
      }
      if (posterPreview && typeof URL !== "undefined" && URL.createObjectURL) {
        if (previewURL) URL.revokeObjectURL(previewURL);
        previewURL = URL.createObjectURL(file);
        posterPreview.src = previewURL;
        posterPreview.hidden = false;
      }
      return true;
    }

    if (posterInput) {
      posterInput.addEventListener("change", validatePosterFile);
    }

    // Game-only questions (addiction, pay-to-win, loot boxes) apply to games only.
    var mediaSelect = submitForm.querySelector("[name='media_type']");
    function syncGameQuestions() {
      var isGame = mediaSelect && mediaSelect.value === "game";
      submitForm.querySelectorAll("[data-games-only]").forEach(function (row) {
        row.hidden = !isGame;
        row.querySelectorAll("input").forEach(function (inp) { inp.disabled = !isGame; });
      });
    }
    if (mediaSelect) {
      mediaSelect.addEventListener("change", syncGameQuestions);
      syncGameQuestions();
    }

    // At least one title is needed.
    var titleError = submitForm.querySelector("[data-title-error]");
    function hasTitle() {
      return Array.prototype.some.call(submitForm.querySelectorAll("input[name^='title_']"), function (inp) {
        return inp.value.trim() !== "";
      });
    }

    // ---- Step-by-step: 1 Find & type, 2 Details, 3 Ratings ----------------------------
    var steps = Array.prototype.slice.call(submitForm.querySelectorAll("[data-step]"));
    var stepper = submitForm.querySelector("[data-stepper]");
    var goToStep = null;
    if (steps.length === 3 && stepper) {
      var cur = 0;
      var fill = stepper.querySelector("[data-stepper-fill]");
      var count = stepper.querySelector("[data-stepper-count]");
      var items = Array.prototype.slice.call(stepper.querySelectorAll("[data-stepper-item]"));
      var nextText = steps[0].getAttribute("data-next") || "Next";
      var backText = steps[0].getAttribute("data-back") || "Back";

      function stepValid(i) {
        var fields = steps[i].querySelectorAll("input, select, textarea");
        for (var k = 0; k < fields.length; k++) {
          var f = fields[k];
          if (f.disabled || f.type === "hidden") continue;
          if (!f.checkValidity()) { f.reportValidity(); return false; }
        }
        if (i === 1 && !hasTitle()) {
          if (titleError) { titleError.hidden = false; }
          var t = submitForm.querySelector("input[name='title_ckb']");
          if (t) { t.focus(); }
          return false;
        }
        if (i === 1 && titleError) { titleError.hidden = true; }
        return true;
      }

      goToStep = function (i, noScroll) {
        cur = i;
        steps.forEach(function (st, k) { st.hidden = k !== i; });
        items.forEach(function (it, k) {
          it.classList.toggle("active", k === i);
          it.classList.toggle("done", k < i);
        });
        if (fill) { fill.style.width = ((i + 1) / steps.length * 100) + "%"; }
        if (count) { count.textContent = (stepper.getAttribute("data-counter") || "{n}/{total}").replace("{n}", i + 1).replace("{total}", steps.length); }
        if (!noScroll) {
          var y = submitForm.getBoundingClientRect().top + window.pageYOffset - headerOffset() - 8;
          window.scrollTo({ top: Math.max(0, y), behavior: "smooth" });
        }
      };

      steps.forEach(function (st, i) {
        var nav = document.createElement("div");
        nav.className = "step-nav";
        if (i > 0) {
          var back = document.createElement("button");
          back.type = "button";
          back.className = "btn btn-secondary";
          back.textContent = backText;
          back.addEventListener("click", function () { goToStep(i - 1); });
          nav.appendChild(back);
        }
        if (i < steps.length - 1) {
          var next = document.createElement("button");
          next.type = "button";
          next.className = "btn btn-primary";
          next.textContent = nextText;
          next.addEventListener("click", function () { if (stepValid(i)) { goToStep(i + 1); } });
          nav.appendChild(next);
          st.appendChild(nav);
        } else {
          var submitWrap = st.querySelector(".step-submit");
          if (submitWrap) { submitWrap.insertBefore(nav, submitWrap.firstChild); } else { st.appendChild(nav); }
        }
      });

      items.forEach(function (it, k) {
        it.addEventListener("click", function () {
          if (k <= cur) { goToStep(k); return; }
          for (var j = cur; j < k; j++) { if (!stepValid(j)) { goToStep(j); return; } }
          goToStep(k);
        });
      });

      document.addEventListener("parezraw:lookup-applied", function (ev) {
        var note = submitForm.querySelector("[data-filled-note]");
        if (note) {
          note.textContent = (note.getAttribute("data-template") || "{source}").replace("{source}", (ev.detail && ev.detail.source) || "");
          note.hidden = false;
        }
        goToStep(1);
      });

      // Keep the sticky step bar just below the sticky site header.
      function headerOffset() {
        var h = document.querySelector(".site-header");
        return h ? h.getBoundingClientRect().height : 0;
      }
      function placeStepper() { stepper.style.top = (headerOffset() + 6) + "px"; }
      window.addEventListener("resize", placeStepper);
      placeStepper();

      stepper.hidden = false;
      var start = submitForm.hasAttribute("data-is-edit") ? 1 : 0;
      if (submitForm.hasAttribute("data-has-error")) { start = hasTitle() ? 2 : 1; }
      goToStep(start, true);
    }

    var setAllZeroBtn = submitForm.querySelector("[data-set-all-zero]");
    if (setAllZeroBtn) {
      setAllZeroBtn.addEventListener("click", function () {
        submitForm.querySelectorAll(".level-pills").forEach(function (group) {
          var radios = group.querySelectorAll("input[type='radio']");
          var hasChecked = Array.prototype.some.call(radios, function (r) { return r.checked; });
          if (!hasChecked) {
            var zero = group.querySelector("input[type='radio'][value='0']");
            if (zero && !zero.disabled) { zero.checked = true; }
          }
        });
      });
    }

    submitForm.addEventListener("submit", function (e) {
      if (!hasTitle()) {
        e.preventDefault();
        if (goToStep) { goToStep(1); }
        if (titleError) { titleError.hidden = false; }
        var first = submitForm.querySelector("input[name='title_ckb']");
        if (first) { first.focus(); }
        return;
      }
      if (titleError) { titleError.hidden = true; }
      if (!validatePosterFile()) {
        e.preventDefault();
        if (posterInput && posterInput.reportValidity) {
          posterInput.reportValidity();
        }
      }
    });
  }

  // Confirmation guard for destructive submit buttons (opt-in per button).
  document.querySelectorAll("form").forEach(function (form) {
    form.addEventListener("submit", function (e) {
      var btn = e.submitter;
      if (btn && btn.hasAttribute("data-confirm")) {
        var msg = btn.getAttribute("data-confirm-msg") || "Are you sure?";
        if (!window.confirm(msg)) {
          e.preventDefault();
        }
      }
    });
  });
})();

// Flag icon tooltips: one floating element (cards clip overflow), shown on
// hover, keyboard focus, or tap (tapping focuses the icon; tapping elsewhere
// blurs it). Content is set with textContent only.
(function () {
  "use strict";
  var tip = null;
  var current = null;

  function ensureTip() {
    if (tip) return tip;
    tip = document.createElement("div");
    tip.className = "flag-tip";
    tip.setAttribute("role", "tooltip");
    tip.id = "flag-tip";
    tip.hidden = true;
    document.body.appendChild(tip);
    return tip;
  }

  function levelClass(el) {
    var m = /\blevel-(\d)\b/.exec(el.className);
    return m ? "tip-l" + m[1] : ""; // own names: global .level-N adds a background
  }

  function show(el) {
    var t = ensureTip();
    current = el;
    while (t.firstChild) t.removeChild(t.firstChild);
    var title = document.createElement("strong");
    title.textContent = el.getAttribute("data-tip") || "";
    t.appendChild(title);
    var lvl = el.getAttribute("data-tip-level");
    if (lvl) {
      var l = document.createElement("span");
      l.className = "tip-level " + levelClass(el);
      l.textContent = lvl;
      t.appendChild(l);
    }
    var detail = el.getAttribute("data-tip-detail");
    if (detail) {
      var d = document.createElement("span");
      d.className = "tip-detail";
      d.textContent = detail;
      t.appendChild(d);
    }
    t.dir = document.documentElement.dir || "auto";
    t.hidden = false;
    el.setAttribute("aria-describedby", "flag-tip");

    // Above the icon when there is room, otherwise below; clamped to the viewport.
    var r = el.getBoundingClientRect();
    var tw = t.offsetWidth, th = t.offsetHeight, gap = 8, pad = 8;
    var left = r.left + r.width / 2 - tw / 2;
    left = Math.max(pad, Math.min(left, window.innerWidth - tw - pad));
    var top = r.top - th - gap;
    if (top < pad) top = r.bottom + gap;
    t.style.left = Math.round(left) + "px";
    t.style.top = Math.round(top) + "px";
  }

  function hide() {
    if (current) current.removeAttribute("aria-describedby");
    current = null;
    if (tip) tip.hidden = true;
  }

  function target(e) {
    return e.target && e.target.closest ? e.target.closest(".flag-ico[data-tip]") : null;
  }

  document.addEventListener("mouseover", function (e) { var el = target(e); if (el && el !== current) show(el); });
  document.addEventListener("mouseout", function (e) {
    var el = target(e);
    if (el && el === current && !el.contains(e.relatedTarget) && document.activeElement !== el) hide();
  });
  document.addEventListener("focusin", function (e) { var el = target(e); if (el) show(el); });
  document.addEventListener("focusout", function (e) { if (target(e)) hide(); });
  document.addEventListener("keydown", function (e) { if (e.key === "Escape") hide(); });
  window.addEventListener("scroll", hide, { passive: true });
  window.addEventListener("resize", hide);
})();
