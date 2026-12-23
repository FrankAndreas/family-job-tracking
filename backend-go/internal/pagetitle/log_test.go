package pagetitle_test

// A link that gives no title is logged by the kind of the failure only: not the link, its host or an address.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pagetitle"
)

func TestLogOfALinkWithoutTitleNamesNoLink(t *testing.T) {
	const link = "https://bewerbung.geheim-ag.example/stellen/vertraulich?token=abc123"
	public := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}
	for kind, fetcher := range map[string]*pagetitle.Fetcher{
		"lookup": {Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}},
		"refused": {Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.1.2.3")}, nil
		}},
		"network": {Resolve: public, Dial: func(_ context.Context, network, addr string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: network, Addr: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(addr)),
				Err: errors.New("connection refused")}
		}},
		"other": {Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			return nil, errors.New("nothing is known about " + host)
		}},
	} {
		out, previous := &bytes.Buffer{}, slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
		if got := title(fetcher, link); got != "<none>" {
			t.Errorf("%s: %q", kind, got)
		}
		slog.SetDefault(previous)
		if !strings.Contains(out.String(), "No title") || !strings.Contains(out.String(), "kind="+kind) {
			t.Errorf("%s is logged as %q", kind, out)
		}
		for _, secret := range []string{"geheim", "vertraulich", "abc123", "10.1.2", "8.8.8.8", "https"} {
			if strings.Contains(out.String(), secret) {
				t.Errorf("%s: the log says %q: %s", kind, secret, out)
			}
		}
	}
}
