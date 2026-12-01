package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRunWorkValidate(t *testing.T) {
	tests := []struct {
		name    string
		work    *RunWork
		wantErr string
	}{
		{"none", nil, ""},
		{"changed", &RunWork{Ending: WorkChanged, Harness: HarnessInfo{Name: "claude-code", Version: "2.1.0"}}, ""},
		{"every ending", &RunWork{Ending: WorkQuestion, Harness: HarnessInfo{Name: "codex", Version: "0.5"}}, ""},
		{"unknown ending", &RunWork{Ending: "great", Harness: HarnessInfo{Name: "codex", Version: "0.5"}}, "work.ending: "},
		{"empty ending", &RunWork{Harness: HarnessInfo{Name: "codex", Version: "0.5"}}, "work.ending: "},
		{"no harness name", &RunWork{Ending: WorkFailed, Harness: HarnessInfo{Version: "1"}}, "work.harness.name: "},
		{"no version", &RunWork{Ending: WorkFailed, Harness: HarnessInfo{Name: "codex"}}, "work.harness.version: "},
		{"version with a newline", &RunWork{Ending: WorkFailed, Harness: HarnessInfo{Name: "codex", Version: "1\n2"}}, "work.harness.version: "},
		{"version too long", &RunWork{Ending: WorkFailed, Harness: HarnessInfo{Name: "codex", Version: strings.Repeat("1", 65)}}, "work.harness.version: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := validRun()
			r.Work = tt.work
			err := r.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestRunWorkRoundTripAndAbsentOnOldRows(t *testing.T) {
	r := validRun()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"work"`) {
		t.Fatalf("a run with no work facts must not write the field: %s", data)
	}
	if _, err := ParseRun(data); err != nil {
		t.Fatalf("old row: %v", err)
	}
	r.Work = &RunWork{Ending: WorkTimedOut, Harness: HarnessInfo{Name: "codex", Version: "0.5.1", Model: "m"}}
	data, _ = json.Marshal(r)
	back, err := ParseRun(data)
	if err != nil {
		t.Fatal(err)
	}
	if back.Work == nil || back.Work.Ending != WorkTimedOut || back.Work.Harness.Version != "0.5.1" {
		t.Fatalf("lost: %+v", back.Work)
	}
}

func TestRunStartValidate(t *testing.T) {
	good := func() *Run {
		r := validRun()
		r.Start = &RunStart{ReadyEvent: "LUE_abc123", Visibility: "private"}
		return r
	}
	if err := good().Validate(); err != nil {
		t.Fatalf("good start: %v", err)
	}
	for name, change := range map[string]func(r *Run){
		"empty event":    func(r *Run) { r.Start.ReadyEvent = "" },
		"space in event": func(r *Run) { r.Start.ReadyEvent = " a" },
		"newline":        func(r *Run) { r.Start.ReadyEvent = "a\nb" },
		"unknown vis":    func(r *Run) { r.Start.Visibility = "secret" },
		"empty vis":      func(r *Run) { r.Start.Visibility = "" },
		"event too long": func(r *Run) { r.Start.ReadyEvent = strings.Repeat("a", MaxReadyEventBytes+1) },
	} {
		r := good()
		change(r)
		if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "start.") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
