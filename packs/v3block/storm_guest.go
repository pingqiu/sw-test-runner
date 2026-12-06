package v3block

// The storm's guests: every volume of the set formatted and
// mounted on the host, one guest process per volume writing to it, its
// acknowledged writes recorded in a ledger on the host's own disk
// (packs/v3block/stormguest), and a check that each volume holds every one.

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// mountOf is where volume v is mounted under root.
func mountOf(root string, v *vsVolume) string { return path.Join(root, v.Name) }

// v3VsMount formats every selected volume's block device (ext4) and mounts it
// at <mount_root>/<volume>. Required: mount_root (an absolute path).
func v3VsMount(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_mount")
	if err != nil {
		return nil, err
	}
	root := requireParam(act, actx, "mount_root")
	if !path.IsAbs(root) || path.Clean(root) == "/" {
		return nil, fmt.Errorf("v3_vs_mount: mount_root %q must be an absolute path below /", root)
	}
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		dev, why := setDeviceOf(ctx, node, v.NQN, 5*time.Second)
		if why != "" {
			return outcome{Result: "unknown", Detail: why}
		}
		mnt := mountOf(root, v)
		cmd := fmt.Sprintf("set -e; mkfs.ext4 -F -q %s; mkdir -p %s; mount %s %s", shellQuote(dev), shellQuote(mnt), shellQuote(dev), shellQuote(mnt))
		_, stderr, code, err := node.RunRoot(ctx, "bash -c "+shellQuote(cmd))
		if err != nil || code != 0 {
			return outcome{Result: "unknown", Detail: fmt.Sprintf("format and mount %s at %s: code %d %s %v", dev, mnt, code, setFirstLine(stderr), err)}
		}
		return outcome{Result: "ok"}
	})
	return report(actx, act, "v3_vs_mount", outs)
}

// v3VsUmount unmounts every selected volume from <mount_root>/<volume>.
// Required: mount_root.
func v3VsUmount(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_umount")
	if err != nil {
		return nil, err
	}
	root := requireParam(act, actx, "mount_root")
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		mnt := mountOf(root, v)
		_, stderr, code, err := node.RunRoot(ctx, "umount "+shellQuote(mnt))
		if err != nil || code != 0 {
			return outcome{Result: "unknown", Detail: fmt.Sprintf("umount %s: code %d %s %v", mnt, code, setFirstLine(stderr), err)}
		}
		return outcome{Result: "ok"}
	})
	return report(actx, act, "v3_vs_umount", outs)
}

// guestArgs are the stormguest run flags an action passes through, with the
// storm's defaults.
var guestArgs = []struct{ param, flag, def string }{
	{"block_iops", "block-iops", "20"},
	{"file_ops", "file-ops", "5"},
	{"block_mib", "block-mib", "256"},
	{"dirs", "dirs", "20"},
	{"max_files", "max-files", "2000"},
	{"stuck_after_seconds", "stuck-after", "60"},
}

