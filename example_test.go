package cc_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tmc/cc"
)

func ExampleNewReader() {
	const jsonl = `{"type":"user","sessionId":"s1","uuid":"u1","message":{"role":"user","content":"hello"}}
{"type":"assistant","sessionId":"s1","uuid":"u2","message":{"role":"assistant","content":[{"type":"text","text":"hi there"}]}}
`
	r := cc.NewReader(context.Background(), strings.NewReader(jsonl))
	for r.Next() {
		e := r.Entry()
		fmt.Println(e.Type, e.UUID)
	}
	if err := r.Err(); err != nil {
		fmt.Println("err:", err)
	}
	// Output:
	// user u1
	// assistant u2
}

func ExampleExtractText() {
	const content = `[{"type":"text","text":"hello   world"}]`
	fmt.Println(cc.ExtractText([]byte(content)))
	// Output: hello world
}

func ExampleSummarize() {
	const jsonl = `{"type":"user","sessionId":"s1","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"do the thing"}]}}
{"type":"assistant","sessionId":"s1","uuid":"u2","message":{"role":"assistant","model":"claude","content":[{"type":"text","text":"ok"}]}}
`
	entries, err := cc.ReadAll(context.Background(), strings.NewReader(jsonl))
	if err != nil {
		fmt.Println("err:", err)
		return
	}
	s := cc.Summarize("example.jsonl", entries)
	fmt.Println(s.SessionID, s.UserMessages, s.AsstMessages, s.FirstPrompt)
	// Output: s1 1 1 do the thing
}

func ExampleClassify() {
	fmt.Println(cc.Classify(cc.Entry{Origin: "human"}))
	fmt.Println(cc.Classify(cc.Entry{Origin: "auto-continuation"}))
	// Output:
	// human
	// system
}

func ExampleClassificationRules() {
	rules := append([]cc.ClassificationRule{func(e cc.Entry) string {
		if e.Content == "consumer event" {
			return "peer"
		}
		return ""
	}}, cc.ClassificationRules()...)
	for _, rule := range rules {
		if kind := rule(cc.Entry{Content: "consumer event"}); kind != "" {
			fmt.Println(kind)
			break
		}
	}
	// Output: peer
}

func ExampleClassificationRule() {
	var rule cc.ClassificationRule = func(e cc.Entry) string {
		if e.Content == "consumer event" {
			return "peer"
		}
		return ""
	}
	fmt.Println(rule(cc.Entry{Content: "consumer event"}))
	// Output: peer
}

func ExampleNewestRateLimits() {
	sample := cc.NewestRateLimits([]cc.Entry{{RateLimits: &cc.RateLimits{
		Primary: &cc.RateLimit{UsedPercent: 25, WindowMinutes: 300},
	}}})
	fmt.Println(sample.Primary.UsedPercent)
	// Output: 25
}

func ExampleRateLimits() {
	limits := cc.RateLimits{Primary: &cc.RateLimit{UsedPercent: 25, WindowMinutes: 300}}
	fmt.Println(limits.Primary.WindowMinutes)
	// Output: 300
}

func ExampleRateLimit() {
	limit := cc.RateLimit{UsedPercent: 25, WindowMinutes: 300, ResetsAt: 1790000000}
	fmt.Println(limit.UsedPercent, limit.WindowMinutes)
	// Output: 25 300
}

func ExampleSubagent() {
	child := cc.Subagent{ParentSessionID: "parent", AgentID: "child", ToolUseID: "tool1"}
	fmt.Println(child.ParentSessionID, child.AgentID, child.ToolUseID)
	// Output: parent child tool1
}

func ExampleSubagents() {
	children, err := cc.Subagents(context.Background(), "testdata/subagent-parent.jsonl")
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, child := range children {
		fmt.Println(child.AgentID, child.ToolUseID)
	}
	// Output: reviewer tool1
}

func ExampleContentBlock_BashWorkdir() {
	block := cc.ContentBlock{Type: "tool_use", Name: "Bash", Input: []byte(`{"command":"pwd","workdir":"/repo"}`)}
	fmt.Println(block.BashWorkdir())
	// Output: /repo
}

func ExampleApplyPatchPaths() {
	for _, path := range cc.ApplyPatchPaths("*** Update File: old.go\n*** Move to: new.go") {
		fmt.Println(path)
	}
	// Output:
	// old.go
	// new.go
}

func ExampleForgetCachedSessions() {
	restore := exampleCacheHome()
	defer restore()
	err := cc.ForgetCachedSessions(filepath.Join(os.Getenv("HOME"), "session.jsonl"))
	fmt.Println(err)
	// Output: <nil>
}

func ExampleRedactSessionCache() {
	restore := exampleCacheHome()
	defer restore()
	fmt.Println(cc.RedactSessionCache())
	// Output: <nil>
}

// Give the examples their own cache.
func exampleCacheHome() func() {
	dir, err := os.MkdirTemp("", "cc-cache-example")
	if err != nil {
		panic(err)
	}
	restore := func() { os.RemoveAll(dir) }
	for k, v := range map[string]string{"HOME": dir, "XDG_CACHE_HOME": dir, "CC_INDEX_REDACT": "true"} {
		old, ok := os.LookupEnv(k)
		if err := os.Setenv(k, v); err != nil {
			panic(err)
		}
		next := restore
		restore = func() {
			if ok {
				os.Setenv(k, old)
			} else {
				os.Unsetenv(k)
			}
			next()
		}
	}
	return restore
}

func ExampleContentBlock_InputPath() {
	b := cc.ContentBlock{Name: "View", Input: []byte(`{"Path":"main.go","StartLine":1}`)}
	fmt.Println(b.InputPath())
	// Output: main.go
}

func ExampleContentBlock_WriteContent() {
	b := cc.ContentBlock{Name: "Write", Input: []byte(`{"Path":"a.go","Content":"package a"}`)}
	fmt.Println(b.InputPath(), b.WriteContent())
	// Output: a.go package a
}

func ExampleTextEdit() {
	edit := cc.TextEdit{Old: "first", New: "second"}
	fmt.Println(strings.Replace("first line", edit.Old, edit.New, 1))
	// Output: second line
}

func ExampleContentBlock_TextEdits() {
	b := cc.ContentBlock{Name: "Edit", Input: []byte(`{"Edits":[{"Target":"one","Replacement":"two"},{"Target":"a","Replacement":"b"}]}`)}
	for _, e := range b.TextEdits() {
		fmt.Println(e.Old, "->", e.New)
	}
	// Output:
	// one -> two
	// a -> b
}

func ExampleAntigravityStep() {
	entries, err := cc.ReadAll(context.Background(), strings.NewReader(`{"step_index":42,"type":"PLANNER_RESPONSE","model":"b","status":"DONE"}`))
	if err != nil {
		fmt.Println(err)
		return
	}
	step := entries[0].Antigravity
	fmt.Println(step.StepIndex, step.Status, entries[0].Message.Model)
	// Output: 42 DONE b
}

func ExampleContentBlock_PatchText() {
	b := cc.ContentBlock{Name: "apply_patch", Input: []byte(`{"input":"*** Update File: a.go\n"}`)}
	fmt.Println(cc.ApplyPatchPaths(b.PatchText()))
	// Output: [a.go]
}

func ExampleOwnEntries() {
	entries := []cc.Entry{
		{SessionID: "worker", Subtype: "session_meta"},
		{SessionID: "parent", Inherited: true},
		{SessionID: "worker", Type: "assistant"},
	}
	for _, e := range cc.OwnEntries(entries) {
		fmt.Println(e.SessionID)
	}
	// Output:
	// worker
	// worker
}
