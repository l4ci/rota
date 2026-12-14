package tracker_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/exitmap"
	"github.com/l4ci/rota/internal/tracker"
)

func TestRESTBodyReadCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := &responseStream{read: func([]byte) (int, error) {
		cancel()
		return 0, ctx.Err()
	}}
	r := &tracker.REST{Base: "http://tracker.invalid", Client: &http.Client{Transport: responseTransport{body}}}
	err := r.Do(ctx, http.MethodGet, "/x", nil, nil)
	checkResponseStreamError(t, body, err, context.Canceled, tracker.KindInternal, 130)
}

func TestRESTBodyReadErrorDistinguishesCallerContext(t *testing.T) {
	for _, tc := range []struct {
		name      string
		caller    func() (context.Context, func(), context.CancelFunc)
		readErr   error
		wantCause error
		wantKind  tracker.Kind
		wantExit  int
	}{
		{
			name: "caller deadline",
			caller: func() (context.Context, func(), context.CancelFunc) {
				ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
				return ctx, func() { <-ctx.Done() }, cancel
			},
			readErr: context.DeadlineExceeded, wantCause: context.DeadlineExceeded,
			wantKind: tracker.KindInternal, wantExit: 70,
		},
		{
			name: "caller cancellation with a different stream error",
			caller: func() (context.Context, func(), context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				return ctx, cancel, cancel
			},
			readErr: io.ErrUnexpectedEOF, wantCause: context.Canceled,
			wantKind: tracker.KindInternal, wantExit: 130,
		},
		{
			name: "stream failure with a live caller", readErr: io.ErrUnexpectedEOF,
			wantKind: tracker.KindUnavailable, wantExit: 5,
		},
		{
			name: "transport deadline with a live caller", readErr: context.DeadlineExceeded,
			wantKind: tracker.KindUnavailable, wantExit: 5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			onRead := func() {}
			if tc.caller != nil {
				var cancel context.CancelFunc
				ctx, onRead, cancel = tc.caller()
				defer cancel()
			}
			body := &responseStream{read: func([]byte) (int, error) {
				onRead()
				return 0, tc.readErr
			}}
			r := &tracker.REST{Base: "http://tracker.invalid", Client: &http.Client{Transport: responseTransport{body}}}
			err := r.Do(ctx, http.MethodGet, "/x", nil, nil)
			checkResponseStreamError(t, body, err, tc.wantCause, tc.wantKind, tc.wantExit)
		})
	}
}

func checkResponseStreamError(t *testing.T, body *responseStream, err, cause error, kind tracker.Kind, exit int) {
	t.Helper()
	if !body.closed {
		t.Error("response body was not closed")
	}
	if cause != nil && !errors.Is(err, cause) {
		t.Errorf("err=%v, want %v in the error chain", err, cause)
	}
	if cause == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		t.Errorf("err=%v, want no caller context cause with a live caller", err)
	}
	if !tracker.IsKind(err, kind) {
		t.Errorf("err=%v, want kind %v", err, kind)
	}
	_, translated := exitmap.Translate(err, exitmap.Options{Classes: exitmap.Tracker})
	var coded *exitcode.Error
	if !errors.As(translated, &coded) || coded.Exit != exit {
		t.Errorf("translated=%v, want exit %d", translated, exit)
	}
}

type responseStream struct {
	read   func([]byte) (int, error)
	closed bool
}

func (s *responseStream) Read(p []byte) (int, error) { return s.read(p) }
func (s *responseStream) Close() error {
	s.closed = true
	return nil
}

type responseTransport struct{ body *responseStream }

func (r responseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: r.body}, nil
}
