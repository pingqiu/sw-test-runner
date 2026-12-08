package v3block

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// readHolderLastExit reads the terminal JSON record from this launch's log.
// The exit file and log have the same per-launch stem. A later launch cannot
// overwrite that log as it can overwrite the durable last-exit file.
func readHolderLastExit(ctx context.Context, node runner, exitFile, volume, pid string, status int) string {
	logFile, ok := strings.CutSuffix(exitFile, ".exit")
	if !ok || logFile == "" {
		return ""
	}
	stdout, _, code, err := node.Run(ctx, "tail -c 16384 -- "+shellQuote(logFile))
	if err != nil || code != 0 {
		return ""
	}
	return holderLastExitReason(stdout, volume, pid, status)
}

func holderLastExitReason(log, volume, pid string, status int) string {
	for rest := strings.TrimSpace(log); rest != ""; {
		split := strings.LastIndexByte(rest, '\n')
		line := rest[split+1:]
		rest = rest[:max(split, 0)]
		if !strings.HasPrefix(line, "blockvolume: exiting status=") {
			continue
		}
		_, body, ok := strings.Cut(line, ` record={"version"`)
		if !ok {
			return ""
		}
		var record struct {
			Version int    `json:"version"`
			Code    int    `json:"code"`
			Reason  string `json:"reason"`
			Facts   struct {
				PID      int    `json:"pid"`
				VolumeID string `json:"volume_id"`
			} `json:"facts"`
		}
		if json.Unmarshal([]byte(`{"version"`+body), &record) != nil || record.Version != 1 ||
			record.Code != status || record.Facts.PID <= 0 || strconv.Itoa(record.Facts.PID) != pid ||
			record.Facts.VolumeID != volume {
			return ""
		}
		return record.Reason
	}
	return ""
}
