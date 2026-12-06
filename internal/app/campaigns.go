package app

import (
	"context"

	"github.com/shutthegoatup/prospector/internal/store"
)

// Sendable is why a campaign can't be sent from this server for this organisation.
func (a *App) Sendable(ctx context.Context, o *store.Org) error { return a.sender.Sendable(ctx, o) }
