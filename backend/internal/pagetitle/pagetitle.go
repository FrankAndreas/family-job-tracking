// Package pagetitle is pagetitle.py: the title of a web page for a suggested link, without letting a link reach into
// the home network.
//
// The link is what a person typed. So a host is looked up once, every one of its addresses must be public, and the
// connection goes to the address that was checked, also after a redirect. The request is written onto that connection
// itself: no proxy, no cookies, no redirect of its own, no connection kept, HTTP/1.1 only.
package pagetitle

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"github.com/frankandreas/family-job-tracking/backend/internal/pyurl"
)

const (
	timeout      = 5 * time.Second // for the whole fetch: lookups, connections, redirects and body
	maxBytes     = 1024 * 1024
	maxHead      = 256 * 1024
	maxRedirects = 3
	maxTitle     = 200
	userAgent    = "Mozilla/5.0 (compatible; FamilyJobTracking/1.0)"
)

var ports = map[string]int{"http": 80, "https": 443}

var redirects = []int{301, 302, 303, 307, 308}

// Fetcher fetches titles. Its zero value uses the system's resolver, network and certificates.
type Fetcher struct {
	// Resolve gives the addresses of a host, Dial connects to one of them ("8.8.8.8:443"); a test gives its own.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	// RootCAs are the authorities TLS trusts (nil: the system's).
	RootCAs *x509.CertPool
}

// Title is the page's title, or nil if it can't or may not be fetched.
func (f *Fetcher) Title(ctx context.Context, url string) *string {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	title, err := f.fetch(ctx, url)
	if err != nil {
		// Only the kind of the failure: the link, its host and its address can name where someone applies
		slog.Info("No title", "kind", kind(ctx, err))
	}
	return title
}

func kind(ctx context.Context, err error) string {
	var lookup *net.DNSError
	var certificate *tls.CertificateVerificationError
	var network *net.OpError
	switch {
	case ctx.Err() != nil:
		return "timeout"
	case errors.Is(err, errRefused):
		return "refused"
	case errors.As(err, &lookup):
		return "lookup"
	case errors.As(err, &certificate):
		return "certificate"
	case errors.As(err, &network):
		return "network"
	}
	return "other"
}

var errRefused = errors.New("pagetitle: the link may not be fetched")

func (f *Fetcher) fetch(ctx context.Context, url string) (*string, error) {
	for range maxRedirects + 1 {
		scheme, host, port, target, ok := split(url)
		if !ok {
			return nil, errRefused
		}
		// The name as DNS, TLS and the Host header have it
		name, err := asciiHost(host)
		if err != nil {
			return nil, err
		}
		address, err := f.publicAddress(ctx, name)
		if err != nil {
			return nil, err
		}
		answer, err := f.request(ctx, scheme, name, netip.AddrPortFrom(address, uint16(port)), target)
		if err != nil {
			return nil, err
		}
		if slices.Contains(redirects, answer.status) && answer.location != "" {
			if url, err = pyurl.Join(url, answer.location); err != nil {
				return nil, err
			}
			continue
		}
		if answer.status != http.StatusOK || !isHTML(answer.contentType) {
			return nil, nil
		}
		return ExtractTitle(Decode(answer.body, charsetOf(answer.contentType, answer.body))), nil
	}
	return nil, nil
}

// split is what of a link is fetched (_split); not ok for what isn't http or https on its own port.
func split(url string) (scheme, host string, port int, target string, ok bool) {
	parts, err := pyurl.Split(url)
	if err != nil {
		return
	}
	standard, known := ports[parts.Scheme]
	host = parts.Hostname()
	written, _, err := parts.Port()
	// Port 0 counts as none
	if !known || host == "" || err != nil || written != 0 && written != standard {
		return "", "", 0, "", false
	}
	if target = parts.Path; target == "" {
		target = "/"
	}
	if parts.Query != "" {
		target += "?" + parts.Query
	}
	return parts.Scheme, host, standard, target, true
}

// hidden are what http.client refuses in a host and in a request's target.
func hidden(r rune) bool { return r <= ' ' || r == 0x7f }

func asciiHost(host string) (string, error) {
	if strings.IndexFunc(host, hidden) >= 0 {
		return "", errRefused
	}
	for i := range len(host) {
		if host[i] >= utf8.RuneSelf {
			// Python's idna codec is the one of 2003, which writes "ß" as "ss"
			return idna.New(idna.MapForLookup(), idna.Transitional(true)).ToASCII(host)
		}
	}
	return host, nil
}

