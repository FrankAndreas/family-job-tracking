package mailparse

import (
	"strings"
	"testing"
	"time"
)

// As Cloudflare writes it, for a mail from Gmail
const gmailResults = "mx.cloudflare.net;\r\n dkim=pass header.d=gmail.com header.s=20230601 header.b=AbC/d+e=;\r\n" +
	" dmarc=pass header.from=gmail.com policy.dmarc=none;\r\n" +
	" spf=none (mx.cloudflare.net: no SPF records found for postmaster@mail-1.google.com) smtp.helo=mail-1.google.com;\r\n" +
	" spf=pass (mx.cloudflare.net: domain of papa@gmail.com designates 192.0.2.1 as permitted sender) smtp.mailfrom=papa@gmail.com;\r\n" +
	" arc=none smtp.remote-ip=192.0.2.1"

func TestSenderProved(t *testing.T) {
	for _, c := range []struct {
		name, results, from string
		want                bool
	}{
		{"Gmail", gmailResults, "papa@gmail.com", true},
		{"the documentation's short form", "mx.cloudflare.net; spf=pass; dkim=pass; dmarc=pass", "papa@example.ch", true},
		{"a version and capitals", "MX.Cloudflare.net 1; DMARC=Pass header.from=Example.CH", "papa@example.ch", true},
		{"DMARC of the parent domain", "mx.cloudflare.net; dmarc=pass header.from=example.ch", "papa@mail.example.ch", true},
		{"no DMARC policy, own signature", "mx.cloudflare.net; dkim=pass header.d=example.ch; dmarc=none", "papa@example.ch", true},
		{"no DMARC policy, own server", "mx.cloudflare.net; dmarc=none; spf=pass smtp.mailfrom=papa@example.ch", "papa@example.ch", true},

		{"no header", "", "papa@example.ch", false},
		{"no results", "mx.cloudflare.net; none", "papa@example.ch", false},
		{"another server's", "mx.evil.example; dmarc=pass", "papa@example.ch", false},
		{"no sender", "mx.cloudflare.net; dmarc=pass", "", false},
		// Everybody's own domain passes SPF and DKIM: that says nothing about the From address
		{"only the forger's own domain", "mx.cloudflare.net; dkim=pass header.d=evil.example; dmarc=none; spf=pass smtp.mailfrom=x@evil.example", "papa@example.ch", false},
		{"DMARC failed", "mx.cloudflare.net; dkim=pass header.d=example.ch; dmarc=fail header.from=example.ch", "papa@example.ch", false},
		{"no DMARC result", "mx.cloudflare.net; dkim=pass header.d=example.ch", "papa@example.ch", false},
		{"signature failed", "mx.cloudflare.net; dkim=fail header.d=example.ch; dmarc=none", "papa@example.ch", false},
		{"DMARC of another From", "mx.cloudflare.net; dmarc=pass header.from=evil.example", "papa@example.ch", false},
		{"a domain that only ends alike", "mx.cloudflare.net; dmarc=pass header.from=ample.ch", "papa@example.ch", false},
		{"only the HELO name", "mx.cloudflare.net; dmarc=none; spf=pass smtp.helo=example.ch", "papa@example.ch", false},
		// What a forger can put into the envelope address
		{"pass in a comment", "mx.cloudflare.net; dmarc=fail (x; dmarc=pass)", "papa@example.ch", false},
		{"pass in quotes", `mx.cloudflare.net; spf=pass smtp.mailfrom="x; dmarc=pass; "@evil.example`, "papa@example.ch", false},
		{"quotes out of a comment", `mx.cloudflare.net; dmarc=none; spf=pass (domain of "a); dkim=pass header.d=example.ch; ("@evil.example)`, "papa@example.ch", false},
		{"two DMARC results", "mx.cloudflare.net; dmarc=pass; dmarc=fail", "papa@example.ch", false},
		{"an open comment", "mx.cloudflare.net; dmarc=pass (", "papa@example.ch", false},
	} {
		if got := senderProved(c.results, c.from); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestOnlyTheFirstResultsCount(t *testing.T) {
	mail := func(headers ...string) *Mail {
		t.Helper()
		parsed, err := Parse([]byte(strings.Join(headers, "\r\n")+"\r\nFrom: papa@gmail.com\r\n\r\nHoi"), "", time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	pass := "Authentication-Results: " + gmailResults
	fail := "Authentication-Results: mx.cloudflare.net; dmarc=fail"
	if !mail("Received: from x", pass, fail).SenderProved {
		t.Error("Cloudflare's own result isn't read")
	}
	// The sender's own headers stand below Cloudflare's
	if mail(fail, pass).SenderProved || mail("Authentication-Results: other.example; none", pass).SenderProved {
		t.Error("a later result counts")
	}
	if mail("ARC-Authentication-Results: i=1; " + gmailResults).SenderProved {
		t.Error("ARC counts")
	}
	encoded := "Authentication-Results: mx.cloudflare.net; spf=pass smtp.mailfrom==?utf-8?q?x=3B_dmarc=3Dpass=3B?=@evil.example"
	if mail(encoded).SenderProved {
		t.Error("encoded words are decoded")
	}
}
