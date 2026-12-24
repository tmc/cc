// Package mcpprobe measures MCP initialization and discovery without calling tools.
package mcpprobe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Server struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type headers struct {
	values   map[string]string
	required atomic.Bool
}

func (h *headers) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	for k, v := range h.values {
		r.Header.Set(k, v)
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if resp != nil && resp.StatusCode == http.StatusUnauthorized {
		h.required.Store(true)
	}
	return resp, err
}

type Result struct {
	Auth      string                     `json:"authentication"`
	Protocol  string                     `json:"protocol,omitempty"`
	Startup   time.Duration              `json:"startup_ns"`
	Handshake time.Duration              `json:"handshake_ns"`
	Discovery time.Duration              `json:"discovery_ns"`
	Tools     []string                   `json:"tools"`
	Resources int                        `json:"resources"`
	Prompts   int                        `json:"prompts"`
	Schemas   map[string]json.RawMessage `json:"-"`
}
type timed struct {
	mcp.Transport
	elapsed time.Duration
}

func (t *timed) Connect(ctx context.Context) (mcp.Connection, error) {
	start := time.Now()
	conn, err := t.Transport.Connect(ctx)
	t.elapsed = time.Since(start)
	return conn, err
}

func Probe(s Server, timeout time.Duration, dir string) (Result, error) {
	r := Result{Auth: "unknown"}
	h := &headers{values: s.Headers}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var transport mcp.Transport
	if s.Command != "" {
		cmd := exec.CommandContext(ctx, s.Command, s.Args...)
		cmd.Dir = dir
		cmd.Env = os.Environ()
		for k, v := range s.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		transport = &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second}
	} else {
		transport = &mcp.StreamableClientTransport{
			Endpoint: s.URL,
			HTTPClient: &http.Client{
				Transport:     h,
				Timeout:       timeout,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
			MaxRetries:           -1,
			DisableStandaloneSSE: true,
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "ccmcp", Version: "1"}, nil)
	tr := &timed{Transport: transport}
	start := time.Now()
	session, err := client.Connect(ctx, tr, nil)
	r.Startup = tr.elapsed
	r.Handshake = time.Since(start) - r.Startup
	if err != nil {
		if h.required.Load() {
			r.Auth = "required"
			return r, errors.New("HTTP authentication required")
		}
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		return r, errors.New("MCP initialization failed")
	}
	defer session.Close()
	start = time.Now()
	init := session.InitializeResult()
	r.Protocol = init.ProtocolVersion
	if s.URL != "" {
		r.Auth = "request accepted"
	} else {
		r.Auth = "not applicable"
	}
	r.Schemas = map[string]json.RawMessage{}
	if init.Capabilities.Tools != nil {
		for t, err := range session.Tools(ctx, nil) {
			if err != nil {
				return r, errors.New("MCP tools/list failed")
			}
			b, err := json.Marshal(t.InputSchema)
			if err != nil {
				return r, err
			}
			r.Schemas[t.Name] = b
			r.Tools = append(r.Tools, t.Name)
		}
	}
	if init.Capabilities.Resources != nil {
		for _, err := range session.Resources(ctx, nil) {
			if err != nil {
				return r, errors.New("MCP resources/list failed")
			}
			r.Resources++
		}
	}
	if init.Capabilities.Prompts != nil {
		for _, err := range session.Prompts(ctx, nil) {
			if err != nil {
				return r, errors.New("MCP prompts/list failed")
			}
			r.Prompts++
		}
	}
	r.Discovery = time.Since(start)
	return r, nil
}
