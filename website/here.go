package main

// ephesus.church/here: the site's visitor numbers, public and unlisted, in the likeness of Jae's other sites' /here
// (adam.cloud's here.go, from denaro's and sugar.video's, carried over from klash-metrics, which serves gnosh.ai/here):
// who is here now, visitors by hour and by day, how they came and where they are, the pages they read and what they
// did on them.
//
// A visitor is a browser that ran a page (static/here.js posts to /here), so scanners and link previews are left out.
// Nothing that names a person or an address is kept: a visitor is a hash of their address and browser with a salt
// that changes every UTC day and is dropped with the day, so one day's visitors cannot be matched with another's.
// Nothing links to /here, and it and its script are served noindex.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	hereFile  = "here.json"
	canonical = "ephesus.church" // the site's own host: a referrer from it is no source
	dayFmt    = "2006-01-02"
	maxSeen   = 200000 // a day with more visitors than this is a flood, not readers; the rest of it goes uncounted
	maxPages  = 400    // pages counted apart in a day; the repository has fewer, and only its pages are counted
)

// cspHere is /here's policy: its own stylesheets and nothing else, with inline styles for the bars' heights and
// widths. Everything the page writes into them is a number.
const cspHere = "default-src 'none'; style-src 'self' 'unsafe-inline'; base-uri 'none'; form-action 'none'; " +
	"frame-ancestors 'none'"

var hereTmpl = template.Must(template.ParseFS(assets, "here.html.tmpl"))

// hereDay is one UTC day's visitor counts.
type hereDay struct {
	Visitors  int            `json:"visitors"`
	Views     int            `json:"views"`
	Hours     [24]int        `json:"hours"`               // visitors seen in each hour
	From      map[string]int `json:"from"`                // where each visitor came from, counted the first time they were seen that day
	Countries map[string]int `json:"countries,omitempty"` // each visitor's country, counted then too ("ZZ" when not known)
	Pages     map[string]int `json:"pages,omitempty"`     // views of each page
	Clicks    map[string]int `json:"clicks,omitempty"`    // visitors who did each of clickBits
}

// hereState is what here.json keeps.
type hereState struct {
	Days  map[string]*hereDay `json:"days"`  // by UTC date
	Today string              `json:"today"` // the day Salt and Seen belong to
	Salt  string              `json:"salt"`
	Seen  map[string]uint64   `json:"seen"` // today's visitors, by hash: the hours (bits 0-23) each was seen in, and clickBits
}

// clickBits are the names of what a visitor can do on a page, which static/here.js reports when it happens. Each has
// a bit in Seen above the hours, so a visitor counts once a day for each; a name not listed here is not counted. A
// visitor's bits in Seen:
//
//	0-23   the UTC hours of today they were seen in
//	24     end      scrolled to the end of a page several screens long
//	25     picture  opened a picture (the page's lightbox, home.html.tmpl, says so)
//	26     out      followed a link to another site
//	27     file     followed a link to one of the site's files that is not a page: a picture, a PDF, a script
//	28-63  free
var clickBits = map[string]uint64{"end": 1 << 24, "picture": 1 << 25, "out": 1 << 26, "file": 1 << 27}

// clickNames say on /here what each of clickBits is, in the order the page lists them.
var clickNames = []struct{ name, label string }{
	{"end", "Scrolled to the end of a long page"},
	{"picture", "Opened a picture"},
	{"out", "Followed a link to another site"},
	{"file", "Opened a file by its link: a picture, a PDF, a script"},
}

type hereStats struct {
	mu     sync.Mutex
	path   string // here.json; "" keeps the counts in memory only
	st     hereState
	recent map[string]time.Time // visitors heard from lately, for "here now"; never saved
	saved  time.Time
	dirty  bool
}

// openHere reads dir/here.json, the counts so far. With no dir, the counts are kept in memory only (go run . on a
// checkout, and the tests).
func openHere(dir string) *hereStats {
	h := &hereStats{recent: map[string]time.Time{}}
	if dir != "" {
		h.path = filepath.Join(dir, hereFile)
		if b, err := os.ReadFile(h.path); err == nil {
			if err := json.Unmarshal(b, &h.st); err != nil {
				log.Printf("here: %s does not parse, starting the counts afresh: %v", h.path, err)
				h.st = hereState{}
			}
		}
	}
	if h.st.Days == nil {
		h.st.Days = map[string]*hereDay{}
	}
	if h.st.Seen == nil {
		h.st.Seen = map[string]uint64{}
	}
	return h
}

