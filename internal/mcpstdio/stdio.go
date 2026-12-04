package mcpstdio

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// A Server answers MCP requests using the supplied tool definitions and handler.
type Server struct {
	Name, Version, Instructions string
	Tools                       []map[string]any

	// Call receives a tool name, its arguments, and its optional _meta object.
	// It returns text and optional structured content. A tool failure is returned
	// to the client as an error result.
	Call func(ctx context.Context, name string, arguments, meta json.RawMessage) (text string, data any, err error)

	// Trace, if non-nil, receives a copy of each input line.
	Trace io.Writer
}

// ErrInvalidParams tells Serve that the call itself is malformed.
var ErrInvalidParams = errors.New("invalid params")

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var protocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// Serve reads requests from in until EOF and writes one response per line to out.
// It runs calls concurrently and cancels outstanding calls when input ends.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	var wmu sync.Mutex
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	write := func(r rpcResponse) {
		wmu.Lock()
		defer wmu.Unlock()
		r.JSONRPC = "2.0"
		enc.Encode(r)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		if s.Trace != nil {
			fmt.Fprintf(s.Trace, "%s\n", sc.Bytes())
		}
		var req rpcRequest
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			write(rpcResponse{ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			continue
		}
		if req.ID == nil {
			continue // notification
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, rerr := s.handle(ctx, &req)
			write(rpcResponse{ID: req.ID, Result: res, Error: rerr})
		}()
	}
	return sc.Err()
}

func (s *Server) handle(ctx context.Context, req *rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		v := protocolVersions[0]
		for _, supported := range protocolVersions {
			if supported == p.ProtocolVersion {
				v = supported
			}
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
			"instructions":    s.Instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": s.Tools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      json.RawMessage `json:"_meta"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{-32602, "invalid params"}
		}
		if s.Call == nil {
			return nil, &rpcError{-32601, "method not found: tools/call"}
		}
		text, data, err := s.Call(ctx, p.Name, p.Arguments, p.Meta)
		if errors.Is(err, ErrInvalidParams) {
			return nil, &rpcError{-32602, "invalid params"}
		}
		if err != nil {
			return map[string]any{"content": []any{map[string]any{"type": "text", "text": err.Error()}}, "isError": true}, nil
		}
		res := map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
		if data != nil {
			res["structuredContent"] = data
		}
		return res, nil
	}
	return nil, &rpcError{-32601, "method not found: " + req.Method}
}
