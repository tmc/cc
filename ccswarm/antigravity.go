package ccswarm

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccpaths"
)

type agSwarmJSON struct {
	Version   int    `json:"version"`
	Backend   string `json:"backend"`
	SwarmID   string `json:"swarm_id"`
	CreatedAt string `json:"created_at"`
}

type agMembersFile struct {
	Title   string              `json:"title"`
	Members map[string]agMember `json:"members"`
}

type agMember struct {
	ConversationID     string `json:"conversation_id"`
	Role               string `json:"role"`
	DesiredState       string `json:"desired_state"`
	DesiredModel       string `json:"desired_model"`
	AppliedModel       string `json:"applied_model"`
	WorkspaceMode      string `json:"workspace_mode"`
	Phase              string `json:"phase"`
	WakeMode           string `json:"wake_mode"`
	WaitSince          int    `json:"wait_since"`
	LastReadSeq        int    `json:"last_read_seq"`
	LastNudgedSeq      int    `json:"last_nudged_seq"`
	LastParkBlockedSeq int    `json:"last_park_blocked_seq"`
	Killed             bool   `json:"killed"`
	Model              string `json:"model"`
}

type agBoardLine struct {
	Seq       int    `json:"seq"`
	Agent     string `json:"agent"`
	Text      string `json:"text"`
	Time      string `json:"time"`
	Kind      string `json:"kind"`
	RequestID string `json:"request_id"`
}

func antigravityBrainRoots(opts Options) ([]string, error) {
	if opts.AntigravityHome != "" {
		return []string{filepath.Join(opts.AntigravityHome, "brain")}, nil
	}
	if opts.GeminiHome != "" {
		return []string{
			filepath.Join(opts.GeminiHome, "antigravity-cli", "brain"),
			filepath.Join(opts.GeminiHome, "antigravity", "brain"),
		}, nil
	}
	root, err := ccpaths.AntigravityHome()
	if err != nil {
		return nil, err
	}
	roots := []string{filepath.Join(root, "brain")}
	if os.Getenv("ANTIGRAVITY_HOME") == "" {
		roots = append([]string{filepath.Join(filepath.Dir(root), "antigravity-cli", "brain")}, roots...)
	}
	return roots, nil
}

func discoverAntigravity(ctx context.Context, opts Options) ([]Swarm, error) {
	roots, err := antigravityBrainRoots(opts)
	if err != nil {
		return nil, err
	}
	var swarms []Swarm
	seen := make(map[string]bool)
	for _, brainRoot := range roots {
		entries, err := os.ReadDir(brainRoot)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("ccswarm: read brain dir %s: %w", brainRoot, err)
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !e.IsDir() {
				continue
			}
			brainDir := filepath.Join(brainRoot, e.Name())
			if !isAntigravityBrainWithSwarm(brainDir) {
				continue
			}
			s, err := readAntigravityDir(ctx, brainDir, opts)
			if err != nil || s == nil {
				continue
			}
			if seen[s.ID] {
				continue
			}
			seen[s.ID] = true
			swarms = append(swarms, *s)
		}
	}
	return swarms, nil
}

