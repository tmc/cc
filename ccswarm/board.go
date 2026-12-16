package ccswarm

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A brief starts with its addressee. The rest is an assignment and
// often contains examples of messages to other members.
var boardTags = regexp.MustCompile(`(?:^|[^[:alnum:]_])@([[:alnum:]_-]+)|\[([[:alpha:]][[:alnum:]_-]*)\]|#([0-9]+)\b`)

func (m *Message) parseTags() {
	text := m.Text
	if m.Kind == "brief" {
		text, _, _ = strings.Cut(strings.TrimSpace(text), " ")
	}
	for _, match := range boardTags.FindAllStringSubmatch(text, -1) {
		switch {
		case match[1] != "":
			if !slices.Contains(m.Mentions, match[1]) {
				m.Mentions = append(m.Mentions, match[1])
			}
		case match[2] != "":
			if !slices.Contains(m.Tags, match[2]) {
				m.Tags = append(m.Tags, match[2])
			}
		case match[3] != "":
			if n, err := strconv.Atoi(match[3]); err == nil {
				m.SeqTags = append(m.SeqTags, n)
			}
		}
	}
}
