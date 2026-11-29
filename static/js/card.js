/* Shareable JPG rating card generator.
 * Draws the embedded #work-card-data payload onto an offscreen canvas
 * (1920x1080 landscape / 1200x1500 portrait) and provides Download JPG
 * and Copy Image with a clipboard fallback toast. Same-origin poster
 * images keep the canvas export untainted.
 */
(function () {
  'use strict';

  var dataEl = document.getElementById('work-card-data');
  var mount = document.getElementById('work-card-mount');
  if (!dataEl || !mount) {
    return;
  }

  var card;
  try {
    card = JSON.parse(dataEl.textContent || '');
  } catch (err) {
    return;
  }
  if (!card || !card.title) {
    return;
  }

  var canvas = document.getElementById('work-card-canvas');
  if (!canvas) {
    canvas = document.createElement('canvas');
    canvas.hidden = true;
    document.body.appendChild(canvas);
  }
  var ctx = canvas.getContext('2d');
  if (!ctx) {
    return;
  }

  var baseMeta = document.querySelector('meta[name="base-path"]');
  var BASE = (baseMeta && baseMeta.getAttribute('content')) || '';

  var SIZES = {
    landscape: [1920, 1080],
    portrait: [1200, 1500]
  };

  var PALETTE = {
    canvasBg: '#e2e8f0',
    cardBg: '#ffffff',
    surface2: '#f8fafc',
    surface3: '#e2e8f0',
    text: '#0f172a',
    muted: '#475569',
    accent: '#1d4ed8',
    accentSoft: '#eff6ff',
    border: '#cbd5e1',
    borderSoft: '#e2e8f0',
    level: ['#15803d', '#a16207', '#c2410c', '#b91c1c'],
    levelBg: ['#dcfce7', '#fef9c3', '#ffedd5', '#fee2e2'],
    levelBorder: ['#86efac', '#fde047', '#fdba74', '#fca5a5'],
    excBg: '#dcfce7',
    excBorder: '#86efac',
    excText: '#15803d'
  };

  var FONT_STACK = "'Vazirmatn', 'Noto Sans', 'Noto Sans Arabic', 'Segoe UI', Tahoma, sans-serif";

  var state = {
    format: 'landscape',
    poster: null,
    posterFailed: false,
    logo: null
  };
  var toastTimer = null;

  function isRTL() {
    return card.dir === 'rtl';
  }

  function roundRect(c, x, y, w, h, r) {
    var radius = Math.min(r, w / 2, h / 2);
    c.beginPath();
    if (c.roundRect) {
      c.roundRect(x, y, w, h, radius);
      return;
    }
    c.moveTo(x + radius, y);
    c.lineTo(x + w - radius, y);
    c.arcTo(x + w, y, x + w, y + radius, radius);
    c.lineTo(x + w, y + h - radius);
    c.arcTo(x + w, y + h, x + w - radius, y + h, radius);
    c.lineTo(x + radius, y + h);
    c.arcTo(x, y + h, x, y + h - radius, radius);
    c.lineTo(x, y + radius);
    c.arcTo(x, y, x + radius, y, radius);
    c.closePath();
  }

  function wrapText(c, text, font, maxWidth, maxLines) {
    c.font = font;
    var words = String(text).split(/\s+/).filter(Boolean);
    if (!words.length) {
      return [];
    }
    var lines = [];
    var line = '';
    for (var i = 0; i < words.length; i++) {
      var candidate = line ? line + ' ' + words[i] : words[i];
      if (c.measureText(candidate).width <= maxWidth || !line) {
        line = candidate;
      } else {
        lines.push(line);
        line = words[i];
        if (lines.length >= maxLines) {
          lines[lines.length - 1] += '…';
          return lines;
        }
      }
    }
    if (line) {
      lines.push(line);
    }
    return lines;
  }

  function drawBackdrop(W, H) {
    ctx.fillStyle = PALETTE.canvasBg;
    ctx.fillRect(0, 0, W, H);

    if (state.poster) {
      ctx.save();
      if ('filter' in ctx) {
        ctx.filter = 'blur(42px) saturate(1.15)';
      }
      var img = state.poster;
      var scale = Math.max(W / img.width, H / img.height) * 1.15;
      var dw = img.width * scale;
      var dh = img.height * scale;
      ctx.drawImage(img, (W - dw) / 2, (H - dh) / 2, dw, dh);
      ctx.restore();

      ctx.fillStyle = 'rgba(248, 250, 252, 0.78)';
      ctx.fillRect(0, 0, W, H);
    }
  }

  function drawPosterBox(x, y, w, h) {
    ctx.save();
    ctx.shadowColor = 'rgba(15, 23, 42, 0.22)';
    ctx.shadowBlur = 32;
    ctx.shadowOffsetY = 12;
    roundRect(ctx, x, y, w, h, 22);
    ctx.fillStyle = PALETTE.surface2;
    ctx.fill();
    ctx.restore();

    ctx.save();
    roundRect(ctx, x, y, w, h, 22);
    ctx.clip();
    ctx.fillStyle = PALETTE.surface2;
    ctx.fillRect(x, y, w, h);

    if (state.poster) {
      var img = state.poster;
      ctx.imageSmoothingEnabled = true;
      ctx.imageSmoothingQuality = 'high';
      var scale = Math.max(w / img.width, h / img.height);
      var dw = img.width * scale;
      var dh = img.height * scale;
      ctx.drawImage(img, x + (w - dw) / 2, y + (h - dh) / 2, dw, dh);
    } else if (!state.posterFailed && card.poster_url) {
      ctx.fillStyle = PALETTE.surface3;
      ctx.fillRect(x, y, w, h);
      ctx.fillStyle = PALETTE.muted;
      ctx.font = '600 32px ' + FONT_STACK;
      ctx.textAlign = 'center';
      ctx.fillText('…', x + w / 2, y + h / 2);
    } else {
      ctx.fillStyle = PALETTE.surface3;
      ctx.fillRect(x, y, w, h);
      ctx.fillStyle = PALETTE.muted;
      ctx.font = '700 36px ' + FONT_STACK;
      ctx.textAlign = 'center';
      var lines = wrapText(ctx, card.title, ctx.font, w - 48, 3);
      var startY = y + h / 2 - ((lines.length - 1) * 28);
      for (var li = 0; li < lines.length; li++) {
        ctx.fillText(lines[li], x + w / 2, startY + li * 54);
      }
    }
    ctx.restore();

    ctx.save();
    roundRect(ctx, x, y, w, h, 22);
    ctx.strokeStyle = 'rgba(255, 255, 255, 0.7)';
    ctx.lineWidth = 3;
    ctx.stroke();
    ctx.restore();
  }

  function drawPill(text, font, fillColor, textColor, borderColor, anchorX, y, alignRight, height) {
    ctx.save();
    ctx.font = font;
    var padX = 22;
    var tw = ctx.measureText(text).width;
    var th = height || 48;
    var pw = tw + padX * 2;
    var x = alignRight ? anchorX - pw : anchorX;
    roundRect(ctx, x, y, pw, th, 14);
    ctx.fillStyle = fillColor;
    ctx.fill();
    ctx.strokeStyle = borderColor || PALETTE.border;
    ctx.lineWidth = 2;
    ctx.stroke();
    ctx.fillStyle = textColor;
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    ctx.fillText(text, x + pw / 2, y + th / 2 + 1);
    ctx.restore();
    return pw;
  }

  function drawPillFlow(items, font, fillColor, textColor, borderColor, startX, endX, startY, rtl) {
    if (!items || !items.length) {
      return startY;
    }
    ctx.save();
    ctx.font = font;
    var gap = 14;
    var rowH = 48;
    var padX = 22;
    var curX = rtl ? endX : startX;
    var curY = startY;
    var maxW = endX - startX;

    for (var i = 0; i < items.length; i++) {
      var text = items[i];
      var pw = Math.min(ctx.measureText(text).width + padX * 2, maxW);
      if (rtl) {
        if (curX - pw < startX && curX < endX) {
          curX = endX;
          curY += rowH + 12;
        }
        drawPill(text, font, fillColor, textColor, borderColor, curX, curY, true, rowH);
        curX -= (pw + gap);
      } else {
        if (curX + pw > endX && curX > startX) {
          curX = startX;
          curY += rowH + 12;
        }
        drawPill(text, font, fillColor, textColor, borderColor, curX, curY, false, rowH);
        curX += (pw + gap);
      }
    }
    ctx.restore();
    return curY + rowH;
  }

  function drawCenteredPillRow(items, font, fillColor, textColor, borderColor, centerX, maxW, startY) {
    if (!items || !items.length) {
      return startY;
    }
    ctx.save();
    ctx.font = font;
    var gap = 14;
    var rowH = 46;
    var padX = 22;

    // Group into rows
    var rows = [];
    var row = [];
    var rowW = 0;
    for (var i = 0; i < items.length; i++) {
      var pw = Math.min(ctx.measureText(items[i]).width + padX * 2, maxW);
      var nextW = row.length ? rowW + gap + pw : pw;
      if (row.length && nextW > maxW) {
        rows.push({ items: row, width: rowW });
        row = [{ text: items[i], w: pw }];
        rowW = pw;
      } else {
        row.push({ text: items[i], w: pw });
        rowW = nextW;
      }
    }
    if (row.length) {
      rows.push({ items: row, width: rowW });
    }

    var curY = startY;
    for (var r = 0; r < rows.length; r++) {
      var curX = centerX - rows[r].width / 2;
      for (var j = 0; j < rows[r].items.length; j++) {
        var it = rows[r].items[j];
        drawPill(it.text, font, fillColor, textColor, borderColor, curX, curY, false, rowH);
        curX += it.w + gap;
      }
      curY += rowH + 12;
    }
    ctx.restore();
    return curY - 12;
  }

  function drawRowText(text, font, color, anchorX, y, align) {
    ctx.save();
    ctx.font = font;
    ctx.fillStyle = color;
    ctx.textAlign = align;
    ctx.textBaseline = 'alphabetic';
    ctx.fillText(text, anchorX, y);
    ctx.restore();
  }

  function formatLevelBadge() {
    var lvl = Math.max(0, Math.min(3, card.max_level | 0));
    var shortLbl = card.level_short || ('' + lvl);
    var fullLbl = card.level_label || '';
    if (fullLbl && fullLbl !== shortLbl) {
      return shortLbl + ' — ' + fullLbl;
    }
    return shortLbl;
  }

  function drawVerdictBanner(x, y, w, lvl, titleText, subText) {
    var h = subText ? 116 : 82;
    ctx.save();
    roundRect(ctx, x, y, w, h, 18);
    ctx.fillStyle = PALETTE.levelBg[lvl];
    ctx.fill();
    ctx.strokeStyle = PALETTE.levelBorder[lvl];
    ctx.lineWidth = 2;
    ctx.stroke();

    ctx.fillStyle = PALETTE.level[lvl];
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    ctx.font = '800 34px ' + FONT_STACK;
    if (subText) {
      ctx.fillText(titleText, x + w / 2, y + 40);
      ctx.fillStyle = PALETTE.text;
      ctx.font = '500 24px ' + FONT_STACK;
      var lines = wrapText(ctx, subText, ctx.font, w - 48, 1);
      ctx.fillText(lines[0] || subText, x + w / 2, y + 82);
    } else {
      ctx.fillText(titleText, x + w / 2, y + h / 2 + 1);
    }
    ctx.restore();
    return h;
  }

  function drawFooter(contentX, contentW, dividerY, footerY) {
    ctx.save();
    ctx.strokeStyle = PALETTE.borderSoft;
    ctx.lineWidth = 2;
    ctx.beginPath();
    ctx.moveTo(contentX, dividerY);
    ctx.lineTo(contentX + contentW, dividerY);
    ctx.stroke();

    var logoSize = 40;
    var brandX = isRTL() ? (contentX + contentW) : contentX;
    var verX = isRTL() ? contentX : (contentX + contentW);

    if (state.logo) {
      var lx = isRTL() ? (brandX - logoSize) : brandX;
      ctx.drawImage(state.logo, lx, footerY - 28, logoSize, logoSize);
      brandX = isRTL() ? (brandX - logoSize - 14) : (brandX + logoSize + 14);
    }

    ctx.font = '700 24px ' + FONT_STACK;
    ctx.fillStyle = PALETTE.text;
    ctx.textAlign = isRTL() ? 'right' : 'left';
    ctx.textBaseline = 'alphabetic';
    ctx.fillText(card.footer_brand || card.brand || card.site_name || 'Parezraw', brandX, footerY);

    ctx.font = '600 22px ' + FONT_STACK;
    ctx.fillStyle = PALETTE.muted;
    ctx.textAlign = isRTL() ? 'left' : 'right';
    ctx.fillText('v' + (card.guide_version || 1), verX, footerY);
    ctx.restore();
  }

  function renderLandscape(W, H) {
    drawBackdrop(W, H);

    var outerPad = 48;
    var cardX = outerPad;
    var cardY = outerPad;
    var cardW = W - outerPad * 2;
    var cardH = H - outerPad * 2;

    ctx.save();
    ctx.shadowColor = 'rgba(15, 23, 42, 0.14)';
    ctx.shadowBlur = 40;
    ctx.shadowOffsetY = 16;
    roundRect(ctx, cardX, cardY, cardW, cardH, 30);
    ctx.fillStyle = PALETTE.cardBg;
    ctx.fill();
    ctx.restore();

    ctx.save();
    roundRect(ctx, cardX, cardY, cardW, cardH, 30);
    ctx.clip();
    ctx.fillStyle = PALETTE.accent;
    ctx.fillRect(cardX, cardY, cardW, 10);
    ctx.restore();

    ctx.save();
    roundRect(ctx, cardX, cardY, cardW, cardH, 30);
    ctx.strokeStyle = 'rgba(203, 213, 225, 0.85)';
    ctx.lineWidth = 2;
    ctx.stroke();
    ctx.restore();

    var innerPad = 56;
    var contentX = cardX + innerPad;
    var contentY = cardY + innerPad + 8;
    var contentW = cardW - innerPad * 2;
    var footerY = cardY + cardH - 36;
    var dividerY = cardY + cardH - 86;

    var posterH = dividerY - contentY - 22;
    var posterW = Math.round(posterH * (2 / 3));
    var posterX = isRTL() ? (contentX + contentW - posterW) : contentX;
    drawPosterBox(posterX, contentY, posterW, posterH);

    var textW = contentW - posterW - 60;
    var textX = isRTL() ? contentX : (contentX + posterW + 60);
    var rightEdge = textX + textW;
    var anchorX = isRTL() ? rightEdge : textX;
    var align = isRTL() ? 'right' : 'left';
    var y = contentY + 46;

    var titleFont = '800 58px ' + FONT_STACK;
    var lines = wrapText(ctx, card.title, titleFont, textW, 2);
    for (var ti = 0; ti < lines.length; ti++) {
      drawRowText(lines[ti], titleFont, PALETTE.text, anchorX, y, align);
      y += 70;
    }

    if (card.alt_title) {
      var altFont = '500 30px ' + FONT_STACK;
      var altLines = wrapText(ctx, card.alt_title, altFont, textW, 1);
      drawRowText(altLines[0] || card.alt_title, altFont, PALETTE.muted, anchorX, y + 2, align);
      y += 48;
    }

    var metaParts = [];
    if (card.media_type_label) metaParts.push(card.media_type_label);
    if (card.release_year) metaParts.push(String(card.release_year));
    if (card.length_label) metaParts.push(card.length_label);
    if (metaParts.length) {
      drawRowText(metaParts.join('  •  '), '600 28px ' + FONT_STACK, PALETTE.muted, anchorX, y + 6, align);
      y += 46;
    }

    y += 10;
    var lvl = Math.max(0, Math.min(3, card.max_level | 0));
    var verdictTitle = formatLevelBadge();
    var verdictSub = (!card.flags || !card.flags.length) ? (card.level_desc || '') : '';
    var vh = drawVerdictBanner(textX, y, textW, lvl, verdictTitle, verdictSub);
    y += vh + 28;

    if (card.flags && card.flags.length) {
      var flagFont = '700 26px ' + FONT_STACK;
      var noteFont = '400 23px ' + FONT_STACK;
      for (var fi = 0; fi < card.flags.length && y < dividerY - 64; fi++) {
        var flag = card.flags[fi];
        var fl = Math.max(0, Math.min(3, flag.level | 0));
        var label = flag.label || flag.key;
        var fShort = flag.level_short || ('' + fl);
        drawPill(label + ' · ' + fShort, flagFont, PALETTE.levelBg[fl], PALETTE.level[fl], PALETTE.levelBorder[fl], anchorX, y, isRTL(), 48);
        y += 60;
        if (flag.note && y < dividerY - 24) {
          var noteLines = wrapText(ctx, flag.note, noteFont, textW, 1);
          if (noteLines.length) {
            drawRowText(noteLines[0], noteFont, PALETTE.muted, anchorX, y + 2, align);
            y += 38;
          }
        }
      }
    }

    if (card.exceptions && card.exceptions.length && y < dividerY - 56) {
      var exItems = card.exceptions.map(function (ex) {
        return '✓ ' + (typeof ex === 'string' ? ex : (ex.label || ex.key));
      });
      y = drawPillFlow(exItems, '700 23px ' + FONT_STACK, PALETTE.excBg, PALETTE.excText, PALETTE.excBorder, textX, rightEdge, y, isRTL()) + 20;
    }

    if (card.helpers && card.helpers.length && y < dividerY - 24) {
      var helpersText = card.helpers.join(' • ');
      var helperLines = wrapText(ctx, helpersText, '500 22px ' + FONT_STACK, textW, 1);
      drawRowText(helperLines[0] || helpersText, '500 22px ' + FONT_STACK, PALETTE.muted, anchorX, y + 10, align);
    }

    drawFooter(contentX, contentW, dividerY, footerY);
  }

  function renderPortrait(W, H) {
    drawBackdrop(W, H);

    var outerPad = 44;
    var cardX = outerPad;
    var cardY = outerPad;
    var cardW = W - outerPad * 2;
    var cardH = H - outerPad * 2;

    ctx.save();
    ctx.shadowColor = 'rgba(15, 23, 42, 0.14)';
    ctx.shadowBlur = 40;
    ctx.shadowOffsetY = 16;
    roundRect(ctx, cardX, cardY, cardW, cardH, 30);
    ctx.fillStyle = PALETTE.cardBg;
    ctx.fill();
    ctx.restore();

    ctx.save();
    roundRect(ctx, cardX, cardY, cardW, cardH, 30);
    ctx.clip();
    ctx.fillStyle = PALETTE.accent;
    ctx.fillRect(cardX, cardY, cardW, 10);
    ctx.restore();

    ctx.save();
    roundRect(ctx, cardX, cardY, cardW, cardH, 30);
    ctx.strokeStyle = 'rgba(203, 213, 225, 0.85)';
    ctx.lineWidth = 2;
    ctx.stroke();
    ctx.restore();

    var innerPad = 56;
    var contentX = cardX + innerPad;
    var contentY = cardY + innerPad + 10;
    var contentW = cardW - innerPad * 2;
    var centerX = contentX + contentW / 2;
    var footerY = cardY + cardH - 36;
    var dividerY = cardY + cardH - 86;

    // Prominent centered 2:3 poster at top
    var hasFlags = card.flags && card.flags.length > 0;
    var posterH = hasFlags ? 570 : 660;
    var posterW = Math.round(posterH * (2 / 3));
    var posterX = centerX - posterW / 2;
    drawPosterBox(posterX, contentY, posterW, posterH);

    var y = contentY + posterH + 58;

    // Centered Title & Meta
    var titleFont = '800 54px ' + FONT_STACK;
    var lines = wrapText(ctx, card.title, titleFont, contentW, 2);
    for (var ti = 0; ti < lines.length; ti++) {
      drawRowText(lines[ti], titleFont, PALETTE.text, centerX, y, 'center');
      y += 66;
    }

    if (card.alt_title) {
      var altFont = '500 28px ' + FONT_STACK;
      var altLines = wrapText(ctx, card.alt_title, altFont, contentW, 1);
      drawRowText(altLines[0] || card.alt_title, altFont, PALETTE.muted, centerX, y - 4, 'center');
      y += 42;
    }

    var metaParts = [];
    if (card.media_type_label) metaParts.push(card.media_type_label);
    if (card.release_year) metaParts.push(String(card.release_year));
    if (card.length_label) metaParts.push(card.length_label);
    if (metaParts.length) {
      drawRowText(metaParts.join('  •  '), '600 26px ' + FONT_STACK, PALETTE.muted, centerX, y + 2, 'center');
      y += 42;
    }

    // Full-width Verdict Banner
    y += 10;
    var lvl = Math.max(0, Math.min(3, card.max_level | 0));
    var verdictTitle = formatLevelBadge();
    var verdictSub = !hasFlags ? (card.level_desc || '') : '';
    var vh = drawVerdictBanner(contentX, y, contentW, lvl, verdictTitle, verdictSub);
    y += vh + 24;

    if (hasFlags) {
      var rightEdge = contentX + contentW;
      var anchorX = isRTL() ? rightEdge : contentX;
      var align = isRTL() ? 'right' : 'left';
      var flagFont = '700 25px ' + FONT_STACK;
      var noteFont = '400 22px ' + FONT_STACK;
      for (var fi = 0; fi < card.flags.length && y < dividerY - 64; fi++) {
        var flag = card.flags[fi];
        var fl = Math.max(0, Math.min(3, flag.level | 0));
        var label = flag.label || flag.key;
        var fShort = flag.level_short || ('' + fl);
        drawPill(label + ' · ' + fShort, flagFont, PALETTE.levelBg[fl], PALETTE.level[fl], PALETTE.levelBorder[fl], anchorX, y, isRTL(), 46);
        y += 56;
        if (flag.note && y < dividerY - 24) {
          var noteLines = wrapText(ctx, flag.note, noteFont, contentW, 1);
          if (noteLines.length) {
            drawRowText(noteLines[0], noteFont, PALETTE.muted, anchorX, y + 2, align);
            y += 34;
          }
        }
      }
    }

    if (card.exceptions && card.exceptions.length && y < dividerY - 52) {
      var exItems = card.exceptions.map(function (ex) {
        return '✓ ' + (typeof ex === 'string' ? ex : (ex.label || ex.key));
      });
      y = drawCenteredPillRow(exItems, '700 22px ' + FONT_STACK, PALETTE.excBg, PALETTE.excText, PALETTE.excBorder, centerX, contentW, y) + 20;
    }

    if (card.helpers && card.helpers.length && y < dividerY - 22) {
      var helpersText = card.helpers.join(' • ');
      var helperLines = wrapText(ctx, helpersText, '500 22px ' + FONT_STACK, contentW, 1);
      drawRowText(helperLines[0] || helpersText, '500 22px ' + FONT_STACK, PALETTE.muted, centerX, y + 10, 'center');
    }

    drawFooter(contentX, contentW, dividerY, footerY);
  }

  function render() {
    var size = SIZES[state.format] || SIZES.landscape;
    var W = size[0];
    var H = size[1];
    canvas.width = W;
    canvas.height = H;
    if (state.format === 'portrait') {
      renderPortrait(W, H);
    } else {
      renderLandscape(W, H);
    }
  }

  function setFormat(next) {
    if (!SIZES[next] || state.format === next) {
      return;
    }
    state.format = next;
    render();
  }

  function showToast(message) {
    var toast = document.getElementById('card-toast');
    if (!toast) {
      return;
    }
    toast.textContent = message;
    toast.hidden = false;
    if (toastTimer) {
      clearTimeout(toastTimer);
    }
    toastTimer = setTimeout(function () {
      toast.hidden = true;
    }, 3500);
  }

  function toImageBlob(mime, quality, cb) {
    if (canvas.toBlob) {
      canvas.toBlob(function (blob) {
        cb(blob);
      }, mime, quality);
      return;
    }
    cb(dataURLtoBlob(canvas.toDataURL(mime, quality)));
  }

  function toJpegBlob(cb) {
    toImageBlob('image/jpeg', 0.95, cb);
  }

  function toPngBlob(cb) {
    toImageBlob('image/png', 1.0, cb);
  }

  function dataURLtoBlob(dataURL) {
    var parts = dataURL.split(',');
    var mime = parts[0].match(/:(.*?);/)[1];
    var bytes = atob(parts[1]);
    var buf = new Uint8Array(bytes.length);
    for (var i = 0; i < bytes.length; i++) {
      buf[i] = bytes.charCodeAt(i);
    }
    return new Blob([buf], { type: mime });
  }

  if (card.poster_url) {
    var img = new Image();
    img.decoding = 'async';
    img.onload = function () {
      state.poster = img;
      render();
    };
    img.onerror = function () {
      state.posterFailed = true;
      render();
    };
    img.src = card.poster_url;
  }

  var logoImg = new Image();
  logoImg.decoding = 'async';
  logoImg.onload = function () {
    state.logo = logoImg;
    render();
  };
  logoImg.src = BASE + '/static/img/logo.png';

  var formatBtns = document.querySelectorAll('.card-format-btn');
  for (var bi = 0; bi < formatBtns.length; bi++) {
    (function (btn) {
      btn.addEventListener('click', function () {
        setFormat(btn.getAttribute('data-card-format'));
        for (var i = 0; i < formatBtns.length; i++) {
          var active = formatBtns[i] === btn;
          formatBtns[i].classList.toggle('card-format-active', active);
          formatBtns[i].setAttribute('aria-pressed', active ? 'true' : 'false');
        }
      });
    })(formatBtns[bi]);
  }

  var downloadBtn = document.getElementById('card-download');
  if (downloadBtn) {
    downloadBtn.addEventListener('click', function () {
      toJpegBlob(function (blob) {
        if (!blob) {
          showToast(card.download_label || 'Download failed');
          return;
        }
        var url = URL.createObjectURL(blob);
        var a = document.createElement('a');
        a.href = url;
        a.download = 'parezraw-' + (card.slug || 'card') + '.jpg';
        document.body.appendChild(a);
        a.click();
        document.body.removeChild(a);
        setTimeout(function () {
          URL.revokeObjectURL(url);
        }, 1000);
      });
    });
  }

  var copyBtn = document.getElementById('card-copy');
  if (copyBtn) {
    copyBtn.addEventListener('click', function () {
      toPngBlob(function (blob) {
        if (!blob) {
          showToast(card.copy_fail || 'Copy failed');
          return;
        }
        try {
          navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })])
            .then(function () {
              showToast(card.copied_label || 'Image copied!');
            })
            .catch(function () {
              showToast(card.copy_fail || 'Copy failed');
            });
        } catch (err) {
          showToast(card.copy_fail || 'Copy failed');
        }
      });
    });
  }

  render();
})();
