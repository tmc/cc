package ccswarm

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/cctaskstore"
	"github.com/tmc/cc/internal/antigravityread"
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
	Workspace          string `json:"workspace"`
	AddedBy            string `json:"added_by"`
}

// agPlan is the coordinator-written plan.json. Current swarms write
// {goal:{title,line}, tasks:{member:text}, threads:[...]}; older ones
// write {goal:"text", groups:[...]}.
type agPlan struct {
	Goal    json.RawMessage   `json:"goal"`
	Tasks   map[string]string `json:"tasks"`
	Threads []agThread        `json:"threads"`
	Groups  []agThread        `json:"groups"`
}

type agThread struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Title   string   `json:"title"`
	Goal    string   `json:"goal"`
	Status  string   `json:"status"`
	Tasks   []string `json:"tasks"`
	Members []string `json:"members"`
}

// agSubagent is a coordinator's .system_generated/subagents/<conv>.json.
type agSubagent struct {
	ConversationID     string `json:"conversationId"`
	SubagentDescriptor struct {
		TypeName string `json:"typeName"`
		Role     string `json:"role"`
	} `json:"subagentDescriptor"`
	State          string   `json:"state"`
	SpawnStepIndex *int     `json:"spawnStepIndex"`
	WorkspaceURIs  []string `json:"workspaceUris"`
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
	var head int
	updatedAt := createdAt
	for _, m := range msgs {
		head = max(head, m.Seq)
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

	var plan agPlan
	if data, err := os.ReadFile(filepath.Join(swarmDir, "plan.json")); err == nil {
		// plan.json is written by the coordinator model; an unexpected
		// shape loses the plan, not the swarm.
		_ = json.Unmarshal(data, &plan)
	}
	subagents := readAntigravitySubagents(filepath.Join(brainDir, ".system_generated", "subagents"))

	roots, _ := antigravityBrainRoots(opts)
	searchRoots := append([]string{brainRoot}, roots...)

	members := make([]Member, 0, len(mf.Members))
	var tasks []cctaskstore.TeamTask
	var coordinatorID, coordinatorPath string
	for name, m := range mf.Members {
		sp := resolveAntigravitySession(searchRoots, m.ConversationID)
		model := m.Model
		if model == "" {
			model = m.DesiredModel
		}
		mem := Member{
			Name:               name,
			Role:               m.Role,
			ConversationID:     m.ConversationID,
			SessionPath:        sp,
			State:              m.DesiredState,
			Model:              model,
			DesiredModel:       m.DesiredModel,
			AppliedModel:       m.AppliedModel,
			WorkspaceMode:      m.WorkspaceMode,
			Workspace:          m.Workspace,
			Phase:              m.Phase,
			WakeMode:           m.WakeMode,
			WaitSince:          m.WaitSince,
			LastNudgedSeq:      m.LastNudgedSeq,
			LastParkBlockedSeq: m.LastParkBlockedSeq,
			Killed:             m.Killed,
			LastReadSeq:        m.LastReadSeq,
			LastPostSeq:        lastPost[name],
			AddedBy:            m.AddedBy,
			Task:               plan.Tasks[name],
		}
		if sub, ok := subagents[m.ConversationID]; ok {
			mem.Liveness = strings.ToLower(strings.TrimPrefix(sub.State, "SUBAGENT_STATE_"))
			mem.ParentID = id
			mem.SpawnStep = sub.SpawnStepIndex
			delete(subagents, m.ConversationID)
			if mem.Workspace == "" {
				mem.Workspace = fileURIsToPaths(sub.WorkspaceURIs)
			}
		}
		if mem.Task != "" {
			tasks = append(tasks, cctaskstore.TeamTask{
				ID:      name,
				Subject: mem.Task,
				Owner:   name,
				Status:  strings.ToLower(m.Phase),
			})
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

	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })

	// invoke_subagent creates a descriptor without adding anyone to
	// the board. Its role is a label and can be shared by several calls.
	var extra []Member
	labels := make(map[string]int)
	for _, m := range members {
		labels[m.Name]++
	}
	for _, sub := range subagents {
		labels[sub.SubagentDescriptor.Role]++
	}
	for child, sub := range subagents {
		if child == coordinatorID || child == "" || child == "." || child == ".." || filepath.Base(child) != child {
			continue
		}
		name := sub.SubagentDescriptor.Role
		if name == "" {
			name = child
		} else if labels[name] > 1 {
			name += " (" + child + ")"
		}
		extra = append(extra, Member{
			Name: name, Role: "subagent", SubagentType: sub.SubagentDescriptor.TypeName,
			ParentID: coordinatorID, ConversationID: child, SpawnStep: sub.SpawnStepIndex,
			SessionPath: resolveAntigravitySession(searchRoots, child), Workspace: fileURIsToPaths(sub.WorkspaceURIs),
			Liveness: strings.ToLower(strings.TrimPrefix(sub.State, "SUBAGENT_STATE_")),
		})
	}
	sort.Slice(extra, func(i, j int) bool {
		a, b := extra[i].SpawnStep, extra[j].SpawnStep
		if (a == nil) != (b == nil) {
			return b == nil
		}
		if a != nil && *a != *b {
			return *a < *b
		}
		return extra[i].ConversationID < extra[j].ConversationID
	})
	return &Swarm{
		Subagents:       extra,
		ID:              id,
		Title:           mf.Title,
		Backend:         "antigravity",
		Directory:       brainDir,
		CoordinatorID:   coordinatorID,
		CoordinatorPath: coordinatorPath,
		Workspace:       resolveAntigravityWorkspace(ctx, coordinatorPath, members),
		Goal:            planGoal(plan.Goal),
		Threads:         planThreads(plan),
		CreatedAt:       createdAt,
		UpdatedAt:       updatedAt,
		Members:         members,
		Messages:        msgs,
		BoardHead:       head,
		Tasks:           tasks,
	}, nil
}

// planGoal renders plan.json's goal, which is either a string or an
// object with title and line fields.
func planGoal(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var g struct {
		Title string `json:"title"`
		Line  string `json:"line"`
	}
	if json.Unmarshal(raw, &g) != nil {
		return ""
	}
	switch {
	case g.Title != "" && g.Line != "":
		return g.Title + ": " + g.Line
	case g.Title != "":
		return g.Title
	}
	return g.Line
}

// planThreads normalizes plan.json threads and the older groups form.
func planThreads(p agPlan) []Thread {
	var out []Thread
	for _, t := range append(p.Threads, p.Groups...) {
		title := t.Title
		if title == "" {
			title = t.Name
		}
		members := t.Tasks
		if len(members) == 0 {
			members = t.Members
		}
		out = append(out, Thread{
			ID:      t.ID,
			Title:   title,
			Goal:    t.Goal,
			Status:  t.Status,
			Members: members,
		})
	}
	return out
}

func readAntigravitySubagents(dir string) map[string]agSubagent {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	subs := make(map[string]agSubagent, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var sub agSubagent
		if json.Unmarshal(data, &sub) != nil {
			continue
		}
		if sub.ConversationID == "" {
			sub.ConversationID = strings.TrimSuffix(e.Name(), ".json")
		}
		subs[sub.ConversationID] = sub
	}
	return subs
}

// fileURIsToPaths converts file:// workspace URIs to a comma-separated
// path list, matching the members.json workspace field.
func fileURIsToPaths(uris []string) string {
	var paths []string
	for _, u := range uris {
		if p, ok := strings.CutPrefix(u, "file://"); ok {
			if unescaped, err := url.PathUnescape(p); err == nil {
				p = unescaped
			}
			paths = append(paths, p)
		}
	}
	return strings.Join(paths, ", ")
}

func readAntigravityBoard(path string) ([]Message, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var msgs []Message
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), cc.MaxLineSize)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var bl agBoardLine
		if err := json.Unmarshal([]byte(line), &bl); err != nil {
			return nil, fmt.Errorf("read board %s:%d: %w", path, n, err)
		}
		if bl.Seq <= 0 || bl.Agent == "" {
			return nil, fmt.Errorf("read board %s:%d: missing sequence or agent", path, n)
		}
		m := Message{
			Seq:       bl.Seq,
			Agent:     bl.Agent,
			Text:      bl.Text,
			Kind:      bl.Kind,
			Time:      parseBoardTime(bl.Time),
			RequestID: bl.RequestID,
		}
		m.parseTags()
		msgs = append(msgs, m)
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
	if convID == "" || convID == "." || convID == ".." || filepath.Base(convID) != convID {
		return ""
	}
	for _, root := range brainRoots {
		if root == "" {
			continue
		}
		if p, _ := antigravityread.TranscriptFile(filepath.Join(root, convID)); p != "" {
			return p
		}
	}
	return ""
}

// resolveAntigravityWorkspace returns the coordinator's working directory,
// falling back to the first member workspace recorded by Antigravity.
func resolveAntigravityWorkspace(ctx context.Context, coordinatorPath string, members []Member) string {
	if coordinatorPath != "" {
		if sum, err := cc.SummarizeFile(ctx, coordinatorPath); err == nil && sum.CWD != "" {
			return sum.CWD
		}
	}
	for _, m := range members {
		if m.Workspace != "" {
			ws, _, _ := strings.Cut(m.Workspace, ",")
			return strings.TrimSpace(ws)
		}
	}
	return ""
}
