#!/bin/sh
# Refresh the layout schemas and conformance examples from the same revision.
set -eu
rev=$1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
curl -fsSL "https://codeload.github.com/dosu-ai/seshi/tar.gz/$rev" -o "$work/seshi.tar.gz"
tar -xzf "$work/seshi.tar.gz" -C "$work" "seshi-$rev/spec/schemas" "seshi-$rev/spec/testdata" \
	"seshi-$rev/integrations/claude-code/testdata" "seshi-$rev/LICENSE"
src=$work/seshi-$rev
mkdir -p testdata
for dir in objects records goldens; do
	rm -rf "testdata/$dir"
	cp -R "$src/spec/testdata/$dir" testdata/
done
claude="$src/integrations/claude-code/testdata"
mkdir -p testdata/claudecode/transcripts testdata/claudecode/goldens
for name in basic compaction queued-input task-notification usage; do
	cp "$claude/transcripts/claude-$name.claude-code.jsonl" testdata/claudecode/transcripts/
	cp "$claude/goldens/claude-$name.records.json" "$claude/goldens/claude-$name.expected.json" testdata/claudecode/goldens/
done
rm -rf schemas
cp -R "$src/spec/schemas" schemas
cp "$src/LICENSE" testdata/LICENSE
cp "$src/LICENSE" schemas/LICENSE
