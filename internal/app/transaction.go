package app

import "context"

func inTransaction(ctx context.Context, run TxRunner, fn func(context.Context) error) error {
	if run != nil {
		return run(ctx, fn)
	}
	return fn(ctx)
}