func readAntigravityDir(ctx context.Context, dir string, opts Options) (*Swarm, error) {
	swarmDir := dir
	brainDir := dir
	if isAntigravityBrainWithSwarm(dir) {
		swarmDir = filepath.Join(dir, ".system_generated", "swarm")
	} else if isAntigravitySwarmDir(dir) {
		// dir is .../<convID>/.system_generated/swarm
		brainDir = filepath.Dir(filepath.Dir(dir))
	} else {
		return nil, nil
	}
	brainRoot := filepath.Dir(brainDir)

	var meta agSwarmJSON
	if data, err := os.ReadFile(filepath.Join(swarmDir, "swarm.json")); err == nil {
		if err := json.Unmarshal(data, &meta); err != nil {
			return nil, fmt.Errorf("ccswarm: parse swarm.json: %w", err)
		}
	} else {
		return nil, fmt.Errorf("ccswarm: read swarm.json: %w", err)
	}

	id := meta.SwarmID
	if id == "" {
		id = filepath.Base(brainDir)
	}

	var createdAt time.Time
	if meta.CreatedAt != "" {
		createdAt, _ = time.Parse(time.RFC3339, meta.CreatedAt)
	}

	msgs, err := readAntigravityBoard(filepath.Join(swarmDir, "board.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	lastPost := make(map[string]int)
	updatedAt := createdAt
	for _, m := range msgs {
		if m.Seq > lastPost[m.Agent] {
			lastPost[m.Agent] = m.Seq
		}
		if m.Time.After(updatedAt) {
			updatedAt = m.Time
		}
	}

	var mf agMembersFile
	if data, err := os.ReadFile(filepath.Join(swarmDir, "members.json")); err == nil {
		if err := json.Unmarshal(data, &mf); err != nil {
			return nil, fmt.Errorf("ccswarm: parse members.json: %w", err)
		}
	}

	roots, _ := antigravityBrainRoots(opts)
	searchRoots := append([]string{brainRoot}, roots...)

	members := make([]Member, 0, len(mf.Members))
	var coordinatorID, coordinatorPath string
	for name, m := range mf.Members {
		sp := resolveAntigravitySession(searchRoots, m.ConversationID)
		model := m.Model
		if model == "" {
			model = m.DesiredModel
		}
		mem := Member{
			Name:           name,
			Role:           m.Role,
			ConversationID: m.ConversationID,
			SessionPath:    sp,
			State:          m.DesiredState,
			Model:          model,
			AppliedModel:   m.AppliedModel,
			WorkspaceMode:  m.WorkspaceMode,
			Phase:          m.Phase,
			Killed:         m.Killed,
			LastReadSeq:    m.LastReadSeq,
			LastPostSeq:    lastPost[name],
		}
		if m.Role == "coordinator" {
			coordinatorID = m.ConversationID
			coordinatorPath = sp
		}
		members = append(members, mem)
	}

	sort.Slice(members, func(i, j int) bool {
		if (members[i].Role == "coordinator") != (members[j].Role == "coordinator") {
			return members[i].Role == "coordinator"
		}
		return members[i].Name < members[j].Name
	})

	if coordinatorID == "" {
		coordinatorID = id
	}
	if coordinatorPath == "" {
		coordinatorPath = resolveAntigravitySession(searchRoots, coordinatorID)
	}

	workspace := resolveAntigravityWorkspace(ctx, coordinatorPath, members)

	return &Swarm{
		ID:              id,
		Title:           mf.Title,
		Backend:         "antigravity",
		CoordinatorID:   coordinatorID,
		CoordinatorPath: coordinatorPath,
		Workspace:       workspace,
		CreatedAt:       createdAt,
		UpdatedAt:       updatedAt,
		Members:         members,
		Messages:        msgs,
	}, nil
}

func readAntigravityBoard(path string) ([]Message, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var msgs []Message
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var bl agBoardLine
		if err := json.Unmarshal([]byte(line), &bl); err != nil {
			continue
		}
		msgs = append(msgs, Message{
			Seq:       bl.Seq,
			Agent:     bl.Agent,
			Text:      bl.Text,
			Kind:      bl.Kind,
			Time:      parseBoardTime(bl.Time),
			RequestID: bl.RequestID,
		})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("ccswarm: scan board.jsonl: %w", err)
	}
	return msgs, nil
}

func parseBoardTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if layout == "2006-01-02 15:04:05" {
			if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
				return t
			}
			continue
		}
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func resolveAntigravitySession(brainRoots []string, convID string) string {
	if convID == "" {
		return ""
	}
	for _, root := range brainRoots {
		if root == "" {
			continue
		}
		logsDir := filepath.Join(root, convID, ".system_generated", "logs")
		for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
			p := filepath.Join(logsDir, name)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

func resolveAntigravityWorkspace(ctx context.Context, coordinatorPath string, members []Member) string {
	var candidates []string
	if coordinatorPath != "" {
		candidates = append(candidates, coordinatorPath)
	}
	for _, m := range members {
		if m.SessionPath != "" && m.SessionPath != coordinatorPath {
			candidates = append(candidates, m.SessionPath)
		}
	}
	for _, p := range candidates {
		sum, err := cc.SummarizeFile(ctx, p)
		if err == nil && sum.CWD != "" {
			return sum.CWD
		}
	}
	return ""
}
