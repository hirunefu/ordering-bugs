package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Run with: go test ordering.go ordering_test.go

const shop = `package order

import (
	"encoding/json"
	"errors"
	"os"
)

type Shop struct {
	Charged, Held int
	Status        string
	hold          int
}

func New() *Shop {
	var c struct{ Hold int }
	data, _ := os.ReadFile("../terraform/prod.tfvars.json")
	json.Unmarshal(data, &c)
	return &Shop{hold: c.Hold}
}

func (s *Shop) Reserve() { s.Status = "reserved" }

func (s *Shop) Pay(lost bool) error {
	if s.Status != "reserved" {
		return nil
	}
	s.Charged++
	if lost {
		return errors.New("lost")
	}
	s.Status = "paid"
	return nil
}

func (s *Shop) Later() {
	s.Held++
	if s.Held > s.hold && s.Status == "reserved" {
		s.Status = "expired"
	}
}

func (s *Shop) Unused() int {
	n := 1
	n++
	return n
}
`

const replayFile = `package ordering

import "example.com/shop/order"

var eventList = []string{"reserve", "pay", "pay lost", "later"}

func replay(seq []string) (broken []string) {
	s, waited := order.New(), 0
	for _, e := range seq {
		switch e {
		case "reserve":
			s.Reserve()
			s.Held, waited = 0, 0
		case "pay", "pay lost":
			_ = s.Pay(e == "pay lost")
		case "later":
			s.Later()
			waited++
			if s.Status == "expired" && waited <= 2 {
				broken = append(broken, "G2")
			}
		}
	}
	if s.Charged > 1 {
		broken = append(broken, "G1")
	}
	return broken
}
`

const configBug = `# 2 G2 the hold in the settings is shorter than promised
run: reserve | later | later
in terraform/prod.tfvars.json
-{"Hold": 1}
+{"Hold": 2}
`

func repository(t *testing.T, bugs string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"go.mod": "module example.com/shop\n\ngo 1.25\n", "order/order.go": shop, "terraform/prod.tfvars.json": "{\"Hold\": 1}\n",
		"ordering/replay_test.go": replayFile, "ordering/bugs.txt": bugs,
	} {
		path := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	return dir
}

// output runs a command and returns what it prints, with its error if any.
func output(f func(io.Writer, []string) error, args ...string) string {
	var out strings.Builder
	if err := f(&out, args); err != nil {
		out.WriteString("error: " + err.Error())
	}
	return out.String()
}

func want(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("missing %q in:\n%s", p, text)
		}
	}
}

func TestCheckConfirmsAndWritesTests(t *testing.T) {
	t.Parallel()
	dir := repository(t, `# 1 G1 charged twice when the first answer is lost
run: reserve | pay lost | pay
in order/order.go
-s.Charged++
+if s.Charged == 0 {
+	s.Charged++
+}
`+configBug)
	out := output(check, "-seconds", "2", filepath.Join(dir, "ordering"))
	want(t, out, "2 of 2 bugs confirmed", "0 kinds of failure left", "order/order.go Unused")
	if strings.Contains(out, "unlike the listed") {
		t.Error("all failures of the original code are listed:\n" + out)
	}
	report, _ := os.ReadFile(filepath.Join(dir, "ordering/REPORT.md"))
	want(t, string(report), "order/order.go:28 Pay", "terraform/prod.tfvars.json:1")
	cmd := exec.Command("go", "test", "./ordering")
	cmd.Dir = dir
	text, err := cmd.CombinedOutput()
	if err == nil {
		t.Error("the tests must fail on the original code")
	}
	want(t, string(text), "FAIL: TestBug1_ChargedTwiceWhenTheFirstAnswerIsLost", "FAIL: TestBug2_")
	data, _ := os.ReadFile(filepath.Join(dir, "order/order.go"))
	if string(data) != shop {
		t.Error("check changed the original code")
	}
}

func TestCheckShowsWhatIsNotListed(t *testing.T) {
	t.Parallel()
	dir := repository(t, configBug)
	want(t, output(check, "-seconds", "2", filepath.Join(dir, "ordering")),
		"1 of 1 bugs confirmed", "- G1: reserve | pay lost | pay", "cured by fix: none alone")
}

