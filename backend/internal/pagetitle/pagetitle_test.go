package pagetitle_test

// tests/test_pagetitle.py (the route's two are in internal/api), and Python's answers in testdata/.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/text/encoding/charmap"

	"github.com/frankandreas/family-job-tracking/backend/internal/pagetitle"
	"github.com/frankandreas/family-job-tracking/backend/internal/pagetitle/fakeweb"
)

var ctx = context.Background()

func html(tags string) fakeweb.Page {
	return fakeweb.Page{Status: 200, ContentType: "text/html; charset=utf-8", Body: []byte("<html><head>" + tags + "</head></html>")}
}

func title(f *pagetitle.Fetcher, url string) string {
	if found := f.Title(ctx, url); found != nil {
		return *found
	}
	return "<none>"
}

func at(host, target string) [2]string { return [2]string{host, target} }

func TestTitleFromOgTitleThenTitle(t *testing.T) {
	web := fakeweb.New(t)
	web.Pages[at("yousty.ch", "/a")] = html(`<title>Fallback</title><meta property="og:title" content="Lehrstelle &amp; Mehr">`)
	web.Pages[at("yousty.ch", "/b?x=1")] = html("<title>\n  Informatiker   EFZ\n</title>")
	f := web.Fetcher()
	if got := title(f, "https://yousty.ch/a"); got != "Lehrstelle & Mehr" {
		t.Errorf("%q", got)
	}
	if got := title(f, "https://yousty.ch/b?x=1#frag"); got != "Informatiker EFZ" {
		t.Errorf("%q", got)
	}
	// Connects to the address it checked, with the hostname for TLS and the Host header
	r := web.Requests()[0]
	if r.Scheme != "https" || r.Host != "yousty.ch" || r.SNI != "yousty.ch" || r.IP != "8.8.8.8" || r.Port != 443 ||
		r.Target != "/a" {
		t.Errorf("%+v", r)
	}
	if r.Header.Get("User-Agent") != "Mozilla/5.0 (compatible; FamilyJobTracking/1.0)" || r.Header.Get("Accept") != "text/html" ||
		r.Header.Get("Accept-Encoding") != "identity" || len(r.Header) != 3 {
		t.Errorf("%v", r.Header)
	}
}

func TestTitleInLatin1(t *testing.T) {
	web := fakeweb.New(t)
	body, err := charmap.ISO8859_1.NewEncoder().String("<html><head><title>Bäcker/in EFZ, Zürich</title></head></html>")
	if err != nil {
		t.Fatal(err)
	}
	web.Pages[at("yousty.ch", "/")] = fakeweb.Page{Status: 200, ContentType: `text/html; charset="iso-8859-1"`, Body: []byte(body)}
	if got := title(web.Fetcher(), "http://yousty.ch"); got != "Bäcker/in EFZ, Zürich" {
		t.Errorf("%q", got)
	}
}

