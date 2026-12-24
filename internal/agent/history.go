package agent

import (
	"encoding/json"
	"strings"

	"github.com/Israel-Laguan/agenth/internal/llm"
	"github.com/Israel-Laguan/agenth/internal/tools"
)

// size is about how many bytes the next request has.
func (s *Session) size() int {
	size := jsonSize(toolDefs(s.tools.List))
	for _, m := range s.messages {
		size += jsonSize(m)
	}
	return size
}

// shrink makes a history over limit bytes shorter, and reports whether it did.
// It removes the oldest tool results, and only if that is not enough cuts those
// of the latest turn. It goes well below the limit, so it does not run again on
// every turn.
// shortcut: only tool results shrink, so a very long run can still outgrow the
// model; summarize old turns when tasks hit that.
func (s *Session) shrink(limit int) (changed bool) {
	size := s.size()
	if limit <= 0 || size <= limit {
		return false
	}
	latest := 0 // the latest turn starts at the last assistant message
	for i, m := range s.messages {
		if m.Role == "assistant" {
			latest = i
		}
	}
	replace := func(m *llm.Message, text string) {
		size -= jsonSize(m)
		m.Content = &text
		size += jsonSize(m)
		changed = true
	}
	for i := range s.messages[:latest] {
		m := &s.messages[i]
		if m.Role != "tool" || len(*m.Content) <= len(trimmedResult) {
			continue
		}
		replace(m, trimmedResult)
		if size <= limit*3/4 {
			return changed
		}
	}
	if size <= limit {
		return changed
	}
	var results []*llm.Message
	total := 0
	for i := range s.messages[latest:] {
		if m := &s.messages[latest+i]; m.Role == "tool" {
			results = append(results, m)
			total += jsonSize(m)
		}
	}
	for _, m := range results {
		text := *m.Content
		// An even share of the room the rest leaves, less what JSON adds.
		keep := (limit*3/4 - (size - total)) / len(results)
		keep = max(keep*len(text)/jsonSize(m), minResult)
		if len(text) <= keep+len(cutResult) {
			continue
		}
		before := jsonSize(m)
		replace(m, strings.ToValidUTF8(text[:keep/2], "")+cutResult+strings.ToValidUTF8(text[len(text)-keep/2:], ""))
		total -= before - jsonSize(m)
	}
	return changed
}

func jsonSize(v any) int {
	data, _ := json.Marshal(v) // everything here was already sent as JSON
	return len(data)
}

// toolDefs describes tools the way the model API wants them.
func toolDefs(list []tools.Tool) []any {
	defs := make([]any, len(list))
	for i, t := range list {
		defs[i] = map[string]any{"type": "function", "function": map[string]any{
			"name": t.Name, "description": t.Description, "parameters": t.Schema,
		}}
	}
	return defs
}
