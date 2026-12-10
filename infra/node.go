package infra

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/pingqiu/sw-test-runner/childcg"
)

// Node represents an SSH-accessible (or local WSL2/native) machine.
type Node struct {
	Host     string
	User     string
	KeyFile  string
	HostKey  string // Operator-approved OpenSSH public host key; required for remote SSH.
	IsLocal  bool   // WSL2 mode: use exec.CommandContext via wsl instead of SSH
	IsNative bool   // Native local mode: use bash -c directly (for Linux agents)

	mu     sync.Mutex
	client *ssh.Client
}

// Connect establishes the SSH connection (no-op for local/native mode).
func (n *Node) Connect() error {
	if n.IsLocal || n.IsNative {
		return nil
	}
	config, err := n.sshConfig()
	if err != nil {
		return err
	}
	addr := n.sshAddress()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.client, err = ssh.Dial("tcp", addr, config)
	if err != nil {
		return fmt.Errorf("SSH dial %s: %w", addr, err)
	}
	return nil
}

func (n *Node) sshConfig() (*ssh.ClientConfig, error) {
	hostKey, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(n.HostKey))
	if err != nil || len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 || bytes.ContainsAny(bytes.TrimSpace([]byte(n.HostKey)), "\r\n") {
		return nil, fmt.Errorf("SSH host %s requires one approved public host key (no options)", n.sshAddress())
	}

	key, err := os.ReadFile(n.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("read SSH key %s: %w", n.KeyFile, err)
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("parse SSH key: %w", err)
	}

	algorithms := []string{hostKey.Type()}
	if hostKey.Type() == ssh.KeyAlgoRSA {
		algorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return &ssh.ClientConfig{
		User:              n.User,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback:   ssh.FixedHostKey(hostKey),
		HostKeyAlgorithms: algorithms,
		Timeout:           10 * time.Second,
	}, nil
}

func (n *Node) sshAddress() string {
	if _, _, err := net.SplitHostPort(n.Host); err == nil {
		return n.Host
	}
	return net.JoinHostPort(strings.Trim(n.Host, "[]"), "22")
}

// Run executes a command and returns stdout, stderr, exit code.
// Cancelling an SSH command aborts that connection; reconnect before reuse.
func (n *Node) Run(ctx context.Context, cmd string) (stdout, stderr string, exitCode int, err error) {
	if n.IsNative {
		return n.runNative(ctx, cmd)
	}
	if n.IsLocal {
		return n.runLocal(ctx, cmd)
	}
	return n.runSSH(ctx, cmd)
}

// endedErr is a command's error once its caller's context ended: the
// context's error, joined after a failed leaf end (a run stop), which is
// never dropped behind it.
func endedErr(ctx context.Context, err error) error {
	cerr := fmt.Errorf("command timed out: %w", ctx.Err())
	if childcg.EndFailed(err) {
		return errors.Join(err, cerr)
	}
	return cerr
}

func (n *Node) runNative(ctx context.Context, cmd string) (string, string, int, error) {
	c := childcg.CommandContext(ctx, "bash", "-c", cmd)
	var outBuf, errBuf bytes.Buffer
	c.Stdout = &outBuf
	c.Stderr = &errBuf

	err := c.Run()
	if ctx.Err() != nil {
		return outBuf.String(), errBuf.String(), -1, endedErr(ctx, err)
	}
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return outBuf.String(), errBuf.String(), exitErr.ExitCode(), nil
		}
		return outBuf.String(), errBuf.String(), -1, err
	}
	return outBuf.String(), errBuf.String(), 0, nil
}

func (n *Node) runLocal(ctx context.Context, cmd string) (string, string, int, error) {
	var c *childcg.Cmd
	if runtime.GOOS == "windows" {
		c = childcg.CommandContext(ctx, "wsl", "-e", "bash", "-c", cmd)
	} else {
		c = childcg.CommandContext(ctx, "bash", "-c", cmd)
	}
	var outBuf, errBuf bytes.Buffer
	c.Stdout = &outBuf
	c.Stderr = &errBuf

	err := c.Run()
	if ctx.Err() != nil {
		return outBuf.String(), errBuf.String(), -1, endedErr(ctx, err)
	}
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return outBuf.String(), errBuf.String(), exitErr.ExitCode(), nil
		}
		return outBuf.String(), errBuf.String(), -1, err
	}
	return outBuf.String(), errBuf.String(), 0, nil
}

