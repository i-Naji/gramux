package oauth

import (
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// Whoever finds the address can register clients and ask for consent. Each
// request costs the service a row and, at worst, the owner a message.
const (
	perAddress   = 10   // requests a minute from one address
	perMinute    = 60   // and from all of them
	maxAddresses = 1000 // that are remembered
)

// limiter counts the requests of the last minute.
type limiter struct {
	mu   sync.Mutex
	from map[netip.Prefix][]time.Time
	all  []time.Time
}

// allow reports whether a request may be looked at, and counts it if so.
func (l *limiter) allow(r *http.Request, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := func(at []time.Time) []time.Time {
		for len(at) > 0 && now.Sub(at[0]) >= time.Minute {
			at = at[1:]
		}
		return at
	}
	l.all = recent(l.all)
	who := address(r)
	mine := recent(l.from[who])
	if len(mine) >= perAddress || len(l.all) >= perMinute {
		return false
	}
	if l.from == nil {
		l.from = map[netip.Prefix][]time.Time{}
	}
	if _, known := l.from[who]; !known && len(l.from) >= maxAddresses {
		for a, at := range l.from {
			if len(recent(at)) == 0 {
				delete(l.from, a)
			}
		}
		if len(l.from) >= maxAddresses {
			return false
		}
	}
	l.from[who], l.all = append(mine, now), append(l.all, now)
	return true
}

// address is who a connection is from: one IPv4 address, or the network of an
// IPv6 customer, who has all the addresses in it. What a header says about it
// can be written by anyone. Behind a tunnel or proxy all are from one address.
func address(r *http.Request) netip.Prefix {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Prefix{}
	}
	a := ap.Addr().Unmap().WithZone("")
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return netip.Prefix{}
	}
	return p
}