var guestNumber = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// v3VsGuest runs the guests or checks what they acknowledged.
//
// mode run: one guest process per selected volume, ALL at once (the set's
// parallel bound does not apply: the guests are the load), each for
// duration_seconds on <mount_root>/<volume>, its ledger
// <ledger_dir>/<volume>.jsonl (a new file: a step's ledger is its own). A
// guest that exits non-zero is an unknown outcome (its ledger holds what it
// acknowledged, and its failed or stuck operation). Required: guest_bin,
// mount_root, ledger_dir, duration_seconds. Optional: seed (1; the volume's
// index is added), block_iops, file_ops, block_mib, dirs, max_files,
// stuck_after_seconds.
//
// mode verify: each volume's directory against its ledger (the final state).
// A volume that does not hold an acknowledged write is refused (the product
// returned other data), with the first findings.
func v3VsGuest(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_guest")
	if err != nil {
		return nil, err
	}
	mode := requireParam(act, actx, "mode")
	bin, root, ledgers := requireParam(act, actx, "guest_bin"), requireParam(act, actx, "mount_root"), requireParam(act, actx, "ledger_dir")
	if bin == "" || root == "" || ledgers == "" {
		return nil, errors.New("v3_vs_guest: guest_bin, mount_root and ledger_dir are required")
	}
	ledgerOf := func(v *vsVolume) string { return path.Join(ledgers, v.Name+".jsonl") }
	sel := s.selectVolumes(act)
	switch mode {
	case "run":
		secs := actions.ParseInt(optionalParam(act, "duration_seconds"), 0)
		if secs <= 0 {
			return nil, errors.New("v3_vs_guest: duration_seconds (> 0) is required for mode run")
		}
		seed := int64(actions.ParseInt(optionalParam(act, "seed"), 1))
		flags, err := guestFlags(func(k string) string { return optionalParam(act, k) })
		if err != nil {
			return nil, err
		}
		if _, _, code, err := node.RunRoot(ctx, "mkdir -p "+shellQuote(ledgers)); err != nil || code != 0 {
			return nil, fmt.Errorf("v3_vs_guest: ledger_dir %s: code %d %v", ledgers, code, err)
		}
		index := map[string]int{}
		for k, i := range sel {
			index[s.Volumes[i].Name] = k
		}
		all := *s
		all.Parallel = len(sel) // every guest at once
		outs := all.forEach(ctx, sel, func(ctx context.Context, v *vsVolume) outcome {
			cmd := guestRunCommand(bin, mountOf(root, v), ledgerOf(v), v.Name, seed+int64(index[v.Name]), secs, flags)
			_, stderr, code, err := node.RunRoot(ctx, cmd)
			if err != nil || code != 0 {
				return outcome{Result: "unknown", Detail: fmt.Sprintf("guest: %s (code %d) %s %v", guestRunExit(code), code, setFirstLine(stderr), err)}
			}
			return outcome{Result: "ok"}
		})
		return report(actx, act, "v3_vs_guest run", outs)
	case "verify":
		outs := s.forEach(ctx, sel, func(ctx context.Context, v *vsVolume) outcome {
			stdout, stderr, code, err := node.RunRoot(ctx, fmt.Sprintf("%s verify --dir %s --ledger %s", shellQuote(bin), shellQuote(mountOf(root, v)), shellQuote(ledgerOf(v))))
			return guestVerifyOutcome(stdout, stderr, code, err)
		})
		// The checkers need a volume that returned other data (refused: a
		// FAIL) apart from one that could not be checked (unknown).
		refused, unknown := guestVerifyCounts(outs)
		if act.SaveAs != "" {
			actx.Vars[act.SaveAs+"_refused"], actx.Vars[act.SaveAs+"_unknown"] = strconv.Itoa(refused), strconv.Itoa(unknown)
			actx.Vars[act.SaveAs+"_volumes"] = strconv.Itoa(len(outs))
		}
		return report(actx, act, "v3_vs_guest verify", outs)
	default:
		return nil, fmt.Errorf("v3_vs_guest: mode %q is run or verify", mode)
	}
}

// guestFlags are the stormguest run flags from the action's params (param
// returns "" for one not given): the plan's default for a missing one, and an
// error for one that is not a number.
func guestFlags(param func(string) string) ([]string, error) {
	var flags []string
	for _, a := range guestArgs {
		val := param(a.param)
		if val == "" {
			val = a.def
		}
		if !guestNumber.MatchString(val) {
			return nil, fmt.Errorf("v3_vs_guest: %s %q is not a number", a.param, val)
		}
		if strings.HasSuffix(a.flag, "-after") {
			val += "s"
		}
		flags = append(flags, "--"+a.flag+"="+val)
	}
	return flags, nil
}

// guestRunCommand is one volume's guest command line.
func guestRunCommand(bin, dir, ledger, volume string, seed int64, secs int, flags []string) string {
	return fmt.Sprintf("%s run --dir %s --ledger %s --volume %s --seed %d --duration %ds %s",
		shellQuote(bin), shellQuote(dir), shellQuote(ledger), shellQuote(volume), seed, secs, strings.Join(flags, " "))
}

// guestVerifyOutcome is a volume's outcome from stormguest verify: exit 0 ok,
// 3 refused (the volume does not hold an acknowledged write: the product
// returned other data), anything else unknown (nothing was judged).
func guestVerifyOutcome(stdout, stderr string, code int, err error) outcome {
	switch {
	case err != nil:
		return outcome{Result: "unknown", Detail: err.Error()}
	case code == 0:
		return outcome{Result: "ok", Detail: setFirstLine(stdout)}
	case code == 3:
		return outcome{Result: "refused", Detail: "acknowledged writes not held: " + truncate(setFirstLine(stdout), 600)}
	default:
		return outcome{Result: "unknown", Detail: "verify: code " + strconv.Itoa(code) + " " + setFirstLine(stderr)}
	}
}

// guestVerifyCounts counts the volumes a verify refused and the ones it
// could not check.
func guestVerifyCounts(outs []outcome) (refused, unknown int) {
	for _, o := range outs {
		switch o.Result {
		case "refused":
			refused++
		case "unknown":
			unknown++
		}
	}
	return refused, unknown
}

// guestRunExit names a stormguest run exit code (cmd/stormguest).
func guestRunExit(code int) string {
	switch code {
	case 1:
		return "an operation failed, or none ran"
	case 2:
		return "refused before it wrote anything (configuration, or a ledger on the tested file system)"
	case 4:
		return "interrupted before the planned duration"
	case 5:
		return "killed past its bound and reaped (an operation never returned)"
	case 6:
		return "not terminal: the guest was not reaped, or its ledger's end was not written (no final verify judges it)"
	default:
		return "ended"
	}
}
