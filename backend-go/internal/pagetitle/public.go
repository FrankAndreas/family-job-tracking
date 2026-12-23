package pagetitle

import (
	"net/netip"
	"slices"
)

func prefixes(texts ...string) []netip.Prefix {
	found := make([]netip.Prefix, len(texts))
	for i, text := range texts {
		found[i] = netip.MustParsePrefix(text)
	}
	return found
}

// Python 3.14's ipaddress: the blocks that are not globally reachable (IANA's special registries), the exceptions in
// them, the shared space of providers (100.64.0.0/10, neither private nor global there), and multicast.
var (
	notPublic = prefixes(
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
		"192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"224.0.0.0/4",

		"::1/128", "::/128", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
		"fc00::/7", "fe80::/10", "ff00::/8",
	)
	publicInThem = prefixes(
		"192.0.0.9/32", "192.0.0.10/32",
		"2001:1::1/128", "2001:1::2/128", "2001:3::/32", "2001:4:112::/48", "2001:20::/28", "2001:30::/28",
	)
)

// IsPublic tells whether the address is on the public internet: Python's is_global and not is_multicast, of an IPv4
// address written as IPv6 (::ffff:1.2.3.4) what holds for the IPv4 one. A zone ("%eth0") counts for nothing.
func IsPublic(address netip.Addr) bool {
	address = address.WithZone("").Unmap()
	contains := func(p netip.Prefix) bool { return p.Contains(address) }
	return address.IsValid() && (!slices.ContainsFunc(notPublic, contains) || slices.ContainsFunc(publicInThem, contains))
}
