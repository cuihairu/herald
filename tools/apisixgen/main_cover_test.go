package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestMainProcessSuccessPath builds the tool with `go build -cover`, runs it
// as a real child process under GOCOVERDIR against a minimal fixture tree,
// and asserts that main's statements were executed. The child renders the
// config and route table to files and exits 0, so the coverage dump is
// flushed. The only uncovered statement left is the os.Exit(1) failure
// path: exiting skips the profile dump by design, which the Go toolchain
// cannot measure.
func TestMainProcessSuccessPath(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "apisixgen-under-cover")
	build := exec.Command("go", "build", "-cover", "-coverpkg=./...", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build -cover: %v\n%s", err, out)
	}

	serverPath, configPath, templatePath := writeRunFixture(t, "")
	out := filepath.Join(t.TempDir(), "apisix.yaml")
	routesOut := filepath.Join(t.TempDir(), "routes.md")

	covdir := t.TempDir()
	cmd := exec.Command(bin,
		"-config", configPath,
		"-template", templatePath,
		"-api-server", serverPath,
		"-out", out,
		"-routes", routesOut)
	cmd.Env = append(os.Environ(), "GOCOVERDIR="+covdir)
	var logs strings.Builder
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child did not exit cleanly: %v; output: %q", err, logs.String())
	}
	for _, path := range []string{out, routesOut} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("child did not write %s: %v", path, err)
		}
	}
	assertApisixgenMainCovered(t, covdir)
}

// assertApisixgenMainCovered converts the GOCOVERDIR dump to a text profile
// and asserts that every statement of main() is covered, except the os.Exit
// line: exiting skips the dump by design, so that statement is unmeasurable
// by the Go toolchain (registered in KNOWN_UNCOVERABLE.md like every other
// main()).
func assertApisixgenMainCovered(t *testing.T, covdir string) {
	t.Helper()

	prof := filepath.Join(t.TempDir(), "main.cov")
	conv := exec.Command("go", "tool", "covdata", "textfmt", "-i", covdir, "-o", prof)
	if out, err := conv.CombinedOutput(); err != nil {
		t.Fatalf("covdata textfmt: %v\n%s", err, out)
	}

	// HERALD_MAIN_COVERDIR (CI coverage-merge flow): keep the converted
	// dump outside t.TempDir() so tools/covermerge.py can fold these
	// subprocess counts into the gate profile.
	if dir := os.Getenv("HERALD_MAIN_COVERDIR"); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("HERALD_MAIN_COVERDIR mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "apisixgen.cov"), []byte(mustReadFile(t, prof)), 0o644); err != nil {
			t.Fatalf("persist converted profile: %v", err)
		}
	}
	data := mustReadFile(t, prof)

	src := mustReadFile(t, "main.go")
	start, end := mainFuncRange(string(src))
	exitLn := findLine(string(src), "os.Exit(1)")

	re := regexp.MustCompile(regexp.QuoteMeta("github.com/cuihairu/herald/tools/apisixgen/main.go") + `:(\d+)\.\d+,(\d+)\.\d+ (\d+) (\d+)`)
	seen := false
	for _, line := range strings.Split(string(data), "\n") {
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ln, endLn, cnt := atoiOf(t, m[1]), atoiOf(t, m[2]), atoiOf(t, m[4])
		if ln < start || ln > end {
			continue
		}
		if cnt == 0 {
			// A block whose span covers the os.Exit statement is exempt:
			// exiting skips the GOCOVERDIR dump by design.
			if ln <= exitLn && exitLn <= endLn {
				continue
			}
			t.Errorf("main:%d was not covered by the child run", ln)
		}
		seen = true
	}
	if !seen {
		t.Fatalf("no coverage blocks inside main() [%d,%d] in the dump", start, end)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func findLine(src, needle string) int {
	for i, l := range strings.Split(src, "\n") {
		if strings.Contains(l, needle) {
			return i + 1
		}
	}
	return 0
}

// mainFuncRange returns the [start, end] line numbers of func main.
func mainFuncRange(src string) (int, int) {
	lines := strings.Split(src, "\n")
	start, depth := 0, 0
	for i, l := range lines {
		if start == 0 && strings.HasPrefix(l, "func main()") {
			start = i + 1
			depth = 1
			continue
		}
		if start != 0 {
			depth += strings.Count(l, "{") - strings.Count(l, "}")
			if depth == 0 {
				return start, i + 1
			}
		}
	}
	return start, start
}

func atoiOf(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}
