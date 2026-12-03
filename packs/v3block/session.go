package v3block

// v3_op_session: benchmark 1's scripted guest session with its checkpoint
// driver (not implemented yet: the tests of session_test.go state it).

import (
	"context"
	"errors"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

var (
	sessionCheckpoint = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return nil, errors.New("not implemented")
	}
	sessionRetire = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return nil, errors.New("not implemented")
	}
	sessionTicks = func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTicker(d)
		return t.C, t.Stop
	}
	sessionEvent func(kind, what string)
)

type sessionTree struct {
	Hash                               string
	Entries, Files, Dirs, Links, Other int
}

func v3OpSession(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	return nil, errors.New("v3_op_session: not implemented")
}

func sessionOutcome(code int, err error, wall, bound time.Duration) (string, string) { return "", "" }

func sessionTreeCommand(ws string, exclude []string) string { return "" }

func sessionTreeHash(listing string) (sessionTree, error) {
	return sessionTree{}, errors.New("not implemented")
}
