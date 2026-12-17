//go:build unix

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

type signalCancelError struct {
	sig  os.Signal
	code int
}

func (e *signalCancelError) Error() string {
	return fmt.Sprintf("received signal %s", e.sig)
}

// WithSignalContext returns a context that is canceled with a typed signal
// cause on SIGINT or SIGTERM so callers can map cancellation to exit 130 or 143.
func WithSignalContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)

	done := make(chan struct{})

	go func() {
		select {
		case sig := <-ch:
			code := ExitSIGINT
			if sig == syscall.SIGTERM {
				code = ExitSIGTERM
			}

			cancel(&signalCancelError{sig: sig, code: code})
		case <-done:
		case <-ctx.Done():
		}
	}()

	stop := func() {
		signal.Stop(ch)

		select {
		case <-done:
		default:
			close(done)
		}

		cancel(nil)
	}

	return ctx, stop
}

func signalExitCode(ctx context.Context) (int, bool) {
	if sigErr, ok := errors.AsType[*signalCancelError](context.Cause(ctx)); ok {
		return sigErr.code, true
	}

	return 0, false
}
