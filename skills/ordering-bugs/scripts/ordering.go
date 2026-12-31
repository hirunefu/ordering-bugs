// Command ordering packs Go source for a model to read, and checks the bugs the model suspects.
//
//	go run ordering.go pack [-part N] <package pattern | file | directory>...
//	go run ordering.go ask [-dir ordering] <what pack takes>...
//	go run ordering.go check [-sandbox] [-seconds 20] <directory with replay_test.go and bugs.txt>
//	go run ordering.go find [-dir ordering] [-model sonnet] [-effort low] [-calls 4] <what pack takes>...
//
// find asks a model for the suspected bugs with as few and as short calls of Claude Code as it can,
// and runs check on the answer. The tests that the model wrote run without network, cannot write
// outside a temporary directory and cannot read the home directory. ask only writes down what find
// would ask, for an agent that answers by itself and then runs check.
//
// It uses only the standard library and never changes existing files. check writes bugs_test.go and
// REPORT.md into the given directory; every fix is applied to temporary copies of the repository.
package main

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fail("usage: ordering.go pack|ask|check|find ...")
	}
	var err error
	switch os.Args[1] {
	case "pack":
		err = pack(os.Stdout, os.Args[2:])
	case "ask":
		err = ask(os.Stdout, os.Args[2:])
	case "check":
		err = check(os.Stdout, os.Args[2:])
	case "find":
		err = find(os.Stdout, os.Args[2:])
	default:
		err = errors.New("unknown command " + os.Args[1])
	}
	if err != nil {
		fail(err.Error())
	}
}

func fail(text string) {
	fmt.Println(text)
	os.Exit(1)
}

func run(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ---- pack ----

const partSize = 28_000 // characters; Claude Code cuts command output at 30,000

type goPackage struct {
	Dir, ImportPath string
	Module          *struct{ Main bool }
	GoFiles         []string
	TestGoFiles     []string
	XTestGoFiles    []string
	DepOnly         bool
	ForTest         string
}

var generated = regexp.MustCompile(`(?m)^// Code generated .* DO NOT EDIT\.$`)

// pack prints the named files, then the named packages with the packages of this module that they
// and their tests need, dependencies first. Imports, blank lines and the bodies of generated files are left out.
func pack(out io.Writer, args []string) error {
	flags := flag.NewFlagSet("pack", flag.ExitOnError)
	part := flags.Int("part", 1, "part to print")
	flags.Parse(args)
	text, err := packed(flags.Args(), true)
	if err != nil {
		return err
	}
	parts := split(text)
	if *part > len(parts) {
		return nil // SKILL.md always asks for the same number of parts
	}
	fmt.Fprintf(out, "part %d of %d\n%s", *part, len(parts), parts[*part-1])
	return nil
}

// packed returns the text that pack prints. Without bodies it has only the declarations.
func packed(args []string, bodies bool) (string, error) {
	var text strings.Builder
	var patterns []string
	for _, arg := range args {
		info, err := os.Stat(arg)
		switch {
		case err != nil && !strings.Contains(arg, "..."):
			return "", err
		case err != nil || info.IsDir() && has(arg, "*.go") && !has(arg, "*.tf"):
			patterns = append(patterns, local(arg))
		case info.IsDir():
			if has(arg, "*.go") {
				patterns = append(patterns, local(arg))
			}
			filepath.WalkDir(arg, func(path string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() && strings.HasPrefix(d.Name(), ".") && path != arg {
					return filepath.SkipDir
				}
				if err == nil && !d.IsDir() && slices.Contains([]string{".tf", ".tfvars", ".json", ".yaml", ".yml", ".sql", ".proto"}, filepath.Ext(path)) &&
					!private.MatchString(path) {
					addPlain(&text, path)
				}
				return nil
			})
		default:
			addPlain(&text, arg)
		}
	}
	if len(patterns) > 0 {
		listed, err := exec.Command("go", append([]string{"list", "-deps", "-test", "-json=Dir,ImportPath,Module,GoFiles,TestGoFiles,XTestGoFiles,DepOnly,ForTest"}, patterns...)...).Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return "", fmt.Errorf("go list: %s", exit.Stderr)
			}
			return "", err
		}
		here, _ := os.Getwd()
		if module, err := exec.Command("go", "list", "-m").Output(); err == nil {
			fmt.Fprintf(&text, "module %s", module)
		}
		seen := map[string]bool{}
		for dec := json.NewDecoder(bytes.NewReader(listed)); ; {
			var p goPackage
			if err := dec.Decode(&p); err == io.EOF {
				break
			} else if err != nil {
				return "", err
			}
			// -test adds helpers that only tests import, but also test mains and second copies.
			path, _, _ := strings.Cut(p.ImportPath, " [")
			if p.Module == nil || !p.Module.Main || strings.HasSuffix(path, ".test") || p.ForTest != "" && strings.TrimSuffix(path, "_test") == p.ForTest || seen[path] {
				continue
			}
			seen[path] = true
			files := p.GoFiles
			if !p.DepOnly {
				files = slices.Concat(p.GoFiles, p.TestGoFiles, p.XTestGoFiles)
			}
			for _, name := range files {
				path := filepath.Join(p.Dir, name)
				if short, err := filepath.Rel(here, path); err == nil {
					path = short
				}
				addGo(&text, path, bodies)
			}
		}
	}
	return text.String(), nil
}

// private matches names of files in a directory that pack leaves out because they may hold secrets.
var private = regexp.MustCompile(`(?i)tfstate|secret|credential|password|token|private`)

func has(dir, pattern string) bool {
	found, _ := filepath.Glob(filepath.Join(dir, pattern))
	return len(found) > 0
}

// local turns services/orders into ./services/orders, which go list needs for a directory.
func local(pattern string) string {
	dir, _, _ := strings.Cut(pattern, "...")
	if info, err := os.Stat(dir); err == nil && info.IsDir() && !filepath.IsAbs(pattern) && !strings.HasPrefix(pattern, ".") {
		return "./" + pattern
	}
	return pattern
}

func addPlain(out *strings.Builder, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	fmt.Fprintf(out, "=== %s\n%s", path, squeeze(string(data)))
}

func addGo(out *strings.Builder, path string, bodies bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, path, data, parser.ParseComments)
	if err != nil {
		fmt.Fprintf(out, "=== %s\n%s", path, squeeze(string(data)))
		return
	}
	cut := func(from, to token.Pos) {
		for i := set.Position(from).Offset; i < set.Position(to).Offset; i++ {
			if data[i] != '\n' {
				data[i] = ' '
			}
		}
	}
	isGenerated := generated.Match(data)
	for _, decl := range file.Decls {
		if d, ok := decl.(*ast.GenDecl); ok && d.Tok == token.IMPORT {
			cut(d.Pos(), d.End())
		}
		if d, ok := decl.(*ast.FuncDecl); ok && (isGenerated || !bodies) && d.Body != nil {
			cut(d.Body.Pos(), d.Body.End())
		}
	}
	fmt.Fprintf(out, "=== %s\n%s", path, squeeze(string(data)))
}

