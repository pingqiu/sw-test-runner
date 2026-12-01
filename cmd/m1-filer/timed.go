package main

import (
	"context"
	"sync"
	"time"

	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore"
	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/filerpb"
)

// A probe rides in the context of one measured operation and collects the
// product's own sub-calls under it (the Filer and Blobs calls the layout
// code makes), each timed alone and typed by its own error. A context with
// no probe is not measured: the wrappers only forward.
type probe struct {
	mu    sync.Mutex
	calls []subRec
	errs  map[string]error // the last error of each method, for typing
	hists *subHists        // instead of calls: aggregate by method (long sweeps)
}

type probeKey struct{}

func withProbe(ctx context.Context, p *probe) context.Context {
	return context.WithValue(ctx, probeKey{}, p)
}

func (p *probe) add(method string, d time.Duration, err error) {
	o, r := classify(err)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hists != nil {
		p.hists.add(method, d.Nanoseconds(), o)
		return
	}
	p.calls = append(p.calls, subRec{M: method, Ns: d.Nanoseconds(), O: o, R: r})
	if p.errs == nil {
		p.errs = map[string]error{}
	}
	p.errs[method] = err
}

// lastErr returns the last error the named sub-call returned, and whether
// that sub-call ran at all.
func (p *probe) lastErr(method string) (error, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	err, ok := p.errs[method]
	return err, ok
}

func record(ctx context.Context, method string, start time.Time, err error) {
	if p, ok := ctx.Value(probeKey{}).(*probe); ok {
		p.add(method, time.Since(start), err)
	}
}

// subHists aggregates sub-call durations by method, exact counts per bucket.
type subHists struct {
	mu sync.Mutex
	m  map[string]*hdr
	o  map[string]map[string]int64
}

func newSubHists() *subHists {
	return &subHists{m: map[string]*hdr{}, o: map[string]map[string]int64{}}
}

func (s *subHists) add(method string, ns int64, outcome string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.m[method]
	if !ok {
		h = &hdr{}
		s.m[method] = h
		s.o[method] = map[string]int64{}
	}
	h.add(ns)
	s.o[method][outcome]++
}

// timedFiler is the product's Filer interface, wrapped: every call goes to
// the product's client unchanged, and is timed into the context's probe.
type timedFiler struct{ inner chunkstore.Filer }

var _ chunkstore.Filer = (*timedFiler)(nil)

func (t *timedFiler) LookupEntry(ctx context.Context, dir, name string) (*filerpb.Entry, error) {
	s := time.Now()
	e, err := t.inner.LookupEntry(ctx, dir, name)
	record(ctx, "Filer.LookupEntry", s, err)
	return e, err
}

func (t *timedFiler) CreateEntry(ctx context.Context, dir string, e *filerpb.Entry, oExcl bool) error {
	s := time.Now()
	err := t.inner.CreateEntry(ctx, dir, e, oExcl)
	record(ctx, "Filer.CreateEntry", s, err)
	return err
}

func (t *timedFiler) UpdateEntry(ctx context.Context, dir string, e *filerpb.Entry, expected map[string][]byte) error {
	s := time.Now()
	err := t.inner.UpdateEntry(ctx, dir, e, expected)
	record(ctx, "Filer.UpdateEntry", s, err)
	return err
}

func (t *timedFiler) ListEntries(ctx context.Context, dir, prefix, startAfter string, limit uint32) ([]*filerpb.Entry, error) {
	s := time.Now()
	es, err := t.inner.ListEntries(ctx, dir, prefix, startAfter, limit)
	record(ctx, "Filer.ListEntries", s, err)
	return es, err
}

func (t *timedFiler) DeleteEntry(ctx context.Context, dir, name string, expected map[string][]byte) error {
	s := time.Now()
	err := t.inner.DeleteEntry(ctx, dir, name, expected)
	record(ctx, "Filer.DeleteEntry", s, err)
	return err
}

// timedBlobs is the product's Blobs, wrapped the same way. It keeps the
// optional DeleteBlob the product's LayoutStore.Create looks for (it
// reclaims the new needle of a refused create): present exactly when the
// wrapped Blobs has it, so the product takes the same branch it would.
type timedBlobs struct{ inner chunkstore.Blobs }

var _ chunkstore.Blobs = (*timedBlobs)(nil)

func (t *timedBlobs) Put(ctx context.Context, data []byte) (string, error) {
	s := time.Now()
	fid, err := t.inner.Put(ctx, data)
	record(ctx, "Blobs.Put", s, err)
	return fid, err
}

func (t *timedBlobs) Get(ctx context.Context, fid string) ([]byte, error) {
	s := time.Now()
	b, err := t.inner.Get(ctx, fid)
	record(ctx, "Blobs.Get", s, err)
	return b, err
}

type blobDeleter interface {
	DeleteBlob(context.Context, string) error
}

type timedDeletingBlobs struct {
	timedBlobs
	d blobDeleter
}

func (t *timedDeletingBlobs) DeleteBlob(ctx context.Context, fid string) error {
	s := time.Now()
	err := t.d.DeleteBlob(ctx, fid)
	record(ctx, "Blobs.DeleteBlob", s, err)
	return err
}

// wrapBlobs returns the timed Blobs, with DeleteBlob only when b has it.
func wrapBlobs(b chunkstore.Blobs) chunkstore.Blobs {
	if d, ok := b.(blobDeleter); ok {
		return &timedDeletingBlobs{timedBlobs{b}, d}
	}
	return &timedBlobs{b}
}