func (n *Node) runSSH(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	if n.client == nil {
		n.mu.Unlock()
		return "", "", -1, fmt.Errorf("SSH not connected")
	}
	client := n.client
	session, err := client.NewSession()
	n.mu.Unlock()
	if err != nil {
		return "", "", -1, fmt.Errorf("new SSH session: %w", err)
	}
	defer session.Close()

	var outBuf, errBuf bytes.Buffer
	session.Stdout = &outBuf
	session.Stderr = &errBuf

	done := make(chan error, 1)
	go func() { done <- session.Run(cmd) }()

	select {
	case <-ctx.Done():
		_ = session.Signal(ssh.SIGKILL)
		// Abort this connection even if the peer never sends an exit receipt.
		// Run/Wait joins both output copy goroutines before buffers are read.
		_ = client.Close()
		<-done
		return outBuf.String(), errBuf.String(), -1, fmt.Errorf("command timed out: %w", ctx.Err())
	case err := <-done:
		if err != nil {
			if exitErr, ok := err.(*ssh.ExitError); ok {
				return outBuf.String(), errBuf.String(), exitErr.ExitStatus(), nil
			}
			return outBuf.String(), errBuf.String(), -1, err
		}
		return outBuf.String(), errBuf.String(), 0, nil
	}
}

// RunRoot executes a command as root: with sudo -n (non-interactive), or
// as it is on a native node already running as root.
func (n *Node) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, n.rootCommand(cmd))
}

// geteuid is the runner's effective user id (a test's seam).
var geteuid = os.Geteuid

// rootCommand is cmd as RunRoot runs it. A native node already running as
// root runs it as it is: sudo would add nothing but its per-call hostname
// lookup, which holds every concurrent caller for the resolver's timeout
// (5 s) when one DNS reply is lost. Otherwise sudo -n, and a compound
// command (containing ; && || |) is wrapped in sh -c '...' so the whole
// command runs under sudo, not just its first part.
func (n *Node) rootCommand(cmd string) string {
	if n.IsNative && geteuid() == 0 {
		return cmd
	}
	if strings.ContainsAny(cmd, ";|&") {
		// Escape single quotes in cmd for sh -c wrapping.
		escaped := strings.ReplaceAll(cmd, "'", "'\"'\"'")
		return "sudo -n sh -c '" + escaped + "'"
	}
	return "sudo -n " + cmd
}

// Upload copies a local file to the remote node via SCP.
func (n *Node) Upload(local, remote string) error {
	if n.IsNative {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		_, stderr, code, err := n.Run(ctx, fmt.Sprintf("cp %s %s && chmod +x %s", local, remote, remote))
		if err != nil || code != 0 {
			return fmt.Errorf("native upload: code=%d stderr=%s err=%v", code, stderr, err)
		}
		return nil
	}
	if n.IsLocal {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		src := local
		if runtime.GOOS == "windows" {
			src = ToWSLPath(local)
		}
		_, stderr, code, err := n.Run(ctx, fmt.Sprintf("cp %s %s && chmod +x %s", src, remote, remote))
		if err != nil || code != 0 {
			return fmt.Errorf("local upload: code=%d stderr=%s err=%v", code, stderr, err)
		}
		return nil
	}
	return n.scpUpload(local, remote)
}

func (n *Node) scpUpload(local, remote string) error {
	data, err := os.ReadFile(local)
	if err != nil {
		return fmt.Errorf("read local file %s: %w", local, err)
	}

	n.mu.Lock()
	if n.client == nil {
		n.mu.Unlock()
		return fmt.Errorf("SSH not connected")
	}
	session, err := n.client.NewSession()
	n.mu.Unlock()
	if err != nil {
		return fmt.Errorf("new SSH session: %w", err)
	}
	defer session.Close()

	// Use cat+chmod over stdin — simpler and more reliable than SCP protocol.
	w, err := session.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}

	go func() {
		w.Write(data)
		w.Close()
	}()

	cmd := fmt.Sprintf("cat > %s && chmod +x %s", remote, remote)
	if err := session.Run(cmd); err != nil {
		return fmt.Errorf("upload run: %w", err)
	}
	return nil
}

