package cc

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

func TestOTLPSnapshot(t *testing.T) {
	const batch = `{"resourceSpans":[{"scopeSpans":[{"spans":[{
		"traceId":"11111111111111111111111111111111","spanId":"2222222222222222",
		"name":"chat synthetic","attributes":[
			{"key":"gen_ai.operation.name","value":{"stringValue":"chat"}},
			{"key":"gen_ai.conversation.id","value":{"stringValue":"test-conversation"}},
			{"key":"gen_ai.response.id","value":{"stringValue":"%s"}},
			{"key":"gen_ai.usage.input_tokens","value":{"intValue":"8"}}
		]}]}]}]}`
	path := filepath.Join(t.TempDir(), "trace.otlp.json")
	tail, err := NewTail(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "revised"} {
		data := fmt.Sprintf(batch, id)
		writeTestFile(t, path, data)
		ctx := t.Context()
		got, err := ReadFile(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].SessionID != "test-conversation" || got[0].Message == nil || got[0].Message.ID != id {
			t.Fatalf("ReadFile = %+v, want one assistant with message ID %q", got, id)
		}
		entries, offset, partial, err := ReadFileWithOffset(ctx, path)
		if err != nil || !reflect.DeepEqual(entries, got) || offset != int64(len(data)) || partial != nil {
			t.Fatalf("ReadFileWithOffset = (%+v, %d, %+v, %v)", entries, offset, partial, err)
		}
		if _, _, _, err := ReadFileFrom(ctx, path, offset); !errors.Is(err, ErrTailInvalid) {
			t.Fatalf("ReadFileFrom at %d: got %v, want ErrTailInvalid", offset, err)
		}
		wantSummary := Summarize(path, got)
		sum, err := SummarizeFile(ctx, path)
		if err != nil || !reflect.DeepEqual(sum, wantSummary) {
			t.Fatalf("SummarizeFile = (%+v, %v), want %+v", sum, err, wantSummary)
		}
		update, err := tail.Poll(ctx)
		if err != nil || !update.Replace || !reflect.DeepEqual(update.Entries, got) || !reflect.DeepEqual(update.Summary, sum) {
			t.Fatalf("Poll = (%+v, %v), want replacement snapshot", update, err)
		}
	}
}
