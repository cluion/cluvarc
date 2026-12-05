// Package cluvarc provides the Cluvarc core: application instances, module registration and lifecycle.
package cluvarc

import (
	"context"
	"fmt"
	"regexp"
)

// ModuleID is a module's stable, unique identifier.
// It uses lowercase letters, digits and underscores, optionally namespaced with dots, such as "user" or "framework.http".
type ModuleID string

// Module is a unit that can be registered with an App.
type Module interface {
	ID() ModuleID
}

// Lifecycle is implemented by modules that need to do work when the app starts and stops.
// If Start fails, the module must release whatever it acquired; App calls Stop only on modules that started successfully.
type Lifecycle interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

// Runner is implemented by modules that perform long-running work, such as an HTTP server or a worker.
// Run is called after all modules have started and must return when ctx is canceled.
// Returning nil means the work finished normally; App then stops the other runners and shuts down.
type Runner interface {
	Run(ctx context.Context) error
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

func validateID(id ModuleID) error {
	if !idPattern.MatchString(string(id)) {
		return fmt.Errorf("%w: %q", ErrInvalidID, id)
	}
	return nil
}