// Download copies a remote file to local via SCP.
func (n *Node) Download(remote, local string) error {
	if n.IsNative {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		_, stderr, code, err := n.Run(ctx, fmt.Sprintf("cp %s %s", remote, local))
		if err != nil || code != 0 {
			return fmt.Errorf("native download: code=%d stderr=%s err=%v", code, stderr, err)
		}
		return nil
	}
	if n.IsLocal {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		dst := local
		if runtime.GOOS == "windows" {
			dst = ToWSLPath(local)
		}
		_, stderr, code, err := n.Run(ctx, fmt.Sprintf("cp %s %s", remote, dst))
		if err != nil || code != 0 {
			return fmt.Errorf("local download: code=%d stderr=%s err=%v", code, stderr, err)
		}
		return nil
	}
	return n.scpDownload(remote, local)
}

func (n *Node) scpDownload(remote, local string) error {
	n.mu.Lock()
	if n.client == nil {
		n.mu.Unlock()
		return fmt.Errorf("SSH not connected")
	}
	session, err := n.client.NewSession()
	n.mu.Unlock()
	if err != nil {
		return fmt.Errorf("new SSH session: %w", err)
	}
	defer session.Close()

	var buf bytes.Buffer
	session.Stdout = &buf
	if err := session.Run(fmt.Sprintf("cat %s", remote)); err != nil {
		return fmt.Errorf("read remote %s: %w", remote, err)
	}
	return os.WriteFile(local, buf.Bytes(), 0644)
}

// Kill sends SIGKILL to a process by PID.
func (n *Node) Kill(pid int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _, _, err := n.RunRoot(ctx, fmt.Sprintf("kill -9 %d", pid))
	return err
}

// HasCommand checks if a command is available on the node.
func (n *Node) HasCommand(cmd string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, code, err := n.Run(ctx, fmt.Sprintf("which %s", cmd))
	return err == nil && code == 0
}

// Close closes the SSH connection.
func (n *Node) Close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.client != nil {
		n.client.Close()
		n.client = nil
	}
}

// DialTCP opens a direct TCP connection through the SSH tunnel.
func (n *Node) DialTCP(addr string) (net.Conn, error) {
	if n.IsLocal || n.IsNative {
		return net.DialTimeout("tcp", addr, 5*time.Second)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.client == nil {
		return nil, fmt.Errorf("SSH not connected")
	}
	return n.client.Dial("tcp", addr)
}

// StreamRun executes a command and streams stdout to the writer.
func (n *Node) StreamRun(ctx context.Context, cmd string, w io.Writer) error {
	if n.IsNative {
		c := childcg.CommandContext(ctx, "bash", "-c", cmd)
		c.Stdout = w
		c.Stderr = w
		return c.Run()
	}
	if n.IsLocal {
		var c *childcg.Cmd
		if runtime.GOOS == "windows" {
			c = childcg.CommandContext(ctx, "wsl", "-e", "bash", "-c", cmd)
		} else {
			c = childcg.CommandContext(ctx, "bash", "-c", cmd)
		}
		c.Stdout = w
		c.Stderr = w
		return c.Run()
	}

	n.mu.Lock()
	if n.client == nil {
		n.mu.Unlock()
		return fmt.Errorf("SSH not connected")
	}
	session, err := n.client.NewSession()
	n.mu.Unlock()
	if err != nil {
		return err
	}
	defer session.Close()

	session.Stdout = w
	session.Stderr = w

	done := make(chan error, 1)
	go func() { done <- session.Run(cmd) }()

	select {
	case <-ctx.Done():
		_ = session.Signal(ssh.SIGKILL)
		return ctx.Err()
	case err := <-done:
		return err
	}
}

// ToWSLPath converts a Windows path to a WSL path.
func ToWSLPath(winPath string) string {
	p := strings.ReplaceAll(winPath, "\\", "/")
	if len(p) >= 2 && p[1] == ':' {
		drive := strings.ToLower(string(p[0]))
		p = "/mnt/" + drive + p[2:]
	}
	return p
}

func remoteName(path string) string {
	parts := strings.Split(path, "/")
	return parts[len(parts)-1]
}

func remoteDir(path string) string {
	idx := strings.LastIndex(path, "/")
	if idx < 0 {
		return "."
	}
	return path[:idx]
}
