/* Sooquna App Bridge (specs-v2/43). An app's page inside the Sooquna admin
 * loads this file from the admin's origin and talks to the admin with it:
 *
 *   <script src="https://admin.sooquna.com/app-bridge.js"></script>
 *   const token = await sooquna.idToken();        // a fresh session token (JWT, 1 minute)
 *   sooquna.toast("Saved");                        // a toast in the admin
 *   sooquna.navigate("/settings");                 // the app's own path: kept in the admin's address
 *   sooquna.navigate({ admin: "/orders" });        // an admin page
 *   sooquna.resize();                              // fit the frame to the page (also on load and resize)
 */
(function () {
  "use strict";
  if (window.top === window) return; // not inside the admin
  var admin = (document.currentScript && new URL(document.currentScript.src).origin) || "*";
  var pending = {};
  var seq = 0;
  function send(msg) { window.parent.postMessage(msg, admin); }
  window.addEventListener("message", function (e) {
    if (e.source !== window.parent || (admin !== "*" && e.origin !== admin)) return;
    var m = e.data || {};
    if (m.type === "sooquna:session_token" && pending[m.id]) {
      var p = pending[m.id];
      delete pending[m.id];
      if (m.token) p.resolve(m.token); else p.reject(new Error(m.error || "no session token"));
    }
  });
  function idToken() {
    return new Promise(function (resolve, reject) {
      var id = "t" + (++seq);
      pending[id] = { resolve: resolve, reject: reject };
      send({ type: "sooquna:session_token", id: id });
      setTimeout(function () { if (pending[id]) { delete pending[id]; reject(new Error("timed out")); } }, 10000);
    });
  }
  function resize() { send({ type: "sooquna:resize", height: document.documentElement.scrollHeight }); }
  window.sooquna = {
    idToken: idToken,
    toast: function (message, opts) { send({ type: "sooquna:toast", message: String(message), error: !!(opts && opts.error) }); },
    navigate: function (to) {
      if (typeof to === "string") send({ type: "sooquna:navigate", path: to });
      else if (to && to.admin) send({ type: "sooquna:navigate", admin: to.admin });
    },
    resize: resize,
  };
  // fetch() with the session token as Authorization: Bearer.
  window.sooquna.fetch = function (input, init) {
    return idToken().then(function (t) {
      init = init || {};
      var h = new Headers(init.headers || {});
      h.set("Authorization", "Bearer " + t);
      init.headers = h;
      return fetch(input, init);
    });
  };
  window.addEventListener("load", resize);
  if (window.ResizeObserver) new ResizeObserver(resize).observe(document.documentElement);
})();
