// Screenherd panel behaviour. No inline scripts: the pages are served with a strict CSP.
(function () {
  "use strict";

  // Forms that ask before they submit.
  document.addEventListener("submit", function (e) {
    var msg = e.target.getAttribute && e.target.getAttribute("data-confirm");
    if (msg && !window.confirm(msg)) e.preventDefault();
  });

  // Put the cursor in the code field when an adopt dialog opens.
  document.addEventListener("shown.bs.modal", function (e) {
    var input = e.target.querySelector("input[name=code]");
    if (input) input.focus();
  });

  // While the server updates itself, watch it and reload once it is back.
  var uw = document.getElementById("update-wait");
  if (uw && window.fetch) {
    var was = uw.getAttribute("data-version");
    var tick = function () {
      fetch("/api/admin/update", { credentials: "same-origin", cache: "no-store" })
        .then(function (r) { if (!r.ok) throw new Error(r.status); return r.json(); })
        .then(function (s) {
          if (s.version !== was || s.state === "idle" || s.state === "failed") { window.location.href = "/update"; return; }
          setTimeout(tick, 3000);
        })
        .catch(function () { setTimeout(tick, 3000); }); // the server is restarting
    };
    setTimeout(tick, 3000);
  }

  // Media uploads: one request per file, with a progress bar.
  var up = document.getElementById("upload-form");
  if (up && window.FormData) {
    var errs = document.getElementById("upload-errors");
    var showErrors = function (list) {
      errs.textContent = "";
      list.forEach(function (line) {
        var d = document.createElement("div");
        d.textContent = line;
        errs.appendChild(d);
      });
    };
    try { // errors of the round before the page was reloaded
      var kept = JSON.parse(window.sessionStorage.getItem("sf_upload_errors") || "[]");
      window.sessionStorage.removeItem("sf_upload_errors");
      if (kept.length) showErrors(kept);
    } catch (x) { /* no session storage */ }
    up.addEventListener("submit", function (e) {
      e.preventDefault();
      var files = Array.prototype.slice.call(document.getElementById("upload-files").files);
      if (!files.length) return;
      var csrf = up.querySelector("input[name=csrf]").value;
      var max = Number(up.getAttribute("data-max")) || 0;
      var box = document.getElementById("upload-progress"), bar = document.getElementById("upload-bar");
      var label = document.getElementById("upload-label"), button = document.getElementById("upload-button");
      var failed = [], sent = 0, i = 0;
      box.classList.remove("d-none");
      button.disabled = true;
      showErrors([]);
      function next() {
        if (i >= files.length) {
          if (!failed.length) { window.location = "/media?ok=uploaded"; return; }
          if (!sent) { box.classList.add("d-none"); button.disabled = false; showErrors(failed); return; }
          try { window.sessionStorage.setItem("sf_upload_errors", JSON.stringify(failed)); } catch (x) { /* shown nowhere then */ }
          window.location = "/media";
          return;
        }
        var file = files[i++];
        label.textContent = up.getAttribute("data-uploading") + " " + i + "/" + files.length + ": " + file.name;
        bar.style.width = "0%";
        if (max && file.size > max) { failed.push(file.name + ": " + up.getAttribute("data-too-big")); next(); return; }
        var data = new FormData();
        data.append("csrf", csrf); // must come before the file: the server reads the body as a stream
        data.append("file", file);
        var xhr = new XMLHttpRequest();
        xhr.open("POST", "/media");
        xhr.setRequestHeader("Accept", "application/json");
        xhr.upload.onprogress = function (ev) {
          if (ev.lengthComputable) bar.style.width = Math.round(ev.loaded / ev.total * 100) + "%";
        };
        xhr.onload = function () {
          var r = {};
          try { r = JSON.parse(xhr.responseText); } catch (x) { /* not JSON */ }
          if (xhr.status === 200) sent++; else failed.push(file.name + ": " + (r.err || up.getAttribute("data-failed")));
          next();
        };
        xhr.onerror = function () { failed.push(file.name + ": " + up.getAttribute("data-failed")); next(); };
        xhr.send(data);
      }
      next();
    });
  }

  // A choice that fills in another field, such as a brand and the stream path its devices use.
  document.querySelectorAll("select[data-fill]").forEach(function (sel) {
    var target = document.getElementById(sel.getAttribute("data-fill"));
    if (!target) return;
    function sync() {
      var known = Array.prototype.some.call(sel.options, function (o) { return o.value === target.value; });
      sel.value = known ? target.value : "";
    }
    sync();
    target.addEventListener("input", sync);
    sel.addEventListener("change", function () {
      if (sel.value) target.value = sel.value; else target.focus();
    });
  });

  // A form whose answer takes a while says so, and cannot be sent twice.
  document.addEventListener("submit", function (e) {
    var msg = e.target.getAttribute && e.target.getAttribute("data-busy");
    var b = msg && !e.defaultPrevented ? e.target.querySelector("button[type=submit]") : null;
    if (b) { b.disabled = true; b.textContent = msg; }
  });

  // A small picture that could not be fetched gives way to the words next to it.
  function noPicture(img) {
    img.classList.add("d-none");
    if (img.nextElementSibling) img.nextElementSibling.classList.remove("d-none");
  }
  document.addEventListener("error", function (e) {
    if (e.target && e.target.hasAttribute && e.target.hasAttribute("data-thumb")) noPicture(e.target);
  }, true);
  document.querySelectorAll("img[data-thumb]").forEach(function (img) {
    if (img.complete && img.naturalWidth === 0 && img.currentSrc) noPicture(img);
  });

  // A new schedule starts on the clock of the browser it is made in.
  document.querySelectorAll("[data-browser-tz]").forEach(function (el) {
    try { el.value = Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (e) { /* the server falls back to its own */ }
  });

  // A choice that reloads the page with a different form, such as a wall's grid.
  document.addEventListener("change", function (e) {
    if (e.target.hasAttribute && e.target.hasAttribute("data-autosubmit") && e.target.form) e.target.form.submit();
  });

  // A camera wall's cells: ticked in a list, then dragged into place. The selects the page came with
  // stay in the form, hidden, and carry what is saved: one camera per cell, in order.
  var wallCells = document.getElementById("wall-cells"), wallPick = document.getElementById("wall-pick");
  if (wallCells && wallPick) {
    var sels = Array.prototype.slice.call(wallCells.querySelectorAll("select[name=cam]"));
    var picks = Array.prototype.slice.call(wallPick.querySelectorAll("[data-pick]"));
    var cells = sels.map(function (sel) { return sel.value; }); // camera ids as text, "0" for an empty cell
    var names = {}, tiles = [], picked = -1, drag = null, held = false;
    var full = document.getElementById("wall-full"), count = document.getElementById("wall-count"), unsaved = document.getElementById("wall-unsaved");
    var word = function (k) { return wallCells.getAttribute("data-" + k); };
    if (sels[0]) Array.prototype.forEach.call(sels[0].options, function (o) { names[o.value] = o.textContent; });

    var draw = function () {
      var used = 0;
      tiles.forEach(function (t, i) {
        var id = cells[i], empty = id === "0";
        if (!empty) used++;
        sels[i].value = id;
        t.name.textContent = empty ? word("empty") : names[id] || id;
        t.x.classList.toggle("d-none", empty);
        t.el.classList.toggle("wall-tile-empty", empty);
        t.el.classList.toggle("wall-tile-picked", i === picked);
        t.el.setAttribute("aria-pressed", i === picked ? "true" : "false");
        t.el.setAttribute("aria-label", word("cell") + " " + (i + 1) + ": " + t.name.textContent);
      });
      picks.forEach(function (box) { box.checked = cells.indexOf(box.value) >= 0; });
      count.textContent = used + " / " + cells.length;
    };
    var change = function (how) {
      how();
      picked = -1;
      full.classList.add("d-none");
      unsaved.classList.remove("d-none");
      draw();
    };
    var swap = function (a, b) {
      if (a === b) { picked = -1; draw(); return; }
      change(function () { var keep = cells[a]; cells[a] = cells[b]; cells[b] = keep; });
      tiles[b].el.focus();
    };
    // One press per turn of the event loop. The click that ends a drag is not one, and neither is the
    // click the admin theme makes of Enter on anything with the role of a button.
    var hold = function () {
      held = true;
      window.setTimeout(function () { held = false; }, 0);
    };
    // Click or press Enter on a camera, then on the cell it should go to: the way without dragging.
    var press = function (i) {
      if (held) return;
      hold();
      if (picked >= 0) swap(picked, i);
      else if (cells[i] !== "0") { picked = i; draw(); }
    };

    sels.forEach(function (sel, i) {
      var el = document.createElement("div"), no = document.createElement("span"), name = document.createElement("span"), x = document.createElement("button");
      el.className = "wall-tile"; el.tabIndex = 0; el.setAttribute("role", "button");
      no.className = "wall-tile-no"; no.textContent = i + 1; no.setAttribute("aria-hidden", "true");
      x.type = "button"; x.className = "btn-close wall-tile-x"; x.setAttribute("aria-label", word("remove"));
      wallCells.insertBefore(el, sel);
      sel.classList.add("d-none");
      el.appendChild(no); el.appendChild(name); el.appendChild(x); el.appendChild(sel);
      tiles.push({ el: el, name: name, x: x });

      x.addEventListener("click", function (e) { e.stopPropagation(); change(function () { cells[i] = "0"; }); });
      el.addEventListener("click", function () { press(i); });
      el.addEventListener("keydown", function (e) {
        if (e.target !== el) return;
        if (e.key === "Enter" || e.key === " ") { e.preventDefault(); press(i); }
        else if (e.key === "Escape" && picked >= 0) { picked = -1; draw(); }
      });
      // A finger scrolls the page, so only a mouse or a pen drags; a finger taps one cell, then the other.
      el.addEventListener("pointerdown", function (e) {
        if (e.button !== 0 || e.pointerType === "touch" || cells[i] === "0" || e.target === x) return;
        drag = { from: i, pointer: e.pointerId, x: e.clientX, y: e.clientY, over: -1, ghost: null };
      });
    });

    var tileAt = function (px, py) {
      var hit = document.elementFromPoint(px, py), el = hit && hit.closest ? hit.closest(".wall-tile") : null;
      for (var n = 0; el && n < tiles.length; n++) if (tiles[n].el === el) return n;
      return -1;
    };
    var endDrag = function (to) {
      var d = drag;
      drag = null;
      if (!d || !d.ghost) return; // the pointer never left its starting point: that was a click
      d.ghost.remove();
      wallCells.classList.remove("wall-dragging");
      tiles.forEach(function (t) { t.el.classList.remove("wall-tile-drag", "wall-tile-over"); });
      hold();
      if (to >= 0 && to !== d.from) swap(d.from, to);
    };
    document.addEventListener("pointermove", function (e) {
      if (!drag || e.pointerId !== drag.pointer) return;
      if (!drag.ghost) {
        if (Math.abs(e.clientX - drag.x) + Math.abs(e.clientY - drag.y) < 8) return;
        picked = -1;
        draw();
        drag.ghost = document.createElement("div");
        drag.ghost.className = "wall-ghost";
        drag.ghost.textContent = names[cells[drag.from]] || "";
        document.body.appendChild(drag.ghost);
        tiles[drag.from].el.classList.add("wall-tile-drag");
        wallCells.classList.add("wall-dragging");
      }
      drag.ghost.style.transform = "translate(" + (e.clientX + 14) + "px," + (e.clientY + 14) + "px)";
      var over = tileAt(e.clientX, e.clientY);
      if (over === drag.over) return;
      if (drag.over >= 0) tiles[drag.over].el.classList.remove("wall-tile-over");
      if (over >= 0 && over !== drag.from) tiles[over].el.classList.add("wall-tile-over");
      drag.over = over;
    });
    document.addEventListener("pointerup", function (e) {
      if (drag && e.pointerId === drag.pointer) endDrag(tileAt(e.clientX, e.clientY));
    });
    document.addEventListener("pointercancel", function (e) {
      if (drag && e.pointerId === drag.pointer) endDrag(-1);
    });
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && drag) endDrag(-1);
    });

    picks.forEach(function (box) {
      box.addEventListener("change", function () {
        if (!box.checked) {
          change(function () { cells = cells.map(function (id) { return id === box.value ? "0" : id; }); });
          return;
        }
        var free = cells.indexOf("0");
        if (free < 0) { box.checked = false; full.classList.remove("d-none"); return; }
        change(function () { cells[free] = box.value; });
      });
    });
    wallPick.classList.remove("d-none");
    draw();
  }

  // Pictures that refresh by themselves while they can be fetched, such as a wall's preview.
  document.querySelectorAll("img[data-refresh]").forEach(function (img) {
    var every = Number(img.getAttribute("data-every")) || 4000;
    function load() {
      if (document.hidden) { window.setTimeout(load, every); return; }
      img.src = img.getAttribute("data-refresh") + "?t=" + Date.now();
    }
    img.onload = function () { img.classList.remove("d-none"); window.setTimeout(load, every); };
    img.onerror = function () { img.classList.add("d-none"); window.setTimeout(load, every); };
    load();
  });

  // One picture of a camera, on request.
  var snapBox = document.getElementById("snap-box");
  if (snapBox) {
    document.addEventListener("click", function (e) {
      var b = e.target.closest ? e.target.closest("[data-snap]") : null;
      if (!b) return;
      var img = document.getElementById("snap-img"), msg = document.getElementById("snap-msg"), name = b.getAttribute("data-name");
      snapBox.classList.remove("d-none");
      img.classList.add("d-none");
      msg.textContent = snapBox.getAttribute("data-loading") + " " + name + "…";
      img.onload = function () { img.classList.remove("d-none"); msg.textContent = name; };
      img.onerror = function () { msg.textContent = name + ": " + snapBox.getAttribute("data-failed"); };
      img.src = b.getAttribute("data-snap") + "?t=" + Date.now();
      snapBox.scrollIntoView({ block: "nearest" });
    });
  }

  // State badges of cameras, walls and server-side browsers.
  var tags = document.querySelectorAll("[data-cam],[data-wall],[data-browser]");
  if (tags.length) {
    var colours = { live: "text-bg-success", running: "text-bg-success", streaming: "text-bg-success", ready: "text-bg-info",
      lost: "text-bg-danger", starting: "text-bg-warning", restarting: "text-bg-warning" };
    var paint = function () {
      if (document.hidden) return;
      fetch("/api/admin/streams", { headers: { Accept: "application/json" } })
        .then(function (r) { return r.ok ? r.json() : Promise.reject(r.status); })
        .then(function (d) {
          tags.forEach(function (el) {
            var kind = el.hasAttribute("data-cam") ? "cameras" : el.hasAttribute("data-wall") ? "walls" : "browsers";
            var line = d[kind][el.getAttribute("data-cam") || el.getAttribute("data-wall") || el.getAttribute("data-browser")];
            el.textContent = line ? line.text : el.getAttribute("data-idle");
            el.className = "badge text-wrap text-start " + (line && colours[line.state] || "text-bg-secondary");
            var current = kind === "browsers" && document.getElementById("remote-current");
            if (current) current.textContent = line && line.url || "";
          });
        })
        .catch(function () { /* the next round tries again */ });
    };
    paint();
    window.setInterval(paint, 3000);
  }

  // Working a server-side browser: its picture, and the clicks and keys sent to it.
  var remote = document.getElementById("remote");
  if (remote) {
    var rid = remote.getAttribute("data-id"), rcsrf = remote.getAttribute("data-csrf");
    var view = document.getElementById("remote-screen"), waiting = document.getElementById("remote-wait");
    var rerr = document.getElementById("remote-error"), queue = Promise.resolve();
    var send = function (fields) { // one at a time, so keys arrive in the order they were pressed
      queue = queue.then(function () {
        var body = new URLSearchParams(fields);
        body.set("csrf", rcsrf);
        return fetch("/contents/" + rid + "/input", { method: "POST", body: body, headers: { Accept: "application/json" } })
          .then(function (r) {
            return r.json().catch(function () { return {}; }).then(function (d) {
              rerr.textContent = r.ok ? "" : (d.error || remote.getAttribute("data-failed"));
            });
          })
          .catch(function () { rerr.textContent = remote.getAttribute("data-failed"); });
      });
      return queue;
    };
    var frame = function () {
      if (document.hidden) { window.setTimeout(frame, 1000); return; }
      view.src = "/contents/" + rid + "/preview.jpg?t=" + Date.now();
    };
    view.onload = function () { waiting.classList.add("d-none"); window.setTimeout(frame, 350); };
    view.onerror = function () { waiting.classList.remove("d-none"); window.setTimeout(frame, 2000); };
    frame();
    var at = function (e) {
      var r = view.getBoundingClientRect();
      return { x: Math.round((e.clientX - r.left) / r.width * 1920), y: Math.round((e.clientY - r.top) / r.height * 1080) };
    };
    view.addEventListener("click", function (e) {
      view.focus();
      var p = at(e);
      send({ type: "click", x: p.x, y: p.y });
    });
    view.addEventListener("contextmenu", function (e) {
      e.preventDefault();
      var p = at(e);
      send({ type: "click", x: p.x, y: p.y, button: 3 });
    });
    var wheel = 0, wheelAt = null, wheelTimer = 0;
    view.addEventListener("wheel", function (e) {
      e.preventDefault();
      wheel += e.deltaY;
      wheelAt = at(e);
      if (wheelTimer) return;
      wheelTimer = window.setTimeout(function () {
        var steps = Math.max(-5, Math.min(5, Math.round(wheel / 100) || (wheel > 0 ? 1 : -1)));
        send({ type: "scroll", x: wheelAt.x, y: wheelAt.y, dy: steps });
        wheel = 0;
        wheelTimer = 0;
      }, 150);
    }, { passive: false });
    var named = { Enter: 1, Backspace: 1, Tab: 1, Escape: 1, Delete: 1, ArrowLeft: 1, ArrowRight: 1, ArrowUp: 1, ArrowDown: 1,
      Home: 1, End: 1, PageUp: 1, PageDown: 1, F5: 1 };
    var typed = "", typedTimer = 0;
    var flush = function () {
      typedTimer = 0;
      if (typed) send({ type: "text", text: typed });
      typed = "";
    };
    view.addEventListener("keydown", function (e) {
      if (e.metaKey) return;
      var combo = e.ctrlKey || e.altKey;
      if (named[e.key] || (combo && /^[A-Za-z0-9]$/.test(e.key))) {
        if (e.ctrlKey && (e.key === "v" || e.key === "V")) return; // pasting is handled below
        e.preventDefault();
        if (typedTimer) { window.clearTimeout(typedTimer); flush(); }
        var f = { type: "key", key: e.key };
        if (e.ctrlKey) f.ctrl = 1;
        if (e.altKey) f.alt = 1;
        if (e.shiftKey && named[e.key]) f.shift = 1;
        send(f);
      } else if (e.key.length === 1 && !combo) {
        e.preventDefault();
        typed += e.key;
        if (!typedTimer) typedTimer = window.setTimeout(flush, 80);
      }
    });
    document.addEventListener("paste", function (e) {
      if (document.activeElement !== view) return;
      var text = (e.clipboardData || window.clipboardData).getData("text");
      e.preventDefault();
      if (text) send({ type: "text", text: text });
    });
    remote.addEventListener("click", function (e) {
      var b = e.target.closest ? e.target.closest("[data-act]") : null;
      if (b) send({ type: b.getAttribute("data-act") });
    });
    document.getElementById("remote-nav").addEventListener("submit", function (e) {
      e.preventDefault();
      send({ type: "nav", url: document.getElementById("remote-url").value });
    });
    var box = document.getElementById("remote-text");
    var typeIt = function (enter) {
      if (box.value) send({ type: "text", text: box.value });
      if (enter) send({ type: "key", key: "Enter" });
      box.value = "";
    };
    document.getElementById("remote-type").addEventListener("submit", function (e) { e.preventDefault(); typeIt(false); });
    document.getElementById("remote-enter").addEventListener("click", function () { typeIt(true); });
    document.getElementById("remote-show").addEventListener("change", function (e) { box.type = e.target.checked ? "text" : "password"; });
  }

  // Keep online badges and status lines current without reloading.
  var rows = document.querySelectorAll("[data-dev]");
  var live = document.getElementById("live");
  if (!rows.length && !live) return;
  function refresh() {
    if (document.hidden) return;
    fetch("/api/admin/devices", { headers: { Accept: "application/json" } })
      .then(function (r) { return r.ok ? r.json() : Promise.reject(r.status); })
      .then(function (data) {
        var byId = {};
        data.devices.forEach(function (d) { byId[d.id] = d; });
        rows.forEach(function (row) {
          var d = byId[row.getAttribute("data-dev")];
          if (!d) return;
          var badge = row.querySelector("[data-f=badge]"), info = row.querySelector("[data-f=info]");
          if (badge) {
            badge.textContent = d.badge;
            badge.classList.toggle("text-bg-success", d.online);
            badge.classList.toggle("text-bg-secondary", !d.online);
          }
          if (info) info.textContent = d.info;
        });
        // A screen appeared or left the waiting list: show it, unless a dialog is open.
        if (live && String(data.pending) !== live.getAttribute("data-pending") && !document.querySelector(".modal.show")) {
          window.location.reload();
        }
      })
      .catch(function () { /* the next round tries again */ });
  }
  window.setInterval(refresh, 5000);
})();
