package mcpprobe

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAuth(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer s.Close()
	got, err := Probe(Server{URL: s.URL}, 2*time.Second, t.TempDir())
	if err == nil || got.Auth != "required" {
		t.Fatalf("%+v %v", got, err)
	}
}
