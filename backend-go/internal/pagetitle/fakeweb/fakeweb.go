// Package fakeweb is the internet of the tests: names with their addresses, and pages served over connections in
// memory, with TLS for https. No test reaches a real network.
package fakeweb

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pagetitle"
)

// Page is an answer of the fake web. Raw, if set, is the answer as sent, instead of the rest.
type Page struct {
	Status                int
	Location, ContentType string
	Body                  []byte
	Raw                   string
}

// Request is one that arrived.
type Request struct {
	Scheme, Host, IP string
	Port             int
	Target           string
	Header           http.Header
	// SNI is the name TLS was asked for.
	SNI string
}

// Web is the fake internet.
type Web struct {
	mu sync.Mutex
	// DNS has the addresses of a host; a host not in it is unknown.
	DNS map[string][]string
	// Pages are by host and target; what isn't there is a 404.
	Pages map[[2]string]Page
	// Serve, if set, answers a request itself, on the connection.
	Serve func(conn net.Conn, r Request)
	// CertName, if set, is the only name the certificates are for.
	CertName string
	requests []Request
	lookups  []string
	dials    []string
	ca       *x509.Certificate
	key      *ecdsa.PrivateKey
}

// New is a web with yousty.ch at 8.8.8.8.
func New(t testing.TB) *Web {
	t.Helper()
	w := &Web{DNS: map[string][]string{"yousty.ch": {"8.8.8.8"}}, Pages: map[[2]string]Page{}}
	var err error
	if w.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Invented CA"}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		NotBefore: time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &w.key.PublicKey, w.key)
	if err == nil {
		w.ca, err = x509.ParseCertificate(der)
	}
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// Fetcher is one that lives in this web.
func (w *Web) Fetcher() *pagetitle.Fetcher {
	roots := x509.NewCertPool()
	roots.AddCert(w.ca)
	return &pagetitle.Fetcher{Resolve: w.Resolve, Dial: w.Dial, RootCAs: roots}
}

// Requests are those that arrived.
func (w *Web) Requests() []Request {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Request(nil), w.requests...)
}

// Lookups are the names asked for, Dials the addresses connected to.
func (w *Web) Lookups() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.lookups...)
}

// Dials are the addresses connected to.
func (w *Web) Dials() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.dials...)
}

// Resolve looks a host up in DNS; an address is its own.
func (w *Web) Resolve(_ context.Context, host string) ([]netip.Addr, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lookups = append(w.lookups, host)
	texts, known := w.DNS[host]
	if !known {
		if address, err := netip.ParseAddr(host); err == nil {
			return []netip.Addr{address}, nil
		}
		return nil, fmt.Errorf("unknown host %s", host)
	}
	var addresses []netip.Addr
	for _, text := range texts {
		addresses = append(addresses, netip.MustParseAddr(text))
	}
	return addresses, nil
}

// Dial connects to the server of an address.
func (w *Web) Dial(_ context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" {
		return nil, errors.New("fakeweb: only tcp")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dials = append(w.dials, address)
	client, server := net.Pipe()
	go w.serve(server, netip.MustParseAddrPort(address))
	return client, nil
}

func (w *Web) certificate(name string) (*tls.Certificate, error) {
	if w.CertName != "" {
		name = w.CertName
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		NotBefore: w.ca.NotBefore, NotAfter: w.ca.NotAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, w.ca, &w.key.PublicKey, w.key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: w.key}, nil
}

func (w *Web) serve(conn net.Conn, address netip.AddrPort) {
	defer conn.Close()
	seen := Request{Scheme: "http", IP: address.Addr().String(), Port: int(address.Port())}
	out := net.Conn(conn)
	if address.Port() == 443 {
		seen.Scheme = "https"
		secure := tls.Server(conn, &tls.Config{
			// A ticket would be written while the client still writes, and a pipe has no room for it
			SessionTicketsDisabled: true,
			GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
				seen.SNI = hello.ServerName
				return w.certificate(hello.ServerName)
			},
		})
		if secure.Handshake() != nil {
			return
		}
		out = secure
	}
	request, err := http.ReadRequest(bufio.NewReader(out))
	if err != nil {
		return
	}
	seen.Host, seen.Target, seen.Header = request.Host, request.RequestURI, request.Header
	w.mu.Lock()
	w.requests = append(w.requests, seen)
	page, found := w.Pages[[2]string{strings.ToLower(seen.Host), seen.Target}]
	w.mu.Unlock()
	if w.Serve != nil {
		w.Serve(out, seen)
		return
	}
	if !found {
		page = Page{Status: 404, ContentType: "text/html"}
	}
	answer := page.Raw
	if answer == "" {
		head := "HTTP/1.1 " + strconv.Itoa(page.Status) + " Invented\r\nContent-Type: " + page.ContentType +
			"\r\nContent-Length: " + strconv.Itoa(len(page.Body)) + "\r\n"
		if page.Location != "" {
			head += "Location: " + page.Location + "\r\n"
		}
		answer = head + "\r\n" + string(page.Body)
	}
	_, _ = io.WriteString(out, answer)
}