func squeeze(text string) string {
	var out strings.Builder
	for line := range strings.Lines(text) {
		if line = strings.TrimRight(line, " \t\r\n"); line != "" {
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}

// split cuts the text into parts that fit into one command output, at file or line boundaries.
func split(text string) []string {
	parts, now, size := []string{}, strings.Builder{}, 0
	for line := range strings.Lines(text) {
		n := len([]rune(line))
		if size+n > partSize || strings.HasPrefix(line, "=== ") && size > partSize*9/10 {
			parts, size = append(parts, now.String()), 0
			now.Reset()
		}
		now.WriteString(line)
		size += n
	}
	return append(parts, now.String())
}

// ---- bugs.txt ----

type edit struct {
	file     string
	old, new []string
}

type bug struct {
	id     int
	rule   string
	title  string
	events []string
	edits  []edit
	where  []string // file and function of each edit
}

var head = regexp.MustCompile(`^#+\s*B?(\d+)\s+(\S+)\s+(.+)$`)

// parseBugs reads the format that SKILL.md describes.
func parseBugs(text string) ([]bug, error) {
	var bugs []bug
	file, adding := "", false
	for i, line := range strings.Split(text, "\n") {
		where := fmt.Sprintf("bugs.txt:%d: ", i+1)
		if m := head.FindStringSubmatch(line); m != nil {
			id, _ := strconv.Atoi(m[1])
			bugs = append(bugs, bug{id: id, rule: m[2], title: strings.TrimSpace(m[3])})
			file = ""
			continue
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "note:") {
			continue
		}
		if len(bugs) == 0 {
			return nil, errors.New(where + "expected a heading such as: # 1 G3 title")
		}
		b := &bugs[len(bugs)-1]
		switch {
		case strings.HasPrefix(line, "run:"):
			for e := range strings.SplitSeq(line[4:], "|") {
				if e = strings.TrimSpace(e); e != "" {
					b.events = append(b.events, e)
				}
			}
		case strings.HasPrefix(line, "in "):
			file, adding = strings.TrimSpace(line[3:]), true
		case line[0] == '-' || line[0] == '+':
			if file == "" {
				return nil, errors.New(where + "an edit needs a line before it: in path/to/file.go")
			}
			if line[0] == '-' && adding { // a new block starts
				b.edits, adding = append(b.edits, edit{file: file}), false
			}
			if len(b.edits) == 0 || b.edits[len(b.edits)-1].file != file {
				return nil, errors.New(where + "an edit starts with the lines to remove (-)")
			}
			e := &b.edits[len(b.edits)-1]
			if line[0] == '-' {
				e.old = append(e.old, line[1:])
			} else {
				e.new, adding = append(e.new, line[1:]), true
			}
		default:
			return nil, errors.New(where + "expected '# id rule title', 'run:', 'in ', '-' or '+'")
		}
	}
	seen := map[int]bool{}
	for _, b := range bugs {
		if seen[b.id] || len(b.edits) == 0 {
			return nil, fmt.Errorf("bug %d needs its own number and an edit", b.id)
		}
		seen[b.id] = true
	}
	return bugs, nil
}

// locate returns the index of each line that an edit removes. Indentation and blank lines do not
// count. If the lines do not follow each other, they may have others in between.
func locate(lines []string, e edit) ([]int, error) {
	var old []string
	for _, line := range e.old {
		if line = strings.TrimSpace(line); line != "" {
			old = append(old, line)
		}
	}
	if len(old) == 0 {
		return nil, fmt.Errorf("%s: an edit has only blank lines to remove", e.file)
	}
	var places [][]int
	for _, gap := range []int{0, 40} {
		for i := range lines {
			at, skipped := []int{}, 0
			for k := i; k < len(lines) && len(at) < len(old) && skipped <= gap; k++ {
				switch line := strings.TrimSpace(lines[k]); {
				case line == old[len(at)]:
					at = append(at, k)
				case line != "":
					skipped++
				}
				if len(at) == 0 {
					break
				}
			}
			if len(at) == len(old) {
				places = append(places, at)
			}
		}
		if len(places) > 0 {
			break
		}
	}
	if len(places) != 1 {
		return nil, fmt.Errorf("%s: the removed lines (%q...) occur %d times, need exactly 1. Copy whole lines; add a neighbouring line to both - and + if needed", e.file, old[0], len(places))
	}
	return places[0], nil
}

// splice applies edits that were written against the same text. It fails if two of them touch the same lines.
func splice(text string, edits []edit) (string, error) {
	lines := strings.Split(text, "\n")
	gone, added := map[int]bool{}, map[int][]string{}
	for _, e := range edits {
		at, err := locate(lines, e)
		if err != nil {
			return "", err
		}
		// Lines that are the same before and after are only context.
		same := func(a int, b string) bool { return strings.TrimSpace(lines[a]) == strings.TrimSpace(b) }
		put, place := e.new, at[len(at)-1]+1
		for len(at) > 0 && len(put) > 0 && same(at[len(at)-1], put[len(put)-1]) {
			place, at, put = at[len(at)-1], at[:len(at)-1], put[:len(put)-1]
		}
		for len(at) > 0 && len(put) > 0 && same(at[0], put[0]) {
			at, put = at[1:], put[1:]
		}
		for _, k := range at {
			if gone[k] {
				return "", fmt.Errorf("%s: two fixes change the same line %q", e.file, strings.TrimSpace(lines[k]))
			}
			gone[k] = true
		}
		added[place] = append(added[place], put...)
	}
	var out []string
	for i := 0; i <= len(lines); i++ {
		out = append(out, added[i]...)
		if i < len(lines) && !gone[i] {
			out = append(out, lines[i])
		}
	}
	return strings.Join(out, "\n"), nil
}

func functionAt(path string, line int) string {
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, path, nil, 0)
	if err != nil {
		return ""
	}
	for _, decl := range file.Decls {
		if d, ok := decl.(*ast.FuncDecl); ok && set.Position(d.Pos()).Line <= line && line <= set.Position(d.End()).Line {
			return d.Name.Name
		}
	}
	return ""
}

// ---- copies of the repository ----

type tree struct {
	from, dir string
	changed   map[string]bool
	box       []string // command that runs a program without network and outside writes
}

func newTree(from string, files []string, dir string, box []string) (*tree, error) {
	t := &tree{from: from, dir: dir, changed: map[string]bool{}, box: box}
	for _, name := range files {
		if err := t.restore(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	return t, nil
}

func (t *tree) restore(name string) error {
	info, err := os.Stat(filepath.Join(t.from, name))
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	data, err := os.ReadFile(filepath.Join(t.from, name))
	if err != nil {
		return err
	}
	to := filepath.Join(t.dir, name)
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return os.WriteFile(to, data, info.Mode().Perm()|0o200)
}

// set brings the copy to the original code with the given bugs fixed.
func (t *tree) set(bugs []bug) error {
	for name := range t.changed {
		if err := t.restore(name); err != nil {
			return err
		}
	}
	clear(t.changed)
	edits, ids := map[string][]edit{}, map[string][]int{}
	for _, b := range bugs {
		for _, e := range b.edits {
			edits[e.file], ids[e.file] = append(edits[e.file], e), append(ids[e.file], b.id)
		}
	}
	for name, list := range edits {
		path := filepath.Join(t.dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("%s does not exist", name)
		}
		text, err := splice(string(data), list)
		if err != nil { // one after the other, a fix may change what another one has put there
			text = string(data)
			for _, e := range list {
				if text, err = splice(text, []edit{e}); err != nil {
					return fmt.Errorf("bugs %v do not fit together: %w", ids[name], err)
				}
			}
		}
		t.changed[name] = true
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (t *tree) build(pkg, out string, extra ...string) error {
	args := append([]string{"test", "-c", "-vet=off", "-o", out}, extra...)
	text, err := run(t.dir, nil, "go", append(args, "./"+pkg)...)
	if err != nil {
		return buildError(firstLines(text, 15))
	}
	return nil
}

// imports corrects the imports of the files that the fixes have changed, and tells whether there was something to correct.
func (t *tree) imports(problems string) (corrected bool) {
	for name := range t.changed {
		if strings.HasSuffix(name, ".go") && imports(filepath.Join(t.dir, name), problems, importable("")) {
			corrected = true
		}
	}
	return corrected
}

type buildError string

func (e buildError) Error() string { return string(e) }

func firstLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[:min(n, len(lines))], "\n")
}

// ---- the test that runs inside the package under check ----

const runnerName = "zz_ordering_runner_test.go"

const runner = `package %s

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"
)

type zzJob struct {
	Seqs    [][]string
	Seconds float64
	Seed    uint64
}

type zzFound struct {
	Rule string
	Seq  []string
}

type zzResult struct {
	Broken [][]string
	Runs   int
	Found  []zzFound
	Unknown []string
}

func zzReplay(seq []string) (broken []string) {
	defer func() {
		if r := recover(); r != nil {
			broken = append(broken, fmt.Sprintf("panic(%%.120v)", r))
		}
	}()
	return replay(slices.Clone(seq))
}

func zzShrink(seq []string, rule string, until time.Time) []string {
	for size := max(1, len(seq)/2); size > 0; {
		cut := false
		for i := 0; i < len(seq) && time.Now().Before(until); {
			c := slices.Delete(slices.Clone(seq), i, min(i+size, len(seq)))
			if slices.Contains(zzReplay(c), rule) {
				seq, cut = c, true
			} else {
				i += size
			}
		}
		if !cut || size > 1 {
			size /= 2
		}
	}
	return seq
}

func zzRandom(rng *rand.Rand, bases [][]string) []string {
	pick := func() string { return eventList[rng.IntN(len(eventList))] }
	var seq []string
	if len(bases) > 0 && rng.IntN(5) > 0 {
		seq = slices.Clone(bases[rng.IntN(len(bases))])
	}
	switch rng.IntN(4) {
	case 0: // go on after it
		for n := 1 + rng.IntN(12); n > 0; n-- {
			seq = append(seq, pick())
		}
	case 1: // go on with another one
		if len(bases) > 0 {
			other := bases[rng.IntN(len(bases))]
			seq = append(seq, other[rng.IntN(len(other)+1):]...)
		}
	case 2: // events often matter when they repeat
		for n := 2 + rng.IntN(8); n > 0; n-- {
			e := pick()
			for range 1 + rng.IntN(3) {
				seq = append(seq, e)
			}
		}
	}
	for n := rng.IntN(7); n > 0 || len(seq) == 0; n-- { // change it a little
		i := rng.IntN(len(seq) + 1)
		switch {
		case i < len(seq) && len(seq) > 1 && rng.IntN(4) == 0:
			seq = slices.Delete(seq, i, i+1)
		case i < len(seq) && rng.IntN(4) == 0:
			k := rng.IntN(len(seq))
			seq[i], seq[k] = seq[k], seq[i]
		default:
			seq = slices.Insert(seq, i, pick())
		}
	}
	return seq[:min(len(seq), 80)]
}

func TestZZOrdering(t *testing.T) {
	var job zzJob
	data, err := os.ReadFile(os.Getenv("ORDERING_JOB"))
	if err != nil {
		t.Skip()
	}
	if err := json.Unmarshal(data, &job); err != nil {
		t.Fatal(err)
	}
	var res zzResult
	for _, seq := range job.Seqs {
		res.Broken = append(res.Broken, zzReplay(seq))
		for _, e := range seq {
			if !slices.Contains(eventList, e) && !slices.Contains(res.Unknown, e) {
				res.Unknown = append(res.Unknown, e)
			}
		}
	}
	// A sequence that reaches code for the first time is kept, and later ones grow from it.
	rng, count, reached := rand.New(rand.NewPCG(job.Seed, 7)), map[string]int{}, testing.Coverage()
	start := time.Now()
	for limit := time.Duration(job.Seconds * float64(time.Second)); time.Since(start) < limit; res.Runs++ {
		seq := zzRandom(rng, job.Seqs)
		rules := zzReplay(seq)
		if now := testing.Coverage(); now > reached {
			reached, job.Seqs = now, append(job.Seqs, seq)
		}
		for _, rule := range rules {
			if count[rule]++; count[rule] <= 12 {
				res.Found = append(res.Found, zzFound{rule, zzShrink(seq, rule, time.Now().Add(2*time.Second))})
			}
		}
	}
	out, _ := json.Marshal(res)
	if err := os.WriteFile(os.Getenv("ORDERING_OUT"), out, 0o644); err != nil {
		t.Fatal(err)
	}
}
`

// run runs a test binary in the directory of its package.
func (t *tree) run(pkg string, env []string, binary string, args ...string) (string, error) {
	if len(t.box) == 0 {
		return run(filepath.Join(t.dir, pkg), env, binary, args...)
	}
	cmd := exec.Command(t.box[0], slices.Concat(t.box[1:], []string{binary}, args)...)
	temp := filepath.Dir(binary)
	cmd.Dir, cmd.Env = filepath.Join(t.dir, pkg), append(env, "PATH=/usr/bin:/bin", "HOME="+temp, "TMPDIR="+temp)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// sandbox returns the command prefix for programs that a model wrote and nobody has read, after trying it once.
func sandbox(temp string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var box []string
	switch runtime.GOOS {
	case "darwin":
		box = []string{"/usr/bin/sandbox-exec", "-p", fmt.Sprintf(`(version 1)(allow default)(deny network*)(deny file-write*)(allow file-write* (subpath %q) (literal "/dev/null"))(deny file-read* (subpath %q))(allow file-read* (subpath %q))`, temp, home, temp)}
	case "linux":
		// A read-only mount does not keep a program from talking to a Unix socket, so /run and /tmp are hidden too.
		if path, err := exec.LookPath("bwrap"); err == nil {
			box = []string{path, "--unshare-all", "--die-with-parent", "--ro-bind", "/", "/", "--tmpfs", "/run", "--tmpfs", "/tmp", "--tmpfs", home, "--dev", "/dev", "--proc", "/proc", "--bind", temp, temp}
		}
	}
	if box == nil {
		return nil, errors.New("find runs tests that a model wrote and needs a sandbox: macOS, or Linux with bubblewrap (bwrap) installed. In a throwaway machine you can pass -no-sandbox instead")
	}
	if text, err := exec.Command(box[0], append(box[1:], "/bin/sh", "-c", ":")...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("the sandbox does not start here, perhaps because this runs in another sandbox or a container (%v): %s", err, strings.TrimSpace(string(text)))
	}
	return box, nil
}

type job struct {
	Seqs    [][]string
	Seconds float64
	Seed    uint64
}

type found struct {
	Rule string
	Seq  []string
}

type result struct {
	Broken  [][]string
	Runs    int
	Found   []found
	Unknown []string // events in the listed sequences that eventList does not have
}

func (t *tree) replay(binary, pkg string, j job, extra ...string) (result, error) {
	var res result
	name := fmt.Sprintf("%s.%d", binary, j.Seed)
	data, _ := json.Marshal(j)
	if err := os.WriteFile(name+".job", data, 0o644); err != nil {
		return res, err
	}
	args := append([]string{"-test.run", "^TestZZOrdering$", "-test.timeout", fmt.Sprintf("%ds", int(j.Seconds)+60)}, extra...)
	text, err := t.run(pkg, []string{"ORDERING_JOB=" + name + ".job", "ORDERING_OUT=" + name + ".out"}, binary, args...)
	if err != nil {
		return res, fmt.Errorf("replay did not finish (a hang, os.Exit or a crash in a goroutine?):\n%s", firstLines(text, 15))
	}
	if data, err = os.ReadFile(name + ".out"); err != nil {
		return res, err
	}
	return res, json.Unmarshal(data, &res)
}

// ---- check ----

func check(out io.Writer, args []string) error {
	flags := flag.NewFlagSet("check", flag.ExitOnError)
	seconds := flags.Float64("seconds", 20, "time to search the fixed code for more broken sequences")
	boxed := flags.Bool("sandbox", false, "run the tests in a sandbox")
	flags.Parse(args)
	if flags.NArg() != 1 {
		return errors.New("usage: check <directory with replay_test.go and bugs.txt>")
	}
	_, err := examine(out, flags.Arg(0), *seconds, *boxed)
	return err
}

// examine does the work of check. open is the number of points that need another look at the code.
func examine(out io.Writer, dir string, seconds float64, boxed bool) (open int, err error) {
	place, err := filepath.Abs(dir)
	if err != nil {
		return 0, err
	}
	place, _ = filepath.EvalSymlinks(place)
	text, err := os.ReadFile(filepath.Join(place, "bugs.txt"))
	if err != nil {
		return 0, err
	}
	bugs, err := parseBugs(string(text))
	if err != nil {
		return 0, err
	}
	harness, err := parser.ParseFile(token.NewFileSet(), filepath.Join(place, "replay_test.go"), nil, parser.PackageClauseOnly)
	if err != nil {
		return 0, err
	}
	root, err := run(place, nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return 0, errors.New("check needs a git repository")
	}
	root = strings.TrimSpace(root)
	listed, err := run(root, nil, "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return 0, errors.New(listed)
	}
	pkg, _ := filepath.Rel(root, place)
	module := place
	for {
		if _, err := os.Stat(filepath.Join(module, "go.mod")); err == nil || module == root {
			break
		}
		module = filepath.Dir(module)
	}
	moduleRel, _ := filepath.Rel(root, module)
	pkgInModule, _ := filepath.Rel(module, place)
	var files []string
	for name := range strings.SplitSeq(listed, "\x00") {
		mine := filepath.Dir(name) == pkg && slices.Contains([]string{"bugs_test.go", "bugs.txt", "REPORT.md"}, filepath.Base(name))
		if name != "" && !mine {
			files = append(files, name)
		}
	}
	wrong := ""
	for i := range bugs { // where each edit is, and whether it applies at all
		for _, e := range bugs[i].edits {
			data, err := os.ReadFile(filepath.Join(root, e.file))
			if err != nil {
				return 0, fmt.Errorf("bug %d: %s does not exist (paths start at the repository root)", bugs[i].id, e.file)
			}
			lines, err := locate(strings.Split(string(data), "\n"), e)
			if err != nil {
				wrong += fmt.Sprintf("bug %d: %v\n", bugs[i].id, err)
				continue
			}
			line := lines[0] + 1
			where := fmt.Sprintf("%s:%d", e.file, line)
			if name := functionAt(filepath.Join(root, e.file), line); name != "" {
				where += " " + name
			}
			bugs[i].where = append(bugs[i].where, where)
		}
	}

	if wrong != "" { // tell everything at once
		if err := (&tree{dir: module}).build(pkgInModule, os.DevNull); err != nil {
			wrong += err.Error()
		}
		return 0, errors.New(wrong)
	}

	// In a big repository most Go files have nothing to do with this; the copies go without them.
	packages := []string{"./" + pkgInModule}
	for _, b := range bugs {
		for _, e := range b.edits {
			if rel, err := filepath.Rel(moduleRel, filepath.Dir(e.file)); err == nil && strings.HasSuffix(e.file, ".go") && !slices.Contains(packages, "./"+rel) {
				packages = append(packages, "./"+rel)
			}
		}
	}
	packagesUsed := needed(module, packages...)
	cover := coverage(needed(module, packages[0]), pkgInModule)
	if len(packagesUsed) > 0 {
		dirs := slices.Collect(maps.Values(packagesUsed))
		files = slices.DeleteFunc(files, func(name string) bool {
			return strings.HasSuffix(name, ".go") && !strings.Contains("/"+name, "/vendor/") && !slices.Contains(dirs, filepath.Join(root, filepath.Dir(name)))
		})
	}

	temp, err := os.MkdirTemp("", "ordering-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(temp)
	temp, _ = filepath.EvalSymlinks(temp)
	var box []string
	if boxed {
		if box, err = sandbox(temp); err != nil {
			return 0, err
		}
	}
	type version struct {
		name  string
		fixed []bug
		res   result
		err   error
	}
	versions := []*version{{name: "original"}, {name: "all", fixed: bugs}}
	for i, b := range bugs {
		versions = append(versions, &version{name: "but" + strconv.Itoa(b.id), fixed: []bug{b}},
			&version{name: "only" + strconv.Itoa(b.id), fixed: slices.Concat(bugs[:i:i], bugs[i+1:])})
	}
	var seqs [][]string
	for _, b := range bugs {
		seqs = append(seqs, b.events)
	}
	const workers = 4
	trees := make([]*tree, workers)
	var wait sync.WaitGroup
	errs := make([]error, workers)
	for w := range workers {
		wait.Go(func() {
			dir := filepath.Join(temp, "copy"+strconv.Itoa(w))
			if trees[w], errs[w] = newTree(root, files, dir, box); errs[w] == nil {
				errs[w] = os.WriteFile(filepath.Join(dir, pkg, runnerName), fmt.Appendf(nil, runner, harness.Name.Name), 0o644)
			}
		})
	}
	wait.Wait()
	if err := errors.Join(errs...); err != nil {
		return 0, err
	}
	at := func(t *tree) *tree { return &tree{dir: filepath.Join(t.dir, moduleRel), box: t.box} }
	queue := make(chan *version, len(versions))
	for _, v := range versions {
		queue <- v
	}
	close(queue)
	for w := range workers {
		wait.Go(func() {
			for v := range queue {
				if v.err = trees[w].set(v.fixed); v.err != nil {
					continue
				}
				binary := filepath.Join(temp, v.name+".test")
				v.err = at(trees[w]).build(pkgInModule, binary, cover...)
				for n := 0; n < 2 && v.err != nil && trees[w].imports(v.err.Error()); n++ {
					v.err = at(trees[w]).build(pkgInModule, binary, cover...)
				}
				if v.err == nil {
					v.res, v.err = at(trees[w]).replay(binary, pkgInModule, job{Seqs: seqs})
				}
			}
		})
	}
	wait.Wait()
	if errors.As(versions[0].err, new(buildError)) {
		return 0, versions[0].err // the code itself compiles, so the mistake is in replay_test.go
	}
	for i, b := range bugs {
		if err := versions[2+2*i].err; errors.As(err, new(buildError)) {
			wrong += fmt.Sprintf("with only bug %d fixed: %v\n", b.id, err)
		}
	}
	if wrong != "" {
		return 0, errors.New(wrong)
	}
	for _, v := range versions {
		if v.err != nil {
			return 0, fmt.Errorf("[%s code] %w", v.name, v.err)
		}
	}

	// A sequence that is missing, wrong or mixes two bugs is replaced by one that random search finds
	// in the copy where only this bug is left.
	fits := func(rule string, original, all, but, only []string) bool {
		return slices.Contains(original, rule) && len(all) == 0 && !slices.Contains(but, rule) && slices.Contains(only, rule)
	}
	var claimed [][]string
	repair := func(t *tree, i int) error {
		four := []*version{versions[0], versions[1], versions[2+2*i], versions[3+2*i]}
		ask := func(v *version, j job) (result, error) {
			if err := t.set(v.fixed); err != nil {
				return result{}, err
			}
			return at(t).replay(filepath.Join(temp, v.name+".test"), pkgInModule, j)
		}
		b := bugs[i]
		if fits(b.rule, four[0].res.Broken[i], four[1].res.Broken[i], four[2].res.Broken[i], four[3].res.Broken[i]) {
			return nil
		}
		// Longer the second time, and growing from the sequences of the other bugs too: they reach more of the code.
		for n, first := range []job{{Seqs: claimed[i : i+1], Seconds: 4}, {Seqs: claimed, Seconds: 12}} {
			first.Seed = uint64(100 + 1000*n + i)
			res, err := ask(four[3], first)
			if err != nil {
				return err
			}
			tries := slices.DeleteFunc(res.Found, func(f found) bool { return strings.HasPrefix(f.Rule, "panic(") })
			slices.SortStableFunc(tries, func(x, y found) int {
				return cmp.Or(cmp.Compare(btoi(x.Rule != b.rule), btoi(y.Rule != b.rule)), cmp.Compare(len(x.Seq), len(y.Seq)))
			})
			tries = tries[:min(24, len(tries))]
			if len(tries) == 0 {
				continue
			}
			j := job{Seed: uint64(200 + 1000*n + i)} // the seed also names the files, and other bugs use the same binaries
			for _, f := range tries {
				j.Seqs = append(j.Seqs, f.Seq)
			}
			var got [4]result
			for k, v := range four {
				if got[k], err = ask(v, j); err != nil {
					return err
				}
			}
			for n, f := range tries {
				if fits(f.Rule, got[0].Broken[n], got[1].Broken[n], got[2].Broken[n], got[3].Broken[n]) {
					bugs[i].rule, bugs[i].events, seqs[i] = f.Rule, f.Seq, f.Seq
					for k, v := range four {
						v.res.Broken[i] = got[k].Broken[n]
					}
					return nil
				}
			}
		}
		return nil
	}
	claimed = slices.Clone(seqs) // seqs changes while the workers read it
	unclear := make(chan int, len(bugs))
	for i := range bugs {
		unclear <- i
	}
	close(unclear)
	for w := range workers {
		wait.Go(func() {
			for i := range unclear {
				errs[w] = cmp.Or(errs[w], repair(trees[w], i))
			}
		})
	}
	wait.Wait()
	if err := errors.Join(errs...); err != nil {
		return 0, err
	}

	var problems []string
	bad := map[int]bool{}
	note := func(b bug, format string, args ...any) {
		bad[b.id] = true
		problems = append(problems, fmt.Sprintf("bug %d: ", b.id)+fmt.Sprintf(format, args...))
	}
	original, all := versions[0].res, versions[1].res
	for i, b := range bugs {
		if !slices.Contains(original.Broken[i], b.rule) {
			note(b, "its sequence does not break %s in the original code (broken: %v), and random search with only this bug left finds no other", b.rule, original.Broken[i])
			continue
		}
		if len(all.Broken[i]) > 0 {
			note(b, "with all fixes applied its sequence still breaks %v", all.Broken[i])
			continue
		}
		if but := versions[2+2*i].res; slices.Contains(but.Broken[i], b.rule) {
			note(b, "its own fix alone does not cure its sequence; another bug is on the way, and random search finds no cleaner sequence")
		}
		if only := versions[3+2*i].res; !slices.Contains(only.Broken[i], b.rule) {
			var cured []string
			for j, other := range bugs {
				if j != i && !slices.Contains(versions[2+2*j].res.Broken[i], b.rule) {
					cured = append(cured, strconv.Itoa(other.id))
				}
			}
			note(b, "is also cured by the other fixes (%s), and random search finds nothing that needs this one. Same cause? Then merge them", cmp.Or(strings.Join(cured, ", "), "together"))
		}
	}
	if len(original.Unknown) > 0 && len(bad) > 0 {
		problems = append(problems, fmt.Sprintf("eventList does not have these events of the listed sequences: %q", original.Unknown))
	}

	// Copies 0 and 1 search the fixed code for what is left, copy 2 searches the original code for
	// failures unlike the listed ones, and copy 3 runs the existing tests and measures what was reached.
	for w := range workers {
		wait.Go(func() {
			if errs[w] = trees[w].set(bugs); w == 2 {
				errs[w] = trees[w].set(nil)
			}
		})
	}
	wait.Wait()
	if err := errors.Join(errs...); err != nil {
		return 0, err
	}
	var searched [2]result
	var others []found
	var curedBy []string
	var tests, unseen string
	for w := range searched {
		wait.Go(func() {
			searched[w], errs[w] = at(trees[w]).replay(filepath.Join(temp, "all.test"), pkgInModule, job{Seqs: seqs, Seconds: seconds, Seed: uint64(w + 1)})
		})
	}
	wait.Go(func() {
		var res result
		if res, errs[2] = at(trees[2]).replay(filepath.Join(temp, "original.test"), pkgInModule, job{Seqs: seqs, Seconds: seconds / 2, Seed: 3}); errs[2] != nil {
			return
		}
		var known []found
		for _, b := range bugs {
			known = append(known, found{b.rule, b.events})
		}
		others = distinct(known, res.Found)
		others = others[:min(6, len(others))]
		curedBy = make([]string, len(others))
		if len(others) == 0 {
			return
		}
		var ask [][]string
		for _, f := range others {
			ask = append(ask, f.Seq)
		}
		for _, b := range bugs {
			if errs[2] = trees[2].set([]bug{b}); errs[2] != nil {
				return
			}
			res, err := at(trees[2]).replay(filepath.Join(temp, "but"+strconv.Itoa(b.id)+".test"), pkgInModule, job{Seqs: ask, Seed: 4})
			if errs[2] = err; err != nil {
				return
			}
			for i, f := range others {
				if !slices.Contains(res.Broken[i], f.Rule) {
					curedBy[i] += fmt.Sprintf(" %d", b.id)
				}
			}
		}
	})
	wait.Go(func() {
		tests = existingTests(trees[3], temp, bugs, moduleRel)
		unseen = notRun(at(trees[3]), pkgInModule, filepath.Join(temp, "cover.test"), seqs)
	})
	wait.Wait()
	if err := errors.Join(errs...); err != nil {
		return 0, err
	}
	runs := searched[0].Runs + searched[1].Runs
	left := distinct(nil, slices.Concat(searched[0].Found, searched[1].Found))

	if err := writeTests(place, harness.Name.Name, bugs, bad); err != nil {
		return 0, err
	}
	if err := writeReport(place, bugs, notes(string(text)), bad, runs, seconds, left, unseen); err != nil {
		return 0, err
	}
	fmt.Fprintf(out, "%d of %d bugs confirmed: each sequence breaks its rule now, and only its own fix cures it.\n", len(bugs)-len(bad), len(bugs))
	for _, p := range problems {
		fmt.Fprintln(out, "- "+p)
	}
	fmt.Fprintf(out, "Search of the code with all fixes: %d sequences, %d kinds of failure left.\n", runs, len(left))
	for _, f := range left[:min(8, len(left))] {
		fmt.Fprintf(out, "- %s: %s\n", f.Rule, strings.Join(f.Seq, " | "))
	}
	alone := "none alone"
	if len(left) == 0 {
		alone = "several together"
	}
	if len(others) > 0 {
		fmt.Fprintln(out, "The original code also fails in ways unlike the listed sequences. A separate cause, or a fix that is too broad?")
		for i, f := range others {
			fmt.Fprintf(out, "- %s: %s (cured by fix: %s)\n", f.Rule, strings.Join(f.Seq, " | "), cmp.Or(strings.TrimSpace(curedBy[i]), alone))
		}
	}
	if n := len(notes(string(text))); n > 0 {
		fmt.Fprintf(out, "Suspected, not confirmed: %d, in the report.\n", n)
	}
	if tests != "" {
		fmt.Fprintln(out, "Existing tests fail with the fixes applied:\n"+tests)
	}
	if unseen != "" {
		fmt.Fprintln(out, "Never run by any sequence: "+unseen)
	}
	open = len(problems) + len(left)
	if tests != "" {
		open++
	}
	short, _ := filepath.Rel(root, place)
	fmt.Fprintf(out, "Wrote %s/bugs_test.go and %s/REPORT.md.\n", short, short)
	return open, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// distinct keeps the shortest failure of each kind, leaving out the kinds that are known already.
// A failure is of a known kind if it breaks the same rule and contains all event names of the known one.
func distinct(known, all []found) []found {
	slices.SortStableFunc(all, func(a, b found) int {
		return cmp.Or(cmp.Compare(len(a.Seq), len(b.Seq)), cmp.Compare(strings.Join(a.Seq, "|"), strings.Join(b.Seq, "|")))
	})
	kept := slices.Clone(known)
	kinds := func(f found) map[string]bool {
		out := map[string]bool{}
		for _, e := range f.Seq {
			out[strings.Fields(e + " _")[0]] = true
		}
		return out
	}
	for _, f := range all {
		if !slices.ContainsFunc(kept, func(k found) bool {
			if k.Rule != f.Rule {
				return false
			}
			have := kinds(f)
			for e := range kinds(k) {
				if !have[e] {
					return false
				}
			}
			return true
		}) {
			kept = append(kept, f)
		}
	}
	return kept[len(known):]
}

// existingTests runs the tests of the changed packages and returns what fails only because of the fixes.
func existingTests(t *tree, temp string, bugs []bug, moduleRel string) string {
	dirs := map[string]bool{}
	for _, b := range bugs {
		for _, e := range b.edits {
			if rel, err := filepath.Rel(moduleRel, e.file); err == nil && strings.HasSuffix(rel, ".go") {
				dirs[filepath.Dir(rel)] = true
			}
		}
	}
	at := &tree{dir: filepath.Join(t.dir, moduleRel), box: t.box}
	test := func(dir string) (string, bool) {
		binary := filepath.Join(temp, "old.test")
		if err := at.build(dir, binary); err != nil {
			return firstLines(err.Error(), 6), false
		}
		text, err := at.run(dir, nil, binary, "-test.timeout", "60s")
		short := []string{}
		for line := range strings.Lines(text) {
			if s := strings.TrimSpace(line); strings.HasPrefix(s, "--- FAIL") || strings.Contains(s, "_test.go:") {
				short = append(short, s)
			}
		}
		return firstLines(cmp.Or(strings.Join(short, "\n"), text), 6), err == nil
	}
	failed := map[string]string{}
	for dir := range dirs {
		if tests, _ := filepath.Glob(filepath.Join(at.dir, dir, "*_test.go")); len(tests) > 0 {
			if text, ok := test(dir); !ok {
				failed[dir] = text
			}
		}
	}
	if len(failed) == 0 || t.set(nil) != nil {
		return ""
	}
	var lines []string
	for dir, text := range failed {
		if _, ok := test(dir); ok { // a test that fails anyway says nothing about the fixes
			lines = append(lines, text)
		}
	}
	if err := t.set(bugs); err != nil {
		lines = append(lines, err.Error())
	}
	return strings.Join(lines, "\n")
}

var block = regexp.MustCompile(`^(.+):(\d+)\.\d+,(\d+)\.\d+ (\d+) (\d+)$`)

// needed returns the packages of the repository that the given ones and their tests import, with
// their directories, or nothing if they do not load.
func needed(module string, packages ...string) map[string]string {
	list, err := run(module, nil, "go", append([]string{"list", "-deps", "-test", "-f", "{{if .Module}}{{if .Module.Main}}{{.ImportPath}} {{.Dir}}{{end}}{{end}}"}, packages...)...)
	if err != nil {
		return nil
	}
	dirs := map[string]string{}
	for line := range strings.Lines(list) {
		if f := strings.Fields(line); len(f) == 2 && !strings.HasSuffix(f[0], ".test") && !strings.HasSuffix(f[0], "_test") {
			dirs[f[0]] = f[1]
		}
	}
	return dirs
}

// coverage returns the build flags that count what a test runs in the given packages except its own.
func coverage(dirs map[string]string, own string) []string {
	var names []string
	for name := range dirs {
		if !strings.HasSuffix(name, "/"+filepath.ToSlash(own)) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return []string{"-cover", "-covermode=set", "-coverpkg=" + strings.Join(names, ",")}
}

// notRun lists the code of this module that no sequence reached, largest first.
func notRun(t *tree, pkg, binary string, seqs [][]string) string {
	dirs := needed(t.dir, "./"+pkg)
	if len(dirs) == 0 || t.build(pkg, binary, coverage(dirs, pkg)...) != nil {
		return ""
	}
	if _, err := t.replay(binary, pkg, job{Seqs: seqs, Seconds: 4, Seed: 99}, "-test.coverprofile="+binary+".out"); err != nil {
		return ""
	}
	data, _ := os.ReadFile(binary + ".out")
	type gap struct {
		place string
		size  int
	}
	gaps := map[string]*gap{}
	for line := range strings.Lines(string(data)) {
		m := block.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil || m[5] != "0" {
			continue
		}
		dir, name := filepath.Split(m[1])
		from, _ := strconv.Atoi(m[2])
		size, _ := strconv.Atoi(m[4])
		file := filepath.Join(dirs[strings.TrimSuffix(dir, "/")], name)
		function := functionAt(file, from)
		short, _ := filepath.Rel(t.dir, file)
		key := short + " " + function
		if gaps[key] == nil {
			gaps[key] = &gap{place: key}
		}
		gaps[key].size += size
	}
	var list []*gap
	for _, g := range gaps {
		if g.size >= 2 {
			list = append(list, g)
		}
	}
	slices.SortFunc(list, func(a, b *gap) int {
		return cmp.Or(cmp.Compare(b.size, a.size), cmp.Compare(a.place, b.place))
	})
	var out []string
	for _, g := range list[:min(8, len(list))] {
		out = append(out, fmt.Sprintf("%s (%d statements)", g.place, g.size))
	}
	return strings.Join(out, "; ")
}

var notWord = regexp.MustCompile(`[^A-Za-z0-9]+`)

func testName(b bug) string {
	var name strings.Builder
	for _, w := range strings.Fields(notWord.ReplaceAllString(b.title, " ")) {
		if name.Len() < 50 {
			name.WriteString(strings.ToUpper(w[:1]) + w[1:])
		}
	}
	return fmt.Sprintf("TestBug%d_%s", b.id, cmp.Or(name.String(), notWord.ReplaceAllString(b.rule, "")))
}

func writeTests(place, pkg string, bugs []bug, bad map[int]bool) error {
	var out bytes.Buffer
	fmt.Fprintf(&out, "package %s\n\nimport (\n\t\"slices\"\n\t\"testing\"\n)\n", pkg)
	out.WriteString("\n// holds fails the test if the sequence of events breaks the rule.\nfunc holds(t *testing.T, rule string, sequence ...string) {\n\tt.Helper()\n\tif broken := replay(sequence); slices.Contains(broken, rule) {\n\t\tt.Fatalf(\"%s is broken after %q\", rule, sequence)\n\t}\n}\n")
	for _, b := range bugs {
		if bad[b.id] {
			continue
		}
		fmt.Fprintf(&out, "\n// %s: %s\nfunc %s(t *testing.T) {\n\tholds(t, %q", b.rule, b.title, testName(b), b.rule)
		for _, e := range b.events {
			fmt.Fprintf(&out, ",\n\t\t%q", e)
		}
		out.WriteString(")\n}\n")
	}
	return os.WriteFile(filepath.Join(place, "bugs_test.go"), out.Bytes(), 0o644)
}

// notes returns the suspicions that replay cannot show.
func notes(text string) []string {
	var found []string
	for line := range strings.Lines(text) {
		if rest, ok := strings.CutPrefix(line, "note:"); ok {
			found = append(found, strings.TrimSpace(rest))
		}
	}
	return found
}

func writeReport(place string, bugs []bug, unproven []string, bad map[int]bool, runs int, seconds float64, left []found, unseen string) error {
	var out bytes.Buffer
	fmt.Fprintf(&out, "# Ordering bugs\n\n%d confirmed. Each test in bugs_test.go fails now and passes once its own fix is applied.\n", len(bugs)-len(bad))
	for _, b := range bugs {
		status := ""
		if bad[b.id] {
			status = " (not confirmed)"
		}
		fmt.Fprintf(&out, "\n## %d. %s%s\n\n- Breaks: %s\n- Where: %s\n- Sequence: `%s`\n\n```diff\n", b.id, b.title, status, b.rule, strings.Join(b.where, "; "), strings.Join(b.events, " | "))
		for _, e := range b.edits {
			for _, l := range e.old {
				out.WriteString("-" + l + "\n")
			}
			for _, l := range e.new {
				out.WriteString("+" + l + "\n")
			}
		}
		out.WriteString("```\n")
	}
	if len(unproven) > 0 {
		out.WriteString("\n## Suspected, not confirmed\n\nReplaying cannot show these. Check them by hand.\n\n")
		for _, n := range unproven {
			out.WriteString("- " + n + "\n")
		}
	}
	fmt.Fprintf(&out, "\n## What was checked\n\n- Random sequences on a copy with all fixes: %d in %.0f seconds. This is a sample, not a proof that no bug is left.\n", runs, seconds)
	for _, f := range left {
		fmt.Fprintf(&out, "- Still broken there: %s by `%s`\n", f.Rule, strings.Join(f.Seq, " | "))
	}
	if unseen != "" {
		fmt.Fprintf(&out, "- Code that no sequence ran: %s\n", unseen)
	}
	return os.WriteFile(filepath.Join(place, "REPORT.md"), out.Bytes(), 0o644)
}

// ---- find ----

//go:embed find.md
var findText string

//go:embed again.md
var againText string

type answer struct {
	Result string  `json:"result"`
	Error  bool    `json:"is_error"`
	Cost   float64 `json:"total_cost_usd"`
	Usage  struct {
		Input  int `json:"input_tokens"`
		Write  int `json:"cache_creation_input_tokens"`
		Read   int `json:"cache_read_input_tokens"`
		Output int `json:"output_tokens"`
	} `json:"usage"`
	raw []byte
}

func find(out io.Writer, args []string) error {
	flags := flag.NewFlagSet("find", flag.ExitOnError)
	dir := flags.String("dir", "ordering", "directory for the tests and the report; it must not exist yet")
	model := flags.String("model", "sonnet", "model; the default of Claude Code if empty")
	effort := flags.String("effort", "low", "effort level")
	calls := flags.Int("calls", 4, "highest number of calls")
	seconds := flags.Float64("seconds", 20, "time to search the fixed code for more broken sequences")
	open := flags.Bool("no-sandbox", false, "run the tests that the model wrote without a sandbox")
	keep := flags.String("log", "", "directory that receives the prompts and the answers")
	flags.Parse(args)
	if flags.NArg() == 0 {
		return errors.New("usage: find GUARANTEES.md [config files or directories] <package pattern>...")
	}
	code, first, err := question(*dir, !*open, flags.Args())
	if err != nil {
		return err
	}
	known := importable(code)
	c, err := talk(*model, *effort)
	if err != nil {
		return err
	}
	defer c.close()
	spent, tokens := 0.0, [2]int{}
	for prompt, call := first, 1; ; call++ {
		a, err := c.ask(prompt)
		if err != nil {
			return err
		}
		spent += a.Cost
		tokens[0] += a.Usage.Input + a.Usage.Write + a.Usage.Read
		tokens[1] += a.Usage.Output
		if *keep != "" {
			os.MkdirAll(*keep, 0o755)
			os.WriteFile(filepath.Join(*keep, fmt.Sprintf("prompt-%d.txt", call)), []byte(prompt), 0o644)
			os.WriteFile(filepath.Join(*keep, fmt.Sprintf("answer-%d.json", call)), a.raw, 0o644)
		}
		var text strings.Builder
		left, corrected := 1, ""
		if err = store(*dir, a.Result); err == nil {
			left, err = examine(&text, *dir, *seconds, !*open)
			for range 2 {
				if !errors.As(err, new(buildError)) || !imports(filepath.Join(*dir, "replay_test.go"), err.Error(), known) {
					break
				}
				corrected = "The tool has corrected the imports of replay_test.go.\n"
				left, err = examine(&text, *dir, *seconds, !*open)
			}
		}
		if err != nil {
			text.WriteString(err.Error() + "\n")
			left = 1
		}
		if left == 0 || call == *calls {
			fmt.Fprintf(out, "%s%d calls, %d tokens in, %d tokens out, %.3f dollars at list price.\n", text.String(), call, tokens[0], tokens[1], spent)
			return nil
		}
		prompt = strings.Replace(againText, "OUTPUT", strings.TrimSpace(corrected+text.String()), 1)
	}
}

// question makes sure that an answer can be checked, creates the directory for it, and returns the code
// and the whole text to ask.
func question(dir string, boxed bool, args []string) (code, text string, err error) {
	if _, err := os.Stat(dir); err == nil {
		return "", "", fmt.Errorf("%s exists already", dir)
	}
	if boxed {
		if _, err := sandbox(os.TempDir()); err != nil {
			return "", "", err
		}
	}
	if err := ready(); err != nil {
		return "", "", err
	}
	if code, err = packed(args, true); err != nil {
		return "", "", err
	}
	name := notWord.ReplaceAllString(filepath.Base(dir), "")
	return code, code + "\n" + strings.NewReplacer("PACKAGE", name, "DIRECTORY", dir).Replace(findText), os.MkdirAll(dir, 0o755)
}

// ask writes the question of find into a file.
func ask(out io.Writer, args []string) error {
	flags := flag.NewFlagSet("ask", flag.ExitOnError)
	dir := flags.String("dir", "ordering", "directory for the question and the answer; it must not exist yet")
	open := flags.Bool("no-sandbox", false, "do not test whether check can use a sandbox")
	flags.Parse(args)
	if flags.NArg() == 0 {
		return errors.New("usage: ask GUARANTEES.md [config files or directories] <package pattern>...")
	}
	_, text, err := question(*dir, !*open, flags.Args())
	if err != nil {
		return err
	}
	path := filepath.Join(*dir, "question.md")
	fmt.Fprintf(out, "Wrote %s, %d lines. Read all of it.\n", path, strings.Count(text, "\n"))
	return os.WriteFile(path, []byte(text), 0o644)
}

var goLine = regexp.MustCompile(`(?m)^go 1\.(\d+)`)

// ready reports what would stop the check, before a model is asked.
func ready() error {
	if exec.Command("git", "rev-parse", "--show-toplevel").Run() != nil {
		return errors.New("find needs a git repository")
	}
	path, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		return err
	}
	data, _ := os.ReadFile(strings.TrimSpace(string(path)))
	m := goLine.FindSubmatch(data)
	if m == nil {
		return errors.New("find needs a go.mod with a line such as \"go 1.22\"")
	}
	if minor, _ := strconv.Atoi(string(m[1])); minor < 22 {
		return fmt.Errorf("find needs \"go 1.22\" or later in go.mod, not %q", m[0])
	}
	return nil
}

// chat is a conversation with Claude Code. What it has read once is cheap to read again for five minutes.
type chat struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *json.Decoder
	errors bytes.Buffer
	spent  float64
}

func talk(model, effort string) (*chat, error) {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--tools", "", "--strict-mcp-config", "--setting-sources", "", "--no-session-persistence",
		"--effort", effort, "--system-prompt", "You find bugs in Go services and answer in exactly the form that is asked for. A tool checks every claim and you can correct the answer afterwards, so thinking is only for finding suspects. When in doubt, respond directly."}
	if model != "" {
		args = append(args, "--model", model)
	}
	empty, err := os.MkdirTemp("", "ordering-ask-")
	if err != nil {
		return nil, err
	}
	c := &chat{cmd: exec.Command("claude", args...)}
	c.cmd.Dir, c.cmd.Env, c.cmd.Stderr = empty, append(os.Environ(), "FORCE_PROMPT_CACHING_5M=1"), &c.errors
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if c.in, err = c.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	c.out = json.NewDecoder(out)
	return c, c.cmd.Start()
}

func (c *chat) ask(prompt string) (answer, error) {
	var a answer
	message := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": prompt}}
	err := json.NewEncoder(c.in).Encode(message)
	for err == nil {
		var event map[string]any
		if err = c.out.Decode(&event); err != nil || event["type"] != "result" {
			continue
		}
		total, _ := event["total_cost_usd"].(float64) // of the whole conversation
		event["total_cost_usd"], c.spent = total-c.spent, total
		if a.raw, err = json.Marshal(event); err == nil {
			err = json.Unmarshal(a.raw, &a)
		}
		if err == nil && a.Error {
			err = errors.New(a.Result)
		}
		if err != nil {
			break
		}
		return a, nil
	}
	c.close()
	return a, fmt.Errorf("claude: %v\n%s", err, firstLines(c.errors.String(), 10))
}

func (c *chat) close() {
	c.in.Close()
	late := time.AfterFunc(10*time.Second, func() { c.cmd.Process.Kill() })
	c.cmd.Wait()
	late.Stop()
	os.RemoveAll(c.cmd.Dir)
}

// changeBugs puts the entries of a correction in the place of those with the same number.
func changeBugs(old, change string) string {
	entries, order := map[string]string{}, []string{}
	for _, text := range []string{old, change} {
		id := ""
		for line := range strings.Lines(text) {
			line = strings.TrimRight(line, "\r\n") + "\n"
			start := true
			if m := removal.FindStringSubmatch(line); m != nil {
				delete(entries, m[1])
				id, start = "", false
			} else if m := head.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				id = m[1]
			} else if strings.HasPrefix(line, "note:") {
				id = line
			} else {
				start = false
			}
			if start {
				entries[id] = ""
				if !slices.Contains(order, id) {
					order = append(order, id)
				}
			}
			if id != "" {
				entries[id] += line
			}
		}
	}
	var out strings.Builder
	for _, id := range order {
		out.WriteString(entries[id])
	}
	return out.String()
}

var removal = regexp.MustCompile(`^#+\s*B?(\d+)\s+remove\s*$`)

var (
	clause    = regexp.MustCompile(`(?m)^package (\w+)`)
	undefined = regexp.MustCompile(`(?m)undefined: (\w+)$`)
	unused    = regexp.MustCompile(`"([^"]+)" imported and not used`)
	module    = regexp.MustCompile(`(?m)^module (\S+)$`)
)

// importable returns the import paths by package name: some of the standard library, and those in the packed code.
func importable(code string) map[string]string {
	known := map[string]string{"json": "encoding/json"}
	for _, name := range strings.Fields("bytes cmp context errors fmt maps math reflect slices sort strconv strings sync time") {
		known[name] = name
	}
	m := module.FindStringSubmatch(code)
	if m == nil {
		return known
	}
	for _, file := range strings.Split(code, "=== ") {
		path, _, _ := strings.Cut(file, "\n")
		if c := clause.FindStringSubmatch(file); c != nil && strings.HasSuffix(path, ".go") && known[c[1]] == "" && !strings.HasPrefix(path, "..") {
			known[c[1]] = m[1] + "/" + filepath.ToSlash(filepath.Dir(path))
		}
	}
	return known
}

// imports adds or removes the imports that the compiler complains about in a file and tells whether it changed the file.
func imports(path, problems string, known map[string]string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	text, done := string(data), map[string]bool{}
	base, about := filepath.Base(path)+":", ""
	for line := range strings.Lines(problems) {
		if strings.Contains(line, base) {
			about += line
		}
	}
	for _, m := range undefined.FindAllStringSubmatch(about, -1) {
		if name := known[m[1]]; name != "" && !done[name] {
			done[name] = true
			text = clause.ReplaceAllString(text, "$0\n\nimport \""+name+"\"")
		}
	}
	for _, m := range unused.FindAllStringSubmatch(about, -1) {
		text = regexp.MustCompile(`(?m)^[ \t]*(import[ \t]+)?(\w+[ \t]+)?"`+regexp.QuoteMeta(m[1])+`"[ \t]*\n`).ReplaceAllString(text, "")
	}
	return text != string(data) && os.WriteFile(path, []byte(text), 0o644) == nil
}

// store writes the files of an answer.
func store(dir, text string) error {
	name, files, order := "", map[string][]string{}, []string{}
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if rest, ok := strings.CutPrefix(line, "=== "); ok {
			name = strings.TrimSpace(rest)
			order = append(order, name)
			continue
		}
		if name != "" && !strings.HasPrefix(line, "```") {
			files[name] = append(files[name], line)
		}
	}
	for _, name := range order {
		lines := files[name]
		path := filepath.Join(dir, strings.TrimPrefix(strings.TrimPrefix(name, "edit "), "change "))
		switch name {
		case "replay_test.go", "bugs.txt":
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
				return err
			}
		case "change bugs.txt":
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(changeBugs(string(data), strings.Join(lines, "\n"))), 0o644); err != nil {
				return err
			}
		case "edit replay_test.go":
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var e edit
			now := string(data)
			for i := 0; i <= len(lines); i++ {
				end := i == len(lines)
				if len(e.old) > 0 && (end || strings.HasPrefix(lines[i], "-") && len(e.new) > 0 || strings.TrimSpace(lines[i]) == "") {
					e.file = name
					if now, err = splice(now, []edit{e}); err != nil {
						return fmt.Errorf("%w. None of these edits of replay_test.go was applied; the rest of the answer was", err)
					}
					e = edit{}
				}
				if !end && strings.HasPrefix(lines[i], "-") {
					e.old = append(e.old, lines[i][1:])
				} else if !end && strings.HasPrefix(lines[i], "+") {
					e.new = append(e.new, lines[i][1:])
				}
			}
			if err := os.WriteFile(path, []byte(now), 0o644); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the answer has an unexpected file %q", name)
		}
	}
	if len(order) == 0 {
		return errors.New("the answer has no line that starts with ===")
	}
	return nil
}
