package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const browserUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"

// beacon posts what static/here.js posts, through nginx (the loopback, with X-Real-IP) from addr with the browser ua.
func beacon(h http.Handler, addr, ua, origin string, form url.Values) int {
	r := httptest.NewRequest("POST", "/here", strings.NewReader(form.Encode()))
	r.Host = "ephesus.church"
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("X-Real-IP", addr)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	r.Header.Set("User-Agent", ua)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func view(page string) url.Values { return url.Values{"k": {"view"}, "p": {page}} }

func TestHereCounts(t *testing.T) {
	at := time.Date(2026, 11, 30, 21, 5, 0, 0, time.UTC)
	data := t.TempDir()
	stats := openHere(data)
	h, err := newHandler(tree(t), stats, nil, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	const site = "https://ephesus.church"
	for _, b := range []struct {
		addr, ua, origin string
		form             url.Values
		code             int
	}{
		// the first visitor: two pages, a beat, a picture opened twice, a name not counted
		{"203.0.113.7", browserUA, site, url.Values{"k": {"view"}, "p": {"/"}, "r": {"t.co"}}, 204},
		{"203.0.113.7", browserUA, site, view("/OTHER.md"), 204},
		{"203.0.113.7", browserUA, site, url.Values{"k": {"beat"}, "p": {"/OTHER.md"}}, 204},
		{"203.0.113.7", browserUA, site, url.Values{"k": {"click"}, "p": {"/"}, "t": {"picture"}}, 204},
		{"203.0.113.7", browserUA, site, url.Values{"k": {"click"}, "p": {"/"}, "t": {"picture"}}, 204},
		{"203.0.113.7", browserUA, site, url.Values{"k": {"click"}, "p": {"/"}, "t": {"bogus"}}, 204},
		// each page under one name
		{"203.0.113.7", browserUA, site, view("/sub"), 204},
		{"203.0.113.7", browserUA, site, view("/sub/README.md"), 204},
		{"203.0.113.7", browserUA, site, view("/sp%20ace/"), 204},
		{"203.0.113.7", browserUA, site, view("/bare/"), 204},
		// not pages: not counted
		{"203.0.113.7", browserUA, site, view("/images/a.png"), 204},
		{"203.0.113.7", browserUA, site, view("/nope"), 204},
		{"203.0.113.7", browserUA, site, view("/.git/config"), 204},
		{"203.0.113.7", browserUA, site, view("/../outside.txt"), 204},
		{"203.0.113.7", browserUA, site, view("/here"), 204},
		{"203.0.113.7", browserUA, site, view("here"), 204},
		// a second visitor, from a link with a utm_source, sent by a browser that gives no Origin
		{"2001:db8:1:2:3:4:5:6", browserUA, "", url.Values{"k": {"view"}, "p": {"/"}, "s": {"Newsletter"}, "r": {"t.co"}}, 204},
		{"2001:db8:1:2:3:4:5:6", browserUA, "", url.Values{"k": {"click"}, "p": {"/"}, "t": {"out"}}, 204},
		// neither a bot nor another site's page counts
		{"198.51.100.1", "curl/8.7.1", site, view("/"), 204},
		{"198.51.100.2", "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", site, view("/"), 204},
		{"198.51.100.3", browserUA, "https://evil.example", view("/"), 403},
	} {
		if code := beacon(h, b.addr, b.ua, b.origin, b.form); code != b.code {
			t.Errorf("beacon %v from %s: %d, want %d", b.form, b.addr, code, b.code)
		}
	}

	v := stats.numbers(at)
	if v.Now != 2 || v.Today != 2 || v.Visitors != 2 || v.Views != 7 {
		t.Errorf("now %d, today %d, visitors %d, views %d; want 2, 2, 2, 7", v.Now, v.Today, v.Visitors, v.Views)
	}
	pages := map[string]int{}
	for _, p := range v.Pages {
		pages[p.Label] = p.All
	}
	want := map[string]int{"/": 2, "/OTHER.md": 1, "/sub/": 2, "/sp ace/": 1, "/bare/": 1}
	if len(pages) != len(want) {
		t.Errorf("pages %v, want %v", pages, want)
	}
	for p, n := range want {
		if pages[p] != n {
			t.Errorf("page %q: %d views, want %d (all: %v)", p, pages[p], n, pages)
		}
	}
	from := map[string]int{}
	for _, f := range v.From {
		from[f.Label] = f.N
	}
	if len(from) != 2 || from["t.co"] != 1 || from["newsletter"] != 1 {
		t.Errorf("from %v, want t.co 1 and newsletter 1", from)
	}
	did := map[string]int{}
	for _, c := range v.Clicks {
		did[c.Label] = c.Today
	}
	if did["Opened a picture"] != 1 || did["Followed a link to another site"] != 1 || did["Scrolled to the end of a long page"] != 0 {
		t.Errorf("clicks %v", did)
	}
	if v.Days[0].Day != "2026-11-30" || v.Hours == "" || v.Daily != "" {
		t.Errorf("days %v, hours %q, daily %q", v.Days, v.Hours, v.Daily)
	}

	// The page shows the numbers, out of search, with no beacon of its own.
	w := do(h, "GET", "/here")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "<h1>Who is here</h1>") || !strings.Contains(body, "/sp ace/") ||
		!strings.Contains(body, "newsletter") || strings.Contains(body, "here.js") || strings.Contains(body, "203.0.113") {
		t.Errorf("GET /here: %d\n%s", w.Code, body)
	}
	for k, want := range map[string]string{
		"X-Robots-Tag":            "noindex, nofollow",
		"Content-Security-Policy": cspHere,
		"Content-Type":            "text/html; charset=utf-8",
		"Cache-Control":           "no-cache",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("GET /here: %s %q, want %q", k, got, want)
		}
	}

	// The counts outlast a restart, without a word of who.
	stats.save(at)
	b, err := os.ReadFile(filepath.Join(data, hereFile))
	if err != nil || strings.Contains(string(b), "203.0.113") || strings.Contains(string(b), "2001:db8") {
		t.Fatalf("here.json: %v\n%s", err, b)
	}
	if again := openHere(data).numbers(at); again.Visitors != 2 || again.Views != 7 {
		t.Errorf("after a restart: %d visitors, %d views; want 2, 7", again.Visitors, again.Views)
	}

	// The next UTC day, the same browser is a new visitor.
	at = at.Add(24 * time.Hour)
	if code := beacon(h, "203.0.113.7", browserUA, site, view("/")); code != 204 {
		t.Fatalf("next day's beacon: %d", code)
	}
	v = stats.numbers(at)
	if v.Today != 1 || v.Visitors != 3 || len(v.Days) != 2 || v.Daily == "" {
		t.Errorf("next day: today %d, visitors %d, %d days, daily %q", v.Today, v.Visitors, len(v.Days), v.Daily)
	}
}

