package db

import (
	"context"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
)

// Settings is the single settings row, created with its defaults on first use (settings_store.get_settings).
func Settings(ctx context.Context, tx *q.Queries) (q.Setting, error) {
	if err := tx.EnsureSettings(ctx); err != nil {
		return q.Setting{}, err
	}
	return tx.GetSettings(ctx)
}
