package main

import (
	"path/filepath"
	"testing"

	"github.com/cuihairu/herald/config"
)

// APP-M1-11: the §2.4 run-role split gates the background components at
// assembly — the delivery history writer rides the worker role (it
// records terminal states the queue consumer produces), the retention
// cleaner rides the scheduler role (a fleet reaps from one place), and
// the empty roles list keeps both — the single-process default.
func TestAssembleServeRolesGating(t *testing.T) {
	build := func(dir, name string, roles []string) *config.Config {
		return &config.Config{
			Store:  config.StoreConfig{DSN: filepath.Join(dir, name)},
			Server: config.ServerConfig{Roles: roles},
		}
	}
	// The observable is which background components the assembly started:
	// deps.deliveryPersister / deps.historyCleaner.

	t.Run("worker role wires the writer, not the cleaner", func(t *testing.T) {
		deps, err := assembleServeStore(t, build(t.TempDir(), "worker.db", []string{config.RoleWorker}))
		if err != nil {
			t.Fatalf("assemble: %v", err)
		}
		if deps.deliveryPersister == nil {
			t.Error("worker role must run the delivery history writer")
		}
		if deps.historyCleaner != nil {
			t.Error("worker role must not run the retention cleaner")
		}
	})

	t.Run("scheduler role wires the cleaner, not the writer", func(t *testing.T) {
		deps, err := assembleServeStore(t, build(t.TempDir(), "sched.db", []string{config.RoleScheduler}))
		if err != nil {
			t.Fatalf("assemble: %v", err)
		}
		if deps.historyCleaner == nil {
			t.Error("scheduler role must run the retention cleaner")
		}
		if deps.deliveryPersister != nil {
			t.Error("scheduler role must not run the delivery history writer")
		}
	})

	t.Run("api role runs neither background loop", func(t *testing.T) {
		deps, err := assembleServeStore(t, build(t.TempDir(), "api.db", []string{config.RoleAPI}))
		if err != nil {
			t.Fatalf("assemble: %v", err)
		}
		if deps.deliveryPersister != nil || deps.historyCleaner != nil {
			t.Error("api-only replica must stay free of worker/scheduler work")
		}
	})
}
