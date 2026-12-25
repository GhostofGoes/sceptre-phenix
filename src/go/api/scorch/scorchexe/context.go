package scorchexe

import "context"

type runIDKey struct{}

func MustRunID(ctx context.Context) int {
	id, _ := ctx.Value(runIDKey{}).(int)

	return id
}

// HasRunID reports whether ctx has a run ID, as the context that Execute runs
// the scorch app with has. The app framework's running stage gives none.
func HasRunID(ctx context.Context) bool {
	_, ok := ctx.Value(runIDKey{}).(int)

	return ok
}

func SetRunID(ctx context.Context, id int) context.Context {
	return context.WithValue(ctx, runIDKey{}, id)
}

type cleanupOnlyKey struct{}

// CleanupOnly reports whether the run should execute only its cleanup stage.
func CleanupOnly(ctx context.Context) bool {
	only, _ := ctx.Value(cleanupOnlyKey{}).(bool)

	return only
}

// SetCleanupOnly marks the run to execute only its cleanup stage, skipping
// every other stage, its loops, and its data collection.
func SetCleanupOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, cleanupOnlyKey{}, true)
}
