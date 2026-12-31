package mailparse

import "strings"

// cloudflare is the name the family's incoming mail server signs its results with.
const cloudflare = "mx.cloudflare.net"

// senderProved says whether Cloudflare found that the mail really comes from the From address's domain. results is the
// mail's first Authentication-Results header as it stands: Cloudflare puts its own above everything the sender wrote,
// so a later one can be the forger's.
//
// SPF and DKIM alone prove some domain, which may be the forger's own. DMARC is what compares it with From. A domain
// without a DMARC policy (dmarc=none) counts when SPF or DKIM passed for exactly this domain.
//
// Whatever is unclear is not proved: the mail then goes to the inbox like a stranger's.
func senderProved(results, from string) bool {
	domain := SenderDomain(from)
	// Quotes stand only in odd addresses, with which a forger could write results of their own
	if domain == "" || strings.ContainsAny(results, `"\`) {
		return false
	}
	results, ok := withoutComments(strings.ToLower(results))
	if !ok {
		return false
	}
	server, rest, _ := strings.Cut(results, ";")
	if name := strings.Fields(server); len(name) == 0 || name[0] != cloudflare {
		return false
	}
	dmarc, found := "", 0
	policyOf, aligned := "", false
	for _, result := range strings.Split(rest, ";") {
		fields := strings.Fields(result)
		if len(fields) == 0 {
			continue
		}
		method, verdict, _ := strings.Cut(fields[0], "=")
		properties := map[string]string{}
		for _, field := range fields[1:] {
			name, value, _ := strings.Cut(field, "=")
			properties[name] = value
		}
		switch method {
		case "dmarc":
			dmarc, policyOf = verdict, properties["header.from"]
			found++
		case "dkim":
			aligned = aligned || verdict == "pass" && properties["header.d"] == domain
		case "spf":
			aligned = aligned || verdict == "pass" && SenderDomain(properties["smtp.mailfrom"]) == domain
		}
	}
	switch {
	case found != 1:
		return false
	case dmarc == "pass":
		return policyOf == "" || policyOf == domain || strings.HasSuffix(domain, "."+policyOf)
	}
	return dmarc == "none" && aligned
}

// withoutComments is the header without its (comments), which can be nested; false if they don't match up.
func withoutComments(header string) (string, bool) {
	var out strings.Builder
	depth := 0
	for _, c := range header {
		switch {
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth < 0 {
				return "", false
			}
			out.WriteByte(' ')
		case depth == 0:
			out.WriteRune(c)
		}
	}
	return out.String(), depth == 0
}
