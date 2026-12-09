package mcp

// Manager records the state of every configured MCP server for the
// /api/mcp/servers endpoint and owns closing the connected sessions. The
// caller (main wiring) connects and bridges — the manager only observes and
// closes, so there is exactly one session per server.
type Manager struct {
	servers []ServerState
	clients []*Client
}

// ServerState is one server's observable status.
type ServerState struct {
	Name      string
	Transport string
	Connected bool
	Tools     []string // bridged tool names (prefixed)
}

// NewManager assembles the status from connect results: each entry pairs a
// ServerConfig with the client that was successfully connected (nil when the
// connect or bridge failed) and the bridged tool names.
func NewManager(configs []ServerConfig, clients map[string]*Client, bridged map[string][]string) *Manager {
	manager := &Manager{}
	for _, cfg := range configs {
		state := ServerState{Name: cfg.Name, Transport: cfg.Transport, Tools: []string{}}
		if client := clients[cfg.Name]; client != nil {
			state.Connected = true
			manager.clients = append(manager.clients, client)
			if tools := bridged[cfg.Name]; len(tools) > 0 {
				state.Tools = tools
			}
		}
		manager.servers = append(manager.servers, state)
	}
	return manager
}

// Status returns a copy of the per-server states.
func (m *Manager) Status() []ServerState {
	out := make([]ServerState, len(m.servers))
	copy(out, m.servers)
	return out
}

// Close shuts down every connected session (and stdio child processes).
// Errors are joined; close is best-effort during shutdown.
func (m *Manager) Close() error {
	var firstErr error
	for _, client := range m.clients {
		if err := client.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
