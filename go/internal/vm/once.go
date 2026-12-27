package vm

import "context"

// Once runs p alone in a microVM of its own, which is gone when it returns.
// What p prints is copied into the runtime's log on the host's disk.
func (r *Runtime) Once(ctx context.Context, b Boot, p Process) (Ended, error) {
	m, err := r.Start(ctx, b)
	if err != nil {
		return Ended{}, err
	}
	defer m.Close()
	return m.Exec(ctx, p, Stop{Cancelled: ctx.Done()})
}
