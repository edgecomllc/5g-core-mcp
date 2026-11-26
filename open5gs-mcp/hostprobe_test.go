package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type authenticatedTransport struct{}

func (authenticatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer ci-test")
	return http.DefaultTransport.RoundTrip(req)
}

func TestContainerMCPCallsHostProbe(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "probe.sock")
	listener, err := net.Listen("unix", socket)
	if errors.Is(err, syscall.EPERM) {
		t.Skip("execution environment prohibits Unix sockets")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROBE_SOCKET", socket)

	hostMux := http.NewServeMux()
	hostMux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]Component{{Name: "eupf", State: "up"}})
	})
	hostMux.HandleFunc("POST /v1/ping", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.ContentLength != 0 {
			t.Error("client supplied arguments to the host probe")
		}
		json.NewEncoder(w).Encode(ProbeResult{
			Container: "eupf", Namespace: "net:[12345]", Interface: "core",
			Source: "10.2.0.3", Peer: "10.2.0.4", Reachable: true,
		})
	})
	hostServer := &http.Server{Handler: hostMux}
	t.Cleanup(func() { hostServer.Close() })
	go hostServer.Serve(listener)

	server := mcp.NewServer(&mcp.Implementation{Name: "go-mcp-test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "open5gs_status"}, Status)
	registerProbeTool(server, socket)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	public := httptest.NewServer(requireToken("ci-test", handler))
	t.Cleanup(public.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "go-test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: public.URL, HTTPClient: &http.Client{Transport: authenticatedTransport{}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	for _, tool := range []struct {
		name, field string
		value       any
	}{
		{"open5gs_status", "all_up", true},
		{"open5gs_upf_ping", "source_ip", "10.2.0.3"},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool.name, Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("%s: result=%+v error=%v", tool.name, result, err)
		}
		data, ok := result.StructuredContent.(map[string]any)
		if !ok || data[tool.field] != tool.value {
			t.Fatalf("%s: unexpected result %+v", tool.name, result)
		}
	}
}

func TestLabDockerComponents(t *testing.T) {
	components := dockerComponents([]byte("eupf\trunning\tUp 2 minutes (healthy)\nsmf\texited\tExited (1)\n"),
		[]string{"eupf", "smf", "mongodb"})
	if len(components) != 3 || components[0].State != "up" ||
		components[1].State != "down" || components[2].Detail != "not found" {
		t.Fatalf("unexpected Docker status: %+v", components)
	}
}
