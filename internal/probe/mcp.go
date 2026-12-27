package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpCheck shows that the MCP library runs on this computer: it serves one
// dummy tool over streamable HTTP on a loopback port and lists it as a client.
func mcpCheck(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute) // the Pi Zero is slow
	defer cancel()

	server := mcp.NewServer(&mcp.Implementation{Name: "probe", Version: "0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "ping", Description: "Does nothing."},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	web := &http.Server{Handler: mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)}
	go web.Serve(listener)
	defer web.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "probe-client", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             "http://" + listener.Addr().String(),
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer session.Close()

	list, err := session.ListTools(ctx, nil)
	if err != nil {
		return fmt.Errorf("list tools: %w", err)
	}
	if len(list.Tools) != 1 || list.Tools[0].Name != "ping" {
		return errors.New("the tool list is not the one tool served")
	}
	fmt.Fprintf(out, "MCP over HTTP at %s: listed 1 tool, %q\n", listener.Addr(), list.Tools[0].Name)
	return nil
}
