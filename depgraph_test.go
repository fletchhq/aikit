package aikit_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The module graph rules, checked with the go command in module mode so
// go.work cannot hide a missing or forbidden requirement. aikit modules
// resolve from this checkout through localModFile; Fletch modules at the
// versions the go.mod files pin.

const (
	root   = "github.com/fletchhq/aikit"
	fletch = "github.com/fletchhq/fletch"
)

type listedPkg struct {
	path, module string
	std          bool
	imports      []string
}

func goCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", append([]string{args[0], "-modfile=" + localModFile(t, dir)}, args[1:]...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("go %s in %s: %v\n%s", strings.Join(args, " "), dir, err, stderr)
	}
	return string(out)
}

// deps lists the packages matched by patterns and everything they import.
func deps(t *testing.T, dir string, withTests bool, patterns ...string) []listedPkg {
	t.Helper()
	args := []string{"-deps", "-f", "{{.ImportPath}}|{{.Standard}}|{{with .Module}}{{.Path}}{{end}}|{{join .Imports \",\"}}"}
	if withTests {
		args = append(args, "-test")
	}
	out := goCmd(t, dir, append(append([]string{"list"}, args...), patterns...)...)
	var pkgs []listedPkg
	for line := range strings.Lines(out) {
		f := strings.Split(strings.TrimSpace(line), "|")
		if len(f) != 4 {
			continue
		}
		path, _, _ := strings.Cut(f[0], " ")
		p := listedPkg{path: path, std: f[1] == "true", module: f[2]}
		if f[3] != "" {
			p.imports = strings.Split(f[3], ",")
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		t.Fatalf("go list -deps in %s listed nothing", dir)
	}
	return pkgs
}

func isAikit(path string) bool  { return path == root || strings.HasPrefix(path, root+"/") }
func isFletch(path string) bool { return path == fletch || strings.HasPrefix(path, fletch+"/") }

// firstParty reports whether path is in an aikit or Fletch module.
func firstParty(path string) bool { return isAikit(path) || isFletch(path) }

func modulePath(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(goCmd(t, dir, "list", "-m"))
}

func requiredModules(t *testing.T, dir string) []string {
	t.Helper()
	return strings.Fields(goCmd(t, dir, "list", "-m", "-f", "{{.Path}}", "all"))
}

// mods turns aikit directories ("." for the root) and fletch:<dir> names
// into module paths.
func mods(names ...string) []string {
	var out []string
	for _, n := range names {
		switch {
		case n == ".":
			out = append(out, root)
		case strings.HasPrefix(n, "fletch:"):
			out = append(out, fletch+"/"+strings.TrimPrefix(n, "fletch:"))
		default:
			out = append(out, root+"/"+n)
		}
	}
	return out
}

// TestStdlibOnlyLeaves: aikit and aikit/mcp need nothing outside the
// standard library, tests included.
func TestStdlibOnlyLeaves(t *testing.T) {
	for _, dir := range []string{".", "mcp"} {
		t.Run(dir, func(t *testing.T) {
			self := modulePath(t, dir)
			if mods := requiredModules(t, dir); !slices.Equal(mods, []string{self}) {
				t.Errorf("%s requires other modules: %v", self, mods[1:])
			}
			for _, p := range deps(t, dir, true, "./...") {
				if !p.std && p.module != self {
					t.Errorf("%s depends on %s (module %q)", self, p.path, p.module)
				}
			}
		})
	}
}

// TestAdaptersDependOnlyOnTheirContract: each provider requires, from aikit
// and Fletch, only the contract modules it implements, tests included. The
// stdlib-only adapters require nothing else at all.
func TestAdaptersDependOnlyOnTheirContract(t *testing.T) {
	for _, c := range []struct {
		dir        string
		contracts  []string
		stdlibOnly bool
	}{
		{"openai", mods("."), true},
		{"anthropic", mods("."), true},
		{"gemini", mods("."), true},
		{"bedrock", mods("."), false},
		{"vertex", mods(".", "gemini"), false},
		{"mcp/conformance", mods(".", "mcp"), false},
		{"obs", mods("."), false},
		// agent's leaves come with it; TestRuntimeDependsOnlyOnLeaves holds
		// nock's own imports to aikit, agent, and Fletch nock.
		{"nock", mods(".", "agent", "fletch:nock", "fletch:quiver", "fletch:pubsub", "fletch:router", "fletch:audit", "fletch:cli"), false},
	} {
		t.Run(c.dir, func(t *testing.T) {
			t.Setenv("CGO_ENABLED", "0")
			self := modulePath(t, c.dir)
			allowed := append([]string{self}, c.contracts...)
			for _, m := range requiredModules(t, c.dir) {
				if (c.stdlibOnly || firstParty(m)) && !slices.Contains(allowed, m) {
					t.Errorf("%s requires %s", self, m)
				}
			}
			for _, p := range deps(t, c.dir, true, "./...") {
				if p.std || slices.Contains(allowed, p.module) {
					continue
				}
				if c.stdlibOnly || firstParty(p.path) {
					t.Errorf("%s depends on %s (module %q)", self, p.path, p.module)
				}
			}
		})
	}
}

// TestRuntimeDependsOnlyOnLeaves: agent requires, from aikit and Fletch,
// only the stdlib-only leaves it builds on, tests included. The packages of
// live, nock, and converse import only their contract; their module
// graphs, tests included, add nothing beyond the contract and agent's
// leaves.
func TestRuntimeDependsOnlyOnLeaves(t *testing.T) {
	agentLeaves := mods(".", "fletch:quiver", "fletch:pubsub", "fletch:router", "fletch:audit", "fletch:cli")
	for _, c := range []struct {
		dir      string
		contract []string
	}{
		{"agent", agentLeaves},
		{"live", mods(".", "agent", "fletch:live", "fletch:crest")},
		{"nock", mods(".", "agent", "fletch:nock")},
		{"converse", mods(".", "agent", "fletch:quiver", "fletch:router")},
	} {
		t.Run(c.dir, func(t *testing.T) {
			t.Setenv("CGO_ENABLED", "0")
			self := modulePath(t, c.dir)
			direct := append([]string{self}, c.contract...)
			graph := append(slices.Clone(direct), agentLeaves...)
			for _, m := range requiredModules(t, c.dir) {
				if firstParty(m) && !slices.Contains(graph, m) {
					t.Errorf("%s requires %s", self, m)
				}
			}
			for _, p := range deps(t, c.dir, true, "./...") {
				if firstParty(p.path) && !slices.Contains(graph, p.module) {
					t.Errorf("%s depends on %s (module %q)", self, p.path, p.module)
				}
			}
			pkgs := deps(t, c.dir, false, "./...")
			moduleOf := map[string]string{}
			for _, p := range pkgs {
				moduleOf[p.path] = p.module
			}
			for _, p := range pkgs {
				if p.module != self {
					continue
				}
				for _, imp := range p.imports {
					if firstParty(imp) && !slices.Contains(direct, moduleOf[imp]) {
						t.Errorf("%s imports %s (module %q)", p.path, imp, moduleOf[imp])
					}
				}
			}
		})
	}
}

// TestStandaloneExampleSkipsFletch: the standalone example builds with no
// Fletch meta-module in its graph.
func TestStandaloneExampleSkipsFletch(t *testing.T) {
	dir := filepath.Join("examples", "standalone-ai")
	if slices.Contains(requiredModules(t, dir), fletch) {
		t.Errorf("%s requires %s", dir, fletch)
	}
	for _, p := range deps(t, dir, true, "./...") {
		if p.module == fletch {
			t.Errorf("%s imports %s from the Fletch meta-module", dir, p.path)
		}
	}
}

// TestNoOtelOutsideObs: OpenTelemetry stays isolated to obs and never leaks
// into any other aikit module, tests included.
func TestNoOtelOutsideObs(t *testing.T) {
	for _, dir := range []string{".", "mcp", "openai", "anthropic", "gemini", "bedrock", "vertex", "agent", "nock", "live", "converse"} {
		t.Run(dir, func(t *testing.T) {
			for _, m := range requiredModules(t, dir) {
				if strings.HasPrefix(m, "go.opentelemetry.io/") {
					t.Errorf("%s requires OpenTelemetry module %s", dir, m)
				}
			}
			for _, p := range deps(t, dir, true, "./...") {
				if strings.HasPrefix(p.path, "go.opentelemetry.io/") {
					t.Errorf("%s depends on OpenTelemetry package %s", dir, p.path)
				}
			}
		})
	}
}