func TestCheckRejectsWrongClaims(t *testing.T) {
	t.Parallel()
	dir := repository(t, `# 1 G1 the sequence is harmless
run: reserve | pay
in order/order.go
-	s.Charged++
+	s.Charged = 1
# 2 G1 the fix does nothing
run: reserve | pay lost | pay
in order/order.go
-	n := 1
+	n := 2
`)
	want(t, output(check, "-seconds", "1", filepath.Join(dir, "ordering")),
		"1 of 2 bugs confirmed", "bug 2: its own fix alone does not cure")
	tests, _ := os.ReadFile(filepath.Join(dir, "ordering/bugs_test.go"))
	want(t, string(tests), `"pay lost",`) // the tool found the sequence of bug 1
}

func TestCheckExplainsMistakes(t *testing.T) {
	t.Parallel()
	for text, message := range map[string]string{
		"# 1 G1 x\nrun: pay\nin order/order.go\n-	return nil\n+	return err\n": "occur 2 times",
		"# 1 G1 x\nrun: pay\nin order/none.go\n-a\n+b\n":                      "does not exist",
		"# 1 G1 x\nrun: pay\n": "an edit",
		"run: pay\n":           "expected a heading",
		"# 1 G1 x\nrun: pay\nin order/order.go\n-	s.Charged++\n+	s.Charged += x\n": "undefined: x",
	} {
		dir := repository(t, text)
		want(t, output(check, "-seconds", "1", filepath.Join(dir, "ordering")), message)
	}
}

