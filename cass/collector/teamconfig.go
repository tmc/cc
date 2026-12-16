package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tmc/cc/cass/store"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/ccswarm"
)

// teamConfigJSON matches the shape of ~/.claude/teams/<name>/config.json.
type teamConfigJSON struct {
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	CreatedAt     int64             `json:"createdAt"`
	LeadAgentID   string            `json:"leadAgentId"`
	LeadSessionID string            `json:"leadSessionId"`
	Members       []json.RawMessage `json:"members"`
}

type teamMemberJSON struct {
	AgentID       string   `json:"agentId"`
	Name          string   `json:"name"`
	AgentType     string   `json:"agentType"`
	Model         string   `json:"model"`
	Color         string   `json:"color"`
	Prompt        string   `json:"prompt"`
	BackendType   string   `json:"backendType"`
	IsActive      bool     `json:"isActive"`
	JoinedAt      int64    `json:"joinedAt"`
	TmuxPaneID    string   `json:"tmuxPaneId"`
	CWD           string   `json:"cwd"`
	Subscriptions []string `json:"subscriptions"`
}

// ScanTeamConfigs reads all ~/.claude/teams/*/config.json and ~/.gemini/teams/*/config.json files and returns
// parsed TeamConfig records. Pass an empty root to use the default locations,
// which also include Antigravity swarm rosters.
func ScanTeamConfigs(root string) ([]store.TeamConfig, error) {
	var roots []string
	if root == "" {
		ch, err := ccpaths.ClaudeHome()
		if err != nil {
			return nil, fmt.Errorf("home dir: %w", err)
		}
		roots = append(roots, filepath.Join(ch, "teams"))

		gh, err := ccpaths.GeminiHome()
		if err == nil && gh != "" {
			roots = append(roots, filepath.Join(gh, "teams"))
		}
	} else {
		roots = []string{root}
	}

	var configs []store.TeamConfig

	for _, r := range roots {
		entries, err := os.ReadDir(r)
		if err != nil {
			if os.IsNotExist(err) {
				continue // teams dir doesn't exist — not an error
			}
			return nil, fmt.Errorf("read teams dir %s: %w", r, err)
		}

		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			cfgPath := filepath.Join(r, e.Name(), "config.json")
			tc, err := parseTeamConfig(cfgPath)
			if err != nil {
				continue // skip unreadable configs
			}
			configs = append(configs, tc)
		}
	}
	if root == "" {
		configs = append(configs, antigravitySwarmConfigs(context.Background(), ccswarm.Options{})...)
	}
	return configs, nil
}

// antigravitySwarmConfigs converts Antigravity swarm rosters to team
// configs. The team name is the swarm ID, matching the TeamName the
// Antigravity reader stamps on member sessions, and the lead session is
// the coordinator's ag- session.
func antigravitySwarmConfigs(ctx context.Context, opts ccswarm.Options) []store.TeamConfig {
	opts.Backend = "antigravity"
	swarms, err := ccswarm.Discover(ctx, opts)
	if err != nil {
		return nil
	}
	configs := make([]store.TeamConfig, 0, len(swarms))
	for _, s := range swarms {
		membersJSON := "[]"
		if b, err := json.Marshal(s.Members); err == nil {
			membersJSON = string(b)
		}
		members := make([]store.TeamMember, 0, len(s.Members))
		for i, m := range s.Members {
			// A member's workspace may list several paths; the first is
			// where it works.
			cwd, _, _ := strings.Cut(m.Workspace, ",")
			if cwd = strings.TrimSpace(cwd); cwd == "" {
				cwd = s.Workspace
			}
			// Agent IDs follow Claude Code's name@team form, with the
			// coordinator as team-lead, so team link nodes resolve.
			agentName := m.Name
			if m.Role == "coordinator" {
				agentName = "team-lead"
			}
			members = append(members, store.TeamMember{
				TeamName:    s.ID,
				Ordinal:     i,
				AgentID:     agentName + "@" + s.ID,
				Name:        m.Name,
				AgentType:   m.Role,
				Model:       m.Model,
				Prompt:      m.Task,
				BackendType: "antigravity",
				IsActive:    !m.Killed,
				CWD:         cwd,
			})
		}
		var created int64
		if !s.CreatedAt.IsZero() {
			created = s.CreatedAt.Unix()
		}
		configs = append(configs, store.TeamConfig{
			Name:          s.ID,
			LeadSessionID: "ag-" + s.CoordinatorID,
			LeadAgentID:   "team-lead@" + s.ID,
			Description:   s.Title,
			CreatedAt:     created,
			MembersJSON:   membersJSON,
			Members:       members,
		})
	}
	return configs
}

func parseTeamConfig(path string) (store.TeamConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return store.TeamConfig{}, fmt.Errorf("read %s: %w", path, err)
	}
	var raw teamConfigJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return store.TeamConfig{}, fmt.Errorf("parse %s: %w", path, err)
	}

	// Re-encode members array as compact JSON for storage and also normalize
	// each known field into queryable team_members rows.
	membersJSON := "[]"
	if len(raw.Members) > 0 {
		if b, err := json.Marshal(raw.Members); err == nil {
			membersJSON = string(b)
		}
	}
	members := make([]store.TeamMember, 0, len(raw.Members))
	for i, rawMember := range raw.Members {
		var m teamMemberJSON
		if err := json.Unmarshal(rawMember, &m); err != nil {
			continue
		}
		subscriptions := "[]"
		if len(m.Subscriptions) > 0 {
			if b, err := json.Marshal(m.Subscriptions); err == nil {
				subscriptions = string(b)
			}
		}
		members = append(members, store.TeamMember{
			TeamName:          raw.Name,
			Ordinal:           i,
			AgentID:           m.AgentID,
			Name:              m.Name,
			AgentType:         m.AgentType,
			Model:             m.Model,
			Color:             m.Color,
			Prompt:            m.Prompt,
			BackendType:       m.BackendType,
			IsActive:          m.IsActive,
			JoinedAt:          m.JoinedAt / 1000,
			TmuxPaneID:        m.TmuxPaneID,
			CWD:               m.CWD,
			SubscriptionsJSON: subscriptions,
		})
	}

	return store.TeamConfig{
		Name:          raw.Name,
		LeadSessionID: raw.LeadSessionID,
		LeadAgentID:   raw.LeadAgentID,
		Description:   raw.Description,
		CreatedAt:     raw.CreatedAt / 1000, // ms → unix seconds
		MembersJSON:   membersJSON,
		Members:       members,
	}, nil
}
