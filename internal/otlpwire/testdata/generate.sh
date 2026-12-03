#!/bin/sh
# Generate the synthetic OTLP/JSON fixture with the OpenTelemetry Collector.
# A disposable module keeps the Collector's dependencies out of cc.
set -eu
dest=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
export GOWORK=off
go mod init fixture
go get go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp@v1.65.0
cat >main.go <<'GO'
package main

import (
	"bytes"
	"encoding/json"
	"log"
	"os"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

func main() {
	req := ptraceotlp.NewExportRequest()
	rs := req.Traces().ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "fixture")
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("test")
	span := ss.Spans().AppendEmpty()
	span.SetTraceID(pcommon.TraceID{0: 0xab, 15: 0x98})
	span.SetSpanID(pcommon.SpanID{0: 0x10, 7: 0xff})
	span.SetParentSpanID(pcommon.SpanID{0: 0x10, 7: 0xee})
	span.SetName("chat example")
	span.SetKind(ptrace.SpanKindClient)
	span.SetStartTimestamp(1710000000000000001)
	span.SetEndTimestamp(1710000000000000009)

	attrs := span.Attributes()
	attrs.PutInt("count", 9007199254740993)
	attrs.PutStr("empty", "")
	attrs.PutEmptyBytes("octets").FromRaw([]byte{0xfb, 0xff})
	msg := attrs.PutEmptySlice("gen_ai.input.messages").AppendEmpty().SetEmptyMap()
	msg.PutStr("role", "user")
	part := msg.PutEmptySlice("parts").AppendEmpty().SetEmptyMap()
	part.PutStr("type", "text")
	part.PutStr("content", "hello")

	event := span.Events().AppendEmpty()
	event.SetTimestamp(1710000000000000002)
	event.SetName("test.event")
	event.Attributes().PutBool("flag", false)
	link := span.Links().AppendEmpty()
	link.SetTraceID(span.TraceID())
	link.SetSpanID(span.ParentSpanID())
	link.Attributes().PutDouble("weight", 1.5)
	span.Status().SetCode(ptrace.StatusCodeError)
	span.Status().SetMessage("fixture error")

	wire, err := req.MarshalJSON()
	if err != nil {
		log.Fatal(err)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, wire, "", "  "); err != nil {
		log.Fatal(err)
	}
	pretty.WriteByte('\n')
	if err := os.WriteFile("request.json", pretty.Bytes(), 0644); err != nil {
		log.Fatal(err)
	}
}
GO
go run .
cp request.json "$dest/request.json"