// visit is one beacon from static/here.js: who sent it (an address as clientKey groups it, and a browser), what it
// says (kind "view" when a page opens, "beat" while it stays open, "click" when target, one of clickBits, is done),
// on which page, where the visitor came from, and the country of the address ("" when none is known).
type visit struct {
	addr, ua, kind, target, page, from, country string
}

// hit counts v. A visitor counts once a day: in each hour they were seen, and by where they came from and their
// country the first time.
func (h *hereStats) hit(v visit, now time.Time) {
	now = now.UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	day := now.Format(dayFmt)
	if h.st.Today != day {
		h.st.Today, h.st.Salt, h.st.Seen = day, hereSalt()+hereSalt(), map[string]uint64{}
	}
	who := h.visitor(v.addr, v.ua)
	seen, known := h.st.Seen[who]
	if !known && len(h.st.Seen) >= maxSeen {
		return
	}
	d := h.st.Days[day]
	if d == nil {
		d = &hereDay{From: map[string]int{}}
		h.st.Days[day] = d
	}
	if !known {
		d.Visitors++
		bump(&d.From, v.from, 200)
		if v.country != "" {
			bump(&d.Countries, v.country, 300)
		}
	}
	if bit := uint64(1) << now.Hour(); seen&bit == 0 {
		d.Hours[now.Hour()]++
		h.st.Seen[who] = seen | bit
	}
	if v.kind == "view" {
		d.Views++
		bump(&d.Pages, v.page, maxPages)
	}
	if bit := clickBits[v.target]; v.kind == "click" && bit != 0 && seen&bit == 0 {
		h.st.Seen[who] |= bit
		bump(&d.Clicks, v.target, len(clickBits))
	}
	if len(h.recent) < 100000 {
		h.recent[who] = now
	}
	h.dirty = true
	if now.Sub(h.saved) > time.Minute {
		h.saveLocked(now)
	}
}

// bump counts one more key in *m, making the map when it has none yet; once m holds limit keys, a new key counts
// as "other".
func bump(m *map[string]int, key string, limit int) {
	if *m == nil {
		*m = map[string]int{}
	}
	if _, ok := (*m)[key]; !ok && len(*m) >= limit {
		key = "other"
	}
	(*m)[key]++
}

// visitor is today's name for the browser ua at addr; the caller holds h.mu.
func (h *hereStats) visitor(addr, ua string) string {
	sum := sha256.Sum256([]byte(h.st.Salt + "|" + addr + "|" + ua))
	return hex.EncodeToString(sum[:8])
}

// hereNow counts the visitors heard from in the last three minutes, since a page in view says so every minute;
// the caller holds h.mu.
func (h *hereStats) hereNow(now time.Time) int {
	n := 0
	for v, at := range h.recent {
		switch age := now.Sub(at); {
		case age > 10*time.Minute:
			delete(h.recent, v)
		case age <= 3*time.Minute:
			n++
		}
	}
	return n
}

func (h *hereStats) save(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.saveLocked(now)
}

func (h *hereStats) saveLocked(now time.Time) {
	if !h.dirty || h.path == "" {
		return
	}
	b, err := json.Marshal(h.st)
	if err == nil {
		err = writeFileAtomic(h.path, b)
	}
	if err != nil {
		log.Printf("here: saving %s: %v", h.path, err)
		return
	}
	h.saved, h.dirty = now, false
}

// writeFileAtomic puts b at path whole or not at all: a new file, synced, renamed into place, the rename synced.
func writeFileAtomic(path string, b []byte) error {
	tmp := path + ".new"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

var (
	// The bot filter, the same on every /here of Jae's sites: a user agent that names a bot, a tool or a URL, or a
	// browser too old to be a person's now (what scripts put on to pass for one), is not a visitor.
	botUA = regexp.MustCompile(`(?i)bot|crawl|spider|slurp|headless|preview|lighthouse|pingdom|monitor|externalhit|whatsapp|` +
		`curl|wget|python|go-http|httpclient|java/|libwww|okhttp|scrapy|axios|node-fetch|undici|aiohttp|httpx|fetcher|` +
		`scan|checker|leakix|censys|measurement|https?://|^mozilla/[45]\.0$`)
	staleUA    = regexp.MustCompile(`MSIE |Trident/|Edge/1[2-8]\.`) // Internet Explorer, and the old Edge (today's says "Edg/")
	chromeVer  = regexp.MustCompile(`Chrome/(\d+)\.`)
	firefoxVer = regexp.MustCompile(`Firefox/(\d+)\.`)
	iosVer     = regexp.MustCompile(`(?:iPhone|CPU) OS (\d+)_`)
	oldSystem  = regexp.MustCompile(`Android [4-6]\b|Mac OS X 10_(?:9|10|11|12)(?:\D|$)`) // really stuck below Chrome 109
	hostLike   = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)
	tokenLike  = regexp.MustCompile(`^[a-z0-9._-]{1,40}$`)
)

