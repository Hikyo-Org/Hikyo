package domain

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// MaxAllowedNetworks bounds one service account's list.
const MaxAllowedNetworks = 20

// anyNetwork is what an empty current list counts as when two are compared.
var anyNetwork = []netip.Prefix{
	netip.PrefixFrom(netip.IPv4Unspecified(), 0),
	netip.PrefixFrom(netip.IPv6Unspecified(), 0),
}

// ParseAllowedNetworks reads a service account's list of allowed networks in
// CIDR form. A refusal wraps ErrInvalid and names the entry and the reason in
// its second return, which is safe to show the caller.
func ParseAllowedNetworks(entries []string) ([]netip.Prefix, error) {
	if len(entries) > MaxAllowedNetworks {
		return nil, &NetworkEntryError{Reason: fmt.Sprintf("at most %d networks are allowed, got %d", MaxAllowedNetworks, len(entries))}
	}
	out := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		p, err := netip.ParsePrefix(entry)
		var reason string
		switch {
		case err != nil:
			reason = "not a network in CIDR form"
		case p.Addr().Is4In6():
			reason = "an IPv4 network written as IPv6; write it in IPv4 form"
		case p != p.Masked():
			reason = "has host bits set; did you mean " + p.Masked().String()
		case slices.Contains(out, p):
			reason = "listed twice"
		}
		if reason != "" {
			return nil, &NetworkEntryError{Entry: entry, Reason: reason}
		}
		out = append(out, p)
	}
	return out, nil
}

// NetworkEntryError refuses one entry of an allowed-networks list.
type NetworkEntryError struct{ Entry, Reason string }

func (e *NetworkEntryError) Error() string { return e.SafeDetail() }

// SafeDetail is shown to the caller: it echoes only what they sent.
func (e *NetworkEntryError) SafeDetail() string {
	if e.Entry == "" {
		return e.Reason
	}
	entry := e.Entry
	if len(entry) > 64 {
		entry = strings.ToValidUTF8(entry[:64], "") + "..."
	}
	return fmt.Sprintf("network %q: %s", entry, e.Reason)
}

func (e *NetworkEntryError) Unwrap() error { return ErrInvalid }

// NetworksAllow reports whether a list admits one caller address. An empty
// list admits every caller; a non-empty one refuses the zero Addr, which is
// what "no usable address" is.
func NetworksAllow(networks []netip.Prefix, addr netip.Addr) bool {
	if len(networks) == 0 {
		return true
	}
	addr = addr.Unmap().WithZone("")
	return slices.ContainsFunc(networks, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// NetworksNarrow is the one rule deciding a list change's direction: it
// narrows only if every new entry lies inside one current entry, and
// everything else widens. An empty current list is 0.0.0.0/0 and ::/0.
// Emptying a list always widens, whatever it covers: only an empty list admits
// a caller whose address is unknown.
func NetworksNarrow(current, next []netip.Prefix) bool {
	if len(next) == 0 {
		return len(current) == 0
	}
	if len(current) == 0 {
		current = anyNetwork
	}
	for _, n := range next {
		if !slices.ContainsFunc(current, func(c netip.Prefix) bool {
			return c.Bits() <= n.Bits() && c.Contains(n.Addr())
		}) {
			return false
		}
	}
	return true
}

// NetworkStrings renders a list in the canonical form it is stored and shown in.
func NetworkStrings(networks []netip.Prefix) []string {
	out := make([]string, len(networks))
	for i, p := range networks {
		out[i] = p.String()
	}
	return out
}
