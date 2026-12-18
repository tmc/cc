package cc

// A Codex worker with forked context starts with its own session_meta,
// then a copy starting with the parent's session_meta. The copy can include
// complete turns and even a call to spawn the worker itself. All those
// rows are stamped with the time of the fork. The first settings event
// for the new thread marks the return to that thread.
type codexFork struct {
	thread, parent string
	copying        bool
}

func (f *codexFork) mark(e *Entry) {
	switch e.Subtype {
	case "session_meta":
		if f.parent != "" && e.SessionID == f.parent {
			f.copying = true
		} else {
			*f = codexFork{}
			if e.ThreadSource != "" && e.SessionID != "" && e.ForkedFromID != "" {
				f.thread, f.parent = e.SessionID, e.ForkedFromID
			}
		}
	case "thread_settings_applied", "token_usage_record":
		if f.thread != "" && e.SessionID == f.thread {
			*f = codexFork{}
		}
	}
	e.Inherited = f.copying
}

// OwnEntries returns entries without recorded copies of parent history.
// The session header remains. Use [ReadFile] directly to inspect the copies.
// The result can share storage with entries.
func OwnEntries(entries []Entry) []Entry {
	for i, e := range entries {
		if e.Inherited {
			j := i + 1
			for j < len(entries) && entries[j].Inherited {
				j++
			}
			out := make([]Entry, i, i+len(entries)-j)
			copy(out, entries[:i])
			for _, e := range entries[j:] {
				if !e.Inherited {
					out = append(out, e)
				}
			}
			return out
		}
	}
	return entries
}
