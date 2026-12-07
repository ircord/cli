package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type fakeTag struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	BuiltIn  bool   `json:"builtIn"`
	Channels int    `json:"channels"`
}

// tagBackend keeps a channel tag list like the backend's operator routes do.
type tagBackend struct {
	*httptest.Server
	mu    sync.Mutex
	tags  []fakeTag
	calls atomic.Int32
	// answer, when set, replaces the normal handling of every request.
	answer func(w http.ResponseWriter, r *http.Request) bool
}

func newTagBackend(t *testing.T, token string) *tagBackend {
	t.Helper()
	b := &tagBackend{tags: []fakeTag{{ID: "news", BuiltIn: true, Channels: 3}, {ID: "gallery", BuiltIn: true}, {ID: "food", Name: "Food", Channels: 2}}}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.RawQuery != "" {
			t.Error("incorrect tag request credentials", r.Method, r.URL.Path)
		}
		if b.answer != nil && b.answer(w, r) {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		id, item := strings.CutPrefix(r.URL.Path, "/api/v1/admin/channel-tags/")
		var body struct{ ID, Name string }
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 && json.Unmarshal(raw, &body) != nil {
			t.Error("tag body is not JSON")
		}
		index := -1
		for i, tag := range b.tags {
			if tag.ID == id || (!item && tag.ID == body.ID) {
				index = i
			}
		}
		status := http.StatusOK
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/admin/channel-tags":
		case r.Method == "POST" && r.URL.Path == "/api/v1/admin/channel-tags":
			if index >= 0 {
				problem(w, 409, "This server already has a tag with this ID.")
				return
			}
			if strings.Contains(body.ID, "_") {
				problem(w, 422, "Tag IDs use lowercase letters, digits and hyphens.")
				return
			}
			b.tags = append(b.tags, fakeTag{ID: body.ID, Name: body.Name})
			status = http.StatusCreated
		case r.Method == "PATCH" && item:
			if index < 0 {
				problem(w, 404, "This server has no owner tag with this ID.")
				return
			}
			if b.tags[index].BuiltIn {
				problem(w, 409, "Built-in tags can't be renamed or removed.")
				return
			}
			b.tags[index].Name = body.Name
		case r.Method == "DELETE" && item:
			if index >= 0 && b.tags[index].BuiltIn {
				problem(w, 409, "Built-in tags can't be renamed or removed.")
				return
			}
			if index >= 0 {
				b.tags = append(b.tags[:index], b.tags[index+1:]...)
			}
		default:
			t.Error("unexpected tag request", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"tags": b.tags, "maxOwnerTags": 32})
	}))
	t.Cleanup(b.Close)
	return b
}

func tagSetup(t *testing.T) (*tagBackend, string) {
	t.Helper()
	cleanEnvironment(t)
	token := strings.Repeat("ab", 32)
	t.Setenv("IRCORD_ADMIN_TOKEN", token)
	return newTagBackend(t, token), token
}