// pageOf is the page that the address p (a path, as here.js sends location.pathname) shows, the way /here names it:
// "/", "/usdollar/", "/thoughts/free_will.md", or "/files/" for a folder's file list. It is looked up in the
// checkout, as a request for p would be, so only the site's pages count, each under one name. ok is false when p
// shows no page: a picture or another file, a dot path, an address with nothing there.
func (s *site) pageOf(p string) (page string, ok bool) {
	p, err := url.PathUnescape(p)
	if err != nil || !strings.HasPrefix(p, "/") || len(p) > 512 {
		return "", false
	}
	name := strings.Trim(path.Clean(p), "/")
	if name == "" {
		name = "."
	}
	if hidden(name) {
		return "", false
	}
	fi, err := s.root.Stat(name)
	switch {
	case err != nil:
		return "", false
	case fi.IsDir() && name == ".":
		return "/", true
	case fi.IsDir():
		return "/" + name + "/", true
	case !fi.Mode().IsRegular():
		return "", false
	case path.Base(name) == "README.md":
		return dirURL(name), true
	case strings.EqualFold(path.Ext(name), ".md"):
		return "/" + name, true
	}
	return "", false
}

// hitFrom names where a visit came from: the utm_source (or ref) it carried, else the site that linked to it, else
// "direct" (typed in, a bookmark, an app that sends no referrer, or a move about the site's own hosts).
func hitFrom(source, referrer string, own ...string) string {
	if s := strings.ToLower(strings.TrimSpace(source)); tokenLike.MatchString(s) {
		return s
	}
	r := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(referrer)), "www.")
	if i := strings.IndexByte(r, ':'); i >= 0 {
		r = r[:i]
	}
	if len(r) <= 100 && hostLike.MatchString(r) {
		for _, o := range own {
			if r == strings.TrimPrefix(strings.ToLower(o), "www.") {
				return "direct"
			}
		}
		return r
	}
	return "direct"
}

// requestHost is the host a request was sent to, without a port.
func requestHost(r *http.Request) string {
	h := r.Host
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// sameOrigin reports whether the Origin header names the host the request was sent to.
func sameOrigin(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), requestHost(r))
}

// clientKey is who a beacon is from: the address nginx saw (X-Real-IP, trusted only from the loopback), with IPv6
// addresses grouped by /64, since one home gets a whole /64.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		if real := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); real != nil {
			ip = real
		}
	}
	if ip == nil {
		return host
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String()
}

// here serves /here: the beacons static/here.js posts, and the page of numbers.
type here struct {
	site  *site
	stats *hereStats
	geo   *geoTable // where a visitor's address is (geo.go); without a table, countries aren't counted
	limit *limiter
	now   func() time.Time

	mu     sync.Mutex // guards page and pageAt: /here as last drawn, and when
	page   []byte
	pageAt time.Time
}

