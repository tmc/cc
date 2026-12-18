package ccswarm

import (
	"context"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc/cctaskstore"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/antigravityread"
)

// Swarm is a unified view of a multi-agent swarm or team.
type Swarm struct {
	ID              string                 `json:"id"`
	Title           string                 `json:"title,omitempty"`
	Backend         string                 `json:"backend"`
	Directory       string                 `json:"directory,omitempty"` // coordinator brain or team directory
	CoordinatorID   string                 `json:"coordinator_id,omitempty"`
	LeadSessionID   string                 `json:"lead_session_id,omitempty"` // Claude Code team lead session
	CoordinatorPath string                 `json:"coordinator_path,omitempty"`
	Workspace       string                 `json:"workspace,omitempty"`
	Goal            string                 `json:"goal,omitempty"`
	Threads         []Thread               `json:"threads,omitempty"`
	CreatedAt       time.Time              `json:"created_at,omitempty"`
	UpdatedAt       time.Time              `json:"updated_at,omitempty"`
	Subagents       []Member               `json:"subagents,omitempty"` // delegated conversations outside the board roster
	Members         []Member               `json:"members,omitempty"`
	Messages        []Message              `json:"messages,omitempty"`
	BoardHead       int                    `json:"board_head,omitempty"`
	Inbox           []Delivery             `json:"inbox,omitempty"`
	Activity        []Action               `json:"activity,omitempty"`
	Tasks           []cctaskstore.TeamTask `json:"tasks,omitempty"`
	ModelEvents     []ModelEvent           `json:"model_events,omitempty"`
}

// Participants visits roster members followed by the extra subagents
// invoked by the coordinator. Each conversation is listed once.
func (s *Swarm) Participants() iter.Seq[*Member] {
	return func(yield func(*Member) bool) {
		for _, group := range [][]Member{s.Members, s.Subagents} {
			for i := range group {
				if !yield(&group[i]) {
					return
				}
			}
		}
	}
}

