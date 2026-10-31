package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
)

// wireLog is the client's side of a session as mcp.LoggingTransport writes
// it: "write: <message>" for each message the client sent and "read: <message>"
// for each it received.
type wireLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *wireLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// messages returns the messages logged with the prefix ("write: " or "read: ").
func (w *wireLog) messages(t *testing.T, prefix string) []wireMessage {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []wireMessage
	for line := range strings.Lines(w.buf.String()) {
		raw, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		var m wireMessage
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
		out = append(out, m)
	}
	return out
}

// A 2026-07-28 client discovers the server and calls it without initialize
// or notifications/initialized; the process serving it has every vault's
// index building by the time that client is connected.
func TestAStatelessClientFindsEveryIndexStartedWithoutInitialized(t *testing.T) {
	reg, _ := labsOnly(t)
	var mu sync.Mutex
	started := map[*vault.Loader]bool{}
	was := startIndex
	startIndex = func(l *vault.Loader) {
		mu.Lock()
		started[l] = true
		mu.Unlock()
		was(l)
	}
	t.Cleanup(func() { startIndex = was })

	ctx, cancel := context.WithCancel(context.Background())
	toClient, serverOut := io.Pipe()
	serverIn, fromClient := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, reg, serverIn, serverOut, nil, serverLog(t)) }()
	t.Cleanup(func() {
		fromClient.Close()
		cancel()
		<-done
	})
	wire := &wireLog{}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx,
		&mcp.LoggingTransport{Transport: &mcp.IOTransport{Reader: toClient, Writer: fromClient}, Writer: wire},
		&mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })

	mu.Lock()
	for _, v := range reg.Vaults {
		if !started[v.Loader] {
			t.Errorf("vault %s: its index was not started by the time the client connected", v.Name)
		}
	}
	mu.Unlock()
	if r, isErr := call(t, session, "find", map[string]any{"query": "nginx proxy host"}); isErr || !r.Has("hits") {
		t.Fatalf("find: %s", jsonx.Compact(r))
	}
	var methods []string
	for _, m := range wire.messages(t, "write: ") {
		methods = append(methods, m.Method)
		if m.Method == "initialize" || m.Method == "notifications/initialized" {
			t.Errorf("the client sent %s; a 2026-07-28 client is stateless", m.Method)
		}
	}
	if len(methods) == 0 || methods[0] != "server/discover" {
		t.Errorf("the client's messages %q: want server/discover first", methods)
	}
}

// Every result the SDK gives cache-control fields says only the requesting
// user's client may cache it.
func TestEveryCacheableResultIsPrivate(t *testing.T) {
	reg, _ := labsOnly(t)
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	if _, err := New(reg, serverLog(t)).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	wire := &wireLog{}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(ctx, &mcp.LoggingTransport{Transport: ct, Writer: wire}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	if _, err := session.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := session.ListResources(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := session.ListResourceTemplates(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: "vault://labs/quick-index"}); err != nil {
		t.Fatal(err)
	}

	method := map[string]string{}
	for _, m := range wire.messages(t, "write: ") {
		if m.Method != "" && m.ID != nil {
			method[string(m.ID)] = m.Method
		}
	}
	scoped := map[string]bool{}
	for _, m := range wire.messages(t, "read: ") {
		var res struct {
			CacheScope *string `json:"cacheScope"`
		}
		if m.Result == nil || json.Unmarshal(m.Result, &res) != nil || res.CacheScope == nil {
			continue
		}
		name := method[string(m.ID)]
		scoped[name] = true
		if *res.CacheScope != "private" {
			t.Errorf("%s: cacheScope %q, want \"private\"", name, *res.CacheScope)
		}
	}
	for _, want := range []string{"server/discover", "tools/list", "resources/list", "resources/templates/list", "resources/read"} {
		if !scoped[want] {
			t.Errorf("%s: its result carries no cacheScope", want)
		}
	}
}
