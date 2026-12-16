package ccswarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccinboxstore"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/cctaskstore"
	"github.com/tmc/cc/ccteamcfg"
)

func claudeTeamsDir(opts Options) (string, error) {
	if opts.TeamsDir != "" {
		return opts.TeamsDir, nil
	}
	if opts.ClaudeHome != "" {
		return filepath.Join(opts.ClaudeHome, "teams"), nil
	}
	return ccteamcfg.TeamsDir()
}

func claudeTasksDir(opts Options) (string, error) {
	if opts.TasksDir != "" {
		return opts.TasksDir, nil
	}
	if opts.ClaudeHome != "" {
		return filepath.Join(opts.ClaudeHome, "tasks"), nil
	}
	if dir := os.Getenv("CC_TASKS_DIR"); dir != "" {
		return dir, nil
	}
	ch, err := ccpaths.ClaudeHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(ch, "tasks"), nil
}

func discoverClaude(ctx context.Context, opts Options) ([]Swarm, error) {
	teamsDir, err := claudeTeamsDir(opts)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(teamsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("ccswarm: read teams dir %s: %w", teamsDir, err)
	}

	var swarms []Swarm
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() {
			continue
		}
		teamDir := filepath.Join(teamsDir, e.Name())
		if _, err := os.Stat(filepath.Join(teamDir, "config.json")); err != nil {
			continue
		}
		s, err := readClaudeTeamDir(ctx, teamDir, opts)
		if err != nil || s == nil {
			continue
		}
		swarms = append(swarms, *s)
	}
	return swarms, nil
}

func readClaudeTeamDir(ctx context.Context, teamDir string, opts Options) (*Swarm, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(teamDir, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("ccswarm: read team config: %w", err)
	}
	var cfg ccteamcfg.TeamConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("ccswarm: parse team config: %w", err)
	}

	name := cfg.Name
	if name == "" {
		name = filepath.Base(teamDir)
	}
	title := cfg.Description
	if title == "" {
		title = name
	}

	var createdAt time.Time
	if cfg.CreatedAt > 0 {
		createdAt = time.UnixMilli(cfg.CreatedAt)
	}
	updatedAt := createdAt

	var workspace string
	members := make([]Member, 0, len(cfg.Members))
	for _, m := range cfg.Members {
		if m.AgentID == cfg.LeadAgentID && m.CWD != "" {
			workspace = m.CWD
		} else if workspace == "" && m.CWD != "" {
			workspace = m.CWD
		}
		state := "idle"
		if m.IsActive {
			state = "active"
		}
		members = append(members, Member{
			Name:           m.Name,
			Role:           m.AgentType,
			ConversationID: m.AgentID,
			State:          state,
			Model:          m.Model,
			WorkspaceMode:  m.BackendType,
		})
	}

	msgs, err := readClaudeInboxes(filepath.Join(teamDir, "inboxes"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, m := range msgs {
		if m.Time.After(updatedAt) {
			updatedAt = m.Time
		}
	}

	var tasks []cctaskstore.TeamTask
	if tasksRoot, err := claudeTasksDir(opts); err == nil && tasksRoot != "" {
		tasks, _ = readClaudeTasks(filepath.Join(tasksRoot, name))
	}

	return &Swarm{
		ID:            name,
		Title:         title,
		Backend:       "claude",
		Directory:     teamDir,
		CoordinatorID: cfg.LeadAgentID,
		LeadSessionID: cfg.LeadSessionID,
		Workspace:     workspace,
		CreatedAt:     createdAt,
		UpdatedAt:     updatedAt,
		Members:       members,
		Messages:      msgs,
		Tasks:         tasks,
	}, nil
}

func readClaudeInboxes(inboxesDir string) ([]Message, error) {
	entries, err := os.ReadDir(inboxesDir)
	if err != nil {
		return nil, err
	}
	var msgs []Message
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		to := strings.TrimSuffix(e.Name(), ".json")
		data, err := os.ReadFile(filepath.Join(inboxesDir, e.Name()))
		if err != nil || len(data) == 0 {
			continue
		}
		var inbox []ccinboxstore.InboxMessage
		if err := json.Unmarshal(data, &inbox); err != nil {
			continue
		}
		for _, im := range inbox {
			var t time.Time
			if im.Timestamp != "" {
				t, _ = time.Parse(time.RFC3339Nano, im.Timestamp)
			}
			kind := im.Type
			if sm := ccinboxstore.ParseMessage(im); sm != nil {
				kind = sm.Type
			}
			msgs = append(msgs, Message{
				Agent:   im.From,
				Text:    im.Text,
				Kind:    kind,
				Time:    t,
				To:      to,
				ID:      im.MsgID,
				Read:    &im.Read,
				Summary: im.Summary, Color: im.Color, Version: im.MsgV,
			})
		}
	}

	sort.SliceStable(msgs, func(i, j int) bool {
		if !msgs[i].Time.Equal(msgs[j].Time) {
			return msgs[i].Time.Before(msgs[j].Time)
		}
		if msgs[i].To != msgs[j].To {
			return msgs[i].To < msgs[j].To
		}
		return msgs[i].Agent < msgs[j].Agent
	})
	for i := range msgs {
		msgs[i].Seq = i + 1
	}
	return msgs, nil
}

