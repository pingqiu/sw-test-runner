package actions

import (
	"context"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// collectPath copies an arbitrary file or directory from a node into the
// controller-side run bundle. Directories are downloaded as .tgz archives.
//
// Params:
//   - path: remote/local path to collect (required)
//   - dest: controller-side destination directory (default: artifacts_dir)
//   - name: destination filename override
//   - max_bytes: the most a directory may hold before it is archived (default 2 GiB), counted as apparent bytes
//     (a sparse file at its logical size: what tar reads). A larger directory, or one whose size cannot be read,
//     is refused before any archive is written: a run directory can hold a volume's data, which is never meant
//     to be collected (nor to fill the node's /tmp).
func collectPath(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	src := strings.TrimSpace(act.Params["path"])
	if src == "" {
		return nil, fmt.Errorf("collect_path: path param required")
	}

	node, err := GetNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("collect_path: %w", err)
	}

	destDir := strings.TrimSpace(act.Params["dest"])
	if destDir == "" {
		destDir = actx.Vars["artifacts_dir"]
	}
	if destDir == "" {
		destDir = actx.Vars["__artifacts_dir"]
	}
	if destDir == "" && actx.Bundle != nil {
		destDir = actx.Bundle.ArtifactsDir()
	}
	if destDir == "" {
		return nil, fmt.Errorf("collect_path: dest not set and no run bundle artifacts_dir available")
	}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return nil, fmt.Errorf("collect_path: mkdir %s: %w", destDir, err)
	}

	name := strings.TrimSpace(act.Params["name"])
	if name == "" {
		name = filepath.Base(strings.TrimRight(src, "/"))
	}
	if name == "" || name == "." || name == "/" {
		return nil, fmt.Errorf("collect_path: cannot derive destination name from %q", src)
	}

	testCmd := fmt.Sprintf("if [ -d %s ]; then echo dir; elif [ -f %s ]; then echo file; else echo missing; fi",
		execShellQuote(src), execShellQuote(src))
	kindOut, stderr, code, err := node.Run(ctx, testCmd)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("collect_path: stat %s: code=%d stderr=%s err=%v", src, code, stderr, err)
	}
	kind := strings.TrimSpace(kindOut)
	if kind == "missing" || kind == "" {
		return nil, fmt.Errorf("collect_path: %s does not exist", src)
	}

	switch kind {
	case "file":
		localPath := filepath.Join(destDir, name)
		if err := downloadCollectedPath(ctx, node, src, localPath); err != nil {
			return nil, fmt.Errorf("collect_path: download file: %w", err)
		}
		actx.Log("  collect_path: %s -> %s", src, localPath)
		return map[string]string{"value": localPath}, nil
	case "dir":
		limit := int64(defaultCollectMaxBytes)
		if s := strings.TrimSpace(act.Params["max_bytes"]); s != "" {
			v, perr := strconv.ParseInt(s, 10, 64)
			if perr != nil || v <= 0 {
				return nil, fmt.Errorf("collect_path: max_bytes %q is not a positive byte count", s)
			}
			limit = v
		}
		sizeOut, sizeErr, sizeCode, err := node.Run(ctx, collectPathSizeCommand(src))
		size, perr := parseCollectSize(sizeOut)
		if err != nil || sizeCode != 0 || perr != nil {
			return nil, fmt.Errorf("collect_path: the size of %s cannot be read (%q, code=%d stderr=%s err=%v): refusing to archive it",
				src, strings.TrimSpace(sizeOut), sizeCode, strings.TrimSpace(sizeErr), err)
		}
		if size > limit {
			return nil, fmt.Errorf("collect_path: %s holds %d bytes (apparent), above max_bytes %d: refusing to archive it", src, size, limit)
		}
		archiveName := name
		if !strings.HasSuffix(archiveName, ".tgz") && !strings.HasSuffix(archiveName, ".tar.gz") {
			archiveName += ".tgz"
		}
		localPath := filepath.Join(destDir, archiveName)
		remoteArchive := fmt.Sprintf("/tmp/sw-test-runner-collect-%d.tgz", time.Now().UnixNano())
		parent := pathpkg.Dir(strings.TrimRight(src, "/"))
		base := pathpkg.Base(strings.TrimRight(src, "/"))
		tarCmd := collectPathTarCommand(remoteArchive, parent, base)
		if _, stderr, code, err := node.Run(ctx, tarCmd); err != nil || code != 0 {
			return nil, fmt.Errorf("collect_path: archive dir: code=%d stderr=%s err=%v", code, stderr, err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			node.Run(cleanup, fmt.Sprintf("rm -f %s", execShellQuote(remoteArchive)))
		}()
		if err := downloadCollectedPath(ctx, node, remoteArchive, localPath); err != nil {
			return nil, fmt.Errorf("collect_path: download archive: %w", err)
		}
		actx.Log("  collect_path: %s -> %s", src, localPath)
		return map[string]string{"value": localPath}, nil
	default:
		return nil, fmt.Errorf("collect_path: unsupported path kind %q for %s", kind, src)
	}
}

// Legacy collect_path callers may have no action/scenario deadline. Preserve
// their existing transfer behavior; bounded callers use the verified stream.
func downloadCollectedPath(ctx context.Context, node interface {
	Download(string, string) error
	DownloadContext(context.Context, string, string) error
}, remote, local string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, bounded := ctx.Deadline(); bounded {
		return node.DownloadContext(ctx, remote, local)
	}
	return node.Download(remote, local)
}

// defaultCollectMaxBytes bounds a collected directory: logs and samples, not data.
const defaultCollectMaxBytes = 2 << 30

// parseCollectSize reads the size command's answer: exactly one non-negative integer that fits an int64.
func parseCollectSize(out string) (int64, error) {
	f := strings.Fields(out)
	if len(f) != 1 {
		return 0, fmt.Errorf("want one integer, got %q", out)
	}
	v, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("not a non-negative byte count: %q", f[0])
	}
	return v, nil
}

// collectPathSizeCommand prints a directory's apparent size in bytes: what tar would read, a sparse file counted
// at its logical size, not its allocation. GNU du -sb; else (BSD, macOS) the sum of stat -f %z over its files.
// Exactly one integer, or a failure.
func collectPathSizeCommand(dir string) string {
	q := execShellQuote(dir)
	return fmt.Sprintf(`if s=$(du -sb %[1]s 2>/dev/null); then printf '%%s\n' "${s%%%%[[:space:]]*}"; `+
		`else set -o pipefail; find %[1]s -type f -exec stat -f %%z {} + | awk '{t += $1} END {printf "%%d\n", t}'; fi`, q)
}

func collectPathTarCommand(archive, parent, base string) string {
	return fmt.Sprintf(`err="$(mktemp)"
tar -czf %s -C %s %s 2>"$err"
rc=$?
cat "$err" >&2
if [ "$rc" -eq 1 ] && grep -qi 'file changed as we read it' "$err" && [ -s %s ]; then
  rm -f "$err"
  exit 0
fi
rm -f "$err"
exit "$rc"`,
		execShellQuote(archive), execShellQuote(parent), execShellQuote(base), execShellQuote(archive))
}
