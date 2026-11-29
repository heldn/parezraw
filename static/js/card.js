/* Task 9: Shareable Muhafid-style JPG card generator.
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

  var SIZES = {
    landscape: [1920, 1080],
    portrait: [1200, 1500]
  };

  var PALETTE = {
    bg: '#081713',
    surface: '#10251e',
    surface3: '#224538',
    text: '#f5f2e8',
    muted: '#a3b5ab',
    accent: '#d6a947',
    border: 'rgba(61, 110, 89, 0.55)',
    level: ['#59c69a', '#e3c25b', '#f2913d', '#f27d7d'],
    levelBg: ['rgba(89, 198, 154, 0.16)', 'rgba(227, 194, 91, 0.16)', 'rgba(242, 145, 61, 0.17)', 'rgba(242, 125, 125, 0.18)']
  };

  var FONT_STACK = "'Vazirmatn', 'Noto Sans', 'Noto Sans Arabic', 'Segoe UI', Tahoma, sans-serif";

  var state = {
    format: 'landscape',
    poster: null,
    posterFailed: false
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

  function drawPosterBox(x, y, w, h) {
    ctx.save();
    roundRect(ctx, x, y, w, h, 28);
    ctx.clip();
    ctx.fillStyle = PALETTE.surface;
    ctx.fillRect(x, y, w, h);

    if (state.poster) {
      var img = state.poster;
      var scale = Math.max(w / img.width, h / img.height);
      var dw = img.width * scale;
      var dh = img.height * scale;
      ctx.drawImage(img, x + (w - dw) / 2, y + (h - dh) / 2, dw, dh);
    } else if (!state.posterFailed && card.poster_url) {
      ctx.fillStyle = PALETTE.surface3;
      ctx.fillRect(x, y, w, h);
      ctx.fillStyle = PALETTE.muted;
      ctx.font = '600 34px ' + FONT_STACK;
      ctx.textAlign = 'center';
      ctx.fillText('…', x + w / 2, y + h / 2);
    } else {
      ctx.fillStyle = PALETTE.surface3;
      ctx.fillRect(x, y, w, h);
      ctx.fillStyle = PALETTE.muted;
      ctx.font = '600 40px ' + FONT_STACK;
      ctx.textAlign = 'center';
      var lines = wrapText(ctx, card.title, ctx.font, w - 60, 2);
      var startY = y + h / 2 - (lines.length - 1) * 30;
      for (var li = 0; li < lines.length; li++) {
        ctx.fillText(lines[li], x + w / 2, startY + li * 60);
      }
    }
    ctx.restore();

    ctx.save();
    roundRect(ctx, x, y, w, h, 28);
    ctx.strokeStyle = PALETTE.border;
    ctx.lineWidth = 2;
    ctx.stroke();
    ctx.restore();
  }

  function drawPill(text, font, fillColor, textColor, anchorX, y, alignRight) {
    ctx.save();
    ctx.font = font;
    var padX = 26;
    var tw = ctx.measureText(text).width;
    var th = 52;
    var pw = tw + padX * 2;
    var x = alignRight ? anchorX - pw : anchorX;
    roundRect(ctx, x, y, pw, th, 26);
    ctx.fillStyle = fillColor;
    ctx.fill();
    ctx.strokeStyle = PALETTE.border;
    ctx.lineWidth = 2;
    ctx.stroke();
    ctx.fillStyle = textColor;
    ctx.textAlign = 'left';
    ctx.fillText(text, x + padX, y + th / 2 + 10);
    ctx.restore();
    return pw;
  }

  function drawRowText(text, font, color, anchorX, y, alignRight) {
    ctx.save();
    ctx.font = font;
    ctx.fillStyle = color;
    ctx.textAlign = alignRight ? 'right' : 'left';
    ctx.fillText(text, anchorX, y);
    ctx.restore();
  }

  function render() {
    var size = SIZES[state.format] || SIZES.landscape;
    var W = size[0];
    var H = size[1];
    canvas.width = W;
    canvas.height = H;

    ctx.direction = isRTL() ? 'rtl' : 'ltr';
    ctx.textBaseline = 'alphabetic';

    ctx.fillStyle = PALETTE.bg;
    ctx.fillRect(0, 0, W, H);
    ctx.fillStyle = PALETTE.accent;
    ctx.fillRect(0, 0, W, 10);

    var isLandscape = state.format === 'landscape';
    var pad = 64;
    var posterW = isLandscape ? 600 : W - pad * 2;
    var posterH = isLandscape ? H - pad * 2 : 660;
    var posterX = pad;
    var posterY = pad;

    drawPosterBox(posterX, posterY, posterW, posterH);

    var textX = isLandscape ? posterX + posterW + 64 : pad;
    var textW = isLandscape ? W - textX - pad : W - pad * 2;
    var y = isLandscape ? pad + 24 : posterY + posterH + 48;
    var rightEdge = textX + textW;
    var anchorX = isRTL() ? rightEdge : textX;
    var align = isRTL() ? 'right' : 'left';

    var titleFont = (isLandscape ? '700 62px ' : '700 56px ') + FONT_STACK;
    var lines = wrapText(ctx, card.title, titleFont, textW, 2);
    ctx.save();
    ctx.font = titleFont;
    ctx.fillStyle = PALETTE.text;
    ctx.textAlign = align;
    for (var ti = 0; ti < lines.length; ti++) {
      ctx.fillText(lines[ti], anchorX, y);
      y += 76;
    }
    ctx.restore();

    if (card.alt_title) {
      var altFont = (isLandscape ? '400 34px ' : '400 30px ') + FONT_STACK;
      var altLines = wrapText(ctx, card.alt_title, altFont, textW, 1);
      drawRowText(altLines[0] || card.alt_title, altFont, PALETTE.muted, anchorX, y + 6, isRTL());
      y += 56;
    }

    var metaParts = [];
    if (card.media_type_label) {
      metaParts.push(card.media_type_label);
    }
    if (card.release_year) {
      metaParts.push(String(card.release_year));
    }
    if (card.length_label) {
      metaParts.push(card.length_label);
    }
    if (metaParts.length) {
      drawRowText(metaParts.join(' • '), (isLandscape ? '500 30px ' : '500 26px ') + FONT_STACK, PALETTE.muted, anchorX, y + 8, isRTL());
      y += 56;
    }

    if (card.level_short || card.level_label) {
      var lvl = Math.max(0, Math.min(3, card.max_level | 0));
      var badgeText = (card.level_short || ('' + lvl)) + ' — ' + (card.level_label || '');
      drawPill(badgeText, '700 30px ' + FONT_STACK, PALETTE.levelBg[lvl], PALETTE.level[lvl], anchorX, y, isRTL());
      y += 84;
    }

    var flagFont = '600 30px ' + FONT_STACK;
    var noteFont = '400 24px ' + FONT_STACK;
    if (card.flags && card.flags.length) {
      for (var fi = 0; fi < card.flags.length && y < H - 190; fi++) {
        var flag = card.flags[fi];
        var fl = Math.max(0, Math.min(3, flag.level | 0));
        var label = flag.label || flag.key;
        drawPill(label + '  ' + (flag.level_short || flag.level), flagFont, PALETTE.levelBg[fl], PALETTE.level[fl], anchorX, y, isRTL());
        y += 64;
        if (flag.note) {
          var noteLines = wrapText(ctx, flag.note, noteFont, textW, 1);
          if (noteLines.length) {
            drawRowText(noteLines[0], noteFont, PALETTE.muted, anchorX, y - 12, isRTL());
            y += 34;
          }
        }
      }
    } else if (card.level_label) {
      var cleanLines = wrapText(ctx, card.level_label, '500 30px ' + FONT_STACK, textW, 1);
      drawRowText('✓ ' + (cleanLines[0] || card.level_label), '500 30px ' + FONT_STACK, PALETTE.accent, anchorX, y + 4, isRTL());
      y += 52;
    }

    if (card.exceptions && card.exceptions.length && y < H - 150) {
      var exNames = card.exceptions.map(function (ex) {
        return typeof ex === 'string' ? ex : (ex.label || ex.key);
      });
      drawRowText('✓ ' + exNames.join('  •  '), '500 26px ' + FONT_STACK, PALETTE.accent, anchorX, y + 10, isRTL());
      y += 50;
    }

    if (card.helpers && card.helpers.length && y < H - 110) {
      var helpersText = card.helpers.join(', ');
      var helperLines = wrapText(ctx, helpersText, '400 24px ' + FONT_STACK, textW, 1);
      drawRowText(helperLines[0] || helpersText, '400 24px ' + FONT_STACK, PALETTE.muted, anchorX, y, isRTL());
      y += 40;
    }

    var footerFont = '500 26px ' + FONT_STACK;
    ctx.save();
    ctx.font = footerFont;
    ctx.fillStyle = PALETTE.muted;
    var brandX = isRTL() ? W - pad - 8 : pad + 8;
    var verX = isRTL() ? pad + 8 : W - pad - 8;
    ctx.textAlign = isRTL() ? 'right' : 'left';
    ctx.fillText(card.footer_brand || card.brand || card.site_name || 'parezraw', brandX, H - 40);
    ctx.textAlign = isRTL() ? 'left' : 'right';
    ctx.fillText('v' + (card.guide_version || 1), verX, H - 40);
    ctx.restore();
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
    toImageBlob('image/jpeg', 0.92, cb);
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
