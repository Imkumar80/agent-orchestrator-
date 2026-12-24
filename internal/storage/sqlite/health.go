package sqlite

import "context"

// Check checks the live connection without opening a second repository or running migrations.
func (r *Repository) Check(ctx context.Context) error { return r.db.PingContext(ctx) }
