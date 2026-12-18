package collector

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/indexredact"
	"github.com/tmc/cc/internal/nacread"
)

// NAC collects persisted NAC conversations from a SQLite store.
// The zero value uses CC_NAC_STORE or the default NAC home store.
type NAC struct {
	// Store overrides the SQLite store path.
	Store string
}

// Name returns the agent slug "nac".
func (c *NAC) Name() string { return "nac" }

func (c *NAC) store() (string, error) {
	if c.Store != "" {
		return filepath.Abs(c.Store)
	}
	if store := os.Getenv("CC_NAC_STORE"); store != "" {
		return filepath.Abs(store)
	}
	home, err := ccpaths.NACHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "store.db"), nil
}

// Detect reports whether the selected store contains NAC session data.
func (c *NAC) Detect(ctx context.Context) (*cass.DetectionResult, error) {
	result := &cass.DetectionResult{Agent: c.Name()}
	store, err := c.store()
	if err != nil {
		return result, err
	}
	if _, err := os.Stat(store); err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return result, err
	}
	if _, err := nacread.List(ctx, store); err != nil {
		return result, err
	}
	result.Found, result.Paths = true, []string{store}
	return result, nil
}

// Scan reads stores or individual store#nac:ID locators in config.Paths.
func (c *NAC) Scan(ctx context.Context, config cass.ScanConfig, out chan<- cass.Session) error {
	defer close(out)
	paths := config.Paths
	if len(paths) == 0 {
		store, err := c.store()
		if err != nil {
			return err
		}
		if _, err := os.Stat(store); os.IsNotExist(err) {
			return nil
		}
		paths = []string{store}
	}
	seen := map[string]bool{}
	for _, path := range paths {
		store, id, locator := nacread.Split(path)
		if !locator {
			store = path
		}
		sessions, err := nacread.List(ctx, store)
		if err != nil {
			return err
		}
		for _, snapshot := range sessions {
			if locator && snapshot.ID != id {
				continue
			}
			if !config.Since.IsZero() && nacread.Time(snapshot.Updated).Before(config.Since) {
				continue
			}
			if !strings.Contains(strings.ToLower(snapshot.CWD), strings.ToLower(config.Project)) {
				continue
			}
			path := nacread.Path(store, snapshot.ID)
			if seen[path] {
				continue
			}
			seen[path] = true
			raw, err := readSessionFile(ctx, config, path)
			if err != nil {
				return err
			}
			entries, err := indexredact.Entries(raw)
			if err != nil {
				return err
			}
			sum := cc.Summarize(path, entries)
			var messages []cass.Message
			for _, e := range entries {
				if e.Message == nil || e.IsMeta {
					continue
				}
				text := strings.TrimSpace(e.Message.TextContent())
				if text == "" {
					continue
				}
				messages = append(messages, cass.Message{ID: e.UUID, Role: e.Message.Role, Model: e.Message.Model, Content: text, CreatedAt: e.Timestamp})
			}
			episodes, err := nacread.ReadEpisodes(ctx, path)
			if err != nil {
				return err
			}
			episodes, err = indexredact.Entries(episodes)
			if err != nil {
				return err
			}
			for _, e := range episodes {
				messages = append(messages, cass.Message{ID: e.UUID, Role: "assistant", Content: "Retained worker episode (" + e.AgentID + "): " + e.Message.TextContent(), CreatedAt: e.Timestamp})
			}
			session := cass.Session{
				ID: snapshot.ID, NativeID: snapshot.ID, Agent: c.Name(),
				Title: titleFromSummary(sum), Workspace: sum.CWD, SourcePath: path,
				StartedAt: sum.FirstTime, EndedAt: sum.LastTime, Messages: messages,
				Stats: ExtractStats(raw), Skills: ExtractSkills(entries, c.Name()),
				MemoryReads: memoryReads(raw), Usage: cass.UsageEvents(ccusage.FromEntries(c.Name(), raw)),
				Metadata: map[string]any{"model": snapshot.Model, "worker_history": "retained episodes only", "message_timestamps": "unavailable"},
			}
			select {
			case out <- session:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return ctx.Err()
}
