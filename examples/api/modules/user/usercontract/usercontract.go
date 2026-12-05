// Package usercontract is what other modules may use from the user module.
package usercontract

// Created is published after a new user is committed.
type Created struct {
	UserID int64
}
