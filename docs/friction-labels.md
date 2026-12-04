# Labelling session friction

Keep hand labels outside the repository, for example in
`~/tmp/cc/friction-labels/labels.jsonl`. The labels contain only identifiers
and decisions. Keep the sampled transcripts fixed through labelling and scoring.

## Choose and label whole sessions

Sample Claude Code and Codex separately. Have someone other than the labeller
select the sessions, including at least a third with zero detected friction.
Keep the labeller blind to detector output, including which sessions scored zero.
Review all the calls, human prompts and system events in each session, including
its indexed sidechains. Use a local transcript rendering such as `cccat`.

Write one JSON object per line. Copy the full cass `session_id` from
`hits[].session_id` in `cass -json search` output. The indexed harness supplies
the report group. A tool label uses `tool_use_id` from the call. An entry
label uses the entry's `entry_uuid`. When the harness omits the identifier,
use `entry:N` for an entry, or `entry:N/tool:M` for a call. N is the
one-based position in the extractor's normalized entry stream, including
metadata entries. M is the one-based position among all content blocks in
that entry.

```jsonl
{"session_id":"synthetic-a","tool_use_id":"call-1","signals":["failed","recovery"]}
{"session_id":"synthetic-a","tool_use_id":"call-2","signals":["ok","retry"]}
{"session_id":"synthetic-a","entry_uuid":"prompt-1","signals":["correction_heuristic"]}
{"session_id":"synthetic-a","entry_uuid":"prompt-2","signals":[]}
```

Give every call exactly one outcome. Use `interrupted` if execution was
interrupted, `denied` if approval, a hook or a policy blocked it, `failed` if
execution returned an error, `unanswered` if the transcript ends without a
result, and `ok` for a successful result. Within the same agent, mark a `retry`
on a call that repeats the tool and input of a failure in the previous three
calls. Mark `recovery` on the original failed call if the same tool succeeds
within the following three calls.

Use `interrupt` on an actual user interrupt entry, `compaction` on a context
compaction boundary and `api_error` on an API error or model refusal. Judge
the intent of each real user prompt following an assistant response. Label a
redirect or correction `correction_heuristic`, even when the user expresses it
indirectly. Record other user prompts with `"signals":[]`. A session with
no calls, prompts or positive signals can have a single
`{"session_id":"synthetic-empty","signals":[]}` row.

## Score the labels

```sh
cass index -friction
cass friction -validate ~/tmp/cc/friction-labels/labels.jsonl
cass friction -format ndjson -validate ~/tmp/cc/friction-labels/labels.jsonl
```

Scoring uses all indexed predictions in each labelled session. An unlabelled
prediction counts as a false positive. A positive label without a prediction
counts as a false negative, including when the indexed session contains zero
events. An unknown or unmeasured session, or an ambiguous identifier, produces
an error. Sessions outside the label file have no effect.

Each harness and signal gets a true-positive, false-positive and false-negative
count. Precision is TP/(TP+FP) and recall is TP/(TP+FN). A zero denominator
means the rate is undefined. Fewer than 20 labelled positives (TP+FN) yields
`not validated`. At 20 or more, `scored` indicates sufficient support to
inspect the rates. A high error rate can still make a signal unsuitable.
