package ccswarm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc/cctaskstore"
)

// Swarm is a unified view of a multi-agent swarm or team.
type Swarm struct {
	ID              string                 `json:"id"`
	Title           string                 `json:"title,omitempty"`
	Backend         string                 `json:"backend"`
	CoordinatorID   string                 `json:"coordinator_id,omitempty"`
	CoordinatorPath string                 `json:"coordinator_path,omitempty"`
	Workspace       string                 `json:"workspace,omitempty"`
	Goal            string                 `json:"goal,omitempty"`
	Threads         []Thread               `json:"threads,omitempty"`
	CreatedAt       time.Time              `json:"created_at,omitempty"`
	UpdatedAt       time.Time              `json:"updated_at,omitempty"`
	Members         []Member               `json:"members,omitempty"`
	Messages        []Message              `json:"messages,omitempty"`
	Tasks           []cctaskstore.TeamTask `json:"tasks,omitempty"`
}

// Member describes a single participant in a swarm.
type Member struct {
	Name           string `json:"name"`
	Role           string `json:"role,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	SessionPath    string `json:"session_path,omitempty"`
	State          string `json:"state,omitempty"`
	Model          string `json:"model,omitempty"`
	AppliedModel   string `json:"applied_model,omitempty"`
	WorkspaceMode  string `json:"workspace_mode,omitempty"`
	Workspace      string `json:"workspace,omitempty"` // comma-separated paths
	Phase          string `json:"phase,omitempty"`
	WakeMode       string `json:"wake_mode,omitempty"`
	Liveness       string `json:"liveness,omitempty"` // "alive" or "killed" (Antigravity)
	Killed         bool   `json:"killed,omitempty"`
	LastReadSeq    int    `json:"last_read_seq,omitempty"`
	LastPostSeq    int    `json:"last_post_seq,omitempty"`
	ParentID       string `json:"parent_id,omitempty"`
	AddedBy        string `json:"added_by,omitempty"`
	Task           string `json:"task,omitempty"`
}

// Thread is a named group of members working toward a shared goal, as
// recorded in an Antigravity swarm plan.
type Thread struct {
	ID      string   `json:"id,omitempty"`
	Title   string   `json:"title,omitempty"`
	Goal    string   `json:"goal,omitempty"`
	Status  string   `json:"status,omitempty"`
	Members []string `json:"members,omitempty"`
}

// Message is a single board post or inbox message in a swarm.
type Message struct {
	Seq       int       `json:"seq"`
	Agent     string    `json:"agent"`
	Text      string    `json:"text"`
	Kind      string    `json:"kind,omitempty"`
	Time      time.Time `json:"time,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
	To        string    `json:"to,omitempty"`
}

// Options configures swarm discovery and reading.
type Options struct {
	Since           time.Time
	Backend         string // "", "antigravity", or "claude"
	Dir             string // explicit swarm/brain/team directory
	GeminiHome      string
	AntigravityHome string
	ClaudeHome      string
	TeamsDir        string
	TasksDir        string
}

// Discover finds swarms matching opts across configured backends, sorted
// newest first by UpdatedAt (falling back to CreatedAt).
func Discover(ctx context.Context, opts Options) ([]Swarm, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var swarms []Swarm
	if opts.Dir != "" {
		s, err := readDir(ctx, opts.Dir, opts)
		if err != nil {
			return nil, err
		}
		if s != nil && (opts.Since.IsZero() || !swarmLastTime(*s).Before(opts.Since)) {
			swarms = append(swarms, *s)
		}
		return swarms, nil
	}

	wantAntigravity := opts.Backend == "" || opts.Backend == "antigravity"
	wantClaude := opts.Backend == "" || opts.Backend == "claude"

	if wantAntigravity {
		ag, err := discoverAntigravity(ctx, opts)
		if err != nil {
			return nil, err
		}
		swarms = append(swarms, ag...)
	}
	if wantClaude {
		cl, err := discoverClaude(ctx, opts)
		if err != nil {
			return nil, err
		}
		swarms = append(swarms, cl...)
	}

	if !opts.Since.IsZero() {
		filtered := swarms[:0]
		for _, s := range swarms {
			if !swarmLastTime(s).Before(opts.Since) {
				filtered = append(filtered, s)
			}
		}
		swarms = filtered
	}

	sort.SliceStable(swarms, func(i, j int) bool {
		ti := swarmLastTime(swarms[i])
		tj := swarmLastTime(swarms[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return swarms[i].ID < swarms[j].ID
	})
	return swarms, nil
}

// Read locates and parses a single swarm by ID, title substring, or
// brain/team directory path.
func Read(ctx context.Context, target string, opts Options) (*Swarm, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if target == "" {
		return nil, fmt.Errorf("ccswarm: empty target")
	}

	if info, err := os.Stat(target); err == nil && info.IsDir() {
		s, err := readDir(ctx, target, opts)
		if err != nil {
			return nil, err
		}
		if s == nil {
			return nil, fmt.Errorf("ccswarm: no swarm found in %s", target)
		}
		return s, nil
	}

	swarms, err := Discover(ctx, opts)
	if err != nil {
		return nil, err
	}

	// Prefer exact ID match.
	for i := range swarms {
		if swarms[i].ID == target {
			return &swarms[i], nil
		}
	}
	// Fall back to case-insensitive title substring match.
	lower := strings.ToLower(target)
	for i := range swarms {
		if strings.Contains(strings.ToLower(swarms[i].Title), lower) {
			return &swarms[i], nil
		}
	}
	return nil, fmt.Errorf("ccswarm: swarm %q not found", target)
}

func readDir(ctx context.Context, dir string, opts Options) (*Swarm, error) {
	if opts.Backend == "" || opts.Backend == "antigravity" {
		if isAntigravitySwarmDir(dir) || isAntigravityBrainWithSwarm(dir) {
			return readAntigravityDir(ctx, dir, opts)
		}
	}
	if opts.Backend == "" || opts.Backend == "claude" {
		if _, err := os.Stat(filepath.Join(dir, "config.json")); err == nil {
			return readClaudeTeamDir(ctx, dir, opts)
		}
	}
	return nil, nil
}

func isAntigravitySwarmDir(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "swarm.json"))
	return err == nil
}

func isAntigravityBrainWithSwarm(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".system_generated", "swarm", "swarm.json"))
	return err == nil
}

func swarmLastTime(s Swarm) time.Time {
	if !s.UpdatedAt.IsZero() {
		return s.UpdatedAt
	}
	return s.CreatedAt
}
