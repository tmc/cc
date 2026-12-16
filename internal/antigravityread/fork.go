package antigravityread

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/tmc/cc/internal/ccmodel"
)

type fork struct {
	source string
	at     time.Time
}

// A swarm add with a fork argument copies an older worker's entire
// transcript. The copy changes some paths in the system messages, so
// byte comparisons of the two files cannot identify the shared prefix.
// Require both the request and an acknowledgment naming the new ID.
func readForks(dir string, names map[string]string) map[string]fork {
	path, _ := TranscriptFile(dir)
	f, err := OpenTranscript(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	ids := make(map[string]string)
	for id, name := range names {
		ids[name] = id
	}
	forks := make(map[string]fork)
	var pending map[string]string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, ccmodel.InitialBufferSize), ccmodel.MaxLineSize)
	for sc.Scan() {
		if len(pending) == 0 && !bytes.Contains(sc.Bytes(), []byte(`"fork"`)) {
			continue
		}
		var step agStep
		if json.Unmarshal(sc.Bytes(), &step) != nil || step.Source != "MODEL" {
			continue
		}
		switch step.Type {
		case "PLANNER_RESPONSE":
			pending = make(map[string]string)
			for _, c := range step.ToolCalls {
				if c.Name != "swarm" {
					continue
				}
				input := c.Args
				if compactTranscript(path) {
					input = decodeArgValues(input)
				}
				var req struct{ Action, Fork, Name string }
				if json.Unmarshal(input, &req) == nil && req.Action == "add" && ids[req.Fork] != "" && req.Name != req.Fork {
					pending[req.Name] = ids[req.Fork]
				}
			}
		case "GENERIC":
			if step.Status != "DONE" {
				continue
			}
			var result struct {
				Name, Status string
				ID           string `json:"conversation_id"`
			}
			if json.Unmarshal([]byte(ResultBody(step.Content)), &result) != nil ||
				result.Status != "added" || pending[result.Name] == "" || ids[result.Name] != result.ID || result.ID == "" {
				continue
			}
			forks[result.ID] = fork{pending[result.Name], parseTime(step.CreatedAt)}
			delete(pending, result.Name)
		}
	}
	return forks
}

// ResultBody strips the display timestamps on a generic tool result.
func ResultBody(body string) string {
	body = strings.TrimSpace(body)
	for strings.HasPrefix(body, "Created At:") || strings.HasPrefix(body, "Completed At:") || strings.HasPrefix(body, "Duration:") {
		_, body, _ = strings.Cut(body, "\n")
		body = strings.TrimSpace(body)
	}
	return body
}
