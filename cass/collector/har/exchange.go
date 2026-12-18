package har

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tmc/cc/cass"
)

// An Exchange is one captured Messages API call: its parsed metadata and
// its request and response bodies. It carries no HTTP headers.
type Exchange struct {
	Request      cass.APIRequest
	Time         time.Time // capture time, to the precision the source records
	RequestBody  []byte
	ResponseBody []byte // decoded: an SSE stream or a JSON message
}

// ReadExchanges calls fn for each Anthropic Messages API call in a capture,
// in file order. It reads proxy-traffic NDJSON (.jsonl), Proxyman
// .proxymansessionv2 and .proxymanlogv2 archives, and single-entry Proxyman
// HAR exports (any other name). It stops at the first error fn returns.
func ReadExchanges(path string, fn func(*Exchange) error) error {
	name := strings.ToLower(path)
	switch {
	case strings.HasSuffix(name, ".jsonl"):
		return readArtifactExchanges(path, fn)
	case strings.HasSuffix(name, ".proxymansessionv2"), strings.HasSuffix(name, ".proxymanlogv2"):
		entries, err := parseSessionV2Entries(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		for i := range entries {
			e := &entries[i]
			req := convertSessionV2Entry(e, path)
			if req == nil {
				continue
			}
			x := &Exchange{Request: *req, Time: e.Timestamp, RequestBody: []byte(e.RequestBody), ResponseBody: []byte(e.ResponseBody)}
			if err := fn(x); err != nil {
				return err
			}
		}
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	req, err := parseEntry(&f, path)
	if err != nil || !strings.Contains(f.Request.URL, "/v1/messages") || strings.Contains(f.Request.URL, "count_tokens") {
		return nil
	}
	x := &Exchange{Request: *req, Time: time.Unix(req.Timestamp, 0)}
	if f.Request.PostData != nil {
		x.RequestBody = []byte(f.Request.PostData.Text)
	}
	x.ResponseBody = []byte(f.Response.Content.Text)
	if f.Response.Content.Encoding == "base64" {
		if x.ResponseBody, err = base64.StdEncoding.DecodeString(f.Response.Content.Text); err != nil {
			return fmt.Errorf("decode response %s: %w", filepath.Base(path), err)
		}
	}
	return fn(x)
}

func readArtifactExchanges(path string, fn func(*Exchange) error) error {
	it2SessionID, clientPID := extractArtifactPathInfo(path)
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256*1024), 256*1024*1024)
	for sc.Scan() {
		var e proxyEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		req := convertProxyEntry(&e, path, it2SessionID, clientPID)
		if req == nil {
			continue
		}
		x := &Exchange{Request: *req, Time: e.Timestamp, RequestBody: []byte(e.RequestBody), ResponseBody: []byte(e.ResponseBody)}
		if err := fn(x); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}
