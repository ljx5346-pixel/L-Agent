package desktop

import (
	"slices"
	"testing"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

func TestSubscribeTopicsIncludesDispatchAndLogwatch(t *testing.T) {
	required := []string{
		api.TopicDispatchUpdated,
		api.TopicDispatchFinished,
		api.TopicTaskUpdated,
		api.TopicTaskFinished,
		api.TopicSlicesChanged,
		api.TopicLogwatchLine,
		api.TopicLogwatchStatus,
		api.TopicLedgerComm,
	}
	for _, topic := range required {
		if !slices.Contains(subscribeTopics, topic) {
			t.Errorf("subscribeTopics 缺少必要主题 %q", topic)
		}
	}

	seen := make(map[string]struct{}, len(subscribeTopics))
	for _, topic := range subscribeTopics {
		if _, dup := seen[topic]; dup {
			t.Errorf("subscribeTopics 存在重复主题 %q", topic)
		}
		seen[topic] = struct{}{}
	}
}
