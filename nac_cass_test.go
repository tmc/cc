package cc_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/web"
	_ "modernc.org/sqlite"
)

func TestNACIndexedWebAndFollow(t *testing.T) {
	db, store, fixtures := nacStore(t)
	ctx := context.Background()
	svc, err := service.New(service.Config{DBPath: filepath.Join(t.TempDir(), "index.db"), Collectors: []cass.Collector{&collector.NAC{Store: store}}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if n, err := svc.Index(ctx, true); err != nil || n != len(fixtures) {
		t.Fatalf("index=%d,%v", n, err)
	}
	f := fixtures[0]
	path := store + "#nac:" + f.ID
	if source, err := svc.SourcePath(ctx, f.ID); err != nil || source != path {
		t.Fatalf("source=%q,%v", source, err)
	}
	server := httptest.NewServer(web.New(web.Config{Service: svc}).Handler())
	defer server.Close()
	response, err := http.Get(server.URL + "/api/session/" + f.ID + "?order=desc&limit=3")
	if err != nil {
		t.Fatal(err)
	}
	var recent []cc.Entry
	err = json.NewDecoder(response.Body).Decode(&recent)
	response.Body.Close()
	if err != nil || len(recent) != 3 {
		t.Fatalf("recent=%+v,%v, status=%d", recent, err, response.StatusCode)
	}
	requestCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, "GET", server.URL+"/api/session/"+f.ID+"?follow=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/event-stream")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	updated := false
	for scanner.Scan() {
		line := scanner.Text()
		if line == "event: caught_up" && !updated {
			_, err := db.Exec("UPDATE sessions SET messages_json=?,updated_at=? WHERE session_id=?", `[{"role":"user","content":"replacement needle"}]`, time.Now().UTC().Format("2006-01-02 15:04:05.999999999"), f.ID)
			if err != nil {
				t.Fatal(err)
			}
			updated = true
		}
		if line == "event: replace" {
			if !scanner.Scan() || !strings.Contains(scanner.Text(), "replacement needle") {
				t.Fatal("replacement payload missing")
			}
			cancel()
			break
		}
	}
	if requestCtx.Err() != context.Canceled {
		t.Fatalf("no replacement: %v", scanner.Err())
	}
	if n, err := svc.IndexPaths(ctx, []string{store + "-wal"}); err != nil || n < 1 {
		t.Fatalf("WAL index=%d,%v", n, err)
	}
	result, err := svc.Search(ctx, cass.SearchRequest{Query: "replacement needle", Filters: cass.Filters{Agent: "nac"}})
	if err != nil || len(result.Hits) != 1 || result.Hits[0].SessionID != f.ID {
		t.Fatalf("search=%+v,%v", result, err)
	}
	// A worker episode changes without touching the old session timestamp.
	if _, err := db.Exec("INSERT INTO episodes VALUES (1,'worker',?,'inspect','fresh worker retention',?)", fixtures[1].ID, time.Now().UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.IndexPaths(ctx, []string{store + "-wal"}); err != nil || n != len(fixtures) {
		t.Fatalf("episode-only WAL index=%d,%v", n, err)
	}
	result, err = svc.Search(ctx, cass.SearchRequest{Query: "fresh worker retention", Filters: cass.Filters{Agent: "nac"}})
	if err != nil || len(result.Hits) != 1 || result.Hits[0].SessionID != fixtures[1].ID {
		t.Fatalf("worker search=%+v,%v", result, err)
	}
	index, err := cc.AllIndexEntries(time.Minute, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range index {
		if e.SessionID == fixtures[1].ID {
			found = true
		}
	}
	if !found {
		t.Fatal("episode-only activity missing from discovery")
	}
}