// Without a charset in the Content-Type the page's own counts, as browsers read it: only near the start, and Latin-1 is
// Windows-1252.
func TestTitleInTheCharsetThePageNames(t *testing.T) {
	const want = "Bäcker/in – Zürich"
	latin, err := charmap.Windows1252.NewEncoder().String("<title>" + want + "</title>")
	if err != nil {
		t.Fatal(err)
	}
	utf8 := "<title>" + want + "</title>"
	for name, c := range map[string]struct{ contentType, body, want string }{
		"meta charset":           {"text/html", `<html><head><meta charset="iso-8859-1">` + latin, want},
		"meta charset unquoted":  {"text/html", `<META CHARSET=windows-1252>` + latin, want},
		"http-equiv":             {"text/html", `<meta http-equiv="Content-Type" content="text/html; charset=ISO-8859-1" />` + latin, want},
		"http-equiv other order": {"text/html", `<meta content='text/html;charset="iso-8859-1"' http-equiv=content-type>` + latin, want},
		"the header wins":        {"text/html; charset=utf-8", `<meta charset="iso-8859-1">` + utf8, want},
		"in a comment":           {"text/html", `<!-- <meta charset="iso-8859-1"> -->` + utf8, want},
		"another meta":           {"text/html", `<meta name="x" content="charset=iso-8859-1">` + utf8, want},
		"utf-16 can't be true":   {"text/html", `<meta charset="utf-16">` + utf8, want},
		"unknown":                {"text/html", `<meta charset="x-bogus">` + utf8, want},
		"a byte order mark":      {"text/html", "\ufeff" + `<meta charset="iso-8859-1">` + utf8, want},
		"far from the start":     {"text/html", strings.Repeat(" ", 5000) + `<meta charset="iso-8859-1">` + utf8, want},
		"after an empty charset": {"text/html; charset=", `<meta charset="iso-8859-1">` + latin, want},
		"none":                   {"text/html", utf8, want},
	} {
		web := fakeweb.New(t)
		web.Pages[at("yousty.ch", "/")] = fakeweb.Page{Status: 200, ContentType: c.contentType, Body: []byte(c.body)}
		if got := title(web.Fetcher(), "http://yousty.ch"); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestTitleIsCutTo200Characters(t *testing.T) {
	web := fakeweb.New(t)
	web.Pages[at("yousty.ch", "/")] = html("<title>" + strings.Repeat("ü", 300) + "</title>")
	if got := title(web.Fetcher(), "https://yousty.ch/"); got != strings.Repeat("ü", 200) {
		t.Errorf("%q", got)
	}
}

func TestRefusesOtherSchemesAndPorts(t *testing.T) {
	for _, url := range []string{"ftp://yousty.ch/a", "https://yousty.ch:8443/a", "file:///etc/passwd", "https:///nohost"} {
		web := fakeweb.New(t)
		if got := title(web.Fetcher(), url); got != "<none>" || len(web.Dials()) != 0 {
			t.Errorf("%s: %q %v", url, got, web.Dials())
		}
	}
}

func TestRefusesNonPublicAddresses(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "10.0.0.5", "192.168.1.10", "172.16.0.1", "169.254.169.254", "100.64.0.1",
		"0.0.0.0", "::1", "fe80::1", "fd00::1", "::ffff:192.168.1.10", "224.0.0.1"} {
		web := fakeweb.New(t)
		web.DNS["nas.example.ch"] = []string{"8.8.8.8", address} // one bad address is enough
		web.Pages[at("nas.example.ch", "/")] = html("<title>NAS</title>")
		if got := title(web.Fetcher(), "https://nas.example.ch/"); got != "<none>" || len(web.Dials()) != 0 {
			t.Errorf("%s: %q %v", address, got, web.Dials())
		}
	}
}

func TestFollowsRedirectsToPublicHostsOnly(t *testing.T) {
	web := fakeweb.New(t)
	web.DNS["jobs.ch"] = []string{"8.8.4.4"}
	web.DNS["intern.example.ch"] = []string{"192.168.1.10"}
	web.Pages[at("yousty.ch", "/short")] = fakeweb.Page{Status: 301, Location: "https://jobs.ch/long", ContentType: "text/html"}
	web.Pages[at("jobs.ch", "/long")] = html("<title>Koch EFZ</title>")
	f := web.Fetcher()
	if got := title(f, "https://yousty.ch/short"); got != "Koch EFZ" {
		t.Errorf("%q", got)
	}
	web.Pages[at("yousty.ch", "/evil")] = fakeweb.Page{Status: 302, Location: "http://intern.example.ch/admin", ContentType: "text/html"}
	if got := title(f, "https://yousty.ch/evil"); got != "<none>" {
		t.Errorf("%q", got)
	}
	if slices.ContainsFunc(web.Requests(), func(r fakeweb.Request) bool { return r.Target == "/admin" }) {
		t.Errorf("%v", web.Requests())
	}
}

func TestRedirectToTheHomeNetwork(t *testing.T) {
	web := fakeweb.New(t)
	web.DNS["nas.example.ch"] = []string{"192.168.1.10"}
	for _, location := range []string{"https://nas.example.ch/", "//nas.example.ch/", "http://192.168.1.10/",
		"http://[::1]/", "http://[::ffff:127.0.0.1]:80/", "http://169.254.169.254/latest"} {
		web.Pages[at("yousty.ch", "/")] = fakeweb.Page{Status: 307, Location: location, ContentType: "text/html"}
		before := len(web.Dials())
		if got := title(web.Fetcher(), "https://yousty.ch/"); got != "<none>" {
			t.Errorf("%s: %q", location, got)
		}
		if dials := web.Dials()[before:]; !slices.Equal(dials, []string{"8.8.8.8:443"}) {
			t.Errorf("%s: connected to %v", location, dials)
		}
	}
}

func TestOneLookupPerHost(t *testing.T) {
	web := fakeweb.New(t)
	web.Pages[at("yousty.ch", "/")] = html("<title>x</title>")
	f := web.Fetcher()
	lookups := 0
	f.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		// A second answer would point into the home
		if lookups++; lookups > 1 {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("8.8.4.4"), netip.MustParseAddr("8.8.8.8")}, nil
	}
	if got := title(f, "https://yousty.ch/"); got != "x" || lookups != 1 || !slices.Equal(web.Dials(), []string{"8.8.4.4:443"}) {
		t.Errorf("%q, %d lookups, %v", got, lookups, web.Dials())
	}
}

