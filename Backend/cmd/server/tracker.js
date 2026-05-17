/**
 * BehaviourLens Tracker SDK v0.1
 *
 * Usage:
 *   <script src="https://your-backend.com/sdk/tracker.js"></script>
 *   <script>
 *     BehaviourLens.init({
 *       url:           'https://your-backend.com',  // required
 *       userId:        'user_123',                  // optional, auto-generated if omitted
 *       apiKey:        'your-ingest-key',            // required if INGEST_KEY is set on server
 *       flushInterval: 3000,                         // ms between batch flushes (default 3s)
 *       idleTimeout:   8000,                         // ms of inactivity before idle event (default 8s)
 *     });
 *   </script>
 *
 * Manual events:
 *   BehaviourLens.purchase()   // user completed a purchase
 *   BehaviourLens.abandon()    // user explicitly abandoned the flow
 *   BehaviourLens.confirm()    // user confirmed an action
 *   BehaviourLens.track('custom_action', { key: 'value' })
 */
(function (w, d) {
  'use strict';

  var STORAGE_KEY = 'bl_uid';
  var MAX_QUEUE = 50;
  var MAX_RETRIES = 3;

  var cfg = {
    url: '',
    userId: '',
    apiKey: '',
    flushInterval: 3000,
    idleTimeout: 8000,
  };

  var queue = [];
  var flushTimer = null;
  var idleTimer = null;
  var idleFired = false;
  var lastActivity = Date.now();
  var currentPage = d.location.pathname;
  var initialized = false;

  // ── Session ID ──────────────────────────────────────────────────────────────

  function getUserId() {
    if (cfg.userId) return cfg.userId;
    try {
      var id = sessionStorage.getItem(STORAGE_KEY);
      if (!id) {
        id = 'usr_' + Math.random().toString(36).slice(2, 10);
        sessionStorage.setItem(STORAGE_KEY, id);
      }
      return id;
    } catch (e) {
      return 'usr_' + Math.random().toString(36).slice(2, 10);
    }
  }

  // ── Event queue ─────────────────────────────────────────────────────────────

  function track(action, metadata) {
    if (!initialized) return;
    var event = {
      user_id:   getUserId(),
      action:    action,
      page:      currentPage,
      timestamp: Date.now(),
    };
    if (metadata && typeof metadata === 'object') {
      event.metadata = {};
      for (var k in metadata) {
        if (Object.prototype.hasOwnProperty.call(metadata, k)) {
          event.metadata[k] = String(metadata[k]);
        }
      }
    }
    queue.push(event);
    if (queue.length >= MAX_QUEUE) flush(false);
  }

  // ── Flush ───────────────────────────────────────────────────────────────────

  function flush(useBeacon) {
    if (queue.length === 0) return;
    var events = queue.splice(0, queue.length);
    var url = cfg.url + '/events/batch';
    var body = JSON.stringify(events);
    var headers = { 'Content-Type': 'application/json' };
    if (cfg.apiKey) headers['X-API-Key'] = cfg.apiKey;

    if (useBeacon && w.navigator && w.navigator.sendBeacon) {
      try {
        w.navigator.sendBeacon(url, new Blob([body], { type: 'application/json' }));
        return;
      } catch (e) { /* fall through to fetch */ }
    }

    sendWithRetry(url, headers, body, 0);
  }

  function sendWithRetry(url, headers, body, attempt) {
    if (!w.fetch) return; // old browser — silently skip
    w.fetch(url, {
      method: 'POST',
      headers: headers,
      body: body,
      keepalive: true,
    }).catch(function () {
      if (attempt < MAX_RETRIES) {
        setTimeout(function () {
          sendWithRetry(url, headers, body, attempt + 1);
        }, Math.pow(2, attempt) * 1000);
      }
    });
  }

  // ── Idle detection ──────────────────────────────────────────────────────────

  function onActivity() {
    lastActivity = Date.now();
    idleFired = false;
    clearTimeout(idleTimer);
    idleTimer = setTimeout(onIdle, cfg.idleTimeout);
  }

  function onIdle() {
    if (!idleFired) {
      idleFired = true;
      track('idle', { duration_ms: String(Date.now() - lastActivity) });
    }
  }

  // ── Navigation ──────────────────────────────────────────────────────────────

  function onNavigate() {
    currentPage = d.location.pathname;
    track('navigate');
  }

  function patchHistory(method) {
    var orig = history[method];
    history[method] = function () {
      orig.apply(history, arguments);
      onNavigate();
    };
  }

  // ── Public API ──────────────────────────────────────────────────────────────

  var API = {
    init: function (opts) {
      if (initialized) return API;
      if (!opts || !opts.url) {
        console.warn('[BehaviourLens] url is required');
        return API;
      }
      for (var k in opts) {
        if (Object.prototype.hasOwnProperty.call(opts, k)) cfg[k] = opts[k];
      }
      cfg.url = cfg.url.replace(/\/$/, '');
      initialized = true;

      // Initial page view
      onNavigate();

      // SPA navigation
      w.addEventListener('popstate', onNavigate);
      patchHistory('pushState');
      patchHistory('replaceState');

      // Idle
      ['mousemove', 'keydown', 'touchstart', 'click', 'scroll'].forEach(function (e) {
        d.addEventListener(e, onActivity, { passive: true });
      });
      onActivity();

      // Tab visibility
      d.addEventListener('visibilitychange', function () {
        track(d.hidden ? 'tab_hidden' : 'tab_visible');
      });

      // Page unload — Beacon API so it doesn't block navigation
      w.addEventListener('pagehide', function () { flush(true); });
      w.addEventListener('beforeunload', function () { flush(true); });

      // Batch flush timer
      flushTimer = setInterval(function () { flush(false); }, cfg.flushInterval);

      return API;
    },

    track:   track,
    flush:   function () { flush(false); },
    purchase: function () { track('purchase'); flush(false); },
    abandon:  function () { track('abandon');  flush(false); },
    confirm:  function () { track('confirm');  flush(false); },
  };

  w.BehaviourLens = API;

})(window, document);
