package objective

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

const (
	maxTasks    = 12
	maxPlanText = 8000 // For each task's description.
)

// ErrInvalidPlan means that a plan was refused before anything ran.
var ErrInvalidPlan = errors.New("invalid plan")

var taskID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ParsePlan reads and checks a plan. Agent output is untrusted: fromAgent
// refuses plans that try to choose a command to run. Tasks in done are already
// integrated, so new tasks may depend on them but not reuse their IDs, nor any
// ID in used.
func ParsePlan(data []byte, agents []domain.AgentProvider, done, used []string, fromAgent bool) (Plan, error) {
	invalid := func(format string, args ...any) (Plan, error) {
		return Plan{}, fmt.Errorf("%w: %s", ErrInvalidPlan, fmt.Sprintf(format, args...))
	}
	var plan Plan
	if err := json.Unmarshal(data, &plan); err != nil {
		return invalid("%v", err)
	}
	if len(plan.Tasks) == 0 || len(plan.Tasks) > maxTasks {
		return invalid("it has %d tasks; use 1 to %d", len(plan.Tasks), maxTasks)
	}
	ids := map[string]bool{}
	for i := range plan.Tasks {
		t := &plan.Tasks[i]
		// Agents like "low_stock". That is no reason to pay for a new plan.
		t.ID = plainID(t.ID)
		for j, dependency := range t.DependsOn {
			t.DependsOn[j] = plainID(dependency)
		}
		if len(t.ID) > 30 || !taskID.MatchString(t.ID) {
			return invalid("task ID %.40q must be at most 30 lowercase letters, digits and single dashes", t.ID)
		}
		if ids[t.ID] || slices.Contains(used, t.ID) || slices.Contains(done, t.ID) {
			return invalid("task ID %q is used twice", t.ID)
		}
		ids[t.ID] = true
		if strings.TrimSpace(t.Objective) == "" {
			return invalid("task %q has no objective", t.ID)
		}
		if len(t.Objective)+len(t.Description)+len(strings.Join(t.Acceptance, "")) > maxPlanText {
			return invalid("the text of task %q is longer than %d bytes", t.ID, maxPlanText)
		}
		if t.Agent == "" {
			t.Agent = agents[0]
		}
		if !slices.Contains(agents, t.Agent) {
			return invalid("task %q wants the agent %.40q, which was not allowed for this objective", t.ID, t.Agent)
		}
		switch t.Check {
		case "":
			t.Check = CheckTests
		case CheckTests, CheckFinal:
		default:
			return invalid("task %q has the check %.40q; use %q or %q", t.ID, t.Check, CheckTests, CheckFinal)
		}
		if fromAgent && len(t.Verify) > 0 {
			return invalid("task %q sets a command to run; only a plan written by you may do that", t.ID)
		}
		for j, name := range t.Files {
			clean, err := ownedPath(name)
			if err != nil {
				return invalid("task %q: %v", t.ID, err)
			}
			t.Files[j] = clean
		}
	}
	for _, t := range plan.Tasks {
		for _, dependency := range t.DependsOn {
			if !ids[dependency] && !slices.Contains(done, dependency) {
				return invalid("task %q depends on %.40q, which does not exist", t.ID, dependency)
			}
		}
	}
	if cycle := findCycle(plan.Tasks); cycle != "" {
		return invalid("the dependencies of %q form a loop", cycle)
	}
	return plan, nil
}

func plainID(id string) string {
	return strings.NewReplacer("_", "-", " ", "-").Replace(strings.ToLower(strings.TrimSpace(id)))
}

// ownedPath checks a path inside the repository. A directory keeps its final "/".
func ownedPath(name string) (string, error) {
	slashed := strings.ReplaceAll(strings.TrimSpace(name), `\`, "/")
	clean := path.Clean(slashed)
	if slashed == "" || strings.ContainsAny(slashed, "*?[:\n") || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%.80q is not a file or directory inside the repository; wildcards are not supported", name)
	}
	if first, _, _ := strings.Cut(clean, "/"); strings.EqualFold(first, ".git") {
		return "", fmt.Errorf("%.80q belongs to Git", name)
	}
	if clean == "." {
		return "./", nil
	}
	if strings.HasSuffix(slashed, "/") {
		clean += "/"
	}
	return clean, nil
}

func findCycle(tasks []PlannedTask) string {
	left := map[string][]string{}
	for _, t := range tasks {
		left[t.ID] = t.DependsOn
	}
	for len(left) > 0 {
		removed := false
		for id, dependencies := range left {
			if !slices.ContainsFunc(dependencies, func(d string) bool { _, waiting := left[d]; return waiting }) {
				delete(left, id)
				removed = true
			}
		}
		if !removed {
			for _, t := range tasks {
				if _, waiting := left[t.ID]; waiting {
					return t.ID
				}
			}
		}
	}
	return ""
}

// owns reports whether file belongs to the task's declared files. Case is
// ignored, because on Windows and macOS two spellings can be one file.
func owns(files []string, file string) bool {
	file = strings.ToLower(file)
	return slices.ContainsFunc(files, func(owned string) bool {
		owned = strings.ToLower(owned)
		return owned == "./" || owned == file || strings.HasPrefix(file, strings.TrimSuffix(owned, "/")+"/")
	})
}

// overlap reports whether two tasks may change the same file. A task that
// declares no files may change any.
func overlap(a, b *Task) bool {
	if len(a.Files) == 0 || len(b.Files) == 0 {
		return true
	}
	return slices.ContainsFunc(a.Files, func(f string) bool { return owns(b.Files, strings.TrimSuffix(f, "/")) }) ||
		slices.ContainsFunc(b.Files, func(f string) bool { return owns(a.Files, strings.TrimSuffix(f, "/")) })
}
