package v3block

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

// remoteNodeGaps lists, for each remote (not is_local) node of a scenario's
// topology, the connection fields the runner needs that are missing or do not
// resolve: host, user, key, and host_key, which infra.Node.Connect requires
// (an operator-approved OpenSSH public host key, checked with
// ssh.FixedHostKey; empty refuses the connection). Values resolve in one pass
// against vars, as cli resolveTopologyValue does; host_key must then parse as
// one authorized-keys line.
func remoteNodeGaps(raw []byte, vars map[string]string) ([]string, error) {
	var sc struct {
		Topology struct {
			Nodes map[string]map[string]any `yaml:"nodes"`
		} `yaml:"topology"`
	}
	if err := yaml.Unmarshal(raw, &sc); err != nil {
		return nil, err
	}
	var gaps []string
	for name, n := range sc.Topology.Nodes {
		if local, _ := n["is_local"].(bool); local {
			continue
		}
		for _, f := range []string{"host", "user", "key", "host_key"} {
			v, _ := n[f].(string)
			r := resolveOnce(v, vars)
			if strings.TrimSpace(r) == "" || strings.Contains(r, "{{") {
				gaps = append(gaps, name+"."+f+" is missing or does not resolve")
				continue
			}
			if f == "host_key" {
				if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(r)); err != nil {
					gaps = append(gaps, name+".host_key does not parse as an OpenSSH public key: "+err.Error())
				}
			}
		}
	}
	return gaps, nil
}

// L-3's loader is a remote ssh node: with the run's values given, every
// field the runner's connection needs resolves, the host key included. The
// same check refuses the loader node as it was merged without host_key.
func TestL3RemoteNodesCarryWhatTheRunnerConnectionNeeds(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "scenarios", "v3block", "l3-renewal-load.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	env, _ := l3Scenario(t)
	vars := map[string]string{}
	for k, v := range env {
		vars[k] = v
	}
	vars["loader_host"], vars["loader_key"] = "10.0.0.2", "/root/.ssh/l3_loader"
	vars["loader_host_key"] = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJ6BLPFxXNuvypUJKDJ32K84AN03w2LkN+GGXH3mJsAo"
	gaps, err := remoteNodeGaps(raw, vars)
	if err != nil {
		t.Fatal(err)
	}
	if len(gaps) > 0 {
		t.Fatalf("remote nodes the runner cannot connect to: %v", gaps)
	}
	merged := []byte("topology:\n  nodes:\n    host:\n      is_local: true\n    loader:\n      host: \"{{ loader_host }}\"\n      user: \"{{ loader_user }}\"\n      key: \"{{ loader_key }}\"\n")
	if g, _ := remoteNodeGaps(merged, vars); len(g) != 1 || !strings.Contains(g[0], "loader.host_key") {
		t.Fatalf("the loader node without host_key: %v; want refused for its host_key", g)
	}
}
