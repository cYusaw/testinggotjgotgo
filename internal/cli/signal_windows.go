//go:build windows

// File signal_windows.go implements os.Interrupt context cancellation and
// exit-code mapping on Windows platforms.

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
)

// signalCancelError records the OS signal and mapped exit code as the
// context.WithCancelCause cancellation cause.
type signalCancelError struct {
	sig  os.Signal
	code int
}

// Error returns a human-readable description of the terminating signal.
func (e *signalCancelError) Error() string {
	return fmt.Sprintf("received signal %s", e.sig)
}

// WithSignalContext returns a context that is canceled with a typed signal
// cause on os.Interrupt so callers can map cancellation to exit 130.
func WithSignalContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	// Buffer size 1 is required because signal.Notify does not block on send.
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt)

	go func() {
		// Restore default OS signal handling after the first interrupt so a
		// second Ctrl-C force-terminates the process immediately.
		defer signal.Stop(ch)

		select {
		case sig := <-ch:
			cancel(&signalCancelError{sig: sig, code: ExitSIGINT})
		case <-ctx.Done():
		}
	}()

	// OnceFunc makes repeated or concurrent stop calls safe; cancel(nil) is a
	// no-op if a signal already canceled the context, preserving its cause.
	stop := sync.OnceFunc(func() {
		signal.Stop(ch)
		cancel(nil)
	})

	return ctx, stop
}

// signalExitCode inspects context.Cause(ctx) (not ctx.Err()) and returns the
// mapped signal exit code when ctx was canceled by WithSignalContext.
func signalExitCode(ctx context.Context) (int, bool) {
	if sigErr, ok := errors.AsType[*signalCancelError](context.Cause(ctx)); ok {
		return sigErr.code, true
	}

	return 0, false
}
