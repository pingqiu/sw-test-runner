package infra

import "testing"

// A native node already running as root runs a root command as it is: no
// sudo, whose per-call hostname lookup stalls every caller for the
// resolver's 5 s timeout when one DNS reply is lost. Any other node, or a
// native one not root, keeps sudo -n.
func TestRootCommandSkipsSudoOnlyForANativeRoot(t *testing.T) {
	defer func(f func() int) { geteuid = f }(geteuid)
	cases := []struct {
		native bool
		euid   int
		cmd    string
		want   string
	}{
		{true, 0, "dd if=/dev/zero of=/dev/null count=1", "dd if=/dev/zero of=/dev/null count=1"},
		{true, 0, "a; b | c", "a; b | c"},
		{true, 1000, "dd if=x", "sudo -n dd if=x"},
		{true, 1000, "a; b", "sudo -n sh -c 'a; b'"},
		{false, 0, "dd if=x", "sudo -n dd if=x"},
		{false, 0, "it's; b", "sudo -n sh -c 'it'\"'\"'s; b'"},
	}
	for _, c := range cases {
		geteuid = func() int { return c.euid }
		n := &Node{IsNative: c.native}
		if got := n.rootCommand(c.cmd); got != c.want {
			t.Errorf("native %v euid %d %q: %q, want %q", c.native, c.euid, c.cmd, got, c.want)
		}
	}
}
