(function () {
  "use strict";

  function csrfToken() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute("content") : "";
  }

  // Register minimal static-only PWA service worker
  if ("serviceWorker" in navigator) {
    navigator.serviceWorker.register("/sw.js").catch(function () {});
  }

  window.akesToggleSidebar = function () {
    var sb = document.getElementById("akes-sidebar");
    if (sb) sb.classList.toggle("open");
  };

  // Safe lightweight markdown + fenced code block renderer
  function escapeHTML(str) {
    return str.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
  }

  function renderSafeMarkdown(text) {
    if (!text) return "";
    var parts = text.split(/```/);
    var out = "";
    for (var i = 0; i < parts.length; i++) {
      if (i % 2 === 1) {
        var block = parts[i].replace(/^[a-zA-Z0-9_-]*\n/, "");
        var cid = "code_" + Math.random().toString(36).slice(2, 9);
        out += '<div class="code-wrap"><button type="button" class="btn btn-sm copy-btn" data-copy-target="' + cid + '">Copy</button><pre><code id="' + cid + '">' + escapeHTML(block) + "</code></pre></div>";
      } else {
        var seg = escapeHTML(parts[i]);
        seg = seg.replace(/`([^`]+)`/g, "<code>$1</code>");
        seg = seg.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
        out += seg;
      }
    }
    return out;
  }

  document.querySelectorAll(".msg-body[data-md='1']").forEach(function (el) {
    el.innerHTML = renderSafeMarkdown(el.textContent || "");
  });

  document.addEventListener("click", function (evt) {
    var btn = evt.target.closest("[data-copy-target]");
    if (!btn) return;
    var target = document.getElementById(btn.getAttribute("data-copy-target"));
    if (!target || !navigator.clipboard) return;
    navigator.clipboard.writeText(target.textContent || "");
    btn.textContent = "✓";
  });

  // Chat streaming, attachments, and voice recording
  var chatForm = document.getElementById("akes-chat-form");
  if (!chatForm) return;

  var convId = chatForm.getAttribute("data-conv-id") || "";
  var msgInput = document.getElementById("akes-chat-input");
  var msgList = document.getElementById("akes-messages");
  var sendBtn = document.getElementById("akes-send-btn");
  var stopBtn = document.getElementById("akes-stop-btn");
  var attInput = document.getElementById("akes-file-input");
  var attHidden = document.getElementById("akes-attachment-ids");
  var attBadges = document.getElementById("akes-attachment-badges");
  var voiceBtn = document.getElementById("akes-voice-btn");
  var voiceRetryBtn = document.getElementById("akes-voice-retry-btn");
  var streamSource = null;
  var lastAudioBlob = null;
  var lastAudioName = "voice.webm";

  if (msgList) msgList.scrollTop = msgList.scrollHeight;

  function pickAudioMimeType() {
    if (typeof MediaRecorder === "undefined" || !MediaRecorder.isTypeSupported) return "";
    var candidates = [
      "audio/webm;codecs=opus",
      "audio/webm",
      "audio/mp4;codecs=mp4a.40.2",
      "audio/mp4",
      "audio/ogg;codecs=opus"
    ];
    for (var i = 0; i < candidates.length; i++) {
      if (MediaRecorder.isTypeSupported(candidates[i])) return candidates[i];
    }
    return "";
  }

  function audioFilenameForMime(mime) {
    var m = (mime || "").toLowerCase();
    if (m.indexOf("mp4") !== -1 || m.indexOf("m4a") !== -1 || m.indexOf("aac") !== -1) return "voice.m4a";
    if (m.indexOf("ogg") !== -1) return "voice.ogg";
    if (m.indexOf("wav") !== -1) return "voice.wav";
    if (m.indexOf("mpeg") !== -1 || m.indexOf("mp3") !== -1) return "voice.mp3";
    return "voice.webm";
  }

  var asrAbortCtrl = null;
  function sendAudioForTranscription(blob, fname) {
    if (asrAbortCtrl) asrAbortCtrl.abort();
    asrAbortCtrl = new AbortController();
    var fd = new FormData();
    fd.append("audio", blob, fname);
    fd.append("normalize", "1");
    var projSel = document.querySelector('form[action*="/project"] select[name="project_id"]');
    if (projSel && projSel.value) fd.append("project_id", projSel.value);

    fetch("/api/speech/transcribe", {
      method: "POST",
      headers: { "X-CSRF-Token": csrfToken() },
      body: fd,
      credentials: "same-origin",
      signal: asrAbortCtrl.signal,
    })
      .then(function (r) { if (!r.ok) return r.text().then(function (t) { throw new Error(t); }); return r.json(); })
      .then(function (res) {
        lastAudioBlob = null;
        if (voiceRetryBtn) voiceRetryBtn.hidden = true;
        if (res.text) {
          msgInput.value = (msgInput.value ? msgInput.value + " " : "") + res.text;
          if (res.raw_text && res.raw_text !== res.text) {
            msgInput.title = "Raw ASR: " + res.raw_text;
          }
          msgInput.focus();
        }
      })
      .catch(function (err) {
        if (err && err.name === "AbortError") return;
        if (voiceRetryBtn) voiceRetryBtn.hidden = false;
        alert("ASR error (recording preserved for retry): " + err.message);
      });
  }

  if (voiceRetryBtn) {
    voiceRetryBtn.addEventListener("click", function () {
      if (lastAudioBlob) sendAudioForTranscription(lastAudioBlob, lastAudioName);
    });
  }

  if (attInput) {
    attInput.addEventListener("change", function () {
      if (!attInput.files || attInput.files.length === 0) return;
      Array.from(attInput.files).forEach(function (file) {
        var fd = new FormData();
        fd.append("file", file);
        fd.append("conversation_id", convId);
        fetch("/api/attachments", {
          method: "POST",
          headers: { "X-CSRF-Token": csrfToken() },
          body: fd,
          credentials: "same-origin",
        })
          .then(function (r) { if (!r.ok) throw new Error("upload failed"); return r.json(); })
          .then(function (att) {
            var ids = attHidden.value ? attHidden.value.split(",") : [];
            ids.push(att.id);
            attHidden.value = ids.join(",");
            var chip = document.createElement("span");
            chip.className = "badge";
            chip.textContent = att.safe_name + " (" + att.kind + ")";
            attBadges.appendChild(chip);
          })
          .catch(function (err) { alert("Upload error: " + err.message); });
      });
      attInput.value = "";
    });
  }

  // Voice recording via MediaRecorder -> /api/speech/transcribe (populates text field for review)
  var mediaRec = null;
  var audioChunks = [];
  if (voiceBtn) {
    voiceBtn.addEventListener("click", function () {
      if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
        alert("Microphone access requires HTTPS (or localhost) and browser MediaDevices support.");
        return;
      }
      if (mediaRec && mediaRec.state === "recording") {
        mediaRec.stop();
        return;
      }
      var maxRecTimer = null;
      navigator.mediaDevices.getUserMedia({ audio: true }).then(function (stream) {
        audioChunks = [];
        var recMime = pickAudioMimeType();
        mediaRec = recMime ? new MediaRecorder(stream, { mimeType: recMime }) : new MediaRecorder(stream);
        voiceBtn.classList.add("btn-recording");
        mediaRec.ondataavailable = function (e) { if (e.data.size > 0) audioChunks.push(e.data); };
        mediaRec.onstop = function () {
          if (maxRecTimer) { clearTimeout(maxRecTimer); maxRecTimer = null; }
          voiceBtn.classList.remove("btn-recording");
          stream.getTracks().forEach(function (t) { t.stop(); });
          var mime = mediaRec.mimeType || recMime || "audio/webm";
          lastAudioBlob = new Blob(audioChunks, { type: mime });
          lastAudioName = audioFilenameForMime(mime);
          sendAudioForTranscription(lastAudioBlob, lastAudioName);
        };
        mediaRec.start();
        maxRecTimer = setTimeout(function () {
          if (mediaRec && mediaRec.state === "recording") mediaRec.stop();
        }, 300000);
      }).catch(function (err) {
        alert("Microphone access denied or unavailable: " + err.message);
      });
    });
  }

  function attachStream(aDiv, aBody, reloadOnIdle) {
    if (!convId || !window.EventSource) return;
    if (streamSource) streamSource.close();
    var accumulated = "";
    streamSource = new EventSource("/api/conversations/" + convId + "/stream");
    streamSource.onmessage = function (e) {
      var ev = JSON.parse(e.data);
      if (ev.type === "delta") {
        accumulated += ev.content || "";
        aBody.innerHTML = renderSafeMarkdown(accumulated);
        msgList.scrollTop = msgList.scrollHeight;
      } else if (ev.type === "tool_start") {
        var tDiv = document.createElement("div");
        tDiv.className = "msg msg-tool";
        tDiv.textContent = "⚙ " + ev.tool + " " + (ev.args || "");
        msgList.insertBefore(tDiv, aDiv);
      } else if (ev.type === "tool_result") {
        var rDiv = document.createElement("div");
        rDiv.className = "msg msg-tool";
        rDiv.textContent = (ev.ok ? "✓ " : "✕ ") + ev.tool + ": " + (ev.content || "");
        msgList.insertBefore(rDiv, aDiv);
      } else if (ev.type === "done") {
        if (ev.content && !accumulated) aBody.innerHTML = renderSafeMarkdown(ev.content);
        streamSource.close();
        sendBtn.disabled = false;
        if (stopBtn) stopBtn.hidden = true;
      } else if (ev.type === "idle" && reloadOnIdle) {
        streamSource.close();
        window.location.reload();
      } else if (ev.type === "error") {
        aBody.textContent = "Error: " + (ev.error || "unknown");
        streamSource.close();
        sendBtn.disabled = false;
        if (stopBtn) stopBtn.hidden = true;
      }
    };
  }

  if (chatForm.getAttribute("data-running") === "1" && window.EventSource) {
    var reconnDiv = document.createElement("div");
    reconnDiv.className = "msg msg-assistant";
    reconnDiv.innerHTML = '<div class="msg-role">assistant</div><div class="msg-body">...</div>';
    msgList.appendChild(reconnDiv);
    attachStream(reconnDiv, reconnDiv.querySelector(".msg-body"), true);
  }

  if (stopBtn) {
    stopBtn.addEventListener("click", function () {
      if (!convId) return;
      fetch("/api/conversations/" + convId + "/stop", {
        method: "POST",
        headers: { "X-CSRF-Token": csrfToken() },
        credentials: "same-origin",
      }).finally(function () {
        if (streamSource) streamSource.close();
        stopBtn.hidden = true;
        sendBtn.disabled = false;
      });
    });
  }

  function bindProviderModelPicker(connSelId, modelSelId, autoSubmit) {
    var connSel = document.getElementById(connSelId);
    var modelSel = document.getElementById(modelSelId);
    if (!connSel || !modelSel) return;

    function populateModels(connId, preferModel, thenSubmit) {
      if (!connId) return;
      fetch("/api/providers/" + encodeURIComponent(connId) + "/models", { credentials: "same-origin" })
        .then(function (r) { return r.json(); })
        .then(function (data) {
          var models = (data && data.models) ? data.models : [];
          if (!models.length) {
            if (thenSubmit && connSel.form) connSel.form.submit();
            return;
          }
          var target = preferModel || data.current || models[0];
          modelSel.innerHTML = "";
          models.forEach(function (m) {
            var opt = document.createElement("option");
            opt.value = m;
            opt.textContent = m;
            if (m === target) opt.selected = true;
            modelSel.appendChild(opt);
          });
          if (thenSubmit && connSel.form) connSel.form.submit();
        })
        .catch(function () {
          if (thenSubmit && connSel.form) connSel.form.submit();
        });
    }

    if (connSel.value && modelSel.options.length <= 1) {
      populateModels(connSel.value, connSel.getAttribute("data-active-model") || "", false);
    }
    connSel.addEventListener("change", function () {
      var opt = connSel.options[connSel.selectedIndex];
      var defModel = opt ? (opt.getAttribute("data-default-model") || "") : "";
      populateModels(connSel.value, defModel, autoSubmit);
    });
  }

  bindProviderModelPicker("akes-chat-conn", "akes-chat-model", true);
  bindProviderModelPicker("akes-welcome-conn", "akes-welcome-model", false);

  if (msgInput) {
    msgInput.addEventListener("input", function () {
      msgInput.style.height = "auto";
      msgInput.style.height = Math.min(msgInput.scrollHeight, 200) + "px";
    });
    msgInput.addEventListener("keydown", function (evt) {
      if (evt.key === "Enter" && !evt.shiftKey && !evt.isComposing) {
        evt.preventDefault();
        if (chatForm.requestSubmit) {
          chatForm.requestSubmit();
        } else {
          chatForm.dispatchEvent(new Event("submit", { cancelable: true }));
        }
      }
    });
  }

  chatForm.addEventListener("submit", function (evt) {
    if (!convId) {
      evt.preventDefault();
      var firstText = msgInput ? msgInput.value.trim() : "";
      if (!firstText) return;
      if (sendBtn) sendBtn.disabled = true;
      var projSel = document.getElementById("akes-welcome-project");
      var connSel = document.getElementById("akes-welcome-conn");
      var modelSel = document.getElementById("akes-welcome-model");
      var initBody = new URLSearchParams();
      initBody.set("content", firstText);
      if (projSel && projSel.value) initBody.set("project_id", projSel.value);
      if (connSel && connSel.value) initBody.set("connection_id", connSel.value);
      if (modelSel && modelSel.value) initBody.set("model_id", modelSel.value);
      initBody.set("async", "1");
      initBody.set("csrf_token", csrfToken());
      fetch("/api/chat", {
        method: "POST",
        headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
        body: initBody.toString(),
        credentials: "same-origin",
      }).then(function (r) {
        if (!r.ok) return r.text().then(function (t) { throw new Error(t || ("HTTP " + r.status)); });
        return r.json();
      }).then(function (data) {
        if (data && data.conversation_id) {
          window.location.href = "/?conv=" + encodeURIComponent(data.conversation_id);
        } else {
          window.location.reload();
        }
      }).catch(function () {
        if (sendBtn) sendBtn.disabled = false;
      });
      return;
    }
    if (!window.EventSource) return; // fallback to normal form POST
    evt.preventDefault();
    var text = msgInput.value.trim();
    var attIds = attHidden.value;
    if (!text && !attIds) return;

    // Append user bubble immediately
    var uDiv = document.createElement("div");
    uDiv.className = "msg msg-user";
    uDiv.innerHTML = '<div class="msg-role">user</div><div class="msg-body"></div>';
    uDiv.querySelector(".msg-body").textContent = text;
    msgList.appendChild(uDiv);

    var aDiv = document.createElement("div");
    aDiv.className = "msg msg-assistant";
    aDiv.innerHTML = '<div class="msg-role">assistant</div><div class="msg-body">...</div>';
    msgList.appendChild(aDiv);
    var aBody = aDiv.querySelector(".msg-body");
    msgList.scrollTop = msgList.scrollHeight;

    sendBtn.disabled = true;
    if (stopBtn) stopBtn.hidden = false;

    attachStream(aDiv, aBody, false);

    var body = new URLSearchParams();
    body.set("content", text);
    body.set("attachment_ids", attIds);
    body.set("async", "1");
    body.set("csrf_token", csrfToken());
    fetch("/api/conversations/" + convId + "/messages", {
      method: "POST",
      headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
      body: body.toString(),
      credentials: "same-origin",
    }).then(function (r) {
      if (!r.ok) return r.text().then(function (t) { throw new Error(t || ("HTTP " + r.status)); });
    }).catch(function (err) {
      if (streamSource) streamSource.close();
      aBody.textContent = "Error: " + err.message;
      sendBtn.disabled = false;
      if (stopBtn) stopBtn.hidden = true;
    });

    msgInput.value = "";
    attHidden.value = "";
    if (attBadges) attBadges.innerHTML = "";
  });
})();