// Every page carries the beacon; the beacon is served, out of search, and the stylesheet for /here too.
func TestHereScript(t *testing.T) {
	h := checkout(t)
	for _, p := range []string{"/", "/OTHER.md", "/bare/"} {
		if body := do(h, "GET", p).Body.String(); !strings.Contains(body, `<script src="/static/here.js" defer></script>`) {
			t.Errorf("GET %s has no beacon", p)
		}
	}
	w := do(h, "GET", "/static/here.js")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "sendBeacon") || w.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Errorf("GET /static/here.js: %d, X-Robots-Tag %q", w.Code, w.Header().Get("X-Robots-Tag"))
	}
	if w := do(h, "GET", "/static/css/here.css"); w.Code != 200 || !strings.Contains(w.Body.String(), ".plot") {
		t.Errorf("GET /static/css/here.css: %d", w.Code)
	}
	if w := do(h, "GET", "/static/css/style.css"); w.Header().Get("X-Robots-Tag") != "" {
		t.Errorf("the stylesheet is marked noindex")
	}
	if w := do(h, "PUT", "/here"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT /here: %d", w.Code)
	}
}

func TestHitFrom(t *testing.T) {
	for _, tc := range []struct{ source, referrer, want string }{
		{"", "t.co", "t.co"},
		{"", "www.google.com", "google.com"},
		{"", "news.ycombinator.com:443", "news.ycombinator.com"},
		{"Newsletter", "t.co", "newsletter"},
		{"", "ephesus.church", "direct"},
		{"", "www.ephesus.church", "direct"},
		{"", "", "direct"},
		{"", "<script>", "direct"},
		{"a b", "", "direct"},
	} {
		if got := hitFrom(tc.source, tc.referrer, "ephesus.church", canonical); got != tc.want {
			t.Errorf("hitFrom(%q, %q) = %q, want %q", tc.source, tc.referrer, got, tc.want)
		}
	}
}

// Only nginx, on the loopback, names the visitor's address; IPv6 counts by /64.
func TestClientKey(t *testing.T) {
	for _, tc := range []struct{ remote, real, want string }{
		{"127.0.0.1:1", "203.0.113.7", "203.0.113.7"},
		{"127.0.0.1:1", "2001:db8:1:2:3:4:5:6", "2001:db8:1:2::"},
		{"198.51.100.9:1", "203.0.113.7", "198.51.100.9"},
		{"127.0.0.1:1", "", "127.0.0.1"},
	} {
		r := httptest.NewRequest("POST", "/here", nil)
		r.RemoteAddr = tc.remote
		if tc.real != "" {
			r.Header.Set("X-Real-IP", tc.real)
		}
		if got := clientKey(r); got != tc.want {
			t.Errorf("clientKey(%s, X-Real-IP %q) = %q, want %q", tc.remote, tc.real, got, tc.want)
		}
	}
}
