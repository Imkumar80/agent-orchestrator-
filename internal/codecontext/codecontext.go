// Package codecontext finds code relevant to a task without using a model. It
// knows nothing about agents or runs: callers pass a task and get text back.
package codecontext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// maxBytes limits the code added to a task, about 2,500 tokens.
	maxBytes    = 10000
	maxFiles    = 20
	linesAround = 8
)

var (
	word     = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]+`)
	codeLike = regexp.MustCompile(`[a-z0-9][A-Z]|[A-Za-z0-9]_[A-Za-z0-9]`)
	filePath = regexp.MustCompile(`[A-Za-z0-9_./\\-]+\.[A-Za-z0-9]+`)
	testFile = regexp.MustCompile(`(?i)(^|[/._-])(tests?|specs?)([/._-]|$)`)
	// Matches in these files are rarely the code to change.
	notCode = regexp.MustCompile(`(?i)\.(md|txt|rst|json|lock|sum|svg|csv|html)$`)
)

// Result is the text to add to the task and the files it came from.
type Result struct {
	Text  string
	Files []string
}

type candidate struct {
	path    string
	named   bool
	lines   map[int]bool
	matched map[string]bool
}

// Find returns committed code around the names and files mentioned in task. The
// result is empty when the task mentions nothing that exists in the code.
func Find(ctx context.Context, repo, revision, task string) (Result, error) {
	listing, err := git(ctx, repo, "ls-tree", "-r", "-z", "--name-only", revision)
	if err != nil {
		return Result{}, err
	}
	found := map[string]*candidate{}
	at := func(name string) *candidate {
		if found[name] == nil {
			found[name] = &candidate{path: name, lines: map[int]bool{}, matched: map[string]bool{}}
		}
		return found[name]
	}
	for _, name := range namedFiles(strings.Split(string(listing), "\x00"), task) {
		at(name).named = true
	}
	for _, name := range names(task) {
		output, err := git(ctx, repo, "grep", "-n", "-z", "-w", "-I", "-F", "-e", name, revision, "--")
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			continue // No match.
		}
		if err != nil {
			return Result{}, err
		}
		for _, line := range strings.Split(string(output), "\n") {
			file, rest, ok := strings.Cut(strings.TrimPrefix(line, revision+":"), "\x00")
			end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
			if !ok || end < 1 {
				continue
			}
			number, err := strconv.Atoi(rest[:end])
			if err != nil || notCode.MatchString(file) && (found[file] == nil || !found[file].named) {
				continue
			}
			at(file).lines[number] = true
			at(file).matched[name] = true
		}
	}

	ordered := make([]*candidate, 0, len(found))
	for _, c := range found {
		ordered = append(ordered, c)
	}
	// Named files first, then code before tests, then the most names matched.
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.named != b.named {
			return a.named
		}
		if x, y := testFile.MatchString(a.path), testFile.MatchString(b.path); x != y {
			return y
		}
		if len(a.matched) != len(b.matched) {
			return len(a.matched) > len(b.matched)
		}
		if len(a.lines) != len(b.lines) {
			return len(a.lines) > len(b.lines)
		}
		return a.path < b.path
	})

	var result Result
	var text strings.Builder
	for _, c := range ordered[:min(len(ordered), maxFiles)] {
		content, err := git(ctx, repo, "show", revision+":"+c.path)
		if err != nil {
			return Result{}, err
		}
		if !utf8.Valid(content) {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(strings.TrimSuffix(string(content), "\n"), "\r\n", "\n"), "\n")
		added := false
		for _, block := range blocks(c, lines, maxBytes-text.Len()) {
			section := fmt.Sprintf("--- %s lines %d-%d\n%s\n", c.path, block[0], block[1], strings.Join(lines[block[0]-1:block[1]], "\n"))
			if text.Len()+len(section) <= maxBytes {
				text.WriteString(section)
				added = true
			}
		}
		if added {
			result.Files = append(result.Files, c.path)
		}
	}
	if text.Len() > 0 {
		result.Text = "Relevant code found by an automatic search (current contents, so you do not need to read these parts again):\n" + text.String()
	}
	return result, nil
}

// names returns the words in the task that look like code, such as userID,
// SessionStore or max_size. Plain words match too much to be useful.
func names(task string) []string {
	seen := map[string]bool{}
	var result []string
	for _, w := range word.FindAllString(task, -1) {
		if codeLike.MatchString(w) && !seen[w] {
			seen[w] = true
			result = append(result, w)
		}
	}
	return result
}

// namedFiles returns tracked files the task mentions by path, or by name when
// only one file has that name.
func namedFiles(files []string, task string) []string {
	var result []string
	for _, mention := range filePath.FindAllString(task, -1) {
		mention = strings.TrimPrefix(strings.ReplaceAll(mention, `\`, "/"), "./")
		var matches []string
		for _, file := range files {
			if file == mention {
				matches = []string{file}
				break
			}
			if strings.HasSuffix(file, "/"+mention) || path.Base(file) == mention {
				matches = append(matches, file)
			}
		}
		if len(matches) == 1 {
			result = append(result, matches[0])
		}
	}
	return result
}

// blocks returns the line ranges to include: a named file whole when it fits,
// otherwise the merged surroundings of each match.
func blocks(c *candidate, lines []string, space int) [][2]int {
	size := len(c.path) + 40
	for _, line := range lines {
		size += len(line) + 1
	}
	if c.named && size <= space {
		return [][2]int{{1, len(lines)}}
	}
	numbers := make([]int, 0, len(c.lines))
	for n := range c.lines {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	var result [][2]int
	for _, n := range numbers {
		first, last := max(1, n-linesAround), min(len(lines), n+linesAround)
		if k := len(result) - 1; k >= 0 && first <= result[k][1]+1 {
			result[k][1] = last
		} else {
			result = append(result, [2]int{first, last})
		}
	}
	return result
}

func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "git", args...)
	command.Dir = dir
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return output, nil
}
