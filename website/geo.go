package main

// ephesus.church/here's countries, counted as adam.cloud/here, sugar.video/here and gnosh.ai/here count theirs
// (adam's geo.go, from klash-metrics', carried over): a visitor's address is looked up in DB-IP's free IP-to-country
// table (CC BY 4.0, db-ip.com), and only the two-letter country is kept, counted the first time the visitor is seen
// each day.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type v4span struct {
	from, to uint32
	cc       [2]byte
}

type v6span struct {
	from, to [16]byte
	cc       [2]byte
}

// geoTable maps addresses to countries from a DB-IP lite CSV ("first,last,CC" per line, gzipped or not). It reads
// the file again when it changes, so next month's table can be put in its place.
type geoTable struct {
	path string

	mu      sync.RWMutex
	v4      []v4span
	v6      []v6span
	modTime time.Time
	checked time.Time
}

// openGeo reads the table at path; with no path, or none readable yet, every country is unknown.
func openGeo(path string) *geoTable {
	g := &geoTable{path: path}
	g.reload(time.Now())
	return g
}

// reload reads the table again if its file changed since the last read; a file that is missing or does not read
// leaves the table it had.
func (g *geoTable) reload(now time.Time) {
	if g.path == "" {
		return
	}
	g.mu.Lock()
	g.checked = now
	last := g.modTime
	g.mu.Unlock()
	fi, err := os.Stat(g.path)
	if err != nil || fi.ModTime().Equal(last) {
		return
	}
	v4, v6, err := readGeo(g.path)
	if err != nil {
		log.Printf("geo: %s: %v", g.path, err)
		return
	}
	g.mu.Lock()
	g.v4, g.v6, g.modTime = v4, v6, fi.ModTime()
	g.mu.Unlock()
	log.Printf("geo: %d IPv4 and %d IPv6 ranges from %s", len(v4), len(v6), g.path)
}

func readGeo(path string) ([]v4span, []v6span, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		z, err := gzip.NewReader(f)
		if err != nil {
			return nil, nil, err
		}
		defer z.Close()
		r = z
	}
	var v4 []v4span
	var v6 []v6span
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		parts := strings.Split(strings.TrimSpace(sc.Text()), ",")
		if len(parts) < 3 {
			continue
		}
		first, err1 := netip.ParseAddr(strings.Trim(parts[0], `"`))
		last, err2 := netip.ParseAddr(strings.Trim(parts[1], `"`))
		cc := strings.ToUpper(strings.Trim(parts[2], `"`))
		if err1 != nil || err2 != nil || len(cc) != 2 || first.Is4() != last.Is4() {
			return nil, nil, fmt.Errorf("line %d does not read as first,last,CC", n)
		}
		if first.Is4() {
			v4 = append(v4, v4span{binary.BigEndian.Uint32(first.AsSlice()), binary.BigEndian.Uint32(last.AsSlice()), [2]byte{cc[0], cc[1]}})
		} else {
			v6 = append(v6, v6span{first.As16(), last.As16(), [2]byte{cc[0], cc[1]}})
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	if len(v4)+len(v6) == 0 {
		return nil, nil, fmt.Errorf("no ranges")
	}
	sort.Slice(v4, func(i, j int) bool { return v4[i].from < v4[j].from })
	sort.Slice(v6, func(i, j int) bool { return bytes.Compare(v6[i].from[:], v6[j].from[:]) < 0 })
	return v4, v6, nil
}

// country is addr's two-letter country: "ZZ" when the table has no country for it, and "" when there is no table,
// so nothing is counted then. addr is an address as clientKey gives it, an IPv6 one cut to its /64.
func (g *geoTable) country(addr string) string {
	if g == nil || g.path == "" {
		return ""
	}
	if now := time.Now(); now.Sub(g.lastCheck()) > g.every() {
		g.reload(now)
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	if len(g.v4)+len(g.v6) == 0 {
		return ""
	}
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return "ZZ"
	}
	cc := [2]byte{'Z', 'Z'}
	if ip = ip.Unmap(); ip.Is4() {
		a := binary.BigEndian.Uint32(ip.AsSlice())
		if i := sort.Search(len(g.v4), func(i int) bool { return g.v4[i].to >= a }); i < len(g.v4) && g.v4[i].from <= a {
			cc = g.v4[i].cc
		}
	} else {
		a := ip.As16()
		i := sort.Search(len(g.v6), func(i int) bool { return bytes.Compare(g.v6[i].to[:], a[:]) >= 0 })
		if i < len(g.v6) && bytes.Compare(g.v6[i].from[:], a[:]) <= 0 {
			cc = g.v6[i].cc
		}
	}
	return string(cc[:])
}

// countryNames are ISO 3166-1's short names by two-letter code (countries.txt, from Debian's iso-codes).
var countryNames = func() map[string]string {
	b, _ := assets.ReadFile("countries.txt")
	m := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if cc, name, ok := strings.Cut(l, "\t"); ok && len(cc) == 2 {
			m[cc] = name
		}
	}
	return m
}()

// countryLabel is how /here shows a country: its flag and its name.
func countryLabel(cc string) string {
	if cc == "other" {
		return "Other"
	}
	if len(cc) != 2 || cc == "ZZ" || cc[0] < 'A' || cc[0] > 'Z' || cc[1] < 'A' || cc[1] > 'Z' {
		return "Unknown"
	}
	flag := string([]rune{0x1F1E6 + rune(cc[0]-'A'), 0x1F1E6 + rune(cc[1]-'A')})
	if name, ok := countryNames[cc]; ok {
		return flag + " " + name
	}
	return flag + " " + cc
}

func (g *geoTable) lastCheck() time.Time {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.checked
}

// every is how often the table's file is looked at for a change: hourly once a table is in, every minute while there
// is none, so a table copied in after the server started (deploy/install.sh does so on the first install) is read
// within a minute.
func (g *geoTable) every() time.Duration {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if len(g.v4)+len(g.v6) == 0 {
		return time.Minute
	}
	return time.Hour
}
