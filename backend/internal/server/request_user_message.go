package server

import (
	"encoding/json"
	"regexp"
	"strings"
)

// lastUserTextFromChatMessages returns the text of the most recent user
// message in a Chat Completions request. Content may be a plain string or an
// array of typed parts; only text parts are kept.
func lastUserTextFromChatMessages(messages []ChatMessage) string {
	for index := len(messages) - 1; index >= 0; index-- {
		message := messages[index]
		if !strings.EqualFold(message.Role, "user") {
			continue
		}
		if text := userTextFromContent(message.Content); text != "" {
			return text
		}
	}
	return ""
}

// lastUserTextFromResponses returns the text of the most recent user message in
// a Responses API input. The input may be a plain string, a single item, or a
// list of items carrying roles. Only user-authored items count: assistant
// messages, tool results and system instructions are excluded so that history
// sent back by an agent is never mistaken for the user's own message.
func lastUserTextFromResponses(input any) string {
	if text, ok := input.(string); ok {
		return userTextFromContent(text)
	}
	if messages, ok := asAnySlice(input); ok {
		for index := len(messages) - 1; index >= 0; index-- {
			item, ok := normalizedMap(messages[index])
			if !ok {
				continue
			}
			role, _ := item["role"].(string)
			if !strings.EqualFold(role, "user") {
				continue
			}
			if text := userTextFromContent(item); text != "" {
				return text
			}
		}
		// Some Responses clients omit role on plain input-text items. Treat a
		// bare content-bearing item as user input, but never an assistant one.
		for index := len(messages) - 1; index >= 0; index-- {
			item, ok := normalizedMap(messages[index])
			if !ok {
				continue
			}
			role, _ := item["role"].(string)
			if role != "" {
				continue
			}
			if text := userTextFromContent(item); text != "" {
				return text
			}
		}
		return ""
	}
	return userTextFromContent(input)
}

// userContentFromRequestPayload extracts the text of the user's most recent
// message from a decoded gateway request payload. It dispatches on the known
// protocol request shapes and falls back to inspecting the common "messages"
// and "input" JSON keys, so extraction happens from the in-memory request
// rather than from the size-limited audit payload.
func userContentFromRequestPayload(payload any) string {
	switch request := payload.(type) {
	case *ChatCompletionRequest:
		if request != nil {
			return lastUserTextFromChatMessages(request.Messages)
		}
	case ChatCompletionRequest:
		return lastUserTextFromChatMessages(request.Messages)
	case *ResponsesRequest:
		if request != nil {
			return lastUserTextFromResponses(request.Input)
		}
	case ResponsesRequest:
		return lastUserTextFromResponses(request.Input)
	case *anthropicMessagesRequest:
		if request != nil {
			return userTextFromMessagesValue(request.Messages)
		}
	case anthropicMessagesRequest:
		return userTextFromMessagesValue(request.Messages)
	}
	generic, ok := normalizedMap(payload)
	if !ok {
		return ""
	}
	if messages, ok := generic["messages"]; ok {
		if text := userTextFromMessagesValue(messages); text != "" {
			return text
		}
	}
	if input, ok := generic["input"]; ok {
		return userTextFromContent(input)
	}
	return ""
}

// userTextFromMessagesValue scans a generic messages value for the last user
// message, mirroring lastUserTextFromChatMessages for decoded request shapes.
func userTextFromMessagesValue(value any) string {
	messages, ok := asAnySlice(value)
	if !ok {
		return ""
	}
	for index := len(messages) - 1; index >= 0; index-- {
		message, ok := normalizedMap(messages[index])
		if !ok {
			continue
		}
		role, _ := message["role"].(string)
		if !strings.EqualFold(role, "user") {
			continue
		}
		if text := userTextFromContent(message["content"]); text != "" {
			return text
		}
	}
	return ""
}

func asAnySlice(value any) ([]any, bool) {
	switch typed := value.(type) {
	case []any:
		return typed, true
	case []ChatMessage:
		result := make([]any, 0, len(typed))
		for _, message := range typed {
			result = append(result, map[string]any{"role": message.Role, "content": message.Content})
		}
		return result, true
	case json.RawMessage:
		var decoded []any
		if json.Unmarshal(typed, &decoded) == nil {
			return decoded, true
		}
	}
	return nil, false
}

var (
	systemReminderBlock = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	userInputBlock      = regexp.MustCompile(`(?s)<user_input>(.*?)</user_input>`)
)

// stripInjectedContext removes IDE/agent-injected context from a user message so
// only the text the user actually typed is persisted. When a <user_input> block
// is present its content is the authoritative body; otherwise every
// <system-reminder> block is dropped and the remaining text is kept. Messages
// without any injected markers are returned unchanged.
func stripInjectedContext(text string) string {
	if !strings.Contains(text, "<system-reminder>") && !strings.Contains(text, "<user_input>") {
		return text
	}
	if matches := userInputBlock.FindAllStringSubmatch(text, -1); len(matches) > 0 {
		bodies := make([]string, 0, len(matches))
		for _, match := range matches {
			if body := strings.TrimSpace(match[1]); body != "" {
				bodies = append(bodies, body)
			}
		}
		if len(bodies) > 0 {
			return strings.Join(bodies, "\n")
		}
	}
	stripped := systemReminderBlock.ReplaceAllString(text, "")
	stripped = userInputBlock.ReplaceAllString(stripped, "$1")
	return strings.TrimSpace(stripped)
}

// userTextFromContent flattens every textual fragment of a message content
// value. It accepts plain strings, typed content-part arrays and the raw JSON
// forms used by the Responses API, and ignores non-text parts such as images.
func userTextFromContent(value any) string {
	var parts []string
	collectUserText(value, &parts, 0)
	return stripInjectedContext(strings.Join(parts, "\n"))
}

func collectUserText(value any, parts *[]string, depth int) {
	if value == nil || depth > 6 {
		return
	}
	switch typed := value.(type) {
	case string:
		if text := strings.TrimSpace(typed); text != "" {
			*parts = append(*parts, text)
		}
	case json.RawMessage:
		var decoded any
		if json.Unmarshal(typed, &decoded) == nil {
			collectUserText(decoded, parts, depth+1)
		}
	case map[string]any:
		if kind, _ := typed["type"].(string); kind != "" && kind != "text" && kind != "input_text" && kind != "message" && kind != "input_message" {
			return
		}
		if text, ok := typed["text"].(string); ok {
			collectUserText(text, parts, depth+1)
		}
		if content, ok := typed["content"]; ok {
			collectUserText(content, parts, depth+1)
		}
	case []any:
		for _, item := range typed {
			collectUserText(item, parts, depth+1)
		}
	case []map[string]any:
		for _, item := range typed {
			collectUserText(item, parts, depth+1)
		}
	case []ChatMessage:
		for _, item := range typed {
			collectUserText(item.Content, parts, depth+1)
		}
	}
}

func normalizedMap(value any) (map[string]any, bool) {
	switch typed := value.(type) {
	case map[string]any:
		return typed, true
	case json.RawMessage:
		var decoded map[string]any
		if json.Unmarshal(typed, &decoded) == nil {
			return decoded, true
		}
	}
	return nil, false
}
