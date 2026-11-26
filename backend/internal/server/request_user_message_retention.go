package server

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"
)

const (
	requestUserMessageRetentionTaskName  = "request-user-message-retention"
	requestUserMessageRetentionInterval  = time.Hour
	requestUserMessageRetentionBatchSize = 1000
	userMessageRetentionField            = "user_message_retention"
	defaultUserMessageRetentionDays      = 90
	minimumUserMessageRetentionDays      = 1
	maximumUserMessageRetentionDays      = 3650
)

type requestUserMessageRetentionStore interface {
	ListResourcesContext(ctx context.Context, kind string) ([]AdminResource, error)
	DeleteRequestUserMessagesBefore(ctx context.Context, cutoff time.Time, batchSize int) (int64, error)
	RunClusterTask(ctx context.Context, name string, revision int64, fn func(context.Context) error) error
}

type requestUserMessageRetentionService struct {
	store requestUserMessageRetentionStore

	schedulerMu   sync.Mutex
	schedulerStop context.CancelFunc
	schedulerDone chan struct{}
}

func newRequestUserMessageRetentionService(store requestUserMessageRetentionStore) *requestUserMessageRetentionService {
	return &requestUserMessageRetentionService{store: store}
}

func (s *requestUserMessageRetentionService) RunDue(ctx context.Context, now time.Time) (int64, error) {
	now = now.UTC()
	revision := now.Truncate(requestUserMessageRetentionInterval).Unix()
	var deleted int64
	err := s.store.RunClusterTask(ctx, requestUserMessageRetentionTaskName, revision, func(taskCtx context.Context) error {
		settings, err := s.store.ListResourcesContext(taskCtx, "settings")
		if err != nil {
			return fmt.Errorf("read request user message retention settings: %w", err)
		}
		retentionDays := configuredUserMessageRetentionDays(settings)
		cutoff := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
		deleted, err = s.store.DeleteRequestUserMessagesBefore(taskCtx, cutoff, requestUserMessageRetentionBatchSize)
		if err != nil {
			return fmt.Errorf("delete expired request user messages: %w", err)
		}
		return nil
	})
	return deleted, err
}

// configuredUserMessageRetentionDays returns the configured retention in days,
// falling back to the default when the setting is absent or malformed.
func configuredUserMessageRetentionDays(settings []AdminResource) int {
	for _, setting := range settings {
		if setting.ID != gatewaySettingsID || setting.Status != StatusActive {
			continue
		}
		value, ok := setting.Fields[userMessageRetentionField]
		if !ok {
			return defaultUserMessageRetentionDays
		}
		days, ok := parseAuditRetentionDays(value)
		if !ok || days < minimumUserMessageRetentionDays || days > maximumUserMessageRetentionDays {
			return defaultUserMessageRetentionDays
		}
		return days
	}
	return defaultUserMessageRetentionDays
}

func (s *requestUserMessageRetentionService) StartScheduler(interval time.Duration) {
	if interval <= 0 {
		interval = requestUserMessageRetentionInterval
	}
	s.schedulerMu.Lock()
	defer s.schedulerMu.Unlock()
	if s.schedulerStop != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.schedulerStop = cancel
	s.schedulerDone = make(chan struct{})
	go func() {
		defer close(s.schedulerDone)
		s.runScheduled(ctx, time.Now().UTC())
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				s.runScheduled(ctx, now.UTC())
			}
		}
	}()
}

func (s *requestUserMessageRetentionService) runScheduled(ctx context.Context, now time.Time) {
	deleted, err := s.RunDue(ctx, now)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[tokenhub] request user message retention failed: %v", err)
		}
		return
	}
	if deleted > 0 {
		log.Printf("[tokenhub] deleted %d expired request user messages", deleted)
	}
}

func (s *requestUserMessageRetentionService) Shutdown(ctx context.Context) error {
	s.schedulerMu.Lock()
	stop := s.schedulerStop
	done := s.schedulerDone
	s.schedulerMu.Unlock()
	if stop == nil {
		return nil
	}
	stop()
	select {
	case <-done:
		s.schedulerMu.Lock()
		if s.schedulerDone == done {
			s.schedulerStop = nil
			s.schedulerDone = nil
		}
		s.schedulerMu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
