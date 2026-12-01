package main

import (
	"errors"

	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore"
	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/layout"
)

// Outcomes of one operation, typed from the product's own answer.
const (
	outOK      = "ok"
	outRefused = "refused"
	outUnknown = "unknown"
)

// classify types the product's error, by the product's sentinels only:
//
//	refused  the filer's definite refusal before any write: an exclusive
//	         create that found the entry (ENTRY_ALREADY_EXISTS, which SWFS
//	         maps to chunkstore.ErrExists and LayoutStore.Create to
//	         layout.ErrExists), or a conditional write that lost
//	         (FailedPrecondition: chunkstore.ErrPrecondition, which the
//	         layout code reports as layout.ErrPrecondition)
//	unknown  anything else, a lost answer included: the write may have
//	         applied. A not-found is named (reason not_found) but is not a
//	         refusal.
//
// The layout code folds a not-found into layout.ErrPrecondition; callers
// that need the difference type by the filer sub-call's own error (typed).
func classify(err error) (outcome, reason string) {
	switch {
	case err == nil:
		return outOK, ""
	case errors.Is(err, chunkstore.ErrNotFound):
		return outUnknown, "not_found"
	case errors.Is(err, chunkstore.ErrExists), errors.Is(err, layout.ErrExists):
		return outRefused, "exists"
	case errors.Is(err, chunkstore.ErrPrecondition), errors.Is(err, layout.ErrPrecondition):
		return outRefused, "precondition"
	}
	return outUnknown, "other"
}
