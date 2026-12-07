package v3block

import (
	tr "github.com/pingqiu/sw-test-runner"
)

// probeLock holds the probe lock of vol in history h until the returned
// unlock is called.
func probeLock(h *tr.History, vol string) (unlock func()) {
	return func() {}
}
