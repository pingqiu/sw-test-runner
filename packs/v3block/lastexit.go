package v3block

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strings"
)

// lastExitFile is the record's path for the holder launched with argv
// (--durable-root, --volume-id), or "" when the product writes none there.
func lastExitFile(argv []string) string {
	root, vol := argvFlag(argv, "--durable-root"), argvFlag(argv, "--volume-id")
	if root == "" || vol == "" || vol == "." || vol == ".." || strings.ContainsAny(vol, "/\\") {
		return ""
	}
	if layout := argvFlag(argv, "--layout-id"); layout != "" {
		// The holder opens <volume>-<first 8 hex> under the argv root
		// (chunkstore/layout.VolumeDir) before it writes exit diagnostics.
		if len(layout) != 32 || layout != strings.ToLower(layout) || layout == strings.Repeat("0", 32) {
			return ""
		}
		if _, err := hex.DecodeString(layout); err != nil {
			return ""
		}
		root = path.Join(root, vol+"-"+layout[:8])
	}
	d := sha256.Sum256([]byte(vol))
	return path.Join(root, ".last-exit-"+hex.EncodeToString(d[:16])+".json")
}
