// ephesus.church/here's counts, as gnosh.ai/here, sugar.video/here and adam.cloud/here count their own: tells the
// server a browser opened this page, then, while the page stays in view, that it is still here (a minute apart, for
// half an hour at most), and what the visitor did on it, once a page for each: scrolled to the end of a long page,
// opened a picture (the page's lightbox says so with a "here" event), followed a link to another site, or followed
// one to a file of the site that is not a page (a picture, a PDF, a script).
//
// It sends the page, the site that linked here and a utm_source or ref, nothing about the person, and sets no
// cookie. The server keeps the country of the address, never the address. A page shown inside another page's
// frame sends nothing.
(function () {
  "use strict";
  if (!navigator.sendBeacon || !window.URLSearchParams || navigator.webdriver) return; // a browser a script drives is not a visitor
  try {
    if (window.top !== window.self) return; // framed: part of another page's visit, not one of ours
  } catch (e) { return; }
  var from = "", source = "";
  try {
    if (document.referrer) {
      var h = new URL(document.referrer).host;
      if (h && h !== location.host) from = h;
    }
    var q = new URLSearchParams(location.search);
    source = q.get("utm_source") || q.get("ref") || "";
  } catch (e) { /* counting is never worth an error */ }
  function send(kind, target) {
    navigator.sendBeacon("/here", new URLSearchParams({ k: kind, p: location.pathname, r: from, s: source, t: target || "" }));
  }
  send("view");

  var done = {};
  function did(name) {
    if (done[name]) return; // the server counts each once a day a visitor; once a page is plenty to send
    done[name] = true;
    send("click", name);
  }
  // A link used: one to another site, or to one of this site's files that is not a page. A page here is a folder
  // ("/usdollar/", or "/usdollar", which the server sends on to it) or a Markdown file.
  function used(e) {
    if (e.type === "auxclick" && e.button !== 1) return; // the middle button opens a new tab; the right one only a menu
    var el = e.target && (e.target.nodeType === 1 ? e.target : e.target.parentElement);
    var a = el && el.closest ? el.closest("a[href]") : null;
    if (!a) return;
    var u;
    try { u = new URL(a.href, location.href); } catch (err) { return; }
    if (u.protocol !== "http:" && u.protocol !== "https:") return;
    if (u.host !== location.host) { did("out"); return; }
    var p = u.pathname;
    if (/\/$/.test(p) || /\.md$/i.test(p) || !/\.[A-Za-z0-9]+$/.test(p)) return;
    did("file");
  }
  document.addEventListener("click", used, true);
  document.addEventListener("auxclick", used, true);
  // what the page's own script names: the lightbox opened on a picture
  document.addEventListener("here", function (e) {
    if (typeof e.detail === "string" && e.detail) did(e.detail);
  });
  // the end of a page several screens long, reached by scrolling or by the table of contents
  function scrolled() {
    var d = document.documentElement;
    if (d.scrollHeight < 3 * window.innerHeight) return;
    if (window.scrollY + window.innerHeight >= d.scrollHeight - 300) {
      window.removeEventListener("scroll", scrolled);
      did("end");
    }
  }
  window.addEventListener("scroll", scrolled, { passive: true });

  var beats = 0;
  var timer = setInterval(function () {
    if (document.visibilityState !== "visible") return;
    if (++beats > 30) { clearInterval(timer); return; }
    send("beat");
  }, 60000);
})();
