package execution

import "context"

type placedKey struct{}

// OnPlaced lets the scheduler select again once this run has a machine.
func OnPlaced(ctx context.Context, placed func()) context.Context {
	return context.WithValue(ctx, placedKey{}, placed)
}

func Placed(ctx context.Context) {
	if placed, ok := ctx.Value(placedKey{}).(func()); ok {
		placed()
	}
}
