package server

import (
	"context"
	"sync"
	"testing"
	"time"
)

type requestUserMessageRetentionFakeStore struct {
	mu       sync.Mutex
	settings []AdminResource
	revision int64
	cutoff   time.Time
	deleted  int64
}

func (s *requestUserMessageRetentionFakeStore) ListResourcesContext(context.Context, string) ([]AdminResource, error) {
	return s.settings, nil
}

func (s *requestUserMessageRetentionFakeStore) DeleteRequestUserMessagesBefore(_ context.Context, cutoff time.Time, _ int) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cutoff = cutoff
	return s.deleted, nil
}

func (s *requestUserMessageRetentionFakeStore) RunClusterTask(ctx context.Context, _ string, revision int64, fn func(context.Context) error) error {
	s.mu.Lock()
	if s.revision >= revision {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if err := fn(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	s.revision = revision
	s.mu.Unlock()
	return nil
}

func gatewaySettingsWithUserMessageRetention(value string) []AdminResource {
	return []AdminResource{{
		ID:     gatewaySettingsID,
		Status: StatusActive,
		Fields: map[string]any{userMessageRetentionField: value},
	}}
}

func TestConfiguredUserMessageRetentionDays(t *testing.T) {
	tests := []struct {
		name     string
		settings []AdminResource
		want     int
	}{
		{"default when no settings", nil, defaultUserMessageRetentionDays},
		{"default when field missing", []AdminResource{{ID: gatewaySettingsID, Status: StatusActive, Fields: map[string]any{}}}, defaultUserMessageRetentionDays},
		{"configured 30 days", gatewaySettingsWithUserMessageRetention("30d"), 30},
		{"configured 90 days", gatewaySettingsWithUserMessageRetention("90d"), 90},
		{"malformed falls back", gatewaySettingsWithUserMessageRetention("soon"), defaultUserMessageRetentionDays},
		{"below minimum falls back", gatewaySettingsWithUserMessageRetention("0d"), defaultUserMessageRetentionDays},
		{"above maximum falls back", gatewaySettingsWithUserMessageRetention("99999d"), defaultUserMessageRetentionDays},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := configuredUserMessageRetentionDays(tt.settings); got != tt.want {
				t.Fatalf("configuredUserMessageRetentionDays() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestRequestUserMessageRetentionRunDueUsesConfiguredWindow(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	store := &requestUserMessageRetentionFakeStore{
		settings: gatewaySettingsWithUserMessageRetention("30d"),
		deleted:  7,
	}
	service := newRequestUserMessageRetentionService(store)
	deleted, err := service.RunDue(t.Context(), now)
	if err != nil {
		t.Fatalf("RunDue failed: %v", err)
	}
	if deleted != 7 {
		t.Fatalf("deleted = %d, want 7", deleted)
	}
	wantCutoff := now.Add(-30 * 24 * time.Hour)
	if !store.cutoff.Equal(wantCutoff) {
		t.Fatalf("cutoff = %s, want %s", store.cutoff, wantCutoff)
	}
}

func TestDeleteRequestUserMessagesBeforeBatches(t *testing.T) {
	store := NewMemoryStore()
	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		store.RecordRequestUserMessage(RequestUserMessage{
			RequestID:   string(rune('a' + i)),
			UserContent: string(rune('x'+i)) + "-message",
			CreatedAt:   now.Add(-time.Duration(i+1) * 24 * time.Hour),
		})
	}
	deleted, err := store.DeleteRequestUserMessagesBefore(t.Context(), now.Add(-3*24*time.Hour), 2)
	if err != nil {
		t.Fatalf("DeleteRequestUserMessagesBefore failed: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2 (strictly older than 3 days)", deleted)
	}
	remaining := store.ListRequestUserMessages([]string{"a", "b", "c", "d", "e"})
	if len(remaining) != 3 {
		t.Fatalf("remaining = %d, want 3: %+v", len(remaining), remaining)
	}
}
