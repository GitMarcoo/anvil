package task

import "testing"

func TestNewIDIsSafe(t *testing.T) {
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	if !ValidID(id) {
		t.Fatalf("generated unsafe id %q", id)
	}
}

func TestWorkingBranch(t *testing.T) {
	got := WorkingBranch("20260802-120000-abcdef12")
	want := "agent/20260802-120000-abcdef12"
	if got != want {
		t.Fatalf("WorkingBranch() = %q, want %q", got, want)
	}
}
