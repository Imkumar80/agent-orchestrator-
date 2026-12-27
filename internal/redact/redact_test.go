package redact

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// All keys are made up. Each case has one, whose visible parts are in leaks.
const key = "sk-SHORTaBCDEFGHIJKLMNOP"

var leaks = []string{"SHORT", "BCDEFG", "HIJK", "LMNOP"}

func TestKeysBehindHiddenCharacters(t *testing.T) {
	for _, test := range []struct{ text, want string }{
		{"x\x1bsk-SHORTa\u200bBCDEFGHIJKLMNOP", "x\x1b[redacted]"},
		{"\x1b[31m" + key + "\x1b[0m done", "\x1b[31m[redacted]\x1b[0m done"},
		{"\x1b[1;38;5;12m" + key, "\x1b[1;38;5;12m[redacted]"},
		{"sk-SHORTaBC\x1b[0mDEFGHIJKLMNOP", "[redacted]"},
		{"s\x1b[1mk-SHORTa\u200b\x1b[0m\u200bBCDEFGHIJKLMNOP.", "[redacted]."},
		{"\u009b31m" + key + "\u009b0m", "\u009b31m[redacted]\u009b0m"},
		{"sk-SHORTaBC\u009b0mDEFGHIJKLMNOP", "[redacted]"},
		{"x\x1b]0;title\a" + key, "x\x1b]0;title\a[redacted]"},
		{"x\u009d0;title\u009c" + key, "x\u009d0;title\u009c[redacted]"},
		{"sk-SHORTa\x1b]8;;http://example.invalid\x1b\\BCDEFGHIJKLMNOP", "[redacted]"},
		{"\x1b]0;" + key + "\a", "\x1b]0;[redacted]\a"}, // Inside a code.
		{"\x1b[" + key, "\x1b[[redacted]"},              // Not a complete code.
		{"x\x1b(B" + key + "\x1b(B", "x\x1b(B[redacted]\x1b(B"},
		{"x\x1b7" + key, "x\x1b7[redacted]"},
		{"sk-SHORTaBC\u034fDEFGHIJKLMNOP", "[redacted]"},
		{"sk-SHORTaBC\u3164DEFGHIJKLMNOP", "[redacted]"},
		{"sk-SHORTaBC\u2028DEFGHIJKLMNOP", "[redacted]"},
		{"sk-SHORTaBC\ufe0f\U000e0041DEFGHIJKLMNOP", "[redacted]"},
		{"sk-SHORTaBCDEFGHIJK\x01LMNOP", "[redacted]"},
		{"sk-SHORTaBC\xff\xfeDEFGHIJKLMNOP", "[redacted]"},
		{`{"m":"\u001b[31msk-SHORTaBC\u200bDEFGHIJKLMNOP\u001b[0m"}`, `{"m":"\u001b[31m[redacted]\u001b[0m"}`},
		{`\\u001b[31m` + key + `\\n`, `\\u001b[31m[redacted]\\n`},
		{`\u{1b}[31m` + key + `\x1b[0m`, `\u{1b}[31m[redacted]\x1b[0m`},
		{`\033[31msk-SHORTaBC\e[0mDEFGHIJKLMNOP`, `\033[31m[redacted]`},
		{`first line\n` + key + `\nlast line`, `first line\n[redacted]\nlast line`},
		{`x\u009b31m` + key, `x\u009b31m[redacted]`},
		{`sk-SHORTa\u0042CDEFGHIJKLMNOP`, `[redacted]`},
		{"नमस्ते " + key + " 🙂", "नमस्ते [redacted] 🙂"},
		{"Bearer\x1b[0m SHORTaBCDE\u200bFGHIJKLMNOP", "Bearer\x1b[0m [redacted]"},
	} {
		for name, function := range map[string]func(string) string{"Event": Event, "Error": Error} {
			got := function(test.text)
			for _, leak := range leaks {
				if strings.Contains(got, leak) {
					t.Errorf("%s(%+q) = %+q", name, test.text, got)
					break
				}
			}
			if name == "Event" && got != test.want {
				t.Errorf("Event(%+q) = %+q, want %+q", test.text, got, test.want)
			}
			if again := function(got); name == "Event" && again != got {
				t.Errorf("a second Event changed %+q to %+q", got, again)
			}
		}
	}
	for _, text := range []string{"api_key\x1b[0m=\x1b[33mSHORTaBCDEFG", "pass\u200bword: SHORTaBCDEFG", `{\"token\": \"SHORTaBCDEFG\"}`, `C:\token=SHORTaBCDEFG`} {
		if got := Error(text); strings.Contains(got, "SHORT") || strings.Contains(got, "CDEFG") {
			t.Errorf("Error(%+q) = %+q", text, got)
		}
	}
}

