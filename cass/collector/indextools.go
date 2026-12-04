package collector

import (
	"encoding/json"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/indexredact"
)

// indexToolBlock applies the same call/result matching used for cc entries to
// collectors that project native tool events directly into searchable text.
func indexToolBlock(t *ccredact.Transcript, b cc.ContentBlock) (cc.ContentBlock, error) {
	if t == nil {
		return b, nil
	}
	content, err := json.Marshal([]cc.ContentBlock{b})
	if err != nil {
		return cc.ContentBlock{}, err
	}
	entry, err := indexredact.Entry(t, cc.Entry{Message: &cc.Message{Content: content}})
	if err != nil {
		return cc.ContentBlock{}, err
	}
	var blocks [1]cc.ContentBlock
	if err := json.Unmarshal(entry.Message.Content, &blocks); err != nil {
		return cc.ContentBlock{}, err
	}
	return blocks[0], nil
}
