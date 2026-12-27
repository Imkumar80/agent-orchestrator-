package acp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestInstructionsGoInFrontOfTheTask(t *testing.T) {
	for _, instructions := range []string{"", "Do not run commands."} {
		p, out, request := fixture(t, "echo", func(c *Config) { healthy(c); c.Instructions = instructions })
		request.Task.Description, request.MemoryContext = "fix the bug", ""
		ref, err := p.Start(bounded(t), request)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Wait(bounded(t), ref); err != nil {
			t.Fatal(err)
		}
		want := "fix the bug"
		if instructions != "" {
			want = instructions + `\n\n` + want
		}
		if events, _ := json.Marshal(out.snapshot()); !strings.Contains(string(events), `"text":"`+want+`"`) {
			t.Errorf("the agent did not get %q", want)
		}
	}
}