func TestKeyFormats(t *testing.T) {
	for _, text := range []string{
		"sk-proj-abcdefghijklmnop", "sk-ant-api03-Ab1_Cd2-Ef3_Gh4-Ij5_Kl6-Mn7_Op8-Qr9_St0", "sk_live_abcDEF123456", "ghp_abcdefghijklmnopqrst",
		"github_pat_11ABCDEFG0abcdef", "xoxb-123456789012-abcdef", "AKIAABCDEFGHIJKLMNOP",
		"Authorization: Bearer abc.def-ghi", `"authorization":"Basic dXNlcjpwYXNz"`, "bearer eyJhbGciOiJI.eyJzdWIiOiIx.c2ln",
		"Bearer Ab3dEfGh1jKlMnOp", "Bearer SHORTaBCDEFGHIJKLMNOP", "Authorization: Bearer AuthenticationHandler",
	} {
		for _, got := range []string{Event("a (" + text + ") b"), Error("a (" + text + ") b")} {
			if !strings.HasPrefix(got, "a (") || !strings.Contains(got, mask) || strings.Contains(got, text[len(text)-6:]) {
				t.Errorf("%q became %q", text, got)
			}
		}
	}
	if got := Error("skAB12cdefghijklmn"); got != mask {
		t.Errorf("a key without a separator became %q", got)
	}
}

func TestOrdinaryTextIsUnchanged(t *testing.T) {
	for _, text := range []string{
		"token := next()\nif token = lexer.Next(); token == nil {\n\tpassword: \"example\",\n}",
		"Bearer Authentication is required", "Use Bearer AuthenticationHandler.",
		`headers["Authorization"] = "Bearer " + token`, "curl -H \"Authorization: Bearer $TOKEN\"", "a bearer token authentication scheme",
		"skip_integration_tests skeletonanimation SkeletonAnimation ghostwriter ghp_ sk-learn-contrib-packages sk-fading-circle task-SHORTaBCDEFGHIJ",
		"commit 9f43f8c4b1e2a3d4c5f60718293a4b5c6d7e8f90", "123e4567-e89b-12d3-a456-426614174000", "ses_990f11dc3667b4d56d92ca1bd3578e6c task_15d8a25a62ccf1f12f3716e1 call_AbCdEf123456789012",
		`C:\new\table\sk\u1234567\x1y`, "/home/u/.cache/go-build/ab/abcdef0123456789-d",
		"\x1b[32mok  \x1b[0m\tdemo\t0.5s\r\n\x1b[31m--- FAIL: TestMax\x1b[0m",
		"नमस्ते दुनिया, यह एक परीक्षण है", "🙂 👩‍👩‍👧 e\u0301 \ufeff\u00a0", "broken \xff byte", "[redacted] and Authorization: Bearer [redacted]", "",
	} {
		if got := Event(text); got != text {
			t.Errorf("Event(%+q) = %+q", text, got)
		}
		data, _ := json.Marshal(map[string]any{"text": text, "n": 1.50, "list": []any{text, nil}})
		if got := JSON(data); string(got) != string(data) {
			t.Errorf("JSON(%s) = %s", data, got)
		}
	}
	for _, text := range []string{"skip_integration_tests", "SkeletonAnimation", "ghostwriter-component", "token=[redacted]", "Bearer [redacted]", "used [redacted] twice", "\u0928\u092e\u0938\u094d\u0924\u0947"} {
		if got := Error(text); got != text {
			t.Errorf("Error(%q) = %q", text, got)
		}
	}
}

func TestJSONChangesOnlyTheKey(t *testing.T) {
	data := `{ "id" : 12345678901234567890, "text":"\u003cb\u003e \u0928 \u001b[31msk-SHORTaBC\u001b[0mDEFGHIJKLMNOP\u001b[0m\n" ,"` + key + `":[1.0,"a\"b"]}`
	want := `{ "id" : 12345678901234567890, "text":"\u003cb\u003e न \u001b[31m[redacted]\u001b[0m\n" ,"[redacted]":[1.0,"a\"b"]}`
	if got := string(JSON([]byte(data))); got != want || !json.Valid([]byte(got)) {
		t.Errorf("JSON = %s\nwant   %s", got, want)
	}
}

func TestLargeOutputIsFast(t *testing.T) {
	const size = 2 << 20
	duration := func(line string) time.Duration {
		text := strings.Repeat(line, size/len(line))
		started := time.Now()
		Event(text)
		return time.Since(started)
	}
	plain := duration("ok      github.com/example/project/internal/package   0.512s\n")
	// Relative to plain text, so that a slow machine or the race detector does not matter.
	limit := 2*time.Second + 20*plain
	t.Logf("plain: %v, limit: %v", plain, limit)
	for name, line := range map[string]string{
		"coloured":         "\x1b[32mok\x1b[0m \x1b[1mproject/internal\x1b[0m 0.512s\n",
		"non-English":      "नमस्ते दुनिया 🙂 ",
		"escapes":          `\u001b[31m\\n`,
		"key starts":       "sk-\u200b",
		"unfinished codes": "\u009d\x1b]\x1b[",
		"only U+0090":      "\u0090", "only U+0098": "\u0098", "only U+009D": "\u009d", "only U+009E": "\u009e", "only U+009F": "\u009f",
		"only ESC ]": "\x1b]", "only ESC P": "\x1bP", "only written": `\u009d`,
	} {
		took := duration(line)
		t.Logf("%s: %v", name, took)
		if took > limit {
			t.Errorf("%s: %v, more than %v", name, took, limit)
		}
	}
}
