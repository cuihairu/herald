package queue

import (
	"fmt"
	"strings"

	"github.com/cuihairu/herald/core"
)

// registeredTypes names every implementation the factory can build. The
// unknown-type error lists them so a typo in queue.type is actionable
// without reading the source (design §2.5 acceptance 4). APP-Q-002
// replaces the switch with a registry keyed by these names.
var registeredTypes = []string{"memory", "redis"}

// registeredList renders registeredTypes for error messages.
func registeredList() string {
	return strings.Join(registeredTypes, ", ")
}

// NewQueue creates a new queue. An empty type selects the in-memory queue:
// the library zero value is a single-process dev queue with no connection
// config to get wrong. Deployment configs must name their queue type or
// rely on config.Load defaulting queue.type to redis (design §2.5).
func NewQueue(config *QueueConfig) (core.Queue, error) {
	switch config.Type {
	case "memory", "":
		return NewMemoryQueue(config)
	case "redis":
		return NewRedisQueue(config)
	default:
		return nil, fmt.Errorf("unknown queue type: %s (registered: %s)", config.Type, registeredList())
	}
}
