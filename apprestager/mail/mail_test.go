package mail

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func writeConfig(t *testing.T, root, name, content string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spaceConfig.yml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFailureEmails(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "org/space", "org: org\nspace: space\nmetadata:\n  contact: team@example.test\n")
	writeConfig(t, root, "other/space", "org: other\nspace: space\nmetadata:\n  contact: other@example.test\n")
	n, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := n.Write(&output); err != nil || output.Len() != 0 {
		t.Fatalf("empty output = %q, error = %v", output.String(), err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := n.AddFailure("org", "space", "app", errors.New("rolling restart failed")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := n.Write(&output); err != nil {
		t.Fatal(err)
	}
	var messages []Message
	if err := json.Unmarshal(output.Bytes(), &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 20 {
		t.Fatalf("got %d messages, want 20", len(messages))
	}
	for _, m := range messages {
		if m.To != "team@example.test" || m.Cc != "" ||
			!strings.Contains(m.Subject, "org/space/app") ||
			!strings.Contains(m.Message, "rolling restart failed") {
			t.Errorf("unexpected message: %+v", m)
		}
	}
	if err := n.AddFailure("missing", "space", "app", errors.New("failure")); err == nil {
		t.Error("expected missing contact error")
	}
	if err := n.AddFailure("org", "space", "app", nil); err == nil {
		t.Error("expected nil failure error")
	}
	if err := n.Write(failingWriter{}); err == nil {
		t.Error("expected output error")
	}
}

func TestFailureEmailEnvironment(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "space", "org: org\nspace: space\nmetadata:\n  contact: team@example.test\n")
	for _, tt := range []struct {
		name, environment, subject, message string
	}{
		{
			name:        "configured",
			environment: " production ",
			subject:     "[production] App restage/restart failed: org/space/app",
			message:     "CF environment: production\n\nRestaging or restarting app app in org org, space space failed.\n\nError: failed\n",
		},
		{
			name:    "unset",
			subject: "App restage/restart failed: org/space/app",
			message: "Restaging or restarting app app in org org, space space failed.\n\nError: failed\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n, err := NewWithEnvironment(root, tt.environment)
			if err != nil {
				t.Fatal(err)
			}
			if err := n.AddFailure("org", "space", "app", errors.New("failed")); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			if err := n.Write(&output); err != nil {
				t.Fatal(err)
			}
			var messages []Message
			if err := json.Unmarshal(output.Bytes(), &messages); err != nil {
				t.Fatal(err)
			}
			if len(messages) != 1 || messages[0].Subject != tt.subject || messages[0].Message != tt.message {
				t.Fatalf("unexpected messages: %+v", messages)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestConfigErrors(t *testing.T) {
	for _, tt := range []struct {
		name, config, wantError string
		duplicate               bool
	}{
		{name: "empty", wantError: "no spaceConfig.yml"},
		{name: "invalid YAML", config: "metadata: [", wantError: "parse"},
		{name: "missing org", config: "space: space", wantError: "missing org or space"},
		{name: "duplicate", config: "org: org\nspace: space", duplicate: true, wantError: "duplicate"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			if tt.config != "" {
				writeConfig(t, root, "one", tt.config)
			}
			if tt.duplicate {
				writeConfig(t, root, "two", tt.config)
			}
			if _, err := New(root); err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("error = %v, want %q", err, tt.wantError)
			}
		})
	}
	if _, err := New(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("expected missing location error")
	}
}

func TestMissingContact(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "space", "org: org\nspace: space\n")
	n, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.AddFailure("org", "space", "app", errors.New("failed")); err == nil {
		t.Fatal("expected missing contact error")
	}
}