// hit takes a beacon from static/here.js.
func (x *here) hit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if o := r.Header.Get("Origin"); o != "" && !sameOrigin(o, r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	now := x.now()
	addr := clientKey(r)
	if ok, _ := x.limit.take(addr, now); !ok {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ua := r.UserAgent()
	if isBot(ua) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f := r.PostForm
	page, ok := x.site.pageOf(f.Get("p"))
	if !ok {
		w.WriteHeader(http.StatusNoContent) // not a page of the site, so not a page that sent this
		return
	}
	kind, target := "view", ""
	switch f.Get("k") {
	case "beat":
		kind = "beat"
	case "click":
		if kind, target = "click", f.Get("t"); clickBits[target] == 0 {
			w.WriteHeader(http.StatusNoContent) // a name this site does not count
			return
		}
	}
	x.stats.hit(visit{addr: addr, ua: ua, kind: kind, target: target, page: page,
		from: hitFrom(f.Get("s"), f.Get("r"), requestHost(r), canonical), country: x.geo.country(addr)}, now)
	w.WriteHeader(http.StatusNoContent)
}

// hereView fills here.html.tmpl.
type hereView struct {
	Updated, Since              string
	Now, Today, Visitors, Views int
	Hours, Daily                template.HTML // bar charts
	HoursFrom, DailyFrom        string
	HourRows                    []count // the hours as a table, newest first
	From                        []rank
	Countries                   []rank     // the last 30 days, each labelled with its flag and name
	CountriesSince              string     // the first day a country was counted, if any
	Pages                       []countRow // views of each page, most viewed first
	Clicks                      []countRow // clickNames' counts, in their order
	ClicksSince                 string     // the first day anything was counted, if any
	Days                        []dayRow   // newest first
}

type count struct {
	Label string
	N     int
}

// countRow is a count for today and for all the days kept.
type countRow struct {
	Label      string
	Today, All int
}

type rank struct {
	Label  string
	N, Pct int
}

type dayRow struct {
	Day             string
	Visitors, Views int
}

// show serves /here, drawn at most once a minute.
func (x *here) show(w http.ResponseWriter, r *http.Request) {
	now := x.now().UTC()
	x.mu.Lock()
	if x.page == nil || now.Sub(x.pageAt) >= time.Minute {
		var buf bytes.Buffer
		if err := hereTmpl.Execute(&buf, x.stats.numbers(now)); err != nil {
			x.mu.Unlock()
			log.Printf("here: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		x.page, x.pageAt = buf.Bytes(), now
	}
	page := x.page
	x.mu.Unlock()
	h := w.Header()
	h.Set("Content-Security-Policy", cspHere)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	w.Write(page)
}

// numbers gathers the counts behind /here.
func (h *hereStats) numbers(now time.Time) hereView {
	v := hereView{Updated: now.Format("Jan 2, 2006 15:04 UTC")}
	today := now.Format(dayFmt)
	monthAgo := now.AddDate(0, 0, -30).Format(dayFmt)

	h.mu.Lock()
	v.Now = h.hereNow(now)
	if d := h.st.Days[today]; d != nil {
		v.Today = d.Visitors
	}
	from, countries := map[string]int{}, map[string]int{}
	pagesToday, pagesAll := map[string]int{}, map[string]int{}
	clicksToday, clicksAll := map[string]int{}, map[string]int{}
	var seenDays []string
	for day, d := range h.st.Days {
		seenDays = append(seenDays, day)
		v.Visitors += d.Visitors
		v.Views += d.Views
		v.Days = append(v.Days, dayRow{Day: day, Visitors: d.Visitors, Views: d.Views})
		if day >= monthAgo {
			for k, n := range d.From {
				from[k] += n
			}
			for k, n := range d.Countries {
				countries[k] += n
			}
		}
		if len(d.Countries) > 0 && (v.CountriesSince == "" || day < v.CountriesSince) {
			v.CountriesSince = day
		}
		for k, n := range d.Pages {
			pagesAll[k] += n
			if day == today {
				pagesToday[k] += n
			}
		}
		for k, n := range d.Clicks {
			clicksAll[k] += n
			if day == today {
				clicksToday[k] += n
			}
		}
		if len(d.Clicks) > 0 && (v.ClicksSince == "" || day < v.ClicksSince) {
			v.ClicksSince = day
		}
	}
	// the last 48 hours, oldest first
	var hours []int
	var labels []string
	start := now.Truncate(time.Hour).Add(-47 * time.Hour)
	for t := start; !t.After(now); t = t.Add(time.Hour) {
		n := 0
		if d := h.st.Days[t.Format(dayFmt)]; d != nil {
			n = d.Hours[t.Hour()]
		}
		hours = append(hours, n)
		labels = append(labels, t.Format("Jan 2 15:00"))
	}
	slices.Sort(seenDays)
	var daily []int
	var dayLabels []string
	if len(seenDays) > 0 {
		v.Since, v.DailyFrom = dayName(seenDays[0]), dayName(seenDays[0])
		for _, day := range daysFrom(seenDays[0], today) {
			n := 0
			if d := h.st.Days[day]; d != nil {
				n = d.Visitors
			}
			daily = append(daily, n)
			dayLabels = append(dayLabels, dayName(day))
		}
	} else {
		v.Since = dayName(today)
	}
	h.mu.Unlock()

	v.Hours, v.HoursFrom = bars(hours, labels, "visitor"), labels[0]
	for i := len(hours) - 1; i >= 0; i-- {
		v.HourRows = append(v.HourRows, count{labels[i], hours[i]})
	}
	if len(daily) > 1 {
		v.Daily = bars(daily, dayLabels, "visitor")
	}
	v.From = ranks(from, 12)
	v.Countries = ranks(countries, 15)
	for i := range v.Countries {
		v.Countries[i].Label = countryLabel(v.Countries[i].Label)
	}
	if v.CountriesSince != "" {
		v.CountriesSince = dayName(v.CountriesSince)
	}
	for p, n := range pagesAll {
		v.Pages = append(v.Pages, countRow{p, pagesToday[p], n})
	}
	slices.SortFunc(v.Pages, func(a, b countRow) int {
		if a.All != b.All {
			return b.All - a.All
		}
		return strings.Compare(a.Label, b.Label)
	})
	for _, c := range clickNames {
		v.Clicks = append(v.Clicks, countRow{c.label, clicksToday[c.name], clicksAll[c.name]})
	}
	if v.ClicksSince != "" {
		v.ClicksSince = dayName(v.ClicksSince)
	}
	slices.SortFunc(v.Days, func(a, b dayRow) int { return strings.Compare(b.Day, a.Day) })
	return v
}

// daysFrom lists the UTC dates from first to last, both included.
func daysFrom(first, last string) []string {
	t, err := time.Parse(dayFmt, first)
	if err != nil {
		return nil
	}
	var out []string
	for ; t.Format(dayFmt) <= last && len(out) < 3660; t = t.AddDate(0, 0, 1) {
		out = append(out, t.Format(dayFmt))
	}
	return out
}

// dayName is a date the way the page shows it: "Nov 8".
func dayName(day string) string {
	t, err := time.Parse(dayFmt, day)
	if err != nil {
		return day
	}
	return t.Format("Jan 2")
}

// ranks is the n largest counts, largest first and ties in alphabetical order, each with its share of the largest
// as a percentage.
func ranks(counts map[string]int, n int) []rank {
	var out []rank
	for l, c := range counts {
		if c > 0 {
			out = append(out, rank{Label: l, N: c})
		}
	}
	slices.SortFunc(out, func(x, y rank) int {
		if x.N != y.N {
			return y.N - x.N
		}
		return strings.Compare(x.Label, y.Label)
	})
	if len(out) > n {
		out = out[:n]
	}
	for i := range out {
		out[i].Pct = 100 * out[i].N / out[0].N
	}
	return out
}

// bars draws counts as columns on one baseline, scaled to a round top value that the top line names; pointing at a
// column shows its count and label. It is built from numbers and escaped labels only.
func bars(vals []int, labels []string, unit string) template.HTML {
	most, all := 0, 0
	for _, n := range vals {
		most, all = max(most, n), all+n
	}
	top := roundUp(most)
	var b strings.Builder
	fmt.Fprintf(&b, `<div class="plot" role="img" aria-label="%s"><small>%d</small>`,
		html.EscapeString(fmt.Sprintf("%s in all, at most %s in one", plural(all, unit), plural(most, unit))), top)
	for i, n := range vals {
		side := ""
		if i >= len(vals)/2 {
			side = ` class="r"`
		}
		nonzero := ""
		if n > 0 {
			nonzero = ` class="n"`
		}
		fmt.Fprintf(&b, `<span%s><i%s style="height:%.1f%%"><b><em>%s</em> %s</b></i></span>`,
			side, nonzero, 100*float64(n)/float64(top), html.EscapeString(plural(n, unit)), html.EscapeString(labels[i]))
	}
	b.WriteString(`</div>`)
	return template.HTML(b.String())
}

// roundUp is the smallest of 1, 2, 5, 10, 20, 50 ... that is at least n.
func roundUp(n int) int {
	for step := 1; ; step *= 10 {
		for _, m := range []int{1, 2, 5} {
			if m*step >= n {
				return m * step
			}
		}
	}
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func hereSalt() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand does not fail on Linux
	}
	return hex.EncodeToString(b[:])
}

// isBot reports a user agent that is not a person's browser. Each version floor is the last version the oldest systems
// still in use got (Chrome 109 on Windows 7 and 8.1, Firefox 115 ESR, iOS 15 on every phone that ran 13 or 14); the
// systems stuck lower (old Android, old macOS, the iPhone 6 on iOS 12) are let off.
func isBot(ua string) bool {
	ua = strings.TrimSpace(ua)
	if ua == "" || ua == "-" || botUA.MatchString(ua) || staleUA.MatchString(ua) {
		return true
	}
	below := func(rx *regexp.Regexp, floor int) bool {
		m := rx.FindStringSubmatch(ua)
		if m == nil {
			return false
		}
		n, err := strconv.Atoi(m[1])
		return err == nil && n < floor
	}
	return below(chromeVer, 109) && !oldSystem.MatchString(ua) ||
		below(firefoxVer, 115) ||
		below(iosVer, 15) && !strings.Contains(ua, "OS 12_")
}
