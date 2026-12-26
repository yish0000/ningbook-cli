package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIndependentTaskCommands(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	const id = "e9ba779b-2e19-4033-84d6-e94a431cf553"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/capabilities" {
			json.NewEncoder(w).Encode(map[string]bool{"cli_task_reminders": true, "task_reminder_updates": true})
			return
		}
		if r.Header.Get("Authorization") == "" {
			t.Error("missing authorization")
		}
		switch {
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/v1/cli/tasks"):
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if r.URL.Path == "/api/v1/cli/tasks/"+id+"/reminder" {
				payload["version"] = payload["version"].(float64) + 1
			} else if payload["text"] == nil && r.URL.Path != "/api/v1/cli/tasks/"+id+"/complete" {
				t.Error(r.URL.Path)
			}
			payload["id"] = id
			if payload["version"] == nil {
				payload["version"] = 1
			}
			json.NewEncoder(w).Encode(payload)
		case r.Method == "GET" && r.URL.Path == "/api/v1/cli/tasks":
			if r.URL.Query().Get("today") == "" {
				t.Error("missing date")
			}
			json.NewEncoder(w).Encode(map[string]any{"items": []map[string]string{{"id": id, "text": "test", "due": "2000-01-01"}}})
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	p, err := selectProfile("task-test", server.URL, "file")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(p.dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = p.saveConfig(); err != nil {
		t.Fatal(err)
	}
	if err = p.saveCredentials(credentials{AccessToken: strings.Repeat("a", 32), GrantID: testGrantID, Scope: "notes.read", AccessExpires: time.Now().Add(time.Hour), GrantExpires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := newCommand(&options{out: &out, errOut: &out})
		cmd.SetArgs(append([]string{"--profile", "task-test", "--json", "task"}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "task"}, time.Now().Format(time.DateOnly)},
		{[]string{"add", "later", "--no-date"}, `"due":null`},
		{[]string{"add", "chosen", "--date", "2028-02-29"}, "2028-02-29"},
		{[]string{"add", "timed", "--date", "2031-05-03", "--time", "19:10", "--timezone", "Asia/Shanghai", "--advance", "10"}, `"reminder_status":"pending_device_sync"`},
		{[]string{"add", "clock", "--time", "07:00"}, `"timezone":"device"`},
		{[]string{"list", "--today"}, "overdue"},
		{[]string{"complete", id}, id},
		{[]string{"reminder", id, "--if-version", "1", "--time", "08:30", "--advance", "5"}, "08:30"},
		{[]string{"reminder", id, "--if-version", "2", "--cancel"}, `"version":3`},
	} {
		result, err := run(tc.args...)
		if err != nil || !strings.Contains(result, tc.want) {
			t.Fatalf("%v: %v %s", tc.args, err, result)
		}
	}
	for _, args := range [][]string{
		{"reminder", id, "--cancel"}, {"reminder", id, "--if-version", "1", "--time", "08:00", "--cancel"}, {"add", "bad", "--time", "24:00"}, {"add", "bad", "--time", "7:30"},
		{"add", "bad", "--advance", "2"}, {"add", "bad", "--timezone", "UTC"},
		{"add", "bad", "--time", "10:00", "--no-date"},
		{"add", "bad", "--time", "10:00", "--timezone", "Invalid/City"},
		{"add", "bad", "--time", "10:00", "--advance", "1441"},
		{"add", " "}, {"add", "test", "--date", "2026-02-29"}, {"add", "test", "--no-date", "--date", "2026-12-19"}, {"complete", "bad"}} {
		if _, err := run(args...); err == nil {
			t.Errorf("accepted invalid arguments %v", args)
		}
	}
}
