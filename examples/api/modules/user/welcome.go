package user

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cluion/cluvarc/queue"
)

// Welcome is the payload of SendWelcome.
type Welcome struct {
	UserID int64 `json:"user_id"`
}

// SendWelcome is dispatched with each new user; its name is stored with queued jobs, so it must not change.
var SendWelcome = queue.MustJob[Welcome]("user.send_welcome")

// SendWelcome writes the welcome message to the outbox; a retry overwrites the same file, so running twice is harmless.
func (m *Module) SendWelcome(ctx context.Context, w Welcome) error {
	u, err := m.Find(ctx, w.UserID)
	if errors.Is(err, ErrNotFound) {
		// The user was deleted before the job ran.
		return nil
	}
	if err != nil {
		return err
	}
	body := fmt.Sprintf("To: %s\n\nWelcome, %s!\n", u.Email, u.Name)
	return m.disk.Put(ctx, fmt.Sprintf("outbox/welcome-%d.txt", u.ID), strings.NewReader(body))
}
