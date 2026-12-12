package mcpapi

// What tests from outside the package need to see of it.

// NewIdle is New with sessions that end after idle without a call.
var NewIdle = newHandler

// Sessions is how many sessions of a credential are counted.
func (h *Handler) Sessions(credential string) int {
	h.sessions.mu.Lock()
	defer h.sessions.mu.Unlock()
	return h.sessions.count[credential]
}

// Servers is how many servers were built and are kept.
func (h *Handler) Servers() int {
	h.servers.mu.Lock()
	defer h.servers.mu.Unlock()
	return h.servers.order.Len()
}
