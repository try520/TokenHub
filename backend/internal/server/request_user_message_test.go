package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRecordRequestUserMessageDeduplicatesByContent(t *testing.T) {
	store := NewMemoryStore()
	record := func(requestID, content, user string) {
		store.RecordRequestUserMessage(RequestUserMessage{
			RequestID:      requestID,
			UserContent:    content,
			AttributedUser: user,
			CreatedAt:      time.Now().UTC(),
		})
	}

	record("req-1", "same question", "alice")
	record("req-2", "same question", "alice")
	record("req-3", "same question", "bob")
	record("req-4", "different question", "alice")

	got := store.ListRequestUserMessages([]string{"req-1", "req-2", "req-3", "req-4"})
	if len(got) != 3 {
		t.Fatalf("stored %d messages, want 3 (dedup identical content per sender): %+v", len(got), got)
	}
	if _, ok := got["req-1"]; !ok {
		t.Fatal("first identical message was not kept")
	}
	if _, ok := got["req-2"]; ok {
		t.Fatal("duplicate message from the same sender was stored")
	}
	if _, ok := got["req-3"]; !ok {
		t.Fatal("same content from a different sender should be kept")
	}
	if _, ok := got["req-4"]; !ok {
		t.Fatal("different content should be kept")
	}
}

func TestRecordRequestUserMessageSkipsShortContent(t *testing.T) {
	store := NewMemoryStore()
	record := func(requestID, content string) {
		store.RecordRequestUserMessage(RequestUserMessage{
			RequestID:   requestID,
			UserContent: content,
		})
	}

	record("short-1", "hi")     // 2 chars
	record("short-2", "abcd")   // 4 chars
	record("short-3", "    ")   // blank
	record("ok-1", "12345")     // 5 chars exactly
	record("ok-2", "你好世界好")     // 6 runes
	record("ok-3", "  hello  ") // trimmed to 5 chars

	got := store.ListRequestUserMessages([]string{"short-1", "short-2", "short-3", "ok-1", "ok-2", "ok-3"})
	if len(got) != 3 {
		t.Fatalf("stored %d messages, want 3 (content >= 5 runes): %+v", len(got), got)
	}
	for _, id := range []string{"short-1", "short-2", "short-3"} {
		if _, ok := got[id]; ok {
			t.Fatalf("short content %s should not be stored", id)
		}
	}
	for _, id := range []string{"ok-1", "ok-2", "ok-3"} {
		if _, ok := got[id]; !ok {
			t.Fatalf("content %s should be stored", id)
		}
	}
}

func TestLargeContextUserMessagePersistedAndEnriched(t *testing.T) {
	store := NewMemoryStore()
	if err := SeedDemoData(store); err != nil {
		t.Fatal(err)
	}
	app := New(store).Handler()

	before := make(map[string]bool)
	for _, log := range store.ListRequestLogs() {
		before[log.RequestID] = true
	}

	const userText = "DISTINCTIVE_USER_TEXT_capital_is_Paris_9f3a"
	// This context is well beyond the 64 KiB audit scan budget, so the audit
	// payload is replaced with the omission marker. The user message must still
	// be captured from the in-memory request.
	largeContext := strings.Repeat("filler context token ", 5000)
	chatPayload := map[string]any{
		"model": "gpt-4.1-mini",
		"messages": []map[string]any{
			{"role": "system", "content": largeContext},
			{"role": "user", "content": userText},
		},
	}
	resp := doJSON(t, app, http.MethodPost, "/v1/chat/completions", chatPayload, "thk_demo_local")
	if resp.Code != http.StatusOK {
		t.Fatalf("expected chat 200, got %d: %s", resp.Code, resp.Body)
	}

	var requestID string
	for _, log := range store.ListRequestLogs() {
		if !before[log.RequestID] {
			requestID = log.RequestID
			break
		}
	}
	if requestID == "" {
		t.Fatal("no new request log was recorded")
	}

	// The source-captured user message is stored independently of the audit body.
	messages := store.ListRequestUserMessages([]string{requestID})
	message, ok := messages[requestID]
	if !ok {
		t.Fatal("user message was not persisted for the request")
	}
	if message.UserContent != userText {
		t.Fatalf("persisted user_content = %q, want %q", message.UserContent, userText)
	}

	// The audit payload is still omitted exactly as before; that behavior is
	// intentionally left unchanged.
	detail, err := store.GetRequestDetail(requestID)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := detail["payload"].(RequestPayloadLog)
	if !strings.Contains(payload.RequestBody, "payload_exceeds_audit_limit") {
		t.Fatalf("expected audit omission marker, got %q", payload.RequestBody)
	}

	// The admin request-log page exposes the five requested columns after
	// enrichment, even though the audit body was omitted.
	list := doJSON(t, app, http.MethodGet, "/api/admin/audit/requests?page=1&page_size=100&status=all", nil, "dev_admin_token")
	if list.Code != http.StatusOK {
		t.Fatalf("expected admin 200, got %d: %s", list.Code, list.Body)
	}
	var page RequestLogPage
	if err := json.Unmarshal([]byte(list.Body), &page); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, log := range page.Data {
		if log.RequestID != requestID {
			continue
		}
		found = true
		if log.UserContent != userText {
			t.Fatalf("API user_content = %q, want %q", log.UserContent, userText)
		}
		if log.TeamName == "" {
			t.Fatal("API team_name is empty")
		}
		if log.ModelName != "gpt-4.1-mini" {
			t.Fatalf("API model = %q, want gpt-4.1-mini", log.ModelName)
		}
		break
	}
	if !found {
		t.Fatal("new request not present in the admin audit page")
	}
}

