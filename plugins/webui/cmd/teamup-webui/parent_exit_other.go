//go:build !darwin

package main

import "context"

func notifyParentExit(ctx context.Context) (context.Context, func(), error) {
	return ctx, func() {}, nil
}
