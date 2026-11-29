package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const (
	commitA = "0123456789abcdef0123456789abcdef01234567"
	commitB = "fedcba9876543210fedcba9876543210fedcba98"
)

func TestRunValidateNewFields(t *testing.T) {
	failed := func(r *Run) {
		fin := r.CreatedAt.Add(time.Hour)
		r.Phase, r.FinishedAt = PhaseFailed, &fin
	}
	held := func(r *Run) { r.Phase, r.StartedAt = PhaseHeld, nil }
	review := func(r *Run) {
		r.Task = TaskReview
		r.Input.Subject = &RunSubject{Run: "r_subject", Commit: commitA, Attempt: 1}
	}
	tests := []struct {
		name    string
		mutate  func(*Run)
		wantErr string
	}{
		{"working run with no new field", func(*Run) {}, ""},
		{"held with a code", func(r *Run) { held(r); r.HeldReason = HeldCap }, ""},
		{"held with no code", held, "heldReason: "},
		{"held with an unknown code", func(r *Run) { held(r); r.HeldReason = "busy" }, "heldReason: "},
		{"held with a wrong case code", func(r *Run) { held(r); r.HeldReason = "CAP" }, "heldReason: "},
		{"held reason on a working run", func(r *Run) { r.HeldReason = HeldCap }, "heldReason: "},
		{"failed with a rework reason", func(r *Run) { failed(r); r.EndReason = "check_failed" }, ""},
		{"failed with cut_off", func(r *Run) { failed(r); r.EndReason = EndCutOff }, ""},
		{"failed with claim_lost", func(r *Run) { failed(r); r.EndReason = EndClaimLost }, ""},
		{"failed with goal_not_approved", func(r *Run) { failed(r); r.EndReason = EndGoalNotApproved }, ""},
		{"failed with no_process", func(r *Run) { failed(r); r.EndReason = EndNoProcess }, ""},
		{"failed with no reason", failed, "endReason: "},
		{"failed with an unknown reason", func(r *Run) { failed(r); r.EndReason = "oops" }, "endReason: "},
		{"failed with a floor only code", func(r *Run) { failed(r); r.EndReason = "no_review" }, "endReason: "},
		{"end reason on a working run", func(r *Run) { r.EndReason = EndCutOff }, "endReason: "},
		{"end reason on a cancelled run", func(r *Run) {
			fin := r.CreatedAt.Add(time.Hour)
			r.Phase, r.FinishedAt, r.EndReason = PhaseCancelled, &fin, EndCutOff
		}, "endReason: "},
		{"key", func(r *Run) { r.ConcurrencyKey = "ticket:42" }, ""},
		{"key with a space", func(r *Run) { r.ConcurrencyKey = "ticket 42" }, "concurrencyKey: "},
		{"key with a control character", func(r *Run) { r.ConcurrencyKey = "t\n42" }, "concurrencyKey: "},
		{"key too long", func(r *Run) { r.ConcurrencyKey = strings.Repeat("k", 201) }, "concurrencyKey: "},
		{"key not ASCII", func(r *Run) { r.ConcurrencyKey = "t‮42" }, "concurrencyKey: "},
		{"base", func(r *Run) { r.Input.Base = commitA }, ""},
		{"base short", func(r *Run) { r.Input.Base = "9f2c1e7" }, "input.base: "},
		{"base upper case", func(r *Run) { r.Input.Base = strings.ToUpper(commitA) }, "input.base: "},
		{"base a ref name", func(r *Run) { r.Input.Base = "main" }, "input.base: "},
		{"subject on review", review, ""},
		{"review with no subject", func(r *Run) { review(r); r.Input.Subject = nil }, "input.subject: "},
		{"subject on implement", func(r *Run) { r.Input.Subject = &RunSubject{Run: "r_s", Commit: commitA, Attempt: 1} }, "input.subject: "},
		{"subject with no run", func(r *Run) { review(r); r.Input.Subject.Run = "" }, "input.subject.run: "},
		{"subject with a bad run", func(r *Run) { review(r); r.Input.Subject.Run = "r s" }, "input.subject.run: "},
		{"subject with a short commit", func(r *Run) { review(r); r.Input.Subject.Commit = "abc" }, "input.subject.commit: "},
		{"subject with attempt zero", func(r *Run) { review(r); r.Input.Subject.Attempt = 0 }, "input.subject.attempt: "},
		{"claim", func(r *Run) { r.Claim = &RunClaim{Comment: 77} }, ""},
		{"claim released", func(r *Run) { r.Claim = &RunClaim{Comment: 77, Released: true} }, ""},
		{"claim with no comment", func(r *Run) { r.Claim = &RunClaim{} }, "claim.comment: "},
		{"claim with a negative comment", func(r *Run) { r.Claim = &RunClaim{Comment: -3} }, "claim.comment: "},
		{"started on host", func(r *Run) { t := r.CreatedAt; r.StartedOnHost = &t }, ""},
		{"started on host on a queued run", func(r *Run) { t := r.CreatedAt; r.Phase, r.StartedOnHost = PhaseQueued, &t }, "startedOnHost: "},
		{"started on host on a held run", func(r *Run) {
			t := r.CreatedAt
			held(r)
			r.HeldReason, r.StartedOnHost = HeldCap, &t
		}, "startedOnHost: "},
		{"started on host is zero", func(r *Run) { r.StartedOnHost = &time.Time{} }, "startedOnHost: "},
		{"bad id", func(r *Run) { r.ID = "r 1" }, "id: "},
		{"id with a marker break", func(r *Run) { r.ID = "r-->1" }, "id: "},
		{"id of 31 characters", func(r *Run) { r.ID = strings.Repeat("a", 31) }, ""},
		{"id of 32 characters", func(r *Run) { r.ID = strings.Repeat("a", 32) }, "id: "},
		{"id with a dot", func(r *Run) { r.ID = "r.1" }, "id: "},
		{"subject run with a dot", func(r *Run) { review(r); r.Input.Subject.Run = "r.1" }, "input.subject.run: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := validRun()
			tt.mutate(r)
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

func TestRunNewFieldsRoundTripAndStrictParse(t *testing.T) {
	r := validRun()
	host := r.CreatedAt.Add(2 * time.Second)
	r.ConcurrencyKey = "ticket:42"
	r.Input.Base = commitB
	r.Claim = &RunClaim{Comment: 9001}
	r.StartedOnHost = &host
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseRun(data)
	if err != nil {
		t.Fatalf("ParseRun: %v", err)
	}
	if back.ConcurrencyKey != "ticket:42" || back.Input.Base != commitB || back.Claim == nil ||
		back.Claim.Comment != 9001 || back.Claim.Released || back.StartedOnHost == nil || !back.StartedOnHost.Equal(host) {
		t.Errorf("round trip lost data: %+v", back)
	}
	// An unknown key inside the new objects is an error.
	for name, in := range map[string]string{
		"claim extra":   strings.Replace(string(data), `"comment":9001`, `"comment":9001,"x":1`, 1),
		"subject extra": strings.Replace(runJSON, `"promptHash"`, `"subject": {"run":"a","commit":"`+commitA+`","attempt":1,"x":1}, "promptHash"`, 1),
	} {
		if _, err := ParseRun([]byte(in)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// An old record has none of the new fields and must stay valid. This is the
// run JSON of before record 0003.
func TestOldRunRecordStaysValid(t *testing.T) {
	r, err := ParseRun([]byte(runJSON))
	if err != nil {
		t.Fatalf("old record: %v", err)
	}
	data, _ := json.Marshal(r)
	for _, k := range []string{"heldReason", "endReason", "concurrencyKey", "claim", "startedOnHost", "base", "subject"} {
		if strings.Contains(string(data), `"`+k+`"`) {
			t.Errorf("key %q must be omitted when empty: %s", k, data)
		}
	}
}

func TestEndReasonUsesAttempt(t *testing.T) {
	no := []string{EndCutOff, EndClaimLost, EndGoalNotApproved}
	yes := []string{EndNoProcess, "check_failed", "protected_path", "acceptance_regressed", "review_disagrees",
		"person_said_no", "no_change", "bad_result", "deadline", "pull_request_closed"}
	for _, s := range no {
		if !ValidEndReason(s) || EndReasonUsesAttempt(s) {
			t.Errorf("%q must be valid and use no attempt", s)
		}
	}
	for _, s := range yes {
		if !ValidEndReason(s) || !EndReasonUsesAttempt(s) {
			t.Errorf("%q must be valid and use an attempt", s)
		}
	}
	// An empty or unknown reason is never valid, and never "uses no attempt".
	for _, s := range []string{"", "unknown", "Cut_Off"} {
		if ValidEndReason(s) {
			t.Errorf("%q must not be valid", s)
		}
		if !EndReasonUsesAttempt(s) {
			t.Errorf("%q must count as an attempt, the safe reading", s)
		}
	}
}

func TestHeldReasonsAreTheRecordList(t *testing.T) {
	want := []string{"cap", "throttle", "staging_frozen", "level_unset", "level_off", "level_guided", "read_failed",
		"key_busy", "untrusted_trigger", "too_many_cut_offs", "needs_human", "goal_not_approved", "paused", "machine_busy", "waiting_dependency"}
	for _, s := range want {
		if !ValidHeldReason(s) {
			t.Errorf("%q must be a held reason", s)
		}
	}
	if len(HeldReasons()) != len(want) {
		t.Errorf("HeldReasons() = %v, want %d codes", HeldReasons(), len(want))
	}
	if ValidHeldReason("") || ValidHeldReason("done") {
		t.Error("empty and unknown must be invalid")
	}
}