func TestQueryRequestUserMessagesOnlyReadsUserMessageTable(t *testing.T) {
	store := NewMemoryStore()

	// A request_logs row with no matching user message must never appear in
	// the audit table, because the table is sourced only from
	// request_user_messages.
	if err := store.db.Create(&RequestLog{
		ID:        "log-only",
		RequestID: "req-log-only",
		CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	store.RecordRequestUserMessage(RequestUserMessage{
		RequestID:      "req-alice",
		UserContent:    "alice distinctive question about weather",
		AttributedUser: "alice",
		ProjectID:      "project-a",
		APIKeyID:       "key-a",
		ModelName:      "gpt-4.1-mini",
		CreatedAt:      now,
	})
	store.RecordRequestUserMessage(RequestUserMessage{
		RequestID:      "req-bob",
		UserContent:    "bob question about pricing",
		AttributedUser: "bob",
		ProjectID:      "project-b",
		APIKeyID:       "key-b",
		ModelName:      "claude-3",
		CreatedAt:      now.Add(-time.Hour),
	})

	global, err := store.QueryRequestUserMessages(RequestLogQuery{Page: 1, PageSize: 20, Global: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(global.Data) != 2 {
		t.Fatalf("global page returned %d rows, want 2: %+v", len(global.Data), global.Data)
	}
	for _, row := range global.Data {
		if row.RequestID == "req-log-only" {
			t.Fatal("request log without a user message leaked into the table")
		}
	}

	scoped, err := store.QueryRequestUserMessages(RequestLogQuery{Page: 1, PageSize: 20, APIKeyIDs: []string{"key-a"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped.Data) != 1 || scoped.Data[0].RequestID != "req-alice" {
		t.Fatalf("API-key scope returned unexpected rows: %+v", scoped.Data)
	}

	denied, err := store.QueryRequestUserMessages(RequestLogQuery{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(denied.Data) != 0 {
		t.Fatalf("unscoped non-global query should be empty, got %+v", denied.Data)
	}
}

func TestQueryRequestUserMessagesKeywordAndModelFilters(t *testing.T) {
	store := NewMemoryStore()
	now := time.Now().UTC()
	store.RecordRequestUserMessage(RequestUserMessage{
		RequestID:   "req-weather",
		UserContent: "what is the weather in beijing",
		ModelName:   "gpt-4.1-mini",
		CreatedAt:   now,
	})
	store.RecordRequestUserMessage(RequestUserMessage{
		RequestID:   "req-pricing",
		UserContent: "how much does the pro plan cost",
		ModelName:   "claude-3",
		CreatedAt:   now,
	})

	keyword, err := store.QueryRequestUserMessages(RequestLogQuery{Page: 1, PageSize: 20, Global: true, Keyword: "weather"})
	if err != nil {
		t.Fatal(err)
	}
	if len(keyword.Data) != 1 || keyword.Data[0].RequestID != "req-weather" {
		t.Fatalf("keyword filter returned unexpected rows: %+v", keyword.Data)
	}

	model, err := store.QueryRequestUserMessages(RequestLogQuery{Page: 1, PageSize: 20, Global: true, ModelName: "claude-3"})
	if err != nil {
		t.Fatal(err)
	}
	if len(model.Data) != 1 || model.Data[0].RequestID != "req-pricing" {
		t.Fatalf("model filter returned unexpected rows: %+v", model.Data)
	}
}

func TestUserContentFromRequestPayload(t *testing.T) {
	tests := []struct {
		name    string
		payload any
		want    string
	}{
		{
			name: "chat completions plain string",
			payload: &ChatCompletionRequest{Messages: []ChatMessage{
				{Role: "system", Content: "be helpful"},
				{Role: "user", Content: "hello world"},
			}},
			want: "hello world",
		},
		{
			name: "chat completions typed parts",
			payload: &ChatCompletionRequest{Messages: []ChatMessage{
				{Role: "user", Content: []any{
					map[string]any{"type": "text", "text": "first"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "http://example.test/a.png"}},
					map[string]any{"type": "text", "text": "second"},
				}},
			}},
			want: "first\nsecond",
		},
		{
			name:    "last user message wins",
			payload: ChatCompletionRequest{Messages: []ChatMessage{{Role: "user", Content: "old"}, {Role: "assistant", Content: "reply"}, {Role: "user", Content: "new"}}},
			want:    "new",
		},
		{
			name:    "responses input string",
			payload: &ResponsesRequest{Input: "what is the weather"},
			want:    "what is the weather",
		},
		{
			name: "responses typed input items",
			payload: &ResponsesRequest{Input: []any{
				map[string]any{"role": "user", "type": "message", "content": []any{
					map[string]any{"type": "input_text", "text": "typed question"},
				}},
			}},
			want: "typed question",
		},
		{
			name: "anthropic messages",
			payload: &anthropicMessagesRequest{Messages: []any{
				map[string]any{"role": "user", "content": "anthropic hello"},
			}},
			want: "anthropic hello",
		},
		{
			name:    "generic JSON messages fallback",
			payload: json.RawMessage(`{"messages":[{"role":"user","content":"from json"}]}`),
			want:    "from json",
		},
		{
			name:    "ignores non user messages",
			payload: &ChatCompletionRequest{Messages: []ChatMessage{{Role: "system", Content: "only system"}}},
			want:    "",
		},
		{
			name: "strips injected system reminders",
			payload: &ChatCompletionRequest{Messages: []ChatMessage{{Role: "user", Content: "<system-reminder>notification one</system-reminder>\n" +
				"my real question\n" +
				"<system-reminder>notification two</system-reminder>"}}},
			want: "my real question",
		},
		{
			name: "keeps only user_input body when present",
			payload: &ChatCompletionRequest{Messages: []ChatMessage{{Role: "user", Content: "<system-reminder>context</system-reminder>\n" +
				"<user_input>\n你确定使用request_user_messages 这个表了吗\n</user_input>\n" +
				"<system-reminder>more context</system-reminder>"}}},
			want: "你确定使用request_user_messages 这个表了吗",
		},
		{
			name: "responses input ignores assistant history",
			payload: &ResponsesRequest{Input: []any{
				map[string]any{"role": "user", "type": "message", "content": []any{
					map[string]any{"type": "input_text", "text": "first question"},
				}},
				map[string]any{"role": "assistant", "type": "message", "content": []any{
					map[string]any{"type": "output_text", "text": "the long assistant reply with docker and postgres context"},
				}},
				map[string]any{"role": "user", "type": "message", "content": []any{
					map[string]any{"type": "input_text", "text": "second question"},
				}},
			}},
			want: "second question",
		},
		{
			name:    "plain message unchanged",
			payload: &ChatCompletionRequest{Messages: []ChatMessage{{Role: "user", Content: "just a normal question"}}},
			want:    "just a normal question",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := userContentFromRequestPayload(test.payload); got != test.want {
				t.Fatalf("userContentFromRequestPayload() = %q, want %q", got, test.want)
			}
		})
	}
}
