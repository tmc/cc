package collector

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
	"github.com/tmc/cc/internal/geminiread"
	"github.com/tmc/cc/internal/indexredact"
)

// FrictionForSource reads an indexed session's source with the same rules as its
// collector. An empty slice means the source was measured and had no events.
// A nil slice with no error means its collector does not expose normalized entries.
func FrictionForSource(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error) {
	var events []ccfriction.Event
	var gotID string
	switch agent {
	case "claude-code", "gemini-cli":
		tr, err := readTranscript(ctx, cass.ScanConfig{}, agent, path)
		if err != nil {
			return nil, err
		}
		if tr.childErr != nil {
			return nil, tr.childErr
		}
		gotID, events = sessionID(path), tr.friction
	case "codex", "codex-cli", "codex-app", "pi", "antigravity":
		entries, err := cc.ReadFile(ctx, path)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			return nil, fmt.Errorf("empty session: %s", path)
		}
		nativeID := cc.Summarize(path, entries).SessionID
		gotID = nativeSessionID(path, nativeID)
		if strings.HasPrefix(agent, "codex") {
			harness := codexAgent(entries)
			if agent != "codex" && harness != agent {
				return nil, fmt.Errorf("source %s identifies harness %s, want %s", path, harness, agent)
			}
			events = codexFriction(harness, entries)
		} else {
			if agent == "antigravity" {
				gotID = antigravityID(path, nativeID)
			}
			events = frictionEvents(agent, entries)
		}
	case "opencode":
		sess, err := (&OpenCode{}).parseSession(ctx, path)
		if err != nil {
			return nil, err
		}
		gotID, events = sess.ID, sess.Friction
	default:
		return nil, nil
	}
	if gotID != id {
		return nil, fmt.Errorf("source %s identifies session %s, want %s", path, gotID, id)
	}
	return events, nil
}

func nativeSessionID(path, id string) string {
	if id != "" {
		return id
	}
	return sessionID(path)
}

func frictionEvents(agent string, entries []cc.Entry) []ccfriction.Event {
	events := ccfriction.FromEntries(agent, entries)
	if events == nil {
		return []ccfriction.Event{}
	}
	return events
}

// A spawned Codex rollout is indexed as a separate session. Its metadata
// precedes the copied history removed by ownEntries.
func codexFriction(agent string, entries []cc.Entry) []ccfriction.Event {
	events := frictionEvents(agent, ownEntries(entries))
	for _, e := range entries {
		if e.Subtype == "session_meta" {
			if e.ParentThreadID != "" {
				markSidechain(events, e.SessionID)
			}
			break
		}
	}
	return events
}

func markSidechain(events []ccfriction.Event, agentID string) {
	for i := range events {
		events[i].IsSidechain = true
		if events[i].AgentID == "" {
			events[i].AgentID = agentID
		}
	}
}

// transcript keeps the parent available for queue pairing while providing
// the merged entries used by search. Each sidechain is scored in isolation
// before merging so IDs and retry windows stay local to its transcript.
type transcript struct {
	parent    []cc.Entry
	nativeID  string // recorded by the parent transcript
	entries   []cc.Entry
	parts     []transcriptPart
	workspace string
	childErr  error
	friction  []ccfriction.Event
}

// A transcriptPart identifies one source file in the merged entry slice.
type transcriptPart struct {
	path       string // empty for the parent
	start, end int
}

// indexedEntries keeps tool-call IDs local to the file that recorded them.
// Independent children may reuse their parent's session ID and tool-use IDs.
func (tr *transcript) indexedEntries() ([]cc.Entry, error) {
	if len(tr.parts) <= 1 {
		return indexredact.Entries(tr.entries)
	}
	out := make([]cc.Entry, 0, len(tr.entries))
	for _, part := range tr.parts {
		entries, err := indexredact.Entries(tr.entries[part.start:part.end])
		if err != nil {
			return nil, err
		}
		out = append(out, entries...)
	}
	return out, nil
}

func readTranscript(ctx context.Context, config cass.ScanConfig, agent, path string) (transcript, error) {
	var tr transcript
	var err error
	if agent == "gemini-cli" && strings.HasSuffix(path, ".json") {
		tr.parent, tr.nativeID, err = geminiread.ReadSession(ctx, path)
		if len(tr.parent) > 0 {
			tr.workspace = tr.parent[0].CWD
			if tr.parent[0].Type == "session_meta" {
				tr.parent = tr.parent[1:]
			}
			sort.SliceStable(tr.parent, func(i, j int) bool {
				return tr.parent[i].Timestamp.Before(tr.parent[j].Timestamp)
			})
		}
	} else {
		tr.parent, err = readSessionFile(ctx, config, path)
		tr.nativeID = firstSessionID(tr.parent)
		if agent == "gemini-cli" && len(tr.parent) > 0 {
			tr.workspace = tr.parent[0].CWD
		}
	}
	if err != nil {
		return transcript{}, err
	}
	if len(tr.parent) == 0 {
		return transcript{}, fmt.Errorf("empty session: %s", path)
	}
	tr.entries = tr.parent[:len(tr.parent):len(tr.parent)]
	tr.parts = append(tr.parts, transcriptPart{end: len(tr.parent)})
	tr.friction = frictionEvents(agent, tr.parent)
	if !strings.HasSuffix(path, ".jsonl") {
		return tr, nil
	}

	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	tr.childErr = tr.addSubagents(ctx, config, agent, dir, false)
	if tr.childErr != nil {
		// Keep the readable content available to the regular index. A partial
		// transcript cannot supply an outcome partition for the session.
		tr.friction = nil
	}
	return tr, nil
}

// firstSessionID returns the first session ID recorded in a transcript.
func firstSessionID(entries []cc.Entry) string {
	for _, e := range entries {
		if e.SessionID != "" {
			return e.SessionID
		}
	}
	return ""
}

func (tr *transcript) addSubagents(ctx context.Context, config cass.ScanConfig, agent, dir string, workflow bool) error {
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range files {
		name := f.Name()
		path := filepath.Join(dir, name)
		if f.IsDir() || !strings.HasSuffix(name, ".jsonl") || strings.HasPrefix(name, agentCompactPrefix) {
			continue
		}
		if workflow && !strings.HasPrefix(name, agentFilePrefix) {
			continue
		}
		entries, err := readSessionFile(ctx, config, path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		events := frictionEvents(agent, entries)
		markSidechain(events, strings.TrimSuffix(strings.TrimPrefix(name, agentFilePrefix), ".jsonl"))
		tr.friction = append(tr.friction, events...)
		start := len(tr.entries)
		tr.entries = append(tr.entries, entries...)
		tr.parts = append(tr.parts, transcriptPart{path: path, start: start, end: len(tr.entries)})
	}
	if agent != "claude-code" || workflow {
		return errors.Join(errs...)
	}
	runs, err := os.ReadDir(filepath.Join(dir, "workflows"))
	if err != nil && !os.IsNotExist(err) {
		errs = append(errs, err)
	}
	for _, run := range runs {
		if run.IsDir() {
			if err := tr.addSubagents(ctx, config, agent, filepath.Join(dir, "workflows", run.Name()), true); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
