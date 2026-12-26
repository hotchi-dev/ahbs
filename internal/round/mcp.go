package round

import "slices"

// Server is an MCP server that every session has.
type Server struct {
	Name, What string
	Command    string // started in the sandbox
	Args       []string
	URL        string // or reached over the web
}

// MCP is the same for every harness, and there are no others: a lead's tools
// must not depend on whose they are. T3 Code's own are switched off too.
var MCP = []Server{
	{Name: "browser", What: "opens pages in Chromium, clicks, types, takes screenshots and reads the console", Command: "/usr/local/bin/playwright-mcp", Args: []string{"--config", "/opt/ahbs/browser.json"}},
	{Name: "code", What: "finds definitions, uses, types and errors with the language servers of Go, Rust, Python and TypeScript", Command: "/opt/ahbs/code", Args: []string{"-root", "/work/project"}},
	{Name: "docs", What: "finds current documentation of public libraries (Context7)", URL: "https://mcp.context7.com/mcp"},
}

// CallPath is where the clock reports calls to these servers, on the port for models.
const CallPath = "/ahbs/call"

// Listed says whether a server is one that every session has.
func Listed(name string) bool {
	return slices.ContainsFunc(MCP, func(s Server) bool { return s.Name == name })
}
