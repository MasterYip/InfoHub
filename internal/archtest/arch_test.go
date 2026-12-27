// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package archtest enforces acyclic layering rules adapted from ARK Studio:
//
//	cmd/*    -> anything below
//	api      -> domain, store, platform
//	domain   -> other domains, store, platform
//	store    -> store, platform
//	platform -> platform
//
// domain and store packages may not import net/http (except explicit outbound
// client packages listed in outboundHTTP).
package archtest

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const module = "infohub/go/"

var platformLeaves = map[string]bool{
	"platform": true, "sqlitedb": true, "stream": true, "webui": true,
	"config": true, "dates": true, "backup": true,
}

var outboundHTTP = map[string]bool{
	"internal/ark":      true,
	"internal/organize": true,
	"internal/apps":     true,
}

var allowed = map[string]map[string]bool{
	"cmd":      {"cmd": true, "api": true, "domain": true, "store": true, "platform": true},
	"api":      {"api": true, "domain": true, "store": true, "platform": true},
	"domain":   {"domain": true, "store": true, "platform": true},
	"store":    {"store": true, "platform": true},
	"platform": {"platform": true},
	"test":     {},
}

// Layer classifies a module-relative package path.
func Layer(pkg string) string {
	p := strings.TrimPrefix(pkg, "internal/")
	first := strings.SplitN(p, "/", 2)[0]
	switch {
	case strings.HasPrefix(pkg, "cmd/"):
		return "cmd"
	case first == "archtest":
		return "test"
	case platformLeaves[first]:
		return "platform"
	case first == "store":
		return "store"
	case first == "server":
		return "api"
	default:
		return "domain"
	}
}

func violations(t *testing.T) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-f", "{{.ImportPath}}{{range .Imports}} {{.}}{{end}}", "./...")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var bad []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		from := strings.TrimPrefix(fields[0], module)
		lf := Layer(from)
		for _, imp := range fields[1:] {
			if imp == "net/http" && (lf == "domain" || lf == "store") && !outboundHTTP[from] {
				bad = append(bad, from+" -> net/http")
				continue
			}
			if !strings.HasPrefix(imp, module) {
				continue
			}
			to := strings.TrimPrefix(imp, module)
			if !allowed[lf][Layer(to)] {
				bad = append(bad, from+" -> "+to)
			}
		}
	}
	sort.Strings(bad)
	return bad
}

func readAllowlist(t *testing.T) map[string]bool {
	t.Helper()
	f, err := os.Open("allowlist.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			out[line] = true
		}
	}
	return out
}

func TestDependencyRules(t *testing.T) {
	bad := violations(t)
	allow := readAllowlist(t)
	seen := map[string]bool{}
	for _, e := range bad {
		seen[e] = true
		if !allow[e] {
			t.Errorf("forbidden import (not in allowlist.txt): %s", e)
		}
	}
	for e := range allow {
		if !seen[e] {
			t.Errorf("allowlist.txt entry no longer violated, remove it: %s", e)
		}
	}
}