func TestNoProxyIsUsed(t *testing.T) {
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY"} {
		t.Setenv(name, "http://192.168.1.10:3128")
	}
	web := fakeweb.New(t)
	web.Pages[at("yousty.ch", "/")] = html("<title>x</title>")
	for _, url := range []string{"http://yousty.ch/", "https://yousty.ch/"} {
		if got := title(web.Fetcher(), url); got != "x" {
			t.Errorf("%s: %q", url, got)
		}
	}
	if !slices.Equal(web.Dials(), []string{"8.8.8.8:80", "8.8.8.8:443"}) || web.Requests()[0].Target != "/" {
		t.Errorf("%v %v", web.Dials(), web.Requests())
	}
}

func TestCertificateMustBeTheHosts(t *testing.T) {
	web := fakeweb.New(t)
	web.CertName = "other.example.ch"
	web.Pages[at("yousty.ch", "/")] = html("<title>x</title>")
	if got := title(web.Fetcher(), "https://yousty.ch/"); got != "<none>" || len(web.Requests()) != 0 {
		t.Errorf("%q %v", got, web.Requests())
	}
}

func TestAnUnknownAuthorityIsRefused(t *testing.T) {
	web := fakeweb.New(t)
	web.Pages[at("yousty.ch", "/")] = html("<title>x</title>")
	f := web.Fetcher()
	f.RootCAs = nil // the system's
	if got := title(f, "https://yousty.ch/"); got != "<none>" {
		t.Errorf("%q", got)
	}
}

func TestGivesUpAfterThreeRedirects(t *testing.T) {
	web := fakeweb.New(t)
	for i := range 5 {
		web.Pages[at("yousty.ch", "/"+strconv.Itoa(i))] = fakeweb.Page{Status: 302, Location: "/" + strconv.Itoa(i+1), ContentType: "text/html"}
	}
	web.Pages[at("yousty.ch", "/5")] = html("<title>Ende</title>")
	if got := title(web.Fetcher(), "https://yousty.ch/0"); got != "<none>" || len(web.Requests()) != 4 {
		t.Errorf("%q %d", got, len(web.Requests()))
	}
}

func TestNoTitleForErrorsAndOtherContent(t *testing.T) {
	for _, page := range []fakeweb.Page{
		{Status: 500, ContentType: "text/html", Body: []byte("<title>x</title>")},
		{Status: 200, ContentType: "application/pdf", Body: []byte("%PDF")},
		{Status: 200, ContentType: "text/html"},
		{Status: 302, ContentType: "text/html", Body: []byte("<title>x</title>")},
	} {
		web := fakeweb.New(t)
		web.Pages[at("yousty.ch", "/")] = page
		if got := title(web.Fetcher(), "https://yousty.ch/"); got != "<none>" {
			t.Errorf("%+v: %q", page, got)
		}
	}
}

func TestNetworkErrorsGiveNone(t *testing.T) {
	web := fakeweb.New(t)
	f := web.Fetcher()
	f.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, os.ErrDeadlineExceeded }
	if got := title(f, "https://yousty.ch/"); got != "<none>" {
		t.Errorf("%q", got)
	}
}

