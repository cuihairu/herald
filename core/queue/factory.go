package queue

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cuihairu/herald/core"
)

// builders maps every registered queue.type name to its builder.
// Implementations register from init (memory.go, redis.go); a new backend
// registers the same way and inherits the shared contract suite in
// contract_test.go by adding one entry to contractBackends (design §2.5
// extension contract).
var builders = map[string]func(*QueueConfig) (core.Queue, error){}

// registerQueueType wires a builder under its queue.type name. Duplicate
// names are a programming error at init time and panic rather than pick a
// winner silently.
func registerQueueType(name string, build func(*QueueConfig) (core.Queue, error)) {
	if _, dup := builders[name]; dup {
		panic("queue: duplicate registration for queue type " + name)
	}
	builders[name] = build
}

// registeredTypes returns the registered queue.type names sorted, so the
// unknown-type error is stable and greppable regardless of map iteration
// order (design §2.5 acceptance 4).
func registeredTypes() []string {
	names := make([]string, 0, len(builders))
	for name := range builders {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// registeredList renders registeredTypes for error messages.
func registeredList() string {
	return strings.Join(registeredTypes(), ", ")
}

// NewQueue creates the queue named by config.Type. An empty type selects
// the in-memory queue: the library zero value is a single-process dev
// queue with no connection config to get wrong. Deployment configs must
// name their queue type or rely on config.Load defaulting queue.type to
// redis (design §2.5).
func NewQueue(config *QueueConfig) (core.Queue, error) {
	name := config.Type
	if name == "" {
		name = "memory"
	}
	build, ok := builders[name]
	if !ok {
		return nil, fmt.Errorf("unknown queue type: %s (registered: %s)", name, registeredList())
	}
	return build(config)
}
