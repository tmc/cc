package cc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/nacread"
)

// nacStores lists default stores or one explicitly selected store. Custom
// NAC stores can be selected with CC_NAC_STORE; cc never modifies them.
func nacStores() ([]string, error) {
	if store := os.Getenv("CC_NAC_STORE"); store != "" {
		abs, err := filepath.Abs(store)
		return []string{abs}, err
	}
	home, err := ccpaths.NACHome()
	if err != nil {
		return nil, err
	}
	stores := []string{filepath.Join(home, "store.db")}
	if cwd, err := os.Getwd(); err == nil {
		local := filepath.Join(cwd, ".nac", "store.db")
		if local != stores[0] {
			stores = append(stores, local)
		}
	}
	return stores, nil
}

func nacSessionFiles(ctx context.Context, cutoff time.Time, project string) ([]string, error) {
	stores, err := nacStores()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, store := range stores {
		if _, err := os.Stat(store); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		sessions, err := nacread.List(ctx, store)
		if err != nil {
			return nil, err
		}
		for _, s := range sessions {
			if nacread.Time(s.Updated).Before(cutoff) || !strings.Contains(strings.ToLower(s.CWD), strings.ToLower(project)) {
				continue
			}
			files = append(files, nacread.Path(store, s.ID))
		}
	}
	return files, nil
}

func nacIndexEntries(cutoff time.Time, project string) ([]IndexEntry, error) {
	ctx := context.Background()
	files, err := nacSessionFiles(ctx, cutoff, project)
	if err != nil {
		return nil, err
	}
	var entries []IndexEntry
	for _, path := range files {
		s, err := SummarizeFileCached(ctx, path)
		if err != nil {
			return nil, err
		}
		entries = append(entries, IndexEntry{SessionID: s.SessionID, FullPath: path, ProjectPath: s.CWD, FirstPrompt: s.FirstPrompt, MessageCount: s.UserMessages + s.AsstMessages, Created: s.FirstTime.Format(time.RFC3339Nano), Modified: s.LastTime.Format(time.RFC3339Nano)})
	}
	return entries, nil
}
