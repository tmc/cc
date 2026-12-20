package antigravityread

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

var fixtureRoster = []string{"coordinator", "interface-reviewer", "tester"}

func TestSwarmMembership(t *testing.T) {
	tests := []struct {
		name   string
		conv   string
		want   SwarmMember
		wantOK bool
	}{
		{
			name:   "coordinator",
			conv:   fixtureCoordinator,
			want:   SwarmMember{SwarmID: fixtureCoordinator, Title: fixtureTitle, Name: "coordinator", Role: "coordinator", Members: fixtureRoster},
			wantOK: true,
		},
		{
			name:   "worker",
			conv:   fixtureWorker,
			want:   SwarmMember{SwarmID: fixtureCoordinator, Title: fixtureTitle, Name: "interface-reviewer", Role: "worker", Members: fixtureRoster},
			wantOK: true,
		},
		{
			name: "not a swarm conversation",
			conv: "00000000-0000-0000-0000-000000000000",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := SwarmMembership(filepath.Join(swarmFixture, tt.conv))
			if ok && got.Names[tt.conv] != tt.want.Name {
				t.Errorf("roster names = %v", got.Names)
			}
			got.Names = nil
			got.forks = nil
			got.coordinatorDir, got.workspaceMode = "", ""
			if ok != tt.wantOK || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("SwarmMembership(%s) = %+v, %v; want %+v, %v", tt.conv, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestReadTranscriptSwarmIdentity(t *testing.T) {
	tests := []struct {
		name      string
		conv      string
		wantAgent string
	}{
		{"coordinator is the team lead", fixtureCoordinator, ""},
		{"worker carries its board name", fixtureWorker, "interface-reviewer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(swarmFixture, tt.conv, ".system_generated", "logs", "transcript_full.jsonl")
			entries, err := ReadFile(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) == 0 {
				t.Fatal("no entries")
			}
			for _, e := range entries {
				if e.TeamName != fixtureCoordinator || e.AgentName != tt.wantAgent {
					t.Fatalf("entry %s: team=%q agent=%q; want team=%q agent=%q",
						e.Type, e.TeamName, e.AgentName, fixtureCoordinator, tt.wantAgent)
				}
				if e.CWD != fixtureWorkspace {
					t.Fatalf("entry %s: cwd=%q, want %q", e.Type, e.CWD, fixtureWorkspace)
				}
			}
		})
	}
}

func writeTestRoster(t testing.TB, brainRoot, coordID, title string, workers map[string]string) {
	t.Helper()
	swarmDir := filepath.Join(brainRoot, coordID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	members := map[string]map[string]string{
		"coordinator": {
			"conversation_id": coordID,
			"role":            "coordinator",
		},
	}
	for name, id := range workers {
		members[name] = map[string]string{
			"conversation_id": id,
			"role":            "worker",
			"workspace_mode":  "inherit",
		}
		if err := os.MkdirAll(filepath.Join(brainRoot, id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(map[string]any{
		"title":   title,
		"members": members,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swarmDir, "members.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func tickDirModTime(t testing.TB, dir string) {
	t.Helper()
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	next := fi.ModTime().Add(time.Second)
	if err := os.Chtimes(dir, next, next); err != nil {
		t.Fatal(err)
	}
}

func TestRosterIndexIncrementalRefresh(t *testing.T) {
	brain := filepath.Join(t.TempDir(), "brain")
	if err := os.MkdirAll(brain, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		if err := os.MkdirAll(filepath.Join(brain, fmt.Sprintf("plain-%03d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestRoster(t, brain, "coord-1", "swarm one", map[string]string{"w1": "worker-1"})
	writeTestRoster(t, brain, "coord-2", "swarm two", map[string]string{"w2": "worker-2"})

	// 1. Coordinator-first lookup uses partial fast path without scanning all dirs.
	m, ok := SwarmMembership(filepath.Join(brain, "coord-1"))
	if !ok || m.SwarmID != "coord-1" || m.Role != "coordinator" {
		t.Fatalf("SwarmMembership(coord-1) = %+v, %v", m, ok)
	}
	cache := getBrainRosterCache(brain)
	if snap := cache.snap.Load(); snap == nil || snap.full {
		t.Fatalf("expected partial snapshot after coordinator-only lookup, got %+v", snap)
	}
	if len(cache.knownDirs) != 0 {
		t.Fatalf("expected 0 knownDirs on partial fast path, got %d", len(cache.knownDirs))
	}

	// 2. Non-member lookup promotes to full index.
	if _, ok := SwarmMembership(filepath.Join(brain, "plain-000")); ok {
		t.Fatal("expected plain-000 not to be a swarm member")
	}
	if snap := cache.snap.Load(); snap == nil || !snap.full {
		t.Fatalf("expected full snapshot after non-member lookup, got %+v", snap)
	}
	entry1Before := cache.coordinators["coord-1"]
	entry2Before := cache.coordinators["coord-2"]
	if entry1Before == nil || entry2Before == nil {
		t.Fatalf("expected cached coordinator entries, got %v %v", entry1Before, entry2Before)
	}

	// 3. New plain dir ticks brain mtime; looking up coord-1 must NOT regress to partial
	// and must reuse unchanged coordinator entries.
	if err := os.MkdirAll(filepath.Join(brain, "plain-new"), 0o755); err != nil {
		t.Fatal(err)
	}
	tickDirModTime(t, brain)

	if m, ok := SwarmMembership(filepath.Join(brain, "coord-1")); !ok || m.SwarmID != "coord-1" {
		t.Fatalf("SwarmMembership(coord-1) after tick = %+v, %v", m, ok)
	}
	if snap := cache.snap.Load(); snap == nil || !snap.full {
		t.Fatalf("expected full snapshot to remain full after mtime tick")
	}
	if cache.coordinators["coord-1"] != entry1Before || cache.coordinators["coord-2"] != entry2Before {
		t.Fatal("expected unchanged coordinators to reuse cached rosterEntry")
	}

	// 4. Adding a new coordinator and updating an existing coordinator are both discovered.
	writeTestRoster(t, brain, "coord-3", "swarm three", map[string]string{"w3": "worker-3"})
	writeTestRoster(t, brain, "coord-1", "swarm one", map[string]string{"w1": "worker-1", "w1b": "worker-1b"})
	tickDirModTime(t, brain)

	if m, ok := SwarmMembership(filepath.Join(brain, "worker-3")); !ok || m.SwarmID != "coord-3" || m.Name != "w3" {
		t.Fatalf("SwarmMembership(worker-3) = %+v, %v", m, ok)
	}
	if m, ok := SwarmMembership(filepath.Join(brain, "worker-1b")); !ok || m.SwarmID != "coord-1" || m.Name != "w1b" {
		t.Fatalf("SwarmMembership(worker-1b) = %+v, %v", m, ok)
	}
	if cache.coordinators["coord-2"] != entry2Before {
		t.Fatal("expected untouched coord-2 to still reuse cached rosterEntry")
	}

	// 5. Removing a coordinator removes its members from the index.
	if err := os.RemoveAll(filepath.Join(brain, "coord-3")); err != nil {
		t.Fatal(err)
	}
	tickDirModTime(t, brain)
	if _, ok := SwarmMembership(filepath.Join(brain, "worker-3")); ok {
		t.Fatal("expected worker-3 to be removed after coord-3 deletion")
	}
}

func TestRosterIndexConcurrentRace(t *testing.T) {
	root := t.TempDir()
	brain := filepath.Join(root, "brain")
	if err := os.MkdirAll(brain, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 80 {
		if err := os.MkdirAll(filepath.Join(brain, fmt.Sprintf("plain-%03d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestRoster(t, brain, "coord-1", "concurrent swarm", map[string]string{"w1": "worker-1"})
	historyPath := filepath.Join(root, "history.jsonl")
	if err := os.WriteFile(historyPath, []byte(`{"conversationId":"coord-1","workspace":"/tmp/ws"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Mutator goroutine ticking brain mtime and appending to history.jsonl.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.MkdirAll(filepath.Join(brain, fmt.Sprintf("churn-%d", i)), 0o755)
			if i%5 == 0 {
				f, err := os.OpenFile(historyPath, os.O_APPEND|os.O_WRONLY, 0o644)
				if err == nil {
					_, _ = fmt.Fprintf(f, `{"conversationId":"churn-%d","workspace":"/tmp/ws"}`+"\n", i)
					_ = f.Close()
				}
			}
			time.Sleep(time.Millisecond)
		}
	}()

	// Concurrent readers hitting SwarmMembership and recordedWorkspace.
	const readers = 8
	var rwg sync.WaitGroup
	rwg.Add(readers)
	for g := range readers {
		go func(id int) {
			defer rwg.Done()
			for i := range 100 {
				m, ok := SwarmMembership(filepath.Join(brain, "worker-1"))
				if !ok || m.SwarmID != "coord-1" {
					t.Errorf("reader %d iter %d: SwarmMembership(worker-1) = %+v, %v", id, i, m, ok)
					return
				}
				if ws := recordedWorkspace(filepath.Join(brain, "worker-1")); ws != "/tmp/ws" {
					t.Errorf("reader %d iter %d: recordedWorkspace(worker-1) = %q, want /tmp/ws", id, i, ws)
					return
				}
				SwarmMembership(filepath.Join(brain, fmt.Sprintf("plain-%03d", (id*17+i)%80)))
			}
		}(g)
	}
	rwg.Wait()
	close(stop)
	wg.Wait()
}

func setupBenchBrain(b *testing.B, totalDirs, swarmCount int) string {
	b.Helper()
	brain := filepath.Join(b.TempDir(), "brain")
	if err := os.MkdirAll(brain, 0o755); err != nil {
		b.Fatal(err)
	}
	for i := range totalDirs {
		if err := os.MkdirAll(filepath.Join(brain, fmt.Sprintf("conv-%04d", i)), 0o755); err != nil {
			b.Fatal(err)
		}
	}
	for i := range swarmCount {
		coord := fmt.Sprintf("swarm-%03d", i)
		workers := map[string]string{
			"w1": fmt.Sprintf("swarm-%03d-w1", i),
			"w2": fmt.Sprintf("swarm-%03d-w2", i),
		}
		writeTestRoster(b, brain, coord, "bench swarm", workers)
	}
	return brain
}

func BenchmarkLoadRosterIndex(b *testing.B) {
	const (
		totalDirs  = 1000
		swarmCount = 25
	)

	b.Run("steady_state_parallel", func(b *testing.B) {
		brain := setupBenchBrain(b, totalDirs, swarmCount)
		// Warm full index.
		loadRosterIndex(brain, "conv-0000")
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			i := 0
			for pb.Next() {
				if i%4 == 0 {
					loadRosterIndex(brain, "swarm-000-w1")
				} else {
					loadRosterIndex(brain, "conv-0000")
				}
				i++
			}
		})
	})

	b.Run("incremental_refresh", func(b *testing.B) {
		brain := setupBenchBrain(b, totalDirs, swarmCount)
		loadRosterIndex(brain, "conv-0000")
		fi, err := os.Stat(brain)
		if err != nil {
			b.Fatal(err)
		}
		mod := fi.ModTime()
		b.ResetTimer()
		for range b.N {
			mod = mod.Add(time.Second)
			if err := os.Chtimes(brain, mod, mod); err != nil {
				b.Fatal(err)
			}
			loadRosterIndex(brain, "conv-0000")
		}
	})

	b.Run("cold_scan", func(b *testing.B) {
		brain := setupBenchBrain(b, totalDirs, swarmCount)
		b.ResetTimer()
		for range b.N {
			rosterCaches.mu.Lock()
			delete(rosterCaches.m, filepath.Clean(brain))
			rosterCaches.mu.Unlock()
			loadRosterIndex(brain, "conv-0000")
		}
	})
}