func TestTagsListAddRenameRemove(t *testing.T) {
	backend, token := tagSetup(t)
	code, out, errOut := execute(t, "--server", backend.URL, "tags", "list")
	if code != 0 || errOut != "" || !regexp.MustCompile(`Channel tags · 1 of 32 owner tags`).MatchString(out) ||
		!regexp.MustCompile(`news\s+Built-in · 3 channels`).MatchString(out) || !regexp.MustCompile(`food\s+Food · 2 channels`).MatchString(out) {
		t.Fatalf("list: code=%d out=%s err=%s", code, out, errOut)
	}

	code, out, errOut = execute(t, "--json", "--server", backend.URL, "tags", "add", "game-night", "Game night")
	var list struct {
		Tags []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			BuiltIn bool   `json:"builtIn"`
		} `json:"tags"`
		MaxOwnerTags int `json:"maxOwnerTags"`
	}
	if code != 0 || errOut != "" || json.Unmarshal([]byte(out), &list) != nil || len(list.Tags) != 4 || list.Tags[3].ID != "game-night" || list.Tags[3].Name != "Game night" || list.MaxOwnerTags != 32 || strings.Contains(out, "$schema") {
		t.Fatalf("add: code=%d out=%s err=%s", code, out, errOut)
	}

	code, out, errOut = execute(t, "--server", backend.URL, "tags", "rename", "food", "Cooking")
	if code != 0 || errOut != "" || !strings.Contains(out, "Tag renamed · food") || !regexp.MustCompile(`food\s+Cooking · 2 channels`).MatchString(out) {
		t.Fatalf("rename: code=%d out=%s err=%s", code, out, errOut)
	}

	code, out, errOut = execute(t, "--server", backend.URL, "tags", "remove", "food")
	if code != 0 || errOut != "" || !strings.Contains(out, "Tag removed · food") || !regexp.MustCompile(`Removed from\s+2 channels`).MatchString(out) || regexp.MustCompile(`(?m)^\s+food\s`).MatchString(out) {
		t.Fatalf("remove: code=%d out=%s err=%s", code, out, errOut)
	}
	// Repeating a removal finishes one that failed partway, so the output never claims
	// that nothing changed.
	code, out, errOut = execute(t, "--server", backend.URL, "tags", "remove", "food")
	if code != 0 || errOut != "" || !strings.Contains(out, "Tag not on the list · food") || !regexp.MustCompile(`Channels\s+none carry it now`).MatchString(out) || strings.Contains(out, "nothing changed") {
		t.Fatalf("repeated remove: code=%d out=%s err=%s", code, out, errOut)
	}
	if strings.Contains(out, token) {
		t.Fatal("admin token in output")
	}
}