func readClaudeTasks(dir string) ([]cctaskstore.TeamTask, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var tasks []cctaskstore.TeamTask
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		if name == ".store" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var t cctaskstore.TeamTask
		if err := json.Unmarshal(data, &t); err != nil {
			continue
		}
		tasks = append(tasks, t)
	}
	sort.Slice(tasks, func(i, j int) bool {
		a, _ := strconv.Atoi(tasks[i].ID)
		b, _ := strconv.Atoi(tasks[j].ID)
		return a < b
	})
	return tasks, nil
}

// claudeTranscripts matches a team to its lead session, and each worker
// to a unique sidecar naming both the team and that worker. A member name
// by itself is reused across sessions and even across teams in one session.
func (s *Swarm) claudeTranscripts(ctx context.Context, opts Options) error {
	id := s.LeadSessionID
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
		return nil
	}
	home := opts.ClaudeHome
	if home == "" {
		home = filepath.Dir(filepath.Dir(s.Directory))
	}
	projects := filepath.Join(home, "projects")
	lead := filepath.Join(projects, ccpaths.EncodePath(s.Workspace), id+".jsonl")
	if st, err := os.Stat(lead); err != nil || !st.Mode().IsRegular() {
		// A session can have moved since the team was created.
		dirs, err := os.ReadDir(projects)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read Claude projects: %w", err)
		}
		lead = ""
		for _, dir := range dirs {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !dir.IsDir() {
				continue
			}
			p := filepath.Join(projects, dir.Name(), id+".jsonl")
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				if lead != "" {
					return fmt.Errorf("multiple Claude projects have session %s", id)
				}
				lead = p
			}
		}
		if lead == "" {
			return nil
		}
	}
	s.CoordinatorPath = lead
	dir := filepath.Join(filepath.Dir(lead), id, "subagents")
	match := make(map[string][]string)
	files, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read team subagents: %w", err)
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		name, ok := strings.CutSuffix(f.Name(), ".meta.json")
		if !ok || !strings.HasPrefix(name, "agent-") {
			continue
		}
		meta, err := cc.ReadSubagentMeta(filepath.Join(dir, f.Name()))
		if err != nil || meta.TeamName != s.ID || meta.Name == "" {
			continue
		}
		p := filepath.Join(dir, name+".jsonl")
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			match[meta.Name] = append(match[meta.Name], p)
		}
	}
	for i := range s.Members {
		m := &s.Members[i]
		switch {
		case m.ConversationID != "" && m.ConversationID == s.CoordinatorID:
			m.SessionPath = lead
		case len(match[m.Name]) == 1:
			m.SessionPath = match[m.Name][0]
		case len(match[m.Name]) > 1:
			m.TraceError = "multiple matching transcripts"
		}
	}
	return nil
}
