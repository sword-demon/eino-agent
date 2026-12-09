package dto

// MCPServerStatus is one server's entry in GET /api/mcp/servers.
type MCPServerStatus struct {
	Name      string   `json:"name"`
	Transport string   `json:"transport"`
	Connected bool     `json:"connected"`
	Tools     []string `json:"tools"`
}

// MCPServersResult is the payload of GET /api/mcp/servers.
type MCPServersResult struct {
	Servers []MCPServerStatus `json:"servers"`
}
