package main

import "testing"

func TestParseNote(t *testing.T) {
	tests := []struct {
		name string
		text string
		want Note
		ok   bool
	}{
		{
			name: "claude-teammate",
			text: "commit 6ca68165e7 2026-11-22T16:23:59-08:00\nagent: claude-code 2.1.322 model: claude-opus-5-5 lane: sass-tables\ntty: none pid: 24260 iterm: w0t0p10:E349EC8F-93A5-4F00-9953-ED0BB7CD4B51\nsession=980bc1e2-17f8-471a-848f-68f0065b0c92\n",
			want: Note{ITerm: "E349EC8F-93A5-4F00-9953-ED0BB7CD4B51", Session: "980bc1e2-17f8-471a-848f-68f0065b0c92", Model: "claude-opus-5-5", Agent: "claude-code 2.1.322"},
			ok:   true,
		},
		{
			name: "session-id-is-iterm",
			text: "commit: 000b0f26\nsession_id: w4t0p20:9980FF84-BD51-4FCA-85B8-3DDBFC0B3EE9\nagent: Antigravity\nmodel: gemini\n",
			want: Note{ITerm: "9980FF84-BD51-4FCA-85B8-3DDBFC0B3EE9", Model: "gemini", Agent: "Antigravity"},
			ok:   true,
		},
		{
			name: "lowercase-iterm-key",
			text: "commit: 69041f09\nmodel: gemini-3.1-pro\niterm_session_id: w0t5p0:7d34f83b-05e6-4631-a9b1-69b9fb3c14ac\n",
			want: Note{ITerm: "7D34F83B-05E6-4631-A9B1-69B9FB3C14AC", Model: "gemini-3.1-pro"},
			ok:   true,
		},
		{
			name: "no-session",
			text: "Commit: 0000aa96\nAgent: Antigravity swarm worker\ntty: /dev/ttys196\n",
			ok:   false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseNote(tt.text)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if ok && got != tt.want {
				t.Errorf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestParseIt2(t *testing.T) {
	data := []byte(`[
	{"SessionID":"5e9ad874-7198-4aac-8467-1030ea085131","SessionName":"lead (claude -r c4655181-505c-48b7-b9ae-1434ee08dd5d)","WorkingDirectory":"/w/lib","harness":"claude","agent_state":"idle","is_agent":true},
	{"SessionID":"AAAAAAAA-0000-0000-0000-000000000000","SessionName":"zsh","harness":"","agent_state":"unknown","is_agent":false},
	{"SessionID":"BBBBBBBB-0000-0000-0000-000000000000","SessionName":"codex","harness":"codex","agent_state":"unknown","is_agent":true,"conversation_id":"0D1E2F30-0000-0000-0000-000000000000"}
	]`)
	panes, total, err := parseIt2(data)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(panes) != 2 {
		t.Fatalf("got %d agent panes of %d, want 2 of 3", len(panes), total)
	}
	if p := panes[0]; p.ID != "5E9AD874-7198-4AAC-8467-1030EA085131" || p.Conversation != "c4655181-505c-48b7-b9ae-1434ee08dd5d" || p.Short() != "5E9AD874" {
		t.Errorf("pane 0 = %+v", p)
	}
	if p := panes[1]; p.Conversation != "0d1e2f30-0000-0000-0000-000000000000" {
		t.Errorf("pane 1 conversation = %q", p.Conversation)
	}
}

func TestTranscriptIDs(t *testing.T) {
	m := transcriptIDs([]string{
		"/h/.claude/projects/-w-lib/980bc1e2-17f8-471a-848f-68f0065b0c92.jsonl",
		"/h/.codex/sessions/2026/11/28/rollout-2026-11-28T10-00-00-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl",
		"/h/notes.txt",
	})
	if len(m) != 2 || m["980bc1e2-17f8-471a-848f-68f0065b0c92"] == "" || m["0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"] == "" {
		t.Errorf("transcriptIDs = %v", m)
	}
}