func TestTagsRefusalsAndExitCodes(t *testing.T) {
	for _, c := range []struct {
		name   string
		args   []string
		answer func(http.ResponseWriter, *http.Request) bool
		code   int
		says   string
	}{
		{"id-taken", []string{"add", "news", "News"}, nil, 6, "already has a tag"},
		{"built-in-rename", []string{"rename", "news", "Headlines"}, nil, 6, "Built-in tags"},
		{"built-in-remove", []string{"remove", "gallery"}, nil, 6, "Built-in tags"},
		{"broken-rule", []string{"add", "bad_id", "Bad"}, nil, 2, "lowercase letters"},
		{"unknown-tag", []string{"rename", "missing", "Missing"}, nil, 5, "no owner tag"},
		{"no-accounts", []string{"list"}, func(w http.ResponseWriter, _ *http.Request) bool {
			problem(w, 501, "this backend has no IRCord accounts")
			return true
		}, 5, "no IRCord accounts"},
		// A bare 404 is a backend without these routes, not a missing tag.
		{"no-route", []string{"rename", "food", "Cooking"}, func(w http.ResponseWriter, r *http.Request) bool {
			http.NotFound(w, r)
			return true
		}, 4, "not offered by this backend"},
		{"admin-rejected", []string{"add", "film", "Film"}, func(w http.ResponseWriter, _ *http.Request) bool {
			problem(w, 401, "admin authentication required")
			return true
		}, 3, "admin authentication rejected"},
		// A schema check's reasons are in errors; the submitted value is never shown.
		{"schema-rule", []string{"add", "Bad_ID", "Bad"}, func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"status":422,"detail":"validation failed","errors":[{"message":"expected string to match pattern ^[a-z0-9][a-z0-9-]{0,23}$","location":"body.id","value":"echoed-value"}]}`))
			return true
		}, 2, "validation failed (body.id expected string to match pattern"},
		{"body-too-large", []string{"add", "film", strings.Repeat("n", 5000)}, func(w http.ResponseWriter, _ *http.Request) bool {
			problem(w, 413, "request body is too large limit=4096 bytes")
			return true
		}, 2, "too large"},
		{"unavailable", []string{"list"}, func(w http.ResponseWriter, _ *http.Request) bool {
			problem(w, 503, "The tag list couldn't be saved.")
			return true
		}, 4, "couldn't be saved"},
		{"malformed", []string{"list"}, func(w http.ResponseWriter, _ *http.Request) bool {
			_, _ = w.Write([]byte(`{"tags":[{"id":"food","channels":-1}],"maxOwnerTags":32}`))
			return true
		}, 4, "invalid channel tag response"},
		{"missing-list", []string{"list"}, func(w http.ResponseWriter, _ *http.Request) bool {
			_, _ = w.Write([]byte(`{"maxOwnerTags":32}`))
			return true
		}, 4, "invalid channel tag response"},
	} {
		t.Run(c.name, func(t *testing.T) {
			backend, token := tagSetup(t)
			backend.answer = c.answer
			code, out, errOut := execute(t, append([]string{"--json", "--server", backend.URL, "tags"}, c.args...)...)
			var failure struct {
				Error string
				Code  int
			}
			if code != c.code || out != "" || json.Unmarshal([]byte(errOut), &failure) != nil || failure.Code != c.code || !strings.Contains(failure.Error, c.says) || strings.Contains(errOut, token) || strings.Contains(errOut, "echoed-value") {
				t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
			}
		})
	}
}

func TestTagsInputIsCheckedBeforeAnyRequest(t *testing.T) {
	backend, _ := tagSetup(t)
	for _, args := range [][]string{
		{"tags", "add", "food"},
		{"tags", "add", "", "Food"},
		{"tags", "add", "film", "  "},
		{"tags", "rename", "food", ""},
		{"tags", "remove", ""},
		// "." and ".." would take the request off the tag route.
		{"tags", "remove", ".."},
		{"tags", "rename", ".", "Dot"},
		{"tags", "add", "..", "Dots"},
		{"tags", "remove", "food", "extra"},
		{"tags", "list", "extra"},
	} {
		code, out, errOut := execute(t, append([]string{"--json", "--server", backend.URL}, args...)...)
		if code != 2 || out != "" || !json.Valid([]byte(errOut)) {
			t.Fatalf("%q: code=%d out=%s err=%s", args, code, out, errOut)
		}
	}
	if backend.calls.Load() != 0 {
		t.Fatal("the backend was called with unusable input")
	}
}

func TestTagsTextOutputStripsControlSequences(t *testing.T) {
	backend, _ := tagSetup(t)
	backend.tags = append(backend.tags, fakeTag{ID: "evil\x1b[31m", Name: "Red\x1b[0m‮"})
	code, out, errOut := execute(t, "--server", backend.URL, "tags", "list")
	if code != 0 || errOut != "" || strings.ContainsAny(out, "\x1b‮") || !strings.Contains(out, "Red") {
		t.Fatalf("code=%d out=%q err=%s", code, out, errOut)
	}
	// A timed-out change may still finish, so the message says how to check.
	release := make(chan struct{})
	defer close(release)
	backend.answer = func(http.ResponseWriter, *http.Request) bool {
		<-release
		return true
	}
	code, _, errOut = execute(t, "--server", backend.URL, "--timeout", "200ms", "tags", "rename", "food", "Cooking")
	if code != 4 || !strings.Contains(errOut, "ircordctl tags list") {
		t.Fatalf("timeout: code=%d err=%s", code, errOut)
	}
}

func TestTagsRemoveStopsWhenTheFirstReadTimesOut(t *testing.T) {
	backend, _ := tagSetup(t)
	release := make(chan struct{})
	defer close(release)
	var deletes atomic.Int32
	backend.answer = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == "DELETE" {
			deletes.Add(1)
			return false
		}
		<-release
		return true
	}
	// Nothing was sent that changes the server, so the message doesn't say it may finish.
	code, _, errOut := execute(t, "--server", backend.URL, "--timeout", "200ms", "tags", "remove", "food")
	if code != 4 || !strings.Contains(errOut, "timed out") || strings.Contains(errOut, "may still finish") || deletes.Load() != 0 {
		t.Fatalf("code=%d err=%s deletes=%d", code, errOut, deletes.Load())
	}
}
