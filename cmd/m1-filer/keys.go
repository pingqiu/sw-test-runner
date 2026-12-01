//go:build ignore

package main

import (
	"crypto/sha256"
	"strconv"

	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/layout"
)

// volumeName is the k-th volume's name; its directory is the product's
// layout.VolumeDir(name, id).
func volumeName(k int) string { return "m1v" + strconv.Itoa(k) }

// volumeID derives the k-th volume's id from the run's seed, so a resumed
// fill finds the same directories without a state file of its own.
func volumeID(seed string, k int) layout.VolumeID {
	sum := sha256.Sum256([]byte("m1-filer\x00" + seed + "\x00" + strconv.Itoa(k)))
	var id layout.VolumeID
	copy(id[:], sum[:16])
	if id.IsZero() {
		id[0] = 1
	}
	return id
}

// payload is the tiny content of one chunk: unique per volume and index,
// so its name is the product's content name of these bytes.
func payload(id layout.VolumeID, idx uint64) []byte {
	return []byte("m1 " + id.String() + " " + strconv.FormatUint(idx, 10))
}

// chunkRel is the chunk's path under the volume root, by the product's own
// layout functions: pool/<index/10000>/<index>-<sha256 of its bytes>.
func chunkRel(id layout.VolumeID, idx uint64) string {
	return layout.NameChunk(idx, payload(id, idx)).Path()
}