// Member describes a single participant in a swarm.
type Member struct {
	SubagentType       string             `json:"subagent_type,omitempty"`
	SpawnStep          *int               `json:"spawn_step,omitempty"` // reported spawnStepIndex, shared by a parallel batch
	Name               string             `json:"name"`
	Role               string             `json:"role,omitempty"`
	ConversationID     string             `json:"conversation_id,omitempty"`
	ForkedFromID       string             `json:"forked_from_id,omitempty"`
	InheritedSteps     int                `json:"inherited_steps,omitempty"`
	SessionPath        string             `json:"session_path,omitempty"`
	State              string             `json:"state,omitempty"`
	Model              string             `json:"model,omitempty"`
	DesiredModel       string             `json:"desired_model,omitempty"`
	AppliedModel       string             `json:"applied_model,omitempty"`
	ModelRuns          []ccusage.ModelRun `json:"model_runs,omitempty"`
	TraceError         string             `json:"trace_error,omitempty"`
	WorkspaceMode      string             `json:"workspace_mode,omitempty"`
	Workspace          string             `json:"workspace,omitempty"` // comma-separated paths
	Phase              string             `json:"phase,omitempty"`
	WakeMode           string             `json:"wake_mode,omitempty"`
	WaitSince          int                `json:"wait_since,omitempty"`
	LastNudgedSeq      int                `json:"last_nudged_seq,omitempty"`
	LastParkBlockedSeq int                `json:"last_park_blocked_seq,omitempty"`
	Liveness           string             `json:"liveness,omitempty"` // "alive" or "killed" (Antigravity)
	Killed             bool               `json:"killed,omitempty"`
	LastReadSeq        int                `json:"last_read_seq,omitempty"`
	LastPostSeq        int                `json:"last_post_seq,omitempty"`
	ParentID           string             `json:"parent_id,omitempty"`
	AddedBy            string             `json:"added_by,omitempty"`
	Task               string             `json:"task,omitempty"`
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
	// A matched post or assignment carries the author's actual response
	// model and native steps. The roster can change after publication.
	MatchedBy  string   `json:"matched_by,omitempty"` // sequence, brief or text
	Model      string   `json:"model,omitempty"`
	Step       *int     `json:"step,omitempty"`
	ResultStep *int     `json:"result_step,omitempty"`
	ToolUseID  string   `json:"tool_use_id,omitempty"`
	To         string   `json:"to,omitempty"`
	ID         string   `json:"id,omitempty"`
	Read       *bool    `json:"read,omitempty"`
	Summary    string   `json:"summary,omitempty"`
	Color      string   `json:"color,omitempty"`
	Version    int      `json:"msgV,omitempty"`
	Mentions   []string `json:"mentions,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	SeqTags    []int    `json:"seq_tags,omitempty"` // #N in the text, independent of Seq
}

// Options configures swarm discovery and reading.
type Options struct {
	Models          bool // include member model runs and switch events in Read
	Inbox           bool // include deliveries to individual members in Read
	Activity        bool // include board, status, plan and direct message actions in Read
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

// Read locates and parses a single swarm by ID, title substring,
// brain/team directory, or Antigravity transcript path.
func Read(ctx context.Context, target string, opts Options) (*Swarm, error) {
	s, err := lookup(ctx, target, opts)
	if err != nil {
		return nil, err
	}
	if s.Backend == "claude" {
		if err := s.claudeTranscripts(ctx, opts); err != nil {
			return nil, err
		}
	}
	if opts.Inbox || opts.Activity && s.Backend == "antigravity" {
		opts.Inbox = true
		if err := s.readInbox(ctx); err != nil {
			return nil, err
		}
	}
	if opts.Models || opts.Activity && s.Backend == "antigravity" {
		if err := s.readTranscripts(ctx, opts); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func lookup(ctx context.Context, target string, opts Options) (*Swarm, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if target == "" {
		return nil, fmt.Errorf("ccswarm: empty target")
	}

	if opts.Backend == "" || opts.Backend == "antigravity" {
		// The CLI prints a path to board.jsonl. Accept that path and
		// member message paths just like their conversation directories.
		dir := filepath.Dir(target)
		if filepath.Base(target) == "messages" {
			dir = target
		}
		if (filepath.Base(dir) == "swarm" || filepath.Base(dir) == "messages" || filepath.Base(dir) == "subagents") &&
			filepath.Base(filepath.Dir(dir)) == ".system_generated" {
			target = filepath.Dir(filepath.Dir(dir))
		}
		if antigravityread.IsSessionPath(target) {
			target = antigravityread.SessionDir(target)
			if !isAntigravityBrainWithSwarm(target) {
				if member, ok := antigravityread.SwarmMembership(target); ok {
					target = member.CoordinatorDir()
				}
			}
		}
		// An exact conversation ID should not parse every swarm on disk.
		id := strings.TrimPrefix(target, "ag-")
		if id != "" && filepath.Base(id) == id && id != "." && id != ".." {
			roots, err := antigravityBrainRoots(opts)
			if err != nil {
				return nil, err
			}
			for _, root := range roots {
				dir := filepath.Join(root, id)
				if isAntigravityBrainWithSwarm(dir) {
					return readAntigravityDir(ctx, dir, opts)
				}
				if info, err := os.Stat(dir); err == nil && info.IsDir() {
					if m, ok := antigravityread.SwarmMembership(dir); ok {
						return readAntigravityDir(ctx, m.CoordinatorDir(), opts)
					}
				}
			}
		}
	}
	if opts.Backend == "" || opts.Backend == "claude" {
		if filepath.Base(target) == "config.json" {
			target = filepath.Dir(target)
		} else if filepath.Base(filepath.Dir(target)) == "inboxes" && filepath.Ext(target) == ".json" {
			target = filepath.Dir(filepath.Dir(target))
		}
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
