package domain

import (
	"context"
	"errors"
)

// ErrTaskStarted means that a task with the same ID is running.
var ErrTaskStarted = errors.New("task already started")

// Tasks is the port for work that outlives the request that asked for it.
type Tasks interface {
	// Exists reports whether there is a task with this ID.
	Exists(id string) bool
	// Add adds a task, unless there is one with this ID. Its context ends with the
	// server.
	Add(id string, fn func(context.Context) error)
	// Run runs the task, waits for it, and sends its error to done.
	Run(id string, done chan<- error)
}
