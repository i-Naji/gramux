package mcpapi

import (
	"container/list"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxServers = 64

type cachedServer struct {
	key   string
	build func() *mcp.Server
}
type serverCache struct {
	mu      sync.Mutex
	order   list.List
	entries map[string]*list.Element
}

// Share construction of each cold variant without blocking unrelated hits.
func (c *serverCache) get(key string, build func() *mcp.Server) *mcp.Server {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*list.Element{}
	}
	e := c.entries[key]
	if e == nil {
		e = c.order.PushFront(cachedServer{key, sync.OnceValue(build)})
		c.entries[key] = e
		if c.order.Len() > maxServers {
			old := c.order.Back()
			delete(c.entries, old.Value.(cachedServer).key)
			c.order.Remove(old)
		}
	} else {
		c.order.MoveToFront(e)
	}
	get := e.Value.(cachedServer).build
	c.mu.Unlock()
	return get()
}
