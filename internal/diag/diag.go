// Package diag reports on an instance: what is configured, whether the
// service answers, and whether an agent's credential reaches MCP. Every
// check is bounded and reads nothing from Telegram: no messages, no login
// attempts, no writes.
package diag

import (
	"net"
)

// BaseURL is the address local clients use for a listen address: a
// wildcard host is reached on loopback.
func BaseURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	return "http://" + net.JoinHostPort(host, port)
}