func TestPack(t *testing.T) {
	dir := repository(t, configBug)
	os.WriteFile(filepath.Join(dir, "order/gen.go"), []byte("// Code generated by x. DO NOT EDIT.\n\npackage order\n\nfunc Gen() int {\n\treturn 12345\n}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "terraform/terraform.tfstate.json"), []byte("secret"), 0o644)
	os.WriteFile(filepath.Join(dir, "terraform/db-credentials.json"), []byte("secret"), 0o644)
	t.Chdir(dir)
	out := output(pack, "-part", "1", "terraform", "./ordering")
	want(t, out, "part 1 of 1", "module example.com/shop", "=== order/order.go", "func (s *Shop) Pay", "func Gen() int", "\"Hold\": 1", "=== ordering/replay_test.go")
	for _, no := range []string{"encoding/json\"", "12345", "secret", "\n\n"} {
		if strings.Contains(out, no) {
			t.Errorf("%q should be left out", no)
		}
	}
	if text, err := packed([]string{"./ordering"}, false); err != nil || !strings.Contains(text, "func (s *Shop) Pay(lost bool) error") || strings.Contains(text, "s.Charged++") {
		t.Errorf("only the declarations: %v\n%s", err, text)
	}
	if out := output(pack, "-part", "2", "./ordering"); out != "" {
		t.Errorf("a part that does not exist prints %q", out)
	}
}

func TestSplitKeepsAllLines(t *testing.T) {
	text := strings.Repeat("=== f\n"+strings.Repeat("0123456789\n", 1000), 12)
	parts := split(text)
	if strings.Join(parts, "") != text || len(parts) < 4 {
		t.Errorf("%d parts", len(parts))
	}
	for _, p := range parts {
		if len(p) > partSize {
			t.Errorf("a part has %d characters", len(p))
		}
	}
}

func TestExistingTestsCountOnlyWhatTheFixesBreak(t *testing.T) {
	t.Parallel()
	for body, broken := range map[string]bool{
		`t.Error("always")`: false,
		"s := New()\n\ts.Reserve()\n\tif s.Pay(true); s.Charged != 1 {\n\t\tt.Error(\"not charged\")\n\t}": true,
	} {
		dir := repository(t, "# 1 G1 a fix that breaks a test\nrun: reserve | pay lost | pay\nin order/order.go\n-\ts.Charged++\n+\ts.Charged += 0\n")
		text := "package order\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) {\n\t" + body + "\n}\n"
		if err := os.WriteFile(filepath.Join(dir, "order/order_test.go"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if out := output(check, "-seconds", "1", filepath.Join(dir, "ordering")); strings.Contains(out, "Existing tests fail") != broken {
			t.Errorf("want broken=%v:\n%s", broken, out)
		}
	}
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	read := func(name string) string { data, _ := os.ReadFile(filepath.Join(dir, name)); return string(data) }
	if err := store(dir, "Sure:\n=== replay_test.go\n```go\npackage x\n\nvar a = 1\nvar b = 2\n```\n=== bugs.txt\n# 1 G1 t\n"); err != nil {
		t.Fatal(err)
	}
	if read("replay_test.go") != "package x\n\nvar a = 1\nvar b = 2\n" || read("bugs.txt") != "# 1 G1 t\n" {
		t.Errorf("%q %q", read("replay_test.go"), read("bugs.txt"))
	}
	if err := store(dir, "=== edit replay_test.go\n-var a = 1\n+var a = 3\n-var b = 2\n+var b = 4\n+var c = 5\n"); err != nil {
		t.Fatal(err)
	}
	want(t, read("replay_test.go"), "var a = 3\nvar b = 4\nvar c = 5\n")
	for _, bad := range []string{"no files", "=== ../x\ny\n", "=== edit replay_test.go\n-missing\n+x\n"} {
		if store(dir, bad) == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestSandboxHoldsBack(t *testing.T) {
	temp, _ := filepath.EvalSymlinks(t.TempDir())
	box, err := sandbox(temp)
	if err != nil && os.Getenv("CI") == "" {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
	shell := func(prefix []string, command string) string {
		args := append(slices.Clone(prefix), "/bin/sh", "-c", command)
		text, _ := exec.Command(args[0], args[1:]...).CombinedOutput()
		return string(text)
	}
	inside := filepath.Join(temp, "inside")
	if text := shell(box, "echo x > "+inside); !exists(inside) {
		t.Error("writing in the temporary directory must work:", text)
	}

	home, _ := os.UserHomeDir()
	names, _ := os.ReadDir(home)
	seen := strings.Split(shell(box, "ls -A "+home), "\n")
	for _, name := range names {
		if slices.Contains(seen, name.Name()) {
			t.Errorf("%s is visible in the home directory", name.Name())
		}
	}

	// Each command must work without the sandbox; otherwise its failure inside would show nothing.
	other, err := os.MkdirTemp("", "box") // short, because the path of a Unix socket is limited
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(other)
	tcp, socket := listen(t, "tcp", "127.0.0.1:0"), listen(t, "unix", filepath.Join(other, "s"))
	file := filepath.Join(other, "file")
	for command, happened := range map[string]func() bool{
		"echo x > " + file:                                        func() bool { defer os.Remove(file); return exists(file) },
		"curl -m 3 -s http://" + tcp.addr:                         tcp.called,
		"curl -m 3 -s --unix-socket " + socket.addr + " http://x": socket.called,
	} {
		if text := shell(box, command); happened() {
			t.Errorf("%q works in the sandbox: %s", command, text)
		}
		if text := shell(nil, command); !happened() {
			t.Errorf("%q does not work without the sandbox either: %s", command, text)
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

type listener struct {
	addr  string
	calls chan bool
}

func listen(t *testing.T, network, address string) listener {
	l, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	calls := make(chan bool, 10)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			calls <- true
			c.Close()
		}
	}()
	return listener{l.Addr().String(), calls}
}

// called tells whether somebody has connected since the last time.
func (l listener) called() bool {
	select {
	case <-l.calls:
		return true
	case <-time.After(300 * time.Millisecond):
		return false
	}
}

func TestNotesAndNoBugs(t *testing.T) {
	t.Parallel()
	dir := repository(t, "note: terraform/db.tf:3 the column is shorter than the IDs\n")
	want(t, output(check, "-seconds", "1", filepath.Join(dir, "ordering")), "0 of 0 bugs confirmed", "Suspected, not confirmed: 1", "- G2: reserve | later | later")
	report, _ := os.ReadFile(filepath.Join(dir, "ordering/REPORT.md"))
	want(t, string(report), "## Suspected, not confirmed", "- terraform/db.tf:3 the column")
	cmd := exec.Command("go", "test", "./ordering")
	cmd.Dir = dir
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("without bugs the tests must pass:\n%s", text)
	}
}

func TestChangeBugs(t *testing.T) {
	old := "# 1 G1 one\nrun: a\nin f\n-x\n+y\n\n# 2 G2 two\nrun: b\nin f\n-x\n+z\n# 3 G3 three\nrun: c\nin f\n-x\n+w\nnote: n\n"
	got := changeBugs(old, "# 2 remove\n# 3 G3 better\nrun: d\nin f\n-x\n+v\n# 4 G1 four\nrun: e\nin f\n-x\n+u\n")
	want := "# 1 G1 one\nrun: a\nin f\n-x\n+y\n\n# 3 G3 better\nrun: d\nin f\n-x\n+v\nnote: n\n# 4 G1 four\nrun: e\nin f\n-x\n+u\n"
	if got != want {
		t.Errorf("got:\n%s", got)
	}
}

func TestMistakesInReplay(t *testing.T) {
	t.Parallel()
	dir := repository(t, configBug)
	path := filepath.Join(dir, "ordering/replay_test.go")
	os.WriteFile(path, []byte(strings.Replace(replayFile, "waited := order.New(), 0", "waited := order.Nothing(), 0", 1)), 0o644)
	var out strings.Builder
	_, err := examine(&out, filepath.Join(dir, "ordering"), 1, false)
	if !errors.As(err, new(buildError)) {
		t.Errorf("want a build error, got %v", err)
	}
	os.WriteFile(path, []byte(strings.NewReplacer(`"later"}`, `"wait"}`, `case "later"`, `case "waits"`).Replace(replayFile)), 0o644)
	want(t, output(check, "-seconds", "1", filepath.Join(dir, "ordering")), `eventList does not have these events of the listed sequences: ["later"]`)
}

func TestFindsSequences(t *testing.T) {
	t.Parallel()
	dir := repository(t, strings.Replace(configBug, "run: reserve | later | later\n", "", 1)+`# 1 G2 the rule and the sequence are wrong
run: pay | later
in order/order.go
-	s.Charged++
+	if s.Charged == 0 {
+		s.Charged++
+	}
`)
	want(t, output(check, "-seconds", "1", filepath.Join(dir, "ordering")), "2 of 2 bugs confirmed", "0 kinds of failure left")
	report, _ := os.ReadFile(filepath.Join(dir, "ordering/REPORT.md"))
	want(t, string(report), "- Breaks: G1", "`reserve | pay lost | pay", "`reserve | later | later`")
}

func TestCopiesOnlyWhatIsNeeded(t *testing.T) {
	t.Parallel()
	dir := repository(t, configBug)
	os.MkdirAll(filepath.Join(dir, "other"), 0o755)
	os.WriteFile(filepath.Join(dir, "other/other.go"), []byte("package other\n\nthis does not compile\n"), 0o644)
	want(t, output(check, "-seconds", "1", filepath.Join(dir, "ordering")), "1 of 1 bugs confirmed")
	if dirs := needed(dir, "./ordering"); len(dirs) != 2 || !slices.Equal(coverage(dirs, "ordering"), []string{"-cover", "-covermode=set", "-coverpkg=example.com/shop/order"}) {
		t.Error(dirs, coverage(dirs, "ordering"))
	}
}

func TestPackTerraformWithGoFile(t *testing.T) {
	dir := repository(t, configBug)
	os.WriteFile(filepath.Join(dir, "terraform/main.tf"), []byte("variable \"hold\" {}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "terraform/embed.go"), []byte("package terraform\n\nfunc Values() int {\n\treturn 1\n}\n"), 0o644)
	t.Chdir(dir)
	for _, args := range [][]string{{"terraform", "./..."}, {"terraform", "order"}, {"./terraform", "order/..."}} {
		out := output(pack, append([]string{"-part", "1"}, args...)...)
		want(t, out, "=== terraform/main.tf", "\"Hold\": 1", "func Values() int", "func (s *Shop) Pay")
		if strings.Count(out, "func Values() int") != 1 {
			t.Errorf("%v: a file is packed twice", args)
		}
	}
}

func TestSplice(t *testing.T) {
	text := "a\n\n\tb\nc\nd\ne\nf"
	block := func(old, new string) edit {
		e := edit{file: "x.go", old: strings.Split(old, ",")}
		if new != "" {
			e.new = strings.Split(new, ",")
		}
		return e
	}
	for _, c := range []struct {
		edits []edit
		want  string
	}{
		{[]edit{block("a,b", "a,x,b")}, "a,,x,\tb,c,d,e,f"},                          // a blank line in between
		{[]edit{block("b,e", "x")}, "a,,c,d,x,f"},                                    // lines that do not follow each other
		{[]edit{block("c", "x,d"), block("d", "y")}, "a,,\tb,x,d,y,e,f"},             // the first fix adds a line that the second removes
		{[]edit{block("b,c", "b,x,c"), block("c,d", "c,y,d")}, "a,,\tb,x,c,y,d,e,f"}, // shared context
		{[]edit{block("c", "")}, "a,,\tb,d,e,f"},
	} {
		if got, err := splice(text, c.edits); err != nil || strings.ReplaceAll(got, "\n", ",") != c.want {
			t.Errorf("%v: %q %v", c.edits, got, err)
		}
	}
	for _, edits := range [][]edit{{block("z", "x")}, {block("c", "x"), block("c", "y")}, {block("", "x")}} {
		if got, err := splice(text, edits); err == nil {
			t.Errorf("%v should fail: %q", edits, got)
		}
	}
	if _, err := splice("a\nb\na\n", []edit{block("a", "x")}); err == nil || !strings.Contains(err.Error(), "occur 2 times") {
		t.Error(err)
	}
}

// find is run against a stand-in for claude that gives prepared answers and keeps the prompts.
func TestFind(t *testing.T) {
	payment := "# 1 G1 a lost answer leads to a second payment\nrun: reserve | pay lost | pay\nin order/order.go\n"
	good := payment + "-s.Charged++\n+if s.Charged == 0 {\n+\ts.Charged++\n+}\n"
	answer := func(replay, bugs string) string {
		return "=== replay_test.go\n" + replay + "=== bugs.txt\n" + bugs + configBug
	}
	rename := strings.NewReplacer("order.New()", "order.NewShop()")
	back := "=== edit replay_test.go\n-\ts, waited := order.NewShop(), 0\n+\ts, waited := order.New(), 0\n"
	for name, c := range map[string]struct {
		answers []string
		has     []string // in the last prompt
	}{
		"an entry does not fit": {
			[]string{answer(replayFile, strings.Replace(good, "-s.Charged++", "-s.Charged += 1", 1)), "=== change bugs.txt\n" + good},
			[]string{"bug 1: order/order.go", "occur 0 times"},
		},
		"the test does not compile": {
			[]string{answer(rename.Replace(replayFile), good), back},
			[]string{"undefined: order.NewShop"},
		},
		"an edit does not fit": {
			[]string{answer(rename.Replace(replayFile), good), "=== edit replay_test.go\n-\tno such line\n+\tx\n", back},
			[]string{"no such line", "occur 0 times", "None of these edits"},
		},
		"imports are missing in the test and in a fix": {
			[]string{answer(strings.NewReplacer("import \"example.com/shop/order\"\n", "", "return broken", "return slices.Compact(broken)").Replace(replayFile),
				payment+"-s.Charged++\n+if strings.Repeat(\"x\", s.Charged) == \"\" {\n+\ts.Charged++\n+}\n")},
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := repository(t, "")
			os.RemoveAll(filepath.Join(dir, "ordering"))
			os.WriteFile(filepath.Join(dir, "GUARANTEES.md"), []byte("the guarantees\n"), 0o644)
			fake := t.TempDir()
			for i, a := range c.answers {
				data, _ := json.Marshal(map[string]any{"type": "result", "result": a, "total_cost_usd": float64(i+1) / 4})
				os.WriteFile(filepath.Join(fake, fmt.Sprintf("answer-%d", i+1)), append(data, '\n'), 0o644)
			}
			script := fmt.Sprintf("#!/bin/sh\ncd %q\nn=0\nwhile read -r line; do\nn=$((n + 1))\nprintf '%%s' \"$line\" > prompt-$n\necho '{\"type\": \"system\"}'\ncat answer-$n || exit 1\ndone\n", fake)
			os.WriteFile(filepath.Join(fake, "claude"), []byte(script), 0o755)
			t.Setenv("PATH", fake+":"+os.Getenv("PATH"))
			t.Chdir(dir)
			out := output(find, "-seconds", "1", "GUARANTEES.md", "terraform", "./...")
			if strings.Contains(out, "needs a sandbox") {
				t.Skip(out)
			}
			want(t, out, "2 of 2 bugs confirmed", " 0 kinds of failure left", fmt.Sprintf("%d calls", len(c.answers)), fmt.Sprintf("%.3f dollars", float64(len(c.answers))/4))
			for n := range c.answers {
				prompt, _ := os.ReadFile(filepath.Join(fake, fmt.Sprintf("prompt-%d", n+1)))
				if strings.Contains(string(prompt), "the guarantees") != (n == 0) {
					t.Errorf("the code belongs into the first message only:\n%s", prompt)
				}
				if n > 0 && n == len(c.answers)-1 {
					want(t, string(prompt), c.has...)
				}
			}
		})
	}
	t.Run("claude is not asked in vain", func(t *testing.T) {
		dir, fake := repository(t, ""), t.TempDir()
		os.RemoveAll(filepath.Join(dir, "ordering"))
		os.WriteFile(filepath.Join(fake, "claude"), []byte("#!/bin/sh\necho 'asked' >&2\nexit 1\n"), 0o755)
		t.Setenv("PATH", fake+":"+os.Getenv("PATH"))
		t.Chdir(dir)
		os.WriteFile("go.mod", []byte("module example.com/shop\n\ngo 1.21\n"), 0o644)
		out := output(find, "terraform", "./...")
		if strings.Contains(out, "needs a sandbox") {
			t.Skip(out)
		}
		want(t, out, `find needs "go 1.22" or later in go.mod, not "go 1.21"`)
		os.RemoveAll(".git")
		want(t, output(find, "terraform", "./..."), "find needs a git repository")
		if _, err := os.Stat("ordering"); err == nil {
			t.Error("ordering is left behind")
		}
	})
	t.Run("claude stops", func(t *testing.T) {
		dir, fake := repository(t, ""), t.TempDir()
		os.RemoveAll(filepath.Join(dir, "ordering"))
		os.WriteFile(filepath.Join(fake, "claude"), []byte("#!/bin/sh\necho 'not logged in' >&2\nexit 1\n"), 0o755)
		t.Setenv("PATH", fake+":"+os.Getenv("PATH"))
		t.Chdir(dir)
		if out := output(find, "terraform", "./..."); !strings.Contains(out, "needs a sandbox") {
			want(t, out, "error: claude:", "not logged in")
		}
	})
}

func TestAskAndCheckInTheSandbox(t *testing.T) {
	dir := repository(t, configBug)
	read := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(dir, "ordering", name))
		return string(data)
	}
	replayText, bugsText := read("replay_test.go"), read("bugs.txt")
	t.Chdir(dir)
	want(t, output(ask, "terraform", "./order"), "error: ordering exists already")
	os.RemoveAll("ordering")
	out := output(ask, "terraform", "./order")
	if strings.Contains(out, "sandbox") {
		t.Skip(out)
	}
	want(t, out, "Wrote ordering/question.md")
	want(t, read("question.md"), "func (s *Shop) Reserve()", "package ordering\n", "=== bugs.txt")
	os.WriteFile("ordering/replay_test.go", []byte(replayText), 0o644)
	os.WriteFile("ordering/bugs.txt", []byte(bugsText), 0o644)
	want(t, output(check, "-sandbox", "-seconds", "1", "ordering"), "1 of 1 bugs confirmed")
}

func TestImports(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay_test.go")
	os.WriteFile(path, []byte("package ordering\n\nimport (\n\t\"fmt\"\n\t\"example.com/shop/order\"\n)\n"), 0o644)
	known := importable("module example.com/shop\n=== services/stock/a.go\npackage stock\n=== ../x/x.go\npackage outside\n")
	if !imports(path, "replay_test.go:1:2: undefined: json\nreplay_test.go:3:2: undefined: json\nreplay_test.go:4:2: \"fmt\" imported and not used\nreplay_test.go:5:1: undefined: other\nreplay_test.go:6:1: undefined: stock\na.go:7:1: undefined: bytes", known) {
		t.Fatal("nothing changed")
	}
	data, _ := os.ReadFile(path)
	if want := "package ordering\n\nimport \"example.com/shop/services/stock\"\n\nimport \"encoding/json\"\n\nimport (\n\t\"example.com/shop/order\"\n)\n"; string(data) != want {
		t.Errorf("%q", data)
	}
	if imports(path, "replay_test.go:5:1: undefined: other\nreplay_test.go:5:1: undefined: outside", known) {
		t.Error("an unknown name should change nothing")
	}
}
