package conformance_test

import (
	"context"
	"testing"

	"github.com/fletchhq/aikit"
	"github.com/fletchhq/aikit/mcp"
	"github.com/fletchhq/aikit/mcp/mcptest"
)

// aikit and aikit/mcp share the tool method set without importing each other.
var (
	_ aikit.Tool             = (*mcp.RemoteTool)(nil)
	_ aikit.ToolOutputSchema = (*mcp.RemoteTool)(nil)
	_ aikit.ToolAnnotated    = (*mcp.RemoteTool)(nil)
	_ mcp.ToolHandler        = (aikit.Tool)(nil)
	_ mcp.ToolHandler        = (*aikit.TypedTool[addIn, addOut])(nil)
	_ mcp.ToolOutputSchema   = (*aikit.TypedTool[addIn, addOut])(nil)
	_ mcp.ToolAnnotated      = (*aikit.TypedTool[addIn, addOut])(nil)
)

// TestStructuralInterop: an aikit.NewTool goes straight into mcp.WithTools, and
// the client's RemoteTools go straight into aikit.WithTools.
func TestStructuralInterop(t *testing.T) {
	srv := fletchServer()
	mcptest.Call(srv, "add", addIn{A: 2, B: 40}).AssertOK(t).AssertJSON(t, `{"sum":42}`)
	mcptest.Call(srv, "fail", nil).AssertToolError(t).AssertContains(t, "nope")

	c := mcptest.NewClient(t, srv)
	remote, err := c.Tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tools := make([]aikit.Tool, len(remote))
	for i, r := range remote {
		tools[i] = r
	}
	_ = aikit.WithTools(tools...)
	set, err := aikit.Tools(tools...)
	if err != nil {
		t.Fatal(err)
	}
	add, ok := set.Lookup("add")
	if !ok {
		t.Fatal("add missing from the ai toolset")
	}
	if out, err := add.Call(context.Background(), []byte(`{"a":1,"b":2}`)); err != nil || string(out) != `{"sum":3}` {
		t.Fatalf("add through aikit.Tool: %s %v", out, err)
	}
	if a, ok := add.(aikit.ToolAnnotated); !ok || !a.ReadOnly() {
		t.Fatal("ReadOnly annotation lost across the wire")
	}
}