// publicAddress is the address to connect to; refused if any address of the host is not on the public internet.
func (f *Fetcher) publicAddress(ctx context.Context, host string) (netip.Addr, error) {
	resolve := f.Resolve
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	type found struct {
		addresses []netip.Addr
		err       error
	}
	// Beside the request: a lookup that pays no heed to ctx is not waited for
	done := make(chan found, 1)
	go func() {
		addresses, err := resolve(ctx, host)
		done <- found{addresses, err}
	}()
	select {
	case <-ctx.Done():
		return netip.Addr{}, ctx.Err()
	case r := <-done:
		if r.err != nil {
			return netip.Addr{}, r.err
		}
		if len(r.addresses) == 0 || slices.ContainsFunc(r.addresses, func(a netip.Addr) bool { return !IsPublic(a) }) {
			return netip.Addr{}, fmt.Errorf("%w: %s has no public address", errRefused, host)
		}
		return r.addresses[0].Unmap().WithZone(""), nil
	}
}

type answer struct {
	status                int
	location, contentType string
	body                  []byte
}

// request is one GET on a connection of its own, to address and no other.
func (f *Fetcher) request(ctx context.Context, scheme, host string, address netip.AddrPort, target string) (answer, error) {
	var none answer
	if strings.IndexFunc(target, func(r rune) bool { return hidden(r) || r >= utf8.RuneSelf }) >= 0 {
		return none, errRefused
	}
	dial := f.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(ctx, "tcp", address.String())
	if err != nil {
		return none, err
	}
	// The connection itself, not TLS on it, which would still write at its close
	raw := conn
	defer raw.Close()
	// The end of the time, or of the request that asked, ends every read and write
	defer context.AfterFunc(ctx, func() { raw.Close() })()
	if scheme == "https" {
		secure := tls.Client(conn, &tls.Config{ServerName: host, RootCAs: f.RootCAs, MinVersion: tls.VersionTLS12,
			NextProtos: []string{"http/1.1"}})
		if err := secure.HandshakeContext(ctx); err != nil {
			return none, err
		}
		conn = secure
	}
	header := host
	if strings.Contains(host, ":") {
		bare, _, _ := strings.Cut(host, "%") // the zone is this machine's own business
		header = "[" + bare + "]"
	}
	// As http.client writes it; "identity" asks for no compression
	if _, err := io.WriteString(conn, "GET "+target+" HTTP/1.1\r\nHost: "+header+
		"\r\nAccept-Encoding: identity\r\nUser-Agent: "+userAgent+"\r\nAccept: text/html\r\n\r\n"); err != nil {
		return none, err
	}
	// The head may not be endless
	limited := &io.LimitedReader{R: conn, N: maxHead}
	reader := bufio.NewReader(limited)
	var response *http.Response
	for response == nil || response.StatusCode == http.StatusContinue {
		// Its body is not closed, which would read it to the end: the connection is closed instead
		if response, err = http.ReadResponse(reader, nil); err != nil {
			return none, err
		}
	}
	// What follows is cut at maxBytes below; net/http itself refuses a long trailer and padded chunks
	limited.N = math.MaxInt64
	found := answer{status: response.StatusCode, location: headerText(response.Header, "Location"),
		contentType: headerText(response.Header, "Content-Type")}
	if found.status != http.StatusOK || !isHTML(found.contentType) {
		return found, nil
	}
	found.body, err = io.ReadAll(io.LimitReader(response.Body, maxBytes))
	// A body shorter than announced counts as far as it came, but not one in chunks
	if errors.Is(err, io.ErrUnexpectedEOF) && len(response.TransferEncoding) == 0 {
		err = nil
	}
	if err == nil {
		err = ctx.Err()
	}
	return found, err
}

// headerText is a header as http.client gives it: several of a name joined, the bytes read as Latin-1.
func headerText(header http.Header, name string) string {
	value := strings.Join(header.Values(name), ", ")
	runes := make([]rune, len(value))
	for i := range len(value) {
		runes[i] = rune(value[i])
	}
	return string(runes)
}

func isHTML(contentType string) bool {
	return strings.Contains(strings.ToLower(contentType), "text/html")
}