// What a server sends as http.client takes it.
func TestAnswersOfAllShapes(t *testing.T) {
	const ok, kind = "HTTP/1.1 200 OK\r\n", "Content-Type: text/html\r\n"
	for name, c := range map[string]struct{ answer, want string }{
		"until the end":        {ok + kind + "\r\n<title>x</title>", "x"},
		"chunked":              {ok + kind + "Transfer-Encoding: chunked\r\n\r\n10\r\n<title>x</title>\r\n0\r\n\r\n", "x"},
		"chunked and cut off":  {ok + kind + "Transfer-Encoding: chunked\r\n\r\n100\r\n<title>x</title>", "<none>"},
		"shorter than said":    {ok + kind + "Content-Length: 500\r\n\r\n<title>x</title>", "x"},
		"after a 100":          {"HTTP/1.1 100 Continue\r\n\r\n" + ok + kind + "\r\n<title>x</title>", "x"},
		"a 103 is the answer":  {"HTTP/1.1 103 Early\r\n\r\n" + ok + kind + "\r\n<title>x</title>", "<none>"},
		"no HTTP":              {"SSH-2.0-OpenSSH\r\n", "<none>"},
		"a head without end":   {ok + strings.Repeat("X-A: "+strings.Repeat("a", 1000)+"\r\n", 2000) + kind + "\r\n<title>x</title>", "<none>"},
		"title past one MiB":   {ok + kind + "\r\n" + strings.Repeat(" ", 1<<20) + "<title>x</title>", "<none>"},
		"title before one MiB": {ok + kind + "\r\n" + strings.Repeat(" ", 1<<20-16) + "<title>x</title>" + strings.Repeat(" ", 1<<20), "x"},
		"type in capitals":     {ok + "Content-Type: TEXT/HTML; Charset=UTF-8\r\n\r\n<title>x</title>", "x"},
		"no type":              {ok + "\r\n<title>x</title>", "<none>"},
	} {
		t.Run(name, func(t *testing.T) {
			web := fakeweb.New(t)
			web.Pages[at("yousty.ch", "/")] = fakeweb.Page{Raw: c.answer}
			if got := title(web.Fetcher(), "http://yousty.ch/"); got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}

// What http.client won't send, and a name that isn't ASCII.
func TestTheRequestLineAsPython(t *testing.T) {
	web := fakeweb.New(t)
	web.DNS["xn--mller-kva.ch"] = []string{"8.8.8.8"}
	web.Pages[at("xn--mller-kva.ch", "/")] = html("<title>x</title>")
	for _, url := range []string{"http://yousty.ch/a b", "http://yousty.ch/ü", "http://yousty.ch/a\x00", "http://yousty.ch/?q=\x7f"} {
		if got := title(web.Fetcher(), url); got != "<none>" || len(web.Requests()) != 0 {
			t.Errorf("%q: %q %v", url, got, web.Requests())
		}
	}
	if got := title(web.Fetcher(), "https://Müller.ch/"); got != "x" || web.Requests()[0].SNI != "xn--mller-kva.ch" {
		t.Errorf("%q %v", got, web.Requests())
	}
}

// A server that drips bytes faster than any single read would time out must not hold the request: five seconds in all.
func TestASlowPageIsGivenUpAfterTheOverallTimeout(t *testing.T) {
	web := fakeweb.New(t)
	web.Serve = func(conn net.Conn, _ fakeweb.Request) {
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\n\r\n<html><head><title>x</title>")
		for range 100 {
			time.Sleep(200 * time.Millisecond)
			if _, err := io.WriteString(conn, "x"); err != nil {
				return
			}
		}
	}
	for _, url := range []string{"http://yousty.ch/", "https://yousty.ch/"} {
		bubble(t, func(t *testing.T) {
			start := time.Now()
			if got := title(web.Fetcher(), url); got != "<none>" || time.Since(start) != 5*time.Second {
				t.Errorf("%s: %q after %v", url, got, time.Since(start))
			}
		})
	}
}

// Redirects share the five seconds.
func TestRedirectsShareTheTimeout(t *testing.T) {
	web := fakeweb.New(t)
	web.Serve = func(conn net.Conn, _ fakeweb.Request) {
		time.Sleep(2 * time.Second)
		_, _ = io.WriteString(conn, "HTTP/1.1 302 Found\r\nLocation: /again\r\nContent-Length: 0\r\n\r\n")
	}
	bubble(t, func(t *testing.T) {
		start := time.Now()
		if got := title(web.Fetcher(), "http://yousty.ch/"); got != "<none>" || time.Since(start) != 5*time.Second {
			t.Errorf("%q after %v", got, time.Since(start))
		}
	})
}

// A lookup, a connection or a handshake that hangs, also one that pays no heed to the context.
func TestAHangingDNSLookupIsGivenUp(t *testing.T) {
	web := fakeweb.New(t)
	for name, change := range map[string]func(*pagetitle.Fetcher){
		"lookup": func(f *pagetitle.Fetcher) {
			f.Resolve = func(context.Context, string) ([]netip.Addr, error) {
				time.Sleep(30 * time.Second)
				return nil, nil
			}
		},
		"connection": func(f *pagetitle.Fetcher) {
			f.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
		},
		"handshake": func(f *pagetitle.Fetcher) {
			f.Dial = func(context.Context, string, string) (net.Conn, error) {
				client, server := net.Pipe()
				go func() { _, _ = io.Copy(io.Discard, server) }()
				return client, nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				f := web.Fetcher()
				change(f)
				start := time.Now()
				if got := title(f, "https://yousty.ch/"); got != "<none>" || time.Since(start) != 5*time.Second {
					t.Errorf("%q after %v", got, time.Since(start))
				}
			})
		})
	}
}

// The request that asked for the title is gone: so is the fetch.
func TestAHangUpEndsTheFetch(t *testing.T) {
	web := fakeweb.New(t)
	web.Serve = func(conn net.Conn, _ fakeweb.Request) { _, _ = io.Copy(io.Discard, conn) }
	bubble(t, func(t *testing.T) {
		gone, hangUp := context.WithTimeout(context.Background(), time.Second)
		defer hangUp()
		start := time.Now()
		if got := web.Fetcher().Title(gone, "https://yousty.ch/"); got != nil || time.Since(start) != time.Second {
			t.Errorf("%v after %v", got, time.Since(start))
		}
	})
}

// bubble is synctest.Test, which then gives the fake servers' goroutines the time to end.
func bubble(t *testing.T, test func(*testing.T)) {
	synctest.Test(t, func(t *testing.T) {
		test(t)
		time.Sleep(time.Minute)
	})
}

func table(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
}

func TestAddressesAsPython(t *testing.T) {
	var values struct {
		Addresses []struct {
			Address string
			Public  bool
		}
	}
	table(t, "testdata/addresses.json", &values)
	// Public for Python, refused here: the IPv4 address inside is not public (IsPublic is deliberately stricter)
	stricter := map[string]bool{
		"::2": true, "::192.168.1.1": true,
		"64:ff9b::192.168.1.1": true, "64:ff9b::": true, "64:ff9b::ffff:ffff": true,
		// Old addresses of a site
		"fec0::": true, "feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff": true,
	}
	for _, c := range values.Addresses {
		address, err := netip.ParseAddr(c.Address)
		if err != nil {
			t.Fatal(err)
		}
		want := c.Public && !stricter[c.Address]
		if got := pagetitle.IsPublic(address); got != want {
			t.Errorf("%s: %v, want %v (Python says %v)", c.Address, got, want, c.Public)
		}
	}
	if len(values.Addresses) < 80 || pagetitle.IsPublic(netip.Addr{}) {
		t.Error("too few addresses, or none counts as public")
	}
}

// IPv6 addresses that carry an IPv4 one: the inner one must be public, too.
func TestAddressesWithAnIPv4AddressInside(t *testing.T) {
	for address, want := range map[string]bool{
		// NAT64
		"64:ff9b::192.168.1.1": false, "64:ff9b::10.0.0.1": false, "64:ff9b::127.0.0.1": false, "64:ff9b::9.9.9.9": true,
		// IPv4-translated
		"::ffff:0:192.168.1.1": false, "::ffff:0:127.0.0.1": false, "::ffff:0:9.9.9.9": true,
		// IPv4-compatible
		"::192.168.1.1": false, "::10.0.0.1": false, "::127.0.0.1": false, "::9.9.9.9": true,
		// 6to4: Python refuses all of it, the public ones included, and so it stays
		"2002:c0a8:101::1": false, "2002:a00:1::1": false, "2002:7f00:1::1": false, "2002:909:909::1": false,
		// Teredo, with the server's address in bits 32 to 63 and the client's, inverted, at the end
		"2001:0:c0a8:101::1": false, "2001:0:a00:1::1": false, "2001:0:7f00:1::1": false,
		"2001:0:909:909::3f57:fefe": false,
	} {
		if got := pagetitle.IsPublic(netip.MustParseAddr(address)); got != want {
			t.Errorf("%s: %v, want %v", address, got, want)
		}
	}
}

func TestAPrivateAddressInsideNAT64IsNotConnectedTo(t *testing.T) {
	web := fakeweb.New(t)
	web.DNS["nas.example.ch"] = []string{"64:ff9b::192.168.1.1"}
	web.Pages[at("nas.example.ch", "/")] = html("<title>NAS</title>")
	if got := title(web.Fetcher(), "https://nas.example.ch/"); got != "<none>" || len(web.Dials()) != 0 {
		t.Errorf("%q %v", got, web.Dials())
	}
}

func TestTitlesAsPython(t *testing.T) {
	var values struct {
		Titles []struct {
			HTML  string
			Title *string
		}
	}
	table(t, "testdata/titles.json", &values)
	for _, c := range values.Titles {
		got, want := pagetitle.ExtractTitle(c.HTML), "<none>"
		if c.Title != nil {
			want = *c.Title
		}
		found := "<none>"
		if got != nil {
			found = *got
		}
		if found != want {
			t.Errorf("%q: %q, want %q", c.HTML, found, want)
		}
	}
}

func TestCharsetsAsPython(t *testing.T) {
	var values struct {
		Charsets []struct{ Name, In, Out string }
	}
	table(t, "testdata/charsets.json", &values)
	for _, c := range values.Charsets {
		raw, err := base64.StdEncoding.DecodeString(c.In)
		if err != nil {
			t.Fatal(err)
		}
		if got := pagetitle.Decode(raw, c.Name); got != c.Out {
			want, found := []rune(c.Out), []rune(got)
			i := 0
			for i < min(len(want), len(found)) && want[i] == found[i] {
				i++
			}
			t.Errorf("%s: at %d of %d/%d: %U, want %U", c.Name, i, len(found), len(want),
				found[i:min(i+4, len(found))], want[i:min(i+4, len(want))])
		}
	}
}

// The Fetcher the app runs with: the system's resolver knows these without a network.
func TestTheZeroFetcherRefusesTheHome(t *testing.T) {
	for _, url := range []string{"http://127.0.0.1/", "http://localhost/", "https://[::1]/", "http://192.168.1.10/"} {
		if got := (&pagetitle.Fetcher{}).Title(ctx, url); got != nil {
			t.Errorf("%s: %q", url, *got)
		}
	}
}

// An endless trailer after the last chunk may not fill the memory.
func TestAnEndlessTrailerIsCutOff(t *testing.T) {
	web := fakeweb.New(t)
	sent := 0
	ended := make(chan struct{})
	web.Serve = func(conn net.Conn, _ fakeweb.Request) {
		defer close(ended)
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nTransfer-Encoding: chunked\r\n\r\n"+
			"10\r\n<title>x</title>\r\n0\r\n")
		line := "X-A: " + strings.Repeat("a", 4000) + "\r\n"
		for sent < 1<<28 {
			n, err := io.WriteString(conn, line)
			if sent += n; err != nil {
				return
			}
		}
	}
	if got := title(web.Fetcher(), "http://yousty.ch/"); got != "<none>" {
		t.Errorf("%q", got)
	}
	<-ended
	if sent > 16<<20 {
		t.Errorf("%d bytes were read", sent)
	}
}

// A MiB made to be hard to read is read quickly.
func TestHostilePages(t *testing.T) {
	for name, piece := range map[string]string{
		"scripts": "<script><!--</script>", "titles": "<title></title>", "attributes": "<meta a=1 b=2 c=3>",
		"open tags": "<a x='", "open comments": "<!--", "ampersands": "<title>&amp;",
	} {
		start := time.Now()
		pagetitle.ExtractTitle(strings.Repeat(piece, 1<<20/len(piece)))
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("%s took %v", name, took)
		}
	}
}
