package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var fixture = map[string]string{
	"go.mod":                      "module health-receiver\n\ngo 1.27\n",
	"internal/storage/schema.sql": "select 1;\n",
	"internal/words/words.go": `package words

import "fmt"

// Say words a number.
func Say(n int) string { return fmt.Sprint(n) }

func Unused() {}

type Loud string

func (l Loud) String() string { return string(l) }

func Shout(l Loud) string { return fmt.Sprint(l) }
`,
	"internal/other/words.go": `package words

func Say(n int) string { return "other" }
`,
	"internal/storage/calc.go": `package storage

import "health-receiver/internal/words"

type DB struct{ rules []Rule }

type Rule interface{ Apply(int) int }

type double struct{}

func (double) Apply(n int) int { return n * 2 }

type other struct{}

func (other) lonely() int { return 1 }

var registered = map[string]Rule{}

func register(name string, r Rule) { registered[name] = r }

func init() { register("double", double{}) }

var active bool

func configure() bool { active = true; return true }

var _ = configure()

func Sum(a, b int) int { return a + b }

func ByRule(n int) int { return registered["double"].Apply(n) }

func Card(n int) string { return words.Say(n) }

func Noise() string { return words.Shout("x") }

const (
	first = iota
	second
)
`,
	"internal/storage/calc_test.go": `package storage

import (
	"os"
	"testing"
)

func setup() {}

func TestMain(m *testing.M) { setup(); os.Exit(m.Run()) }

func TestSum(t *testing.T) { Sum(1, 2) }

func TestRule(t *testing.T) { ByRule(2) }

func TestCard(t *testing.T) { Card(3) }

func TestNoise(t *testing.T) { Noise() }

func TestActive(t *testing.T) { _ = active }

func TestConst(t *testing.T) { _ = second }

func TestSource(t *testing.T) { _, _ = os.ReadFile("calc.go") }
`,
}

func TestAffected(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for path, text := range fixture {
		write(path, text)
	}
	for _, name := range []string{"classify-test-lanes.sh", "insight-light-paths.sh"} {
		text, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		write("scripts/"+name, string(text))
	}
	write("scripts/storage-deps.txt", "internal/storage\ninternal/words\ninternal/other\n")
	git("init", "-q")
	git("add", "-A")
	git("commit", "-qm", "base")

	const calc, test, words = "internal/storage/calc.go", "internal/storage/calc_test.go", "internal/words/words.go"
	for _, c := range []struct {
		name, path, old, new string
		want                 string // tests, "all" or "none"; TestSource reads files and always runs
	}{
		{"a function", calc, "return a + b", "return b + a", "TestSource TestSum"},
		{"a function of another package", words, "fmt.Sprint(n)", "fmt.Sprintln(n)", "TestCard TestSource"},
		{"a method called through an interface of a registry", calc, "n * 2", "n + n", "TestRule TestSource"},
		{"what an init function registers", calc, `register("double", double{})`, `register("double", nil)`, "TestRule TestSource"},
		{"a method that only a library calls", words, "return string(l)", "return string(l) + \"!\"", "TestNoise TestSource"},
		{"a block of constants", calc, "first = iota", "first = iota + 1", "TestConst TestSource"},
		{"what the value of a variable sets on the way", calc, "active = true;", "active = false;", "TestActive TestSource"},
		{"another package under the same name", calc, `"health-receiver/internal/words"`, `"health-receiver/internal/other"`, "all"},
		{"a comment", words, "// Say words", "// Say really words", "TestSource"},
		{"a test", test, "Sum(1, 2)", "Sum(2, 2)", "TestSource TestSum"},
		{"a function nobody calls goes", words, "func Unused() {}", "", "TestSource"},
		{"a method nobody can call goes", calc, "func (other) lonely() int { return 1 }", "", "TestSource"},
		{"the init function goes", calc, `func init() { register("double", double{}) }`, "", "all"},
		{"what every test runs", test, "func setup() {}", "func setup() { _ = 1 }", "all"},
		{"a build line", words, "package words", "//go:build !never\n\npackage words", "all"},
		{"SQL", "internal/storage/schema.sql", "1", "2", "all"},
		{"module file", "go.mod", "1.27", "1.27.0", "all"},
		{"docs", "docs/x.md", "", "x", "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := fixture[c.path]
			if !strings.Contains(before, c.old) {
				t.Fatalf("%q is not in %s", c.old, c.path)
			}
			write(c.path, strings.Replace(before, c.old, c.new, 1))
			defer write(c.path, before)
			got := pick(t, root, c.path)
			if got != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}

	t.Run("a new file nobody lists", func(t *testing.T) {
		write("internal/storage/fresh.go", "package storage\n\nfunc fresh() int { return 1 }\n")
		write(calc, strings.Replace(fixture[calc], "return words.Say(n)", "return words.Say(n + fresh())", 1))
		defer write(calc, fixture[calc])
		defer os.Remove(filepath.Join(root, "internal/storage/fresh.go"))
		if got := pick(t, root, "internal/storage/fresh.go"); got != "TestCard TestSource" {
			t.Fatalf("got %s", got)
		}
	})
	t.Run("an empty change", func(t *testing.T) {
		if got := pick(t, root); got != "all" {
			t.Fatalf("got %s", got)
		}
	})
	t.Run("code that does not compile", func(t *testing.T) {
		write(calc, fixture[calc]+"\nfunc broken() int { return nothing }\n")
		defer write(calc, fixture[calc])
		if _, _, err := affected(root, "HEAD", []string{calc}); err == nil {
			t.Fatal("want an error")
		}
	})
}

func pick(t *testing.T, root string, paths ...string) string {
	t.Helper()
	t.Chdir(root)
	names, all, err := affected(root, "HEAD", paths)
	if err != nil {
		t.Fatal(err)
	}
	if all != "" {
		return "all"
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, " ")
}
